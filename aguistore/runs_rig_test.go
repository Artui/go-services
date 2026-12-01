package aguistore

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Artui/go-services/aguix"
)

var update = flag.Bool("update", false, "rewrite the SSE transcripts under testdata")

// golden compares a body with its transcript, which scripts/agui-wire's
// verify-transcripts.mjs reads through the client's own schemas and verifier.
func golden(t *testing.T, name, body string) {
	t.Helper()
	path := filepath.Join("testdata", "agui", "transcripts", name)
	got := []byte(strings.TrimSuffix(body, "\n"))
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run the tests with -update to write it)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s drifted from the transcript:\ngot:\n%s\nwant:\n%s", name, got, want)
	}
}

// rig is a server as the package doc wires one: the agent's runs logged by
// Runs, and the threads routes that replay and cancel them.
type rig struct {
	store  logStore
	runs   *Runs
	server *httptest.Server
}

func newRig(t *testing.T, s logStore, agent aguix.Agent, opts ...HandlerOption) *rig {
	t.Helper()
	return newRigWith(t, s, agent, true, opts...)
}

// newRigWith wires the agent's handler with Runs's options only when observed.
func newRigWith(t *testing.T, s logStore, agent aguix.Agent, observed bool, opts ...HandlerOption) *rig {
	t.Helper()
	runs := NewRuns(s, userFromContext)
	var options []aguix.Option
	if observed {
		options = runs.Options()
	}
	agentHandler, err := aguix.Handler(runs.Agent(agent), options...)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/agent/", agentHandler)
	mux.Handle("/threads/", http.StripPrefix("/threads",
		Handler(s, userFromContext, append([]HandlerOption{WithRuns(runs), WithWatch(5*time.Millisecond, 0, 0)}, opts...)...)))
	server := httptest.NewServer(byHeader(mux))
	t.Cleanup(server.Close)
	return &rig{store: s, runs: runs, server: server}
}

func runInput(thread, run string, messages ...string) string {
	return `{"threadId":"` + thread + `","runId":"` + run + `","protocolVersion":"1.0","messages":[` +
		strings.Join(messages, ",") + `]}`
}

const askHello = `{"id":"u1","role":"user","content":"hello"}`

// request sends one request as user and returns the response, its body open.
func (r *rig) request(t *testing.T, ctx context.Context, method, path, user, body string, headers ...string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, method, r.server.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-User", user)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := r.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// read sends one request and reads its whole body.
func (r *rig) read(t *testing.T, method, path, user, body string, headers ...string) (int, http.Header, string) {
	t.Helper()
	resp := r.request(t, context.Background(), method, path, user, body, headers...)
	defer func() { _ = resp.Body.Close() }()
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, string(got)
}

func (r *rig) run(t *testing.T, user, input string) string {
	t.Helper()
	status, _, body := r.read(t, http.MethodPost, "/agent/", user, input)
	if status != http.StatusOK {
		t.Fatalf("the run answered %d: %s", status, body)
	}
	return body
}

func (r *rig) replay(t *testing.T, user, thread string, after int64) string {
	t.Helper()
	status, header, body := r.read(t, http.MethodGet,
		"/threads/"+thread+"/events/?after="+itoa(after), user, "", "Accept", "text/event-stream")
	if status != http.StatusOK || header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("the replay answered %d %s: %s", status, header.Get("Content-Type"), body)
	}
	return body
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

// types lists a body's frames by type, with each SSE id it carries.
func types(body string) []string {
	var out []string
	id := ""
	scanner := bufio.NewScanner(strings.NewReader(body))
	scanner.Buffer(nil, 1<<20)
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "id: "):
			id = strings.TrimPrefix(line, "id: ") + ":"
		case strings.HasPrefix(line, "data: "):
			var f struct {
				Type string `json:"type"`
			}
			_ = json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &f)
			out = append(out, id+f.Type)
			id = ""
		}
	}
	return out
}

// emit is an agent that streams events in order.
func emit(events ...aguix.Event) aguix.Agent {
	return aguix.AgentFunc(func(_ context.Context, _ aguix.RunInput, out *aguix.Stream) error {
		for _, ev := range events {
			if err := out.Emit(ev); err != nil {
				return err
			}
		}
		return nil
	})
}

// story is a run with one of each item a replay re-opens.
func story() aguix.Agent {
	return emit(
		aguix.ReasoningStart("rs1"),
		aguix.ReasoningMessageStart("rm1"),
		aguix.ReasoningMessageContent("rm1", "thinking"),
		aguix.ReasoningMessageEnd("rm1"),
		aguix.ReasoningEnd("rs1"),
		aguix.TextMessageStart("m1"),
		aguix.TextMessageContent("m1", "Looking "),
		aguix.TextMessageContent("m1", "it up."),
		aguix.TextMessageEnd("m1"),
		aguix.ToolCallStart("c1", "lookup", "m1"),
		aguix.ToolCallArgs("c1", json.RawMessage(`{"q":`)),
		aguix.ToolCallArgs("c1", json.RawMessage(`"x"}`)),
		aguix.ToolCallEnd("c1"),
		aguix.ToolCallResult("t1", "c1", "found", ""),
		aguix.ToolCallStart("c2", "fetch", ""),
		aguix.ToolCallArgs("c2", json.RawMessage(`{}`)),
		aguix.ToolCallEnd("c2"),
		aguix.SubagentStarted("sa1", "helper", "c1"),
		aguix.TextMessageStart("m2").WithSubagentRunID("sa1"),
		aguix.TextMessageContent("m2", "sub").WithSubagentRunID("sa1"),
		aguix.TextMessageEnd("m2").WithSubagentRunID("sa1"),
		aguix.SubagentFinished("sa1"),
		aguix.TextMessageStart("m3"),
		aguix.TextMessageContent("m3", "Done."),
		aguix.TextMessageEnd("m3"),
	)
}
