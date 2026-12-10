package aguistore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	services "github.com/Artui/go-services"
)

func yes() *bool { b := true; return &b }
func no() *bool  { b := false; return &b }

// waitingIn is a store whose thread waits on run, saved at the store clock.
func waitingIn(t *testing.T, s RunStore, thread, run string) {
	t.Helper()
	ctx := context.Background()
	must(t, s.SaveThread(ctx, "alice", thread, nil))
	if _, _, err := s.StartRun(ctx, "alice", thread, run, nil); err != nil {
		t.Fatal(err)
	}
	must(t, s.FinishRun(ctx, "alice", thread, run, StatusWaiting, "", json.RawMessage(approvalFor(run))))
}

// approvalFor is the interrupt aguiadk's Approval parks for call tc-<run>, as interruptFor builds it.
func approvalFor(run string) string {
	return `[{"id":"int-tc-` + run + `","reason":"tool_call","message":"Approve refund({})?",` +
		`"toolCallId":"tc-` + run + `",` +
		`"responseSchema":{"properties":{"approved":{"type":"boolean"},"editedArgs":{"type":"object"}},"required":["approved"],"type":"object"},` +
		`"metadata":{"destructive":false,"kind":"approval"}}]`
}

// clockAt returns a clock fixed at minute past the epoch hour.
func clockAt(minute *int) func() time.Time {
	return func() time.Time { return time.Date(2026, 12, 1, 12, *minute, 0, 0, time.UTC) }
}

