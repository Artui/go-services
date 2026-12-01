package aguistore

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Artui/go-services/aguix"
)

// faultyLog is a store whose thread load fails when loadFails, and whose
// ReadLog call number readFails fails.
type faultyLog struct {
	*Memory
	loadFails bool
	readFails int
	reads     int
}

func (f *faultyLog) LoadThread(ctx context.Context, userID, threadID string) ([]aguix.Message, bool, error) {
	if f.loadFails {
		return nil, false, errDisk
	}
	return f.Memory.LoadThread(ctx, userID, threadID)
}

func (f *faultyLog) ReadLog(ctx context.Context, userID, threadID string, after int64, limit int) (LogPage, bool, error) {
	f.reads++
	if f.reads == f.readFails {
		return LogPage{}, false, errDisk
	}
	return f.Memory.ReadLog(ctx, userID, threadID, after, limit)
}

// cutWriter is a response whose writes fail once it has taken budget bytes.
type cutWriter struct {
	*httptest.ResponseRecorder
	budget int
}

func (w *cutWriter) Write(p []byte) (int, error) {
	if len(p) > w.budget {
		return 0, errDisk
	}
	w.budget -= len(p)
	return w.ResponseRecorder.Write(p)
}

func logged(t *testing.T, s RunLog, frames ...string) {
	t.Helper()
	for i, frame := range frames {
		appendEvent(t, s, "alice", "th1", "r1", int64(i+1), frame)
	}
}

const (
	runOpened  = `{"type":"RUN_STARTED","threadId":"th1","runId":"r1"}`
	textOpened = `{"type":"TEXT_MESSAGE_START","messageId":"m1","role":"assistant"}`
)

func get(h http.Handler, w http.ResponseWriter, ctx context.Context, path string, sse bool) {
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	r.Header.Set("X-User", "alice")
	if sse {
		r.Header.Set("Accept", "text/event-stream")
	}
	h.ServeHTTP(w, r)
}

func TestTheEventsRouteReportsTheStoreFailing(t *testing.T) {
	for _, c := range []struct {
		name string
		log  *faultyLog
		sse  bool
	}{
		{"a page", &faultyLog{readFails: 1}, false},
		{"the thread", &faultyLog{loadFails: true}, true},
		{"the log", &faultyLog{readFails: 1}, true},
	} {
		c.log.Memory = NewMemory()
		logged(t, c.log, runOpened)
		w := httptest.NewRecorder()
		get(mount(c.log), w, context.Background(), "/threads/th1/events/", c.sse)
		if w.Code != http.StatusInternalServerError {
			t.Errorf("%s: %d %s", c.name, w.Code, w.Body)
		}
	}
	log := &faultyLog{Memory: NewMemory(), readFails: 2}
	logged(t, log, runOpened, textOpened)
	w := httptest.NewRecorder()
	get(mount(log), w, context.Background(), "/threads/th1/events/", true)
	if w.Code != http.StatusOK || strings.Count(w.Body.String(), "data:") != 3 {
		t.Errorf("a failed read while following ends the stream quietly: %s", w.Body)
	}
}

func TestAReplayStopsWhenItsClientIsGone(t *testing.T) {
	s := NewMemory()
	logged(t, s, runOpened, textOpened, `{"type":"TEXT_MESSAGE_CONTENT","messageId":"m1","delta":"Hi"}`)
	whole := httptest.NewRecorder()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	get(mount(s), whole, ctx, "/threads/th1/events/", true)
	if !strings.Contains(whole.Body.String(), `"Hi"`) {
		t.Fatalf("%s", whole.Body)
	}
	// Cut in the head, then in the first logged frame.
	for _, budget := range []int{0, strings.Index(whole.Body.String(), "id: ") + 2} {
		w := &cutWriter{ResponseRecorder: httptest.NewRecorder(), budget: budget}
		get(mount(s), w, context.Background(), "/threads/th1/events/", true)
		if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "id: ") {
			t.Errorf("budget %d: %d %s", budget, w.Code, w.Body)
		}
	}
}

