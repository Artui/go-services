package conformance_test

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	services "github.com/Artui/go-services"
	"github.com/Artui/go-services/adkx"
	"github.com/Artui/go-services/aguiadk"
	"github.com/Artui/go-services/aguistore"
	"github.com/Artui/go-services/aguix"
	"google.golang.org/adk/v2/agent/llmagent"
	"google.golang.org/adk/v2/memory"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/genai"
)

// recorder calls the tool its last turn names, then answers, and keeps what it
// was last asked.
type recorder struct {
	mu    sync.Mutex
	asked []string
}

func (*recorder) Name() string { return "recorder" }

func (*recorder) Capabilities() model.Capabilities { return model.Capabilities{} }

func (r *recorder) GenerateContent(_ context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	asked := make([]string, 0, len(req.Contents))
	for _, c := range req.Contents {
		for _, p := range c.Parts {
			switch {
			case p.FunctionCall != nil:
				asked = append(asked, fmt.Sprintf("%s calls %s %v", c.Role, p.FunctionCall.Name, p.FunctionCall.Args["id"]))
			case p.FunctionResponse != nil:
				asked = append(asked, fmt.Sprintf("%s answers %s %v", c.Role, p.FunctionResponse.Name, p.FunctionResponse.Response["id"]))
			case p.InlineData != nil:
				asked = append(asked, fmt.Sprintf("%s sends %q", c.Role, p.InlineData.Data))
			default:
				asked = append(asked, c.Role+": "+p.Text)
			}
		}
	}
	r.mu.Lock()
	r.asked = asked
	r.mu.Unlock()

	reply := genai.NewContentFromText("Done.", genai.RoleModel)
	for _, name := range []string{"find_author", "retire_author"} {
		if asked[len(asked)-1] == "user: "+name {
			reply = &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{
				ID: fmt.Sprintf("c%d", len(asked)), Name: name, Args: map[string]any{"id": 7},
			}}}}
		}
	}
	return func(yield func(*model.LLMResponse, error) bool) {
		yield(&model.LLMResponse{Content: reply, TurnComplete: true}, nil)
	}
}

func (r *recorder) saw(t *testing.T, want ...string) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if !slices.Equal(r.asked, want) {
		t.Errorf("the model was asked\n %q, want\n %q", r.asked, want)
	}
}

// pointed serves the bridge on Runs.Handler with checkpoints, over one store.
type pointed struct {
	http.Handler
	store   *aguistore.SQL
	memory  *aguistore.ADKMemory
	model   *recorder
	retired int
}

