package aguistore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	services "github.com/Artui/go-services"
	"github.com/Artui/go-services/aguix"
)

// WithDetach lets a run that asks to outlive its request, with "detach": true
// in its forwardedProps, do so, ending at timeout as aguix.WithRunTimeout
// ends a run. Without it such a run ends with its client, since nobody may
// come back to stop it.
func WithDetach(timeout time.Duration) RunsOption {
	return func(r *Runs) { r.detachFor = timeout }
}

// WithMaxBodyBytes caps the run input Runs.Handler reads, and hands the same
// cap to aguix; services.DefaultMaxBodyBytes by default.
func WithMaxBodyBytes(limit int64) RunsOption {
	return func(r *Runs) { r.maxBody = limit }
}

// Handler serves agent over AG-UI as aguix.Handler does, wrapped by Agent and
// logged by Options, and claims each run's thread before its stream opens:
//
//   - POST / starts a run. A start on a thread another run of the user's
//     holds answers 409 {"error", "thread_id", "run_id"}, naming that run;
//   - with WithDetach, a run whose forwardedProps carries "detach": true goes
//     on after its client leaves. Its response streams the run while the
//     client stays, and its log replays it after;
//   - POST /resume/<run_id>/ answers the run the thread is parked on: 404
//     {"error", "run_id"} unless it is parked on run_id (the store's run status
//     decides where it names a run, otherwise the thread's log), 400 naming in
//     "unanswered" each interrupt its resume leaves out, and otherwise a run
//     whose RUN_STARTED carries parentRunId: run_id. An agent such as aguiadk's
//     bridge rebuilds a resume from the stored thread.
//
// With WithCheckpoints it also serves the web component's runs surface, whose
// data-runs-url is this handler's URL followed by runs/:
//
//   - GET /runs/ lists {"runs": [{run_id, thread_id, parent_run_id,
//     started_at, continuable, preview}]}, the user's newest 50;
//   - POST /resume/<run_id>/ with no resume entries, for a run the thread is not
//     parked on, starts a run on run_id's own thread from the messages run_id
//     left there, followed by each user message posted that they do not hold.
//     The thread is then cut to those messages and the new exchange;
//   - POST /fork/<run_id>/ starts the same run on a thread the store does not
//     hold, and leaves run_id's as it was. A thread the store holds answers 409
//     {"error", "run_id", "thread_id"}, naming run_id.
//
// Either answers 404 {"error", "run_id"} for a run the user does not have or
// that left no point, 409 for a runId that is run_id, and 400 for no new user
// message. Without WithCheckpoints every fork is that 404.
//
// A run whose body is not UTF-8, or whose threadId or runId holds a NUL, is
// refused with 400, signed in or not, and a run_id in a path that is not text
// is the 404 of a run the user does not have.
//
// The path is matched from its end, so the handler serves with or without
// http.StripPrefix. An anonymous run is neither claimed nor detached, and the
// index, a resume and a fork refuse one with 401, or 403 for an error wrapping
// services.ErrPermission. The claim is this process's, as the run is: a start
// served by another process is not refused. Pass neither aguix.WithObserver nor
// aguix.WithOnFinish in opts, as the log needs both.
func (r *Runs) Handler(agent aguix.Agent, opts ...aguix.Option) (http.Handler, error) {
	if agent == nil {
		return nil, errors.New("aguistore: Handler needs an agent")
	}
	if r.keepPoints && r.checkpoints == nil {
		return nil, errors.New("aguistore: WithCheckpoints needs a CheckpointStore")
	}
	opts = slices.Concat(opts, r.Options(), []aguix.Option{aguix.WithMaxBodyBytes(r.maxBody)})
	attached, _ := aguix.Handler(r.Agent(agent), opts...)
	detached, _ := aguix.Handler(r.Agent(agent), append(opts, aguix.WithRunTimeout(r.detachFor))...)
	return &front{runs: r, attached: attached, detached: detached}, nil
}

const badText = "the run input must be UTF-8, and its threadId and runId hold no NUL"

func textual(body []byte, in aguix.RunInput) bool {
	return utf8.Valid(body) && !unstorable(in.ThreadID) && !unstorable(in.RunID)
}

// textual refuses a run that reaches no check of its own, restoring its body for the agent.
func (r *Runs) textual(w http.ResponseWriter, req *http.Request) bool {
	body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, r.maxBody))
	if err != nil {
		http.Error(w, "the run input could not be read", http.StatusBadRequest)
		return false
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	var in aguix.RunInput
	if json.Unmarshal(body, &in) != nil || textual(body, in) {
		return true
	}
	http.Error(w, badText, http.StatusBadRequest)
	return false
}

type front struct {
	runs     *Runs
	attached http.Handler
	detached http.Handler
}

