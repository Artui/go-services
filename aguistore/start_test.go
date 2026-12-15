package aguistore

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Artui/go-services/aguix"
)

// newServedRig mounts the agent through Runs.Handler, the wiring that claims a
// thread, detaches and resumes.
func newServedRig(t *testing.T, s logStore, agent aguix.Agent, opts ...RunsOption) *rig {
	t.Helper()
	return newServedRigWith(t, s, agent, userFromContext, nil, opts...)
}

// newServedRigWith resolves users with userID and, given ended, says on it
// when the agent's handler has answered a request.
func newServedRigWith(
	t *testing.T, s logStore, agent aguix.Agent, userID func(context.Context) (string, error), ended chan<- struct{},
	opts ...RunsOption,
) *rig {
	t.Helper()
	runs := NewRuns(s, userID, opts...)
	agentHandler, err := runs.Handler(agent)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/agent/", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		agentHandler.ServeHTTP(w, req)
		if ended != nil {
			ended <- struct{}{}
		}
	}))
	mux.Handle("/threads/", http.StripPrefix("/threads",
		Handler(s, userFromContext, WithRuns(runs), WithWatch(5*time.Millisecond, 0, 0))))
	server := httptest.NewServer(byHeader(mux))
	// A test that failed with a run still held open would otherwise wait on it forever.
	t.Cleanup(func() { server.CloseClientConnections(); server.Close() })
	return &rig{store: s, runs: runs, server: server}
}

func detachedInput(thread, run string, messages ...string) string {
	return strings.TrimSuffix(runInput(thread, run, messages...), "}") + `,"forwardedProps":{"detach":true}}`
}

// startAndLeave posts input as alice, waits for the agent to start, then hangs up.
func (r *rig) startAndLeave(t *testing.T, input string, started <-chan struct{}) {
	t.Helper()
	ctx, hangUp := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, r.server.URL+"/agent/", strings.NewReader(input))
		req.Header.Set("X-User", "alice")
		// The hang-up may come before the headers do, which is no failure here.
		if resp, err := r.server.Client().Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
	<-started
	hangUp()
	<-done
}

func TestASecondStartOnARunningThreadIsAConflictNamingTheRun(t *testing.T) {
	started, open := make(chan struct{}), make(chan struct{})
	r := newServedRig(t, NewMemory(), holding(started, open))
	first := make(chan string)
	go func() { first <- r.run(t, "alice", runInput("th1", "r1", askHello)) }()
	<-started

	status, header, body := r.read(t, http.MethodPost, "/agent/", "alice", runInput("th1", "r2", askHello))
	var got map[string]string
	_ = json.Unmarshal([]byte(body), &got)
	if status != http.StatusConflict || header.Get("Content-Type") != "application/json" ||
		got["thread_id"] != "th1" || got["run_id"] != "r1" || got["error"] == "" {
		t.Fatalf("%d %s %s", status, header.Get("Content-Type"), body)
	}
	close(open)
	<-first
	if ends := types(r.run(t, "alice", runInput("th1", "r3", askHello))); ends[len(ends)-1] != "RUN_FINISHED" {
		t.Errorf("the thread stayed held after its run ended: %v", ends)
	}
}

func TestAnotherUsersThreadOfTheSameIDIsNotHeld(t *testing.T) {
	started, open := make(chan struct{}), make(chan struct{})
	r := newServedRig(t, NewMemory(), holding(started, open))
	first := make(chan string)
	go func() { first <- r.run(t, "alice", runInput("th1", "r1", askHello)) }()
	<-started
	status, _, body := r.read(t, http.MethodPost, "/agent/", "bob", runInput("th1", "r2", askHello))
	close(open)
	<-first
	if status != http.StatusOK {
		t.Errorf("%d %s", status, body)
	}
}