func TestAHeartbeatToAGoneClientEndsTheStream(t *testing.T) {
	s := NewMemory()
	logged(t, s, runOpened)
	whole := httptest.NewRecorder()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	get(mount(s), whole, ctx, "/threads/th1/events/", true)
	w := &cutWriter{ResponseRecorder: httptest.NewRecorder(), budget: whole.Body.Len()}
	get(mount(s, WithWatch(time.Hour, time.Nanosecond, 0)), w, context.Background(), "/threads/th1/events/", true)
	if w.Body.String() != whole.Body.String() {
		t.Errorf("%s", w.Body)
	}
}

func TestTheFoldSkipsWhatItCannotPlace(t *testing.T) {
	if got := decodeFrame([]byte("null")); len(got) != 0 {
		t.Errorf("null: %v", got)
	}
	if got := decodeFrame([]byte("{")); len(got) != 0 {
		t.Errorf("a broken frame: %v", got)
	}
	if head, cut := replayHead(nil, nil, 3); head != nil || cut != 0 {
		t.Errorf("an empty log: %v %d", head, cut)
	}
	f := newFold()
	for _, raw := range []string{
		`{"type":"TEXT_MESSAGE_CONTENT","messageId":"m9","delta":"x"}`,
		`{"type":"TEXT_MESSAGE_CONTENT","delta":"x"}`,
		`{"type":"TOOL_CALL_ARGS","toolCallId":"c9","delta":"{}"}`,
	} {
		f.add(decodeFrame([]byte(raw)), []byte(raw))
	}
	if len(f.messages) != 0 || len(f.open) != 0 {
		t.Errorf("%v %v", f.messages, f.open)
	}
}

func TestRunsLeavesAloneWhatItDidNotStart(t *testing.T) {
	runs := NewRuns(brokenLog{NewMemory()}, userFromContext)
	ctx := context.WithValue(context.Background(), ctxUser{}, "alice")
	in := aguix.RunInput{ThreadID: "th1", RunID: "r1"}
	runs.Observe(ctx, in, aguix.TextMessageStart("m1"))
	runs.Observe(ctx, in, aguix.RunStarted("th1", "r1"))
	runs.Observe(ctx, aguix.RunInput{ThreadID: "th1", RunID: "r0"}, aguix.TextMessageStart("m1"))
	if runs.changes("alice", "th1", "r0") != nil || runs.changes("alice", "th1", "r1") == nil {
		t.Error("the live run is not the one started")
	}
	r := newRigWith(t, NewMemory(), story(), false)
	r.run(t, "alice", runInput("th1", "r1", askHello))
	if _, ok := readLog(t, r.store, "alice", "th1", 0, 0); ok {
		t.Error("a run was logged with no observer")
	}
}

func TestACancelToAGoneClientReportsTheWrite(t *testing.T) {
	runs := NewRuns(NewMemory(), userFromContext)
	ctx := context.WithValue(context.Background(), ctxUser{}, "alice")
	in := aguix.RunInput{ThreadID: "th1", RunID: "r1"}
	runs.Observe(ctx, in, aguix.RunStarted("th1", "r1"))
	runs.Observe(ctx, in, aguix.TextMessageStart("m1"))
	agent := runs.Agent(aguix.AgentFunc(func(ctx context.Context, _ aguix.RunInput, _ *aguix.Stream) error {
		runs.Cancel("alice", "th1")
		<-ctx.Done()
		return ctx.Err()
	}))
	stream, err := aguix.NewStream(&cutWriter{ResponseRecorder: httptest.NewRecorder()})
	if err != nil {
		t.Fatal(err)
	}
	if err := agent.Run(ctx, in, stream); !errors.Is(err, errDisk) {
		t.Errorf("%v", err)
	}
}

func TestWithInputKeepsTheTurnAfterTheLastReply(t *testing.T) {
	raw := withInput([]byte(`{"type":"RUN_STARTED"}`), aguix.RunInput{ThreadID: "th1", RunID: "r1"})
	var got struct {
		Input struct {
			Messages []any `json:"messages"`
		} `json:"input"`
	}
	if err := json.Unmarshal(raw, &got); err != nil || got.Input.Messages == nil || len(got.Input.Messages) != 0 {
		t.Errorf("%s %v", raw, err)
	}
}