func (f *front) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	route, parent := runRoute(req.URL.EscapedPath())
	user, err := f.runs.userID(req.Context())
	lists := route == routeRuns && req.Method == http.MethodGet && f.runs.checkpoints != nil
	anonymous := err != nil || user == ""
	if !lists && (req.Method != http.MethodPost || parent == "" && anonymous) {
		if req.Method == http.MethodPost && !f.runs.textual(w, req) {
			return
		}
		f.attached.ServeHTTP(w, req)
		return
	}
	if anonymous {
		status := http.StatusUnauthorized
		if errors.Is(err, services.ErrPermission) {
			status = http.StatusForbidden
		}
		writeError(w, status, http.StatusText(status))
		return
	}
	if lists {
		f.runs.index(w, req.Context(), user)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, f.runs.maxBody))
	var in aguix.RunInput
	if err != nil || json.Unmarshal(body, &in) != nil || in.ThreadID == "" || in.RunID == "" {
		http.Error(w, "the run input could not be read", http.StatusBadRequest)
		return
	}
	if !textual(body, in) {
		http.Error(w, badText, http.StatusBadRequest)
		return
	}
	if unstorable(parent) {
		noResumableRun(w, parent)
		return
	}
	if parent != "" {
		from, ok := f.runs.continues(w, req.Context(), user, in, route, parent)
		if !ok {
			return
		}
		req = req.WithContext(context.WithValue(req.Context(), continuationKey{}, from))
	}
	key := [2]string{user, in.ThreadID}
	run, ok := f.runs.claim(user, in.ThreadID, in.RunID, parent)
	if !ok {
		writeJSON(w, http.StatusConflict, map[string]string{
			"error": "the thread has a run in progress", "thread_id": in.ThreadID, "run_id": run.runID,
		})
		return
	}
	detached := false
	defer func() {
		if !detached {
			f.runs.release(key, run)
		}
	}()
	// Checked under the claim, so of two forks into one thread one starts.
	if route == routeFork && !f.runs.forkable(w, req.Context(), user, in.ThreadID, parent) {
		return
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	if f.runs.detachFor > 0 && detaches(in) {
		detached = true // the run's goroutine releases the thread
		f.detach(w, req, parent, key, run)
		return
	}
	if parent != "" {
		w = &relay{w: w, attached: true, parent: parent}
	}
	f.attached.ServeHTTP(w, req)
}

// detach serves the run on a context its client's leaving does not cancel, and
// streams it to the client while the client stays.
func (f *front) detach(w http.ResponseWriter, req *http.Request, parent string, key [2]string, run *liveRun) {
	out := &relay{w: w, attached: true, detached: true, parent: parent}
	inner := req.Clone(context.WithoutCancel(req.Context()))
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer f.runs.release(key, run)
		defer func() {
			// net/http recovers a request's panic; nothing else would recover this one.
			if value := recover(); value != nil {
				f.runs.onError(fmt.Errorf("aguistore: a detached run panicked: %v", value))
			}
		}()
		f.detached.ServeHTTP(out, inner)
	}()
	select {
	case <-done:
	case <-req.Context().Done():
	}
	out.leave()
}

// detaches reports a run input asking to outlive its request.
func detaches(in aguix.RunInput) bool {
	var props struct {
		Detach bool `json:"detach"`
	}
	_ = json.Unmarshal(in.ForwardedProps, &props)
	return props.Detach
}

// claim holds the user's thread for runID, or returns the run holding it and false.
func (r *Runs) claim(userID, threadID, runID, parent string) (*liveRun, bool) {
	key := [2]string{userID, threadID}
	r.mu.Lock()
	defer r.mu.Unlock()
	if held := r.live[key]; held != nil {
		return held, false
	}
	run := newLiveRun(runID)
	run.parent = parent
	r.live[key] = run
	return run, true
}

// release lets the thread go once its run is over, waking a follower of a run
// that never logged its end.
func (r *Runs) release(key [2]string, run *liveRun) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.live[key] == run {
		delete(r.live, key)
		close(run.changed)
		run.changed = make(chan struct{})
	}
}

// relay hands a run's frames to its client while the client stays, stamping
// RUN_STARTED with the run it continues. A detached relay hides the client's
// leaving from the run, which goes on without it.
type relay struct {
	mu       sync.Mutex
	w        http.ResponseWriter
	attached bool
	detached bool
	parent   string
	header   http.Header
}

const runStartedFrame = `data: {"type":"RUN_STARTED"`

func (r *relay) Header() http.Header {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.attached {
		return r.w.Header()
	}
	if r.header == nil {
		r.header = http.Header{}
	}
	return r.header
}

func (r *relay) WriteHeader(status int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.attached {
		r.w.WriteHeader(status)
	}
}

// Write takes one frame, as aguix's Stream writes them.
func (r *relay) Write(frame []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.attached {
		return len(frame), nil
	}
	out := frame
	if r.parent != "" && bytes.HasPrefix(frame, []byte(runStartedFrame)) {
		payload := bytes.TrimSuffix(bytes.TrimPrefix(frame, []byte("data: ")), []byte("\n\n"))
		out = slices.Concat([]byte("data: "), withParent(payload, r.parent), []byte("\n\n"))
	}
	if _, err := r.w.Write(out); err != nil {
		if !r.detached {
			return 0, err
		}
		r.attached = false
	}
	return len(frame), nil
}

func (r *relay) Flush() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.attached {
		_ = http.NewResponseController(r.w).Flush()
	}
}

// leave stops the relay writing to a client its request no longer holds.
func (r *relay) leave() {
	r.mu.Lock()
	r.attached = false
	r.mu.Unlock()
}

// withParent adds parentRunId to a RUN_STARTED.
func withParent(raw []byte, parent string) []byte {
	id, _ := json.Marshal(parent)
	return splice(raw, "parentRunId", id)
}

// splice adds key to an encoded JSON object.
func splice(raw []byte, key string, value []byte) []byte {
	return slices.Concat(raw[:len(raw)-1], []byte(`,"`+key+`":`), value, []byte("}"))
}