// twoAgents is a directory over two Go agents, each with a waiting thread:
// the support agent's saved at 12:02, the billing agent's at 12:01.
func twoAgents(t *testing.T, change ...func(*DirectoryAgent)) http.Handler {
	t.Helper()
	minute := 2
	support := NewMemory(WithClock(clockAt(&minute)))
	waitingIn(t, support, "th-s", "r-s")
	minute = 1
	billing := NewMemory(WithClock(clockAt(&minute)))
	waitingIn(t, billing, "th-b", "r-b")
	agents := []DirectoryAgent{
		{
			ID: "support", Name: "Support", Description: "Answers questions", Endpoint: "/support/agent/",
			ThreadsURL: "/support/threads/", Store: support, UserID: userFromContext, Resumable: true,
			Capabilities: Capabilities{
				Transport:      &TransportCapabilities{Streaming: yes(), Websocket: no()},
				HumanInTheLoop: &HumanInTheLoopCapabilities{Approvals: yes(), ApproveWithEdits: no()},
				MultiAgent:     &MultiAgentCapabilities{Supported: no()},
			},
		},
		{
			ID: "billing", Name: "Billing", Endpoint: "/billing/agent", Store: billing, UserID: userFromContext,
		},
	}
	for _, c := range change {
		c(&agents[0])
	}
	h, err := Directory(agents...)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func dirGet(t *testing.T, h http.Handler, path, user string, headers ...string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if user != "" {
		req.Header.Set("X-User", user)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	byHeader(h).ServeHTTP(rec, req)
	return rec
}

func TestTheDirectoryListsEachAgentWithItsRoutesAndCapabilities(t *testing.T) {
	rec := dirGet(t, twoAgents(t), "/home/agents/", "alice")
	want := `{"agents":[` +
		`{"id":"support","name":"Support","description":"Answers questions","endpoint":"/support/agent/",` +
		`"tools_url":null,"threads_url":"/support/threads/","runs_url":null,"skills_url":null,` +
		`"skill_editor_url":null,"routines_url":null,"attachments_url":null,"transcribe_url":null,` +
		`"capabilities":{"transport":{"streaming":true,"websocket":false},"multiAgent":{"supported":false},` +
		`"humanInTheLoop":{"approvals":true,"approveWithEdits":false}}},` +
		`{"id":"billing","name":"Billing","description":"","endpoint":"/billing/agent",` +
		`"tools_url":null,"threads_url":null,"runs_url":null,"skills_url":null,` +
		`"skill_editor_url":null,"routines_url":null,"attachments_url":null,"transcribe_url":null,` +
		`"capabilities":{}}]}`
	if rec.Code != http.StatusOK || rec.Body.String() != want {
		t.Fatalf("%d\n%s\nwant\n%s", rec.Code, rec.Body, want)
	}
	writeDirectoryFixture(t, "agents.json", rec.Body.Bytes())
	etag := rec.Header().Get("ETag")
	if again := dirGet(t, twoAgents(t), "/agents", "alice", "If-None-Match", etag); etag == "" || again.Code != http.StatusNotModified {
		t.Errorf("%q answered %d", etag, again.Code)
	}
}

func TestTheEntryDeclaresTheSkillsAndAttachmentsRoutesTheHostServes(t *testing.T) {
	h := twoAgents(t, func(a *DirectoryAgent) {
		a.SkillsURL, a.AttachmentsURL = "/support/skills/", "/support/attachments/"
	})
	body := dirGet(t, h, "/agents", "alice").Body.String()
	for _, want := range []string{
		`"skills_url":"/support/skills/","skill_editor_url":null`,
		`"attachments_url":"/support/attachments/","transcribe_url":null`,
		`"endpoint":"/billing/agent","tools_url":null,"threads_url":null,"runs_url":null,"skills_url":null`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s in\n%s", want, body)
		}
	}
}

func TestEveryCapabilityKeyIsCamelCaseAndAFalseIsKept(t *testing.T) {
	declared := Capabilities{
		Identity:  &IdentityCapabilities{Name: "n", Type: "t", Description: "d", Version: "1", Provider: "p", DocumentationURL: "u", Metadata: map[string]any{"k": 1}},
		Transport: &TransportCapabilities{Streaming: no(), Websocket: no(), HTTPBinary: no(), PushNotifications: no(), Resumable: no()},
		Tools:     &ToolsCapabilities{Supported: no(), Items: json.RawMessage(`[]`), ParallelCalls: no(), ClientProvided: no()},
		Output:    &OutputCapabilities{StructuredOutput: no(), SupportedMimeTypes: []string{"text/plain"}},
		State:     &StateCapabilities{Snapshots: no(), Deltas: no(), Memory: no(), PersistentState: no()},
		MultiAgent: &MultiAgentCapabilities{
			Supported: no(), Delegation: no(), Handoffs: no(), Subagents: json.RawMessage(`[]`),
		},
		Reasoning: &ReasoningCapabilities{Supported: no(), Streaming: no(), Encrypted: no()},
		Multimodal: &MultimodalCapabilities{
			Input:  &MultimodalInputCapabilities{Image: no(), Audio: no(), Video: no(), PDF: no(), File: no()},
			Output: &MultimodalOutputCapabilities{Image: no(), Audio: no()},
		},
		Execution: &ExecutionCapabilities{CodeExecution: no(), Sandboxed: no(), MaxIterations: new(int), MaxExecutionTime: new(float64)},
		HumanInTheLoop: &HumanInTheLoopCapabilities{
			Supported: no(), Approvals: no(), Interventions: no(), Feedback: no(), Interrupts: no(), ApproveWithEdits: no(),
		},
		Custom: map[string]any{"x": false},
	}
	encoded, _ := json.Marshal(declared)
	want := `{"identity":{"name":"n","type":"t","description":"d","version":"1","provider":"p","documentationUrl":"u","metadata":{"k":1}},` +
		`"transport":{"streaming":false,"websocket":false,"httpBinary":false,"pushNotifications":false,"resumable":false},` +
		`"tools":{"supported":false,"items":[],"parallelCalls":false,"clientProvided":false},` +
		`"output":{"structuredOutput":false,"supportedMimeTypes":["text/plain"]},` +
		`"state":{"snapshots":false,"deltas":false,"memory":false,"persistentState":false},` +
		`"multiAgent":{"supported":false,"delegation":false,"handoffs":false,"subagents":[]},` +
		`"reasoning":{"supported":false,"streaming":false,"encrypted":false},` +
		`"multimodal":{"input":{"image":false,"audio":false,"video":false,"pdf":false,"file":false},"output":{"image":false,"audio":false}},` +
		`"execution":{"codeExecution":false,"sandboxed":false,"maxIterations":0,"maxExecutionTime":0},` +
		`"humanInTheLoop":{"supported":false,"approvals":false,"interventions":false,"feedback":false,"interrupts":false,"approveWithEdits":false},` +
		`"custom":{"x":false}}`
	if string(encoded) != want {
		t.Errorf("%s\nwant\n%s", encoded, want)
	}
	writeDirectoryFixture(t, "capabilities.json", encoded)
	if empty, _ := json.Marshal(Capabilities{Transport: &TransportCapabilities{}, Multimodal: &MultimodalCapabilities{}}); string(empty) != `{"transport":{},"multimodal":{}}` {
		t.Errorf("undeclared keys were sent: %s", empty)
	}
}

// writeDirectoryFixture records a body for the wire check against the client's schemas.
func writeDirectoryFixture(t *testing.T, name string, body []byte) {
	t.Helper()
	path := filepath.Join("testdata", "agui", "directory", name)
	if os.Getenv("AGUISTORE_UPDATE_DIRECTORY") == "" {
		if stored, err := os.ReadFile(path); err != nil || string(stored) != string(body)+"\n" {
			t.Errorf("%s drifted from the body; rerun with AGUISTORE_UPDATE_DIRECTORY=1", path)
		}
		return
	}
	must(t, os.MkdirAll(filepath.Dir(path), 0o755))
	must(t, os.WriteFile(path, append(body, '\n'), 0o644))
}

type inboxBody struct {
	Threads []struct {
		ThreadID   string          `json:"thread_id"`
		AgentID    string          `json:"agent_id"`
		Status     string          `json:"status"`
		RunID      *string         `json:"run_id"`
		Interrupts json.RawMessage `json:"interrupts"`
		UpdatedAt  string          `json:"updated_at"`
	} `json:"threads"`
}

func inbox(t *testing.T, h http.Handler, path, user string) (int, inboxBody, string) {
	t.Helper()
	rec := dirGet(t, h, path, user)
	var body inboxBody
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
	}
	return rec.Code, body, rec.Body.String()
}