func newPointed(t *testing.T) *pointed {
	t.Helper()
	ctx := context.Background()
	db, _ := openStore(t, filepath.Join(t.TempDir(), "agent.db"))
	mem, err := aguistore.OpenADKMemory(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	store, err := aguistore.OpenSQL(ctx, db, aguistore.WithMemory(mem, aguiadk.AppName))
	if err != nil {
		t.Fatal(err)
	}
	p := &pointed{store: store, memory: mem, model: &recorder{}}

	yes := true
	reg := services.New[struct{}](nil)
	services.MustRegister(reg, services.Spec[struct{}, retireIn, retireIn]{
		Name: "find_author", Description: "Find an author.", Kind: services.Query,
		Run: func(c services.Ctx[struct{}], in retireIn) (retireIn, error) {
			_, err := aguiadk.PublishSuggestions(c.Context, "next", "Retire the author")
			return in, err
		},
	})
	services.MustRegister(reg, services.Spec[struct{}, retireIn, retireIn]{
		Name: "retire_author", Description: "Retire an author for good.", Kind: services.Mutation, Destructive: &yes,
		Run: func(_ services.Ctx[struct{}], in retireIn) (retireIn, error) {
			p.retired++
			return in, nil
		},
	})
	tools, err := adkx.Toolset(reg, adkx.Anonymous)
	if err != nil {
		t.Fatal(err)
	}
	approval := aguiadk.NewApproval(reg.Entries())
	root, err := llmagent.New(llmagent.Config{
		Name: "recorder", Model: p.model, Toolsets: []tool.Toolset{approval.Gate(tools)},
	})
	if err != nil {
		t.Fatal(err)
	}
	bridge, err := aguiadk.New(root, aguiadk.WithUserID(caller), aguiadk.WithThreadStore(store),
		aguiadk.WithApproval(approval), aguiadk.WithAttachments(store), aguiadk.WithMemory(mem))
	if err != nil {
		t.Fatal(err)
	}
	runs := aguistore.NewRuns(store, caller, aguistore.WithCheckpoints())
	agent, err := runs.Handler(bridge)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/agent/", agent)
	mux.Handle("/threads/", http.StripPrefix("/threads", aguistore.Handler(store, caller, aguistore.WithRuns(runs))))
	p.Handler = asUser("alice", mux)
	return p
}

// atFinish calls read as RUN_FINISHED is written, before its client has it.
type atFinish struct {
	*httptest.ResponseRecorder
	read func()
}

func (w atFinish) Write(frame []byte) (int, error) {
	if strings.Contains(string(frame), `"RUN_FINISHED"`) {
		w.read()
	}
	return w.ResponseRecorder.Write(frame)
}

// send posts in and returns the thread as it read when the run finished.
func (p *pointed) send(t *testing.T, path string, in aguix.RunInput) []string {
	t.Helper()
	body, _ := json.Marshal(in)
	var thread []string
	w := atFinish{httptest.NewRecorder(), func() { thread = p.thread(t, in.ThreadID) }}
	p.ServeHTTP(w, httptest.NewRequest("POST", path, strings.NewReader(string(body))))
	if w.Code != http.StatusOK || thread == nil {
		t.Fatalf("POST %s answered %d without finishing:\n%s", path, w.Code, w.Body)
	}
	return thread
}

func (p *pointed) thread(t *testing.T, id string) []string {
	t.Helper()
	code, body := get(t, p, "/threads/"+id+"/")
	var thread struct{ Messages []json.RawMessage }
	if err := json.Unmarshal([]byte(body), &thread); err != nil || code != http.StatusOK {
		t.Fatalf("the thread %s: %d %s", id, code, body)
	}
	messages := make([]string, len(thread.Messages))
	for i, m := range thread.Messages {
		messages[i] = string(m)
	}
	return messages
}

func turn(thread, run, id, text string) aguix.RunInput {
	return aguix.RunInput{ThreadID: thread, RunID: run, Messages: []aguix.Message{
		{ID: id, Role: "user", Content: aguix.TextContent(text)},
	}}
}

// startWithFile runs th1's first turn: a file, a call, its answer and an activity.
func (p *pointed) startWithFile(t *testing.T) []string {
	t.Helper()
	file := aguistore.Attachment{ID: "f1", Name: "note.txt", Mime: "text/plain", Size: 4}
	if err := p.store.PutAttachment(context.Background(), "alice", file, []byte("note")); err != nil {
		t.Fatal(err)
	}
	in := turn("th1", "r1", "u1", "Look at this")
	in.Messages[0].Metadata = json.RawMessage(`{"attachments":[{"id":"f1","name":"note.txt"}]}`)
	p.send(t, "/agent/", in)
	p.model.saw(t, "user: Look at this", `user sends "note"`)
	source := p.send(t, "/agent/resume/r1/", turn("th1", "r2", "u2", "find_author"))
	if !slices.ContainsFunc(source, func(m string) bool { return strings.Contains(m, aguiadk.SuggestionsActivityType) }) {
		t.Fatalf("the thread holds no activity: %s", source)
	}
	return source
}

// The turns startWithFile leaves, as the next request carries them.
var firstTurns = []string{
	"user: Look at this", `user sends "note"`, "model: Done.",
	"user: find_author", "model calls find_author 7", "user answers find_author 7", "model: Done.",
}

func TestAForkThroughTheBridgeGoesOnFromItsSourcesTurns(t *testing.T) {
	p := newPointed(t)
	source := p.startWithFile(t)

	fork := p.send(t, "/agent/fork/r2/", turn("th2", "r3", "u3", "And then?"))
	p.model.saw(t, append(slices.Clone(firstTurns), "user: And then?")...)
	if len(fork) != len(source)+2 || !slices.Equal(fork[:len(source)], source) {
		t.Errorf("the fork read back as it finished as\n %s, want the source's\n %s, the turn and its answer", fork, source)
	}
	if got := p.thread(t, "th1"); !slices.Equal(got, source) {
		t.Errorf("the source changed to %s", got)
	}

	p.send(t, "/agent/fork/r1/", turn("th3", "r4", "u4", "Why?"))
	p.model.saw(t, append(slices.Clone(firstTurns[:3]), "user: Why?")...)
}

func TestAResumeThroughTheBridgeGoesOnWithTheThread(t *testing.T) {
	p := newPointed(t)
	source := p.startWithFile(t)
	got := p.send(t, "/agent/resume/r2/", turn("th1", "r3", "u3", "And then?"))
	p.model.saw(t, append(slices.Clone(firstTurns), "user: And then?")...)
	if len(got) != len(source)+2 || !slices.Equal(got[:len(source)], source) {
		t.Errorf("the thread became %s", got)
	}
}

func TestAnApprovalSentTwiceWithCheckpointsRunsOnce(t *testing.T) {
	p := newPointed(t)
	p.send(t, "/agent/", turn("th1", "r1", "u1", "retire_author"))
	_, body := get(t, p, "/threads/")
	var list struct {
		Threads []struct {
			RunID      string `json:"run_id"`
			Interrupts []aguix.Interrupt
		}
	}
	if err := json.Unmarshal([]byte(body), &list); err != nil || len(list.Threads) != 1 ||
		list.Threads[0].RunID != "r1" || len(list.Threads[0].Interrupts) != 1 {
		t.Fatalf("the parked thread: %s %v", body, err)
	}
	if code, body := refused(t, p, "/agent/fork/r1/", turn("th2", "r2", "u2", "Go on")); code != http.StatusNotFound {
		t.Errorf("a fork of the parked run answered %d %s", code, body)
	}
	answer := aguix.RunInput{ThreadID: "th1", RunID: "r3", Resume: []aguix.ResumeEntry{{
		InterruptID: list.Threads[0].Interrupts[0].ID, Status: "resolved", Payload: json.RawMessage(`{"approved":true}`),
	}}}
	p.send(t, "/agent/resume/r1/", answer)
	answer.RunID = "r4"
	if code, body := refused(t, p, "/agent/resume/r1/", answer); code != http.StatusNotFound || p.retired != 1 {
		t.Errorf("the same approval again answered %d %s, and the call ran %d times", code, body, p.retired)
	}
	p.send(t, "/agent/fork/r3/", turn("th2", "r5", "u2", "Go on"))
	p.model.saw(t, "user: retire_author", "model calls retire_author 7", "user answers retire_author 7", "model: Done.", "user: Go on")
}

func refused(t *testing.T, h http.Handler, path string, in aguix.RunInput) (int, string) {
	t.Helper()
	body, _ := json.Marshal(in)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", path, strings.NewReader(string(body))))
	return w.Code, w.Body.String()
}

// A fork is a session of its own, so the memory holds the shared turns twice,
// and deleting the source forgets only its own.
func TestAForksMemoryOutlivesItsSource(t *testing.T) {
	p := newPointed(t)
	p.send(t, "/agent/", turn("th1", "r1", "u1", "My locker code is 4417."))
	p.send(t, "/agent/fork/r1/", turn("th2", "r2", "u2", "Thanks."))
	recalled := func() int {
		res, err := p.memory.SearchMemory(context.Background(), &memory.SearchRequest{AppName: aguiadk.AppName, UserID: "alice", Query: "locker"})
		if err != nil {
			t.Fatal(err)
		}
		return len(res.Memories)
	}
	if n := recalled(); n != 2 {
		t.Errorf("the turn is remembered %d times", n)
	}
	w := httptest.NewRecorder()
	p.ServeHTTP(w, httptest.NewRequest("DELETE", "/threads/th1/", nil))
	if n := recalled(); w.Code != http.StatusNoContent || n != 1 {
		t.Errorf("after the source's delete (%d) the turn is remembered %d times", w.Code, n)
	}
	p.send(t, "/agent/fork/r2/", turn("th3", "r3", "u3", "Still there?"))
	p.model.saw(t, "user: My locker code is 4417.", "model: Done.", "user: Thanks.", "model: Done.", "user: Still there?")
}