// holding is an agent whose first run says so on started and waits for open.
func holding(started chan<- struct{}, open <-chan struct{}) aguix.Agent {
	var once sync.Once
	return aguix.AgentFunc(func(ctx context.Context, _ aguix.RunInput, out *aguix.Stream) error {
		for _, ev := range halfSaid {
			if err := out.Emit(ev); err != nil {
				return err
			}
		}
		first := false
		once.Do(func() { first = true; close(started) })
		if first {
			select {
			case <-open:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return out.Emit(aguix.TextMessageEnd("m1"))
	})
}

func TestADetachedRunOutlivesItsRequestAndReplaysToItsFinish(t *testing.T) {
	started, open, ended := make(chan struct{}), make(chan struct{}), make(chan struct{}, 1)
	r := newServedRigWith(t, NewMemory(), holding(started, open), userFromContext, ended, WithDetach(time.Minute))
	r.startAndLeave(t, detachedInput("th1", "r1", askHello), started)
	<-ended // the server saw the client leave, so a run tied to its request is over

	if page, ok := readLog(t, r.store, "alice", "th1", 0, 0); !ok || page.Status != StatusRunning {
		t.Fatalf("the run did not outlive its request: %+v", page)
	}
	close(open)
	if page := await(t, r.store, "alice", "th1"); page.Status != StatusIdle {
		t.Fatalf("%+v", page)
	}
	got := strings.Join(types(r.replay(t, "alice", "th1", 0)), " ")
	if !strings.HasSuffix(got, "TEXT_MESSAGE_END 5:RUN_FINISHED") {
		t.Errorf("the replay is %s", got)
	}
}

func TestADetachedRunStreamsToAClientThatStays(t *testing.T) {
	r := newServedRig(t, NewMemory(), emit(halfSaid...), WithDetach(time.Minute))
	status, _, body := r.read(t, http.MethodPost, "/agent/", "alice", detachedInput("th1", "r1", askHello))
	if got := strings.Join(types(body), " "); status != http.StatusOK ||
		got != "RUN_STARTED TEXT_MESSAGE_START TEXT_MESSAGE_CONTENT RUN_FINISHED" {
		t.Errorf("%d %s", status, got)
	}
}

// finishPanicsOnce is a store whose first FinishLog panics, so that run's log
// never lets its thread go.
type finishPanicsOnce struct {
	*Memory
	panicked atomic.Bool
}

func (s *finishPanicsOnce) FinishLog(ctx context.Context, userID, threadID, runID, status, reason string) error {
	if s.panicked.CompareAndSwap(false, true) {
		panic("the store broke")
	}
	return s.Memory.FinishLog(ctx, userID, threadID, runID, status, reason)
}

func TestADetachedRunWhoseLogNeverEndsLetsItsThreadGo(t *testing.T) {
	store := &finishPanicsOnce{Memory: NewMemory()}
	r := newServedRig(t, store, emit(halfSaid...), WithDetach(time.Minute))
	r.read(t, http.MethodPost, "/agent/", "alice", detachedInput("th1", "r1", askHello))
	if !store.panicked.Load() {
		t.Fatal("the store never panicked")
	}
	if status, _, body := r.read(t, http.MethodPost, "/agent/", "alice", detachedInput("th1", "r2", askHello)); status != http.StatusOK {
		t.Errorf("the next run answered %d %s", status, body)
	}
}

func TestADetachWithNoBoundEndsWithItsClient(t *testing.T) {
	started := make(chan struct{})
	r := newServedRig(t, NewMemory(), gated(started, nil, halfSaid, nil))
	r.startAndLeave(t, detachedInput("th1", "r1", askHello), started)
	if page := await(t, r.store, "alice", "th1"); page.Status != StatusFailed || page.Reason != "interrupted" {
		t.Errorf("%+v", page)
	}
}

func TestAStartThatDoesNotAskToDetachEndsWithItsClientUnderWithDetach(t *testing.T) {
	started := make(chan struct{})
	r := newServedRig(t, NewMemory(), gated(started, nil, halfSaid, nil), WithDetach(time.Minute))
	r.startAndLeave(t, runInput("th1", "r1", askHello), started)
	if page := await(t, r.store, "alice", "th1"); page.Status != StatusFailed || page.Reason != "interrupted" {
		t.Errorf("%+v", page)
	}
}

func TestADetachedRunWhoseAgentPanickedReplaysAsInterrupted(t *testing.T) {
	var mu sync.Mutex
	var reported []error
	started := make(chan struct{})
	r := newServedRig(t, NewMemory(), aguix.AgentFunc(func(_ context.Context, in aguix.RunInput, out *aguix.Stream) error {
		if in.RunID != "r1" {
			return nil
		}
		for _, ev := range halfSaid {
			_ = out.Emit(ev)
		}
		close(started)
		panic("the agent broke")
	}), WithDetach(time.Minute), WithLogErrors(func(err error) {
		mu.Lock()
		reported = append(reported, err)
		mu.Unlock()
	}))
	r.startAndLeave(t, detachedInput("th1", "r1", askHello), started)
	page := await(t, r.store, "alice", "th1")
	body := r.replay(t, "alice", "th1", 0)
	if page.Status != StatusFailed || page.Reason != "interrupted" || !strings.HasSuffix(strings.TrimSpace(body),
		`data: {"code":"interrupted","message":"the run ended without finishing","type":"RUN_ERROR"}`) {
		t.Errorf("%+v\n%s", page, body)
	}
	// The claim goes with the run, so the thread starts again.
	waitFor(t, func() bool {
		status, _, _ := r.read(t, http.MethodPost, "/agent/", "alice", runInput("th1", "r2", askHello))
		return status == http.StatusOK
	})
	mu.Lock()
	defer mu.Unlock()
	if len(reported) != 1 || !strings.Contains(reported[0].Error(), "the agent broke") {
		t.Errorf("the panic was reported as %v", reported)
	}
}

func TestCancelReachesADetachedRun(t *testing.T) {
	started := make(chan struct{})
	r := newServedRig(t, NewMemory(), gated(started, nil, halfSaid, nil), WithDetach(time.Minute))
	r.startAndLeave(t, detachedInput("th1", "r1", askHello), started)
	if status, _, body := r.read(t, http.MethodPost, "/threads/th1/cancel/", "alice", ""); status != http.StatusAccepted {
		t.Fatalf("%d %s", status, body)
	}
	if page := await(t, r.store, "alice", "th1"); page.Status != StatusIdle {
		t.Fatalf("%+v", page)
	}
	body := r.replay(t, "alice", "th1", 0)
	if !strings.Contains(body, `"outcome":{"type":"cancelled"}`) || !strings.Contains(body, "TEXT_MESSAGE_END") {
		t.Errorf("%s", body)
	}
}

func TestADetachedRunEndsAtItsBound(t *testing.T) {
	started := make(chan struct{})
	r := newServedRig(t, NewMemory(), gated(started, nil, halfSaid, nil), WithDetach(20*time.Millisecond))
	r.startAndLeave(t, detachedInput("th1", "r1", askHello), started)
	if page := await(t, r.store, "alice", "th1"); page.Status != StatusIdle {
		t.Errorf("%+v", page)
	}
}

func TestTheStartRefusesWhatAguixWould(t *testing.T) {
	r := newServedRig(t, NewMemory(), emit(), WithMaxBodyBytes(64))
	for _, c := range []struct {
		method, body string
		want         int
	}{
		{http.MethodGet, "", http.StatusMethodNotAllowed},
		{http.MethodPost, "{", http.StatusBadRequest},
		{http.MethodPost, `{"threadId":"th1"}`, http.StatusBadRequest},
		{http.MethodPost, runInput("th1", "r1", askHello, askHello), http.StatusBadRequest},
	} {
		if status, _, body := r.read(t, c.method, "/agent/", "alice", c.body); status != c.want {
			t.Errorf("%s %s answered %d: %s", c.method, c.body, status, body)
		}
	}
}

func TestAnAnonymousStartIsNeitherClaimedNorDetached(t *testing.T) {
	started, open := make(chan struct{}), make(chan struct{})
	r := newServedRig(t, NewMemory(), holding(started, open), WithDetach(time.Minute))
	first := make(chan string)
	go func() { first <- r.run(t, "", detachedInput("th1", "r1")) }()
	<-started
	// The second anonymous run is not refused: nobody owns the thread to claim it.
	status, _, _ := r.read(t, http.MethodPost, "/agent/", "", runInput("th1", "r2"))
	close(open)
	<-first
	if status != http.StatusOK {
		t.Errorf("an anonymous start answered %d", status)
	}
	if _, ok := readLog(t, r.store, "", "th1", 0, 0); ok {
		t.Error("an anonymous run was logged")
	}
}

func TestTheRelayStopsAtItsClient(t *testing.T) {
	w := &relay{w: failingWriter{httptest.NewRecorder()}, attached: true, detached: true}
	if n, err := w.Write([]byte("data: {}\n\n")); n != 10 || err != nil {
		t.Errorf("a detached relay reported %d %v", n, err)
	}
	if w.attached {
		t.Error("the relay kept writing to a client that failed")
	}
	w.WriteHeader(http.StatusOK)
	w.Flush()
	w.Header().Set("X", "y")
	if _, err := w.Write([]byte("data: {}\n\n")); err != nil {
		t.Error(err)
	}
}

func TestAnAttachedRelayReportsItsClientGone(t *testing.T) {
	w := &relay{w: failingWriter{httptest.NewRecorder()}, attached: true, parent: "r1"}
	if _, err := w.Write([]byte(runStartedFrame + "}\n\n")); err == nil {
		t.Error("an attached relay hid its client leaving from the run")
	}
}

func TestHandlerNeedsAnAgent(t *testing.T) {
	if _, err := NewRuns(NewMemory(), userFromContext).Handler(nil); err == nil {
		t.Error("a handler with no agent was built")
	}
}

func TestARunItsLogNeverSawLetsItsThreadGo(t *testing.T) {
	var calls atomic.Int32
	// The claim resolves the user, and every later lookup fails, so the log sees nothing.
	firstOnly := func(ctx context.Context) (string, error) {
		if calls.Add(1) == 1 {
			return "alice", nil
		}
		return "", nil
	}
	r := newServedRigWith(t, NewMemory(), emit(), firstOnly, nil)
	r.run(t, "alice", runInput("th1", "r1", askHello))
	calls.Store(0)
	if status, _, body := r.read(t, http.MethodPost, "/agent/", "alice", runInput("th1", "r2", askHello)); status != http.StatusOK {
		t.Errorf("the thread stayed held: %d %s", status, body)
	}
}

func TestARunStartedTwiceUnderOneIDLogsOnce(t *testing.T) {
	started, open := make(chan struct{}), make(chan struct{})
	r := newRig(t, NewMemory(), holding(started, open))
	first := make(chan string)
	go func() { first <- r.run(t, "alice", runInput("th1", "r1", askHello)) }()
	<-started
	r.run(t, "alice", runInput("th1", "r1", askHello))
	close(open)
	<-first
	if got := strings.Count(r.replay(t, "alice", "th1", 0), `"type":"RUN_STARTED"`); got != 1 {
		t.Errorf("the log holds %d RUN_STARTED frames", got)
	}
}

type failingWriter struct{ *httptest.ResponseRecorder }

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("gone") }

// waitFor polls cond until it holds.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("the condition never held")
}