func TestTheInboxListsAWaitingRowFromEitherAgentNewestFirst(t *testing.T) {
	status, body, raw := inbox(t, twoAgents(t), "/inbox/", "alice")
	if status != http.StatusOK || len(body.Threads) != 2 {
		t.Fatalf("%d %s", status, raw)
	}
	s, b := body.Threads[0], body.Threads[1]
	if s.AgentID != "support" || s.ThreadID != "th-s" || s.Status != StatusWaiting || s.RunID == nil || *s.RunID != "r-s" {
		t.Errorf("the support row: %s", raw)
	}
	if b.AgentID != "billing" || b.ThreadID != "th-b" || b.Status != StatusWaiting || string(b.Interrupts) != approvalFor("r-b") {
		t.Errorf("the billing row: %s", raw)
	}
	if b.RunID != nil {
		t.Errorf("an agent that answers no resume advertised its run: %s", raw)
	}
	writeDirectoryFixture(t, "inbox.json", []byte(raw))
}

func TestTheInboxBreaksATieInAgentOrder(t *testing.T) {
	minute := 0
	first, second := NewMemory(WithClock(clockAt(&minute))), NewMemory(WithClock(clockAt(&minute)))
	must(t, second.SaveThread(context.Background(), "alice", "a", nil))
	must(t, first.SaveThread(context.Background(), "alice", "z", nil))
	h, _ := Directory(
		DirectoryAgent{ID: "one", Endpoint: "/1", Store: first, UserID: userFromContext},
		DirectoryAgent{ID: "two", Endpoint: "/2", Store: second, UserID: userFromContext},
	)
	if _, body, raw := inbox(t, h, "/inbox", "alice"); len(body.Threads) != 2 || body.Threads[0].AgentID != "one" {
		t.Errorf("%s", raw)
	}
}

func TestTheInboxLimitCapsEachAgentsShare(t *testing.T) {
	minute := 0
	one, two := NewMemory(WithClock(clockAt(&minute))), NewMemory(WithClock(clockAt(&minute)))
	for i := range 3 {
		minute = i
		must(t, one.SaveThread(context.Background(), "alice", fmt.Sprint("one-", i), nil))
		must(t, two.SaveThread(context.Background(), "alice", fmt.Sprint("two-", i), nil))
	}
	h, _ := Directory(
		DirectoryAgent{ID: "one", Endpoint: "/1", Store: one, UserID: userFromContext, ListLimit: 1},
		DirectoryAgent{ID: "two", Endpoint: "/2", Store: two, UserID: userFromContext},
	)
	for path, want := range map[string]int{"/inbox": 4, "/inbox?limit=2": 3, "/inbox?limit=5": 4, "/inbox?limit=0": 4, "/inbox?limit=x": 4} {
		if _, body, raw := inbox(t, h, path, "alice"); len(body.Threads) != want {
			t.Errorf("%s listed %d, want %d: %s", path, len(body.Threads), want, raw)
		}
	}
}

func TestTheInboxListsAStoreWithoutRunsAndSkipsAnAgentWithNone(t *testing.T) {
	m := NewMemory()
	waitingIn(t, m, "th1", "r1")
	h, _ := Directory(
		DirectoryAgent{ID: "plain", Endpoint: "/p", Store: plainStore{m}, UserID: userFromContext, Resumable: true},
		DirectoryAgent{ID: "none", Endpoint: "/n", UserID: userFromContext},
	)
	_, body, raw := inbox(t, h, "/inbox", "alice")
	if len(body.Threads) != 1 || body.Threads[0].Status != "" || body.Threads[0].RunID != nil {
		t.Errorf("%s", raw)
	}
}

func TestTheInboxIsEmptyNotNull(t *testing.T) {
	h, _ := Directory(DirectoryAgent{ID: "none", Endpoint: "/n", UserID: userFromContext})
	if _, _, raw := inbox(t, h, "/inbox", "alice"); raw != `{"threads":[]}` {
		t.Errorf("%s", raw)
	}
}

func TestTheDirectoryListsOnlyTheAgentsThatAdmitTheCaller(t *testing.T) {
	deny := func(err error) func(*DirectoryAgent) {
		return func(a *DirectoryAgent) {
			a.UserID = func(context.Context) (string, error) { return "", err }
		}
	}
	h := twoAgents(t, deny(services.ErrPermission))
	rec := dirGet(t, h, "/agents/", "alice")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"support"`) || !strings.Contains(rec.Body.String(), `"billing"`) {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	if _, body, raw := inbox(t, h, "/inbox/", "alice"); len(body.Threads) != 1 || body.Threads[0].AgentID != "billing" {
		t.Errorf("%s", raw)
	}
	for _, c := range []struct {
		name string
		h    http.Handler
		user string
		want int
	}{
		{"anonymous to both", twoAgents(t), "", http.StatusUnauthorized},
		{"refused by both", twoAgents(t), "denied", http.StatusForbidden},
		{"anonymous to one, refused by the other", twoAgents(t, deny(services.ErrPermission)), "", http.StatusUnauthorized},
		{"an error that is no refusal", twoAgents(t, deny(errors.New("down"))), "denied", http.StatusUnauthorized},
	} {
		for _, path := range []string{"/agents/", "/inbox/"} {
			if rec := dirGet(t, c.h, path, c.user); rec.Code != c.want {
				t.Errorf("%s on %s answered %d, want %d", c.name, path, rec.Code, c.want)
			}
		}
	}
}

func TestTheDirectoryServesOnlyGetOnItsTwoRoutes(t *testing.T) {
	h := twoAgents(t)
	if rec := dirGet(t, h, "/home/threads/", "alice"); rec.Code != http.StatusNotFound {
		t.Errorf("another route answered %d", rec.Code)
	}
	req := httptest.NewRequest(http.MethodPost, "/inbox/", nil)
	req.Header.Set("X-User", "alice")
	rec := httptest.NewRecorder()
	byHeader(h).ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET" {
		t.Errorf("a post answered %d", rec.Code)
	}
}

// failingList fails every list.
type failingList struct{ *Memory }

func (failingList) ListThreads(context.Context, string, int) ([]Thread, error) { return nil, errLost }

func TestTheInboxAnswersAStoreErrorWith500(t *testing.T) {
	h, _ := Directory(DirectoryAgent{ID: "a", Endpoint: "/a", Store: failingList{NewMemory()}, UserID: userFromContext})
	if rec := dirGet(t, h, "/inbox", "alice"); rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "lost") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

func TestTheInboxWatchStreamsTheMergedRows(t *testing.T) {
	h := twoAgents(t).(*directory)
	h.watchTiming = watchTiming{poll: time.Millisecond, heartbeat: 0, watchFor: 20 * time.Millisecond}
	rec := dirGet(t, h, "/inbox/", "alice", "Accept", "text/event-stream")
	body := rec.Body.String()
	if rec.Header().Get("Content-Type") != "text/event-stream" || strings.Count(body, "data: ") != 1 ||
		!strings.Contains(body, `"agent_id":"support"`) || !strings.Contains(body, `"agent_id":"billing"`) {
		t.Errorf("%s", body)
	}
}

func TestADirectoryRefusesAnAgentItCannotServe(t *testing.T) {
	ok := DirectoryAgent{ID: "a", Endpoint: "/a", UserID: userFromContext}
	for name, agents := range map[string][]DirectoryAgent{
		"none":        nil,
		"no id":       {{Endpoint: "/a", UserID: userFromContext}},
		"no endpoint": {{ID: "a", UserID: userFromContext}},
		"no user":     {{ID: "a", Endpoint: "/a"}},
		"a repeat":    {ok, ok},
	} {
		if h, err := Directory(agents...); err == nil || h != nil || !strings.HasPrefix(err.Error(), "aguistore: Directory") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestAWaitingThreadNamesItsRunOnlyWhereARunsHandlerResumesIt(t *testing.T) {
	eachLog(t, func(t *testing.T, m logStore) {
		waitingIn(t, m.(RunStore), "th1", "r1")
		for _, c := range []struct {
			opts []HandlerOption
			want string
		}{
			{nil, ""},
			{[]HandlerOption{WithRuns(NewRuns(m, userFromContext))}, `"run_id":"r1"`},
		} {
			rec := dirGet(t, Handler(m, userFromContext, c.opts...), "/", "alice")
			if got := strings.Contains(rec.Body.String(), `"run_id"`); got != (c.want != "") || !strings.Contains(rec.Body.String(), c.want) {
				t.Errorf("%s", rec.Body)
			}
		}
	})
}
