package aguistore

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"

	services "github.com/Artui/go-services"
	"github.com/Artui/go-services/aguix"
)

// Runs logs each run aguix serves to a RunLog, frame by frame, and keeps the
// runs this process is serving, so Handler can follow one live and cancel it.
//
// A run is owned by the process serving it: its log is in the store, so any
// process replays it, but only the owner follows it without polling and only
// the owner can cancel it. Serve the agent through it, error handling left
// out here:
//
//	runs := aguistore.NewRuns(store, userID, aguistore.WithDetach(time.Hour))
//	agent, _ := runs.Handler(bridge)
//	threads := aguistore.Handler(store, userID, aguistore.WithRuns(runs))
//
// aguix.Handler(runs.Agent(bridge), runs.Options()...) logs and cancels runs
// too, but neither claims a thread nor detaches nor resumes a run.
//
// With WithCheckpoints both also keep what each run leaves its thread with,
// which Handler's index, forks and resumes answer from.
//
// A run whose user does not resolve is not logged.
type Runs struct {
	log       RunLog
	userID    func(context.Context) (string, error)
	onError   func(error)
	detachFor time.Duration
	maxBody   int64

	keepPoints bool
	// checkpoints is the log as a CheckpointStore, nil without WithCheckpoints.
	checkpoints CheckpointStore

	mu   sync.Mutex
	live map[[2]string]*liveRun
}

// liveRun is one run this process serves, from its claim or RUN_STARTED until
// its terminal frame, or its end without one.
type liveRun struct {
	runID   string
	parent  string
	seq     int64
	fold    *fold
	cancel  context.CancelCauseFunc
	changed chan struct{}
}

func newLiveRun(runID string) *liveRun {
	return &liveRun{runID: runID, fold: newFold(), changed: make(chan struct{})}
}

// RunsOption configures Runs.
type RunsOption func(*Runs)

// WithLogErrors hands fn every error writing or reading the log or the
// checkpoints, and a detached run's panic. A run never fails for a store error,
// so its replay may then miss frames the client saw, and the runs index may miss
// the run.
func WithLogErrors(fn func(error)) RunsOption {
	return func(r *Runs) { r.onError = fn }
}

// NewRuns returns a Runs writing to log, for the users userID resolves; pass
// the function aguiadk.WithUserID and Handler are given.
func NewRuns(log RunLog, userID func(context.Context) (string, error), opts ...RunsOption) *Runs {
	r := &Runs{log: log, userID: userID, onError: func(error) {}, live: map[[2]string]*liveRun{},
		maxBody: services.DefaultMaxBodyBytes,
	}
	for _, opt := range opts {
		opt(r)
	}
	if r.keepPoints {
		r.checkpoints, _ = log.(CheckpointStore)
	}
	return r
}

// errCancelled is the cause Cancel stops a run with.
var errCancelled = errors.New("aguistore: the run was cancelled")

// unfinishedSubagent closes a sub-agent a cancel cut off, as aguix's own cut does.
const unfinishedSubagent = "the sub-agent was still running when the run ended"

// Options are the aguix.Handler options that log each run: WithObserver with
// Observe and WithOnFinish with Finish. A handler that needs either hook for
// itself calls the method from its own.
func (r *Runs) Options() []aguix.Option {
	return []aguix.Option{aguix.WithObserver(r.Observe), aguix.WithOnFinish(r.Finish)}
}

// Agent wraps agent so Cancel can stop its runs. A cancelled run closes what
// it left open and finishes with a cancelled outcome, as a run past aguix's
// WithRunTimeout does. With WithCheckpoints it also adds the run's row and puts
// the run on the context agent saves its thread under (see CheckpointRun).
func (r *Runs) Agent(agent aguix.Agent) aguix.Agent {
	return aguix.AgentFunc(func(ctx context.Context, in aguix.RunInput, out *aguix.Stream) error {
		if unstorable(in.ThreadID) || unstorable(in.RunID) {
			return errNotText
		}
		ctx, cancel := context.WithCancelCause(ctx)
		defer cancel(nil)
		user, err := r.userID(ctx)
		if err != nil {
			user = ""
		}
		run := r.attach(user, in, cancel)
		ctx, in = r.startFrom(ctx, user, in)
		err = agent.Run(ctx, in, out)
		if run == nil || !errors.Is(context.Cause(ctx), errCancelled) {
			return err
		}
		for _, end := range r.closers(run) {
			if err := out.Emit(end); err != nil {
				return err
			}
		}
		return out.Finish(aguix.Cancelled())
	})
}

// attach hands the live run its cancel, or returns nil when it is not logged.
func (r *Runs) attach(user string, in aguix.RunInput, cancel context.CancelCauseFunc) *liveRun {
	if user == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	run := r.live[[2]string{user, in.ThreadID}]
	if run == nil || run.runID != in.RunID {
		return nil
	}
	run.cancel = cancel
	return run
}

// closers end the run's open items, innermost first.
func (r *Runs) closers(run *liveRun) []aguix.Event {
	r.mu.Lock()
	open := run.fold.opens()
	r.mu.Unlock()
	var out []aguix.Event
	for _, o := range slices.Backward(open) {
		var end aguix.Event
		switch o.event.str("type") {
		case "TEXT_MESSAGE_START":
			end = aguix.TextMessageEnd(o.event.str("messageId"))
		case "TOOL_CALL_START":
			end = aguix.ToolCallEnd(o.event.str("toolCallId"))
		case "REASONING_START":
			end = aguix.ReasoningEnd(o.event.str("messageId"))
		case "REASONING_MESSAGE_START":
			end = aguix.ReasoningMessageEnd(o.event.str("messageId"))
		default: // SUBAGENT_STARTED, the last of the openers
			end = aguix.SubagentError(o.event.str("subagentRunId"), unfinishedSubagent).WithCode("unfinished")
		}
		if id := o.event.str("subagentRunId"); id != "" {
			end = end.WithSubagentRunID(id)
		}
		out = append(out, end)
	}
	return out
}

// Cancel stops the user's live run on the thread, and reports false when this
// process serves none it can stop.
func (r *Runs) Cancel(userID, threadID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	run := r.live[[2]string{userID, threadID}]
	if run == nil || run.cancel == nil {
		return false
	}
	run.cancel(errCancelled)
	return true
}

// changes is a channel closed at the run's next logged frame or end, or nil
// when this process does not serve runID.
func (r *Runs) changes(userID, threadID, runID string) <-chan struct{} {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	run := r.live[[2]string{userID, threadID}]
	if run == nil || run.runID != runID {
		return nil
	}
	return run.changed
}

// Observe logs one frame; a RUN_STARTED is logged with the run's new turn as
// its input, the messages a replay shows before the run saved them, and the
// run it continues as its parentRunId.
func (r *Runs) Observe(ctx context.Context, in aguix.RunInput, ev aguix.Event) {
	user, err := r.userID(ctx)
	if err != nil || user == "" {
		return
	}
	raw, _ := json.Marshal(ev) // Emit encoded it a moment ago
	key := [2]string{user, in.ThreadID}
	if ev.Type == aguix.EventRunStarted {
		if from := continued(ctx); from.turn != nil {
			in.Messages = from.turn
		}
		raw = withInput(raw, in)
		r.mu.Lock()
		// A run Handler claimed is already here; one it did not replaces any other.
		if run := r.live[key]; run == nil || run.runID != in.RunID || run.seq > 0 {
			r.live[key] = newLiveRun(in.RunID)
		} else if run.parent != "" {
			raw = withParent(raw, run.parent)
		}
		r.mu.Unlock()
	}
	r.mu.Lock()
	run := r.live[key]
	if run == nil || run.runID != in.RunID {
		r.mu.Unlock()
		return
	}
	run.seq++
	seq, decoded := run.seq, decodeFrame(raw)
	run.fold.add(decoded, raw)
	r.mu.Unlock()

	if err := r.log.AppendEvent(ctx, user, in.ThreadID, in.RunID, seq, raw); err != nil {
		r.onError(err)
	}
	if !terminal(string(ev.Type)) {
		r.signal(key, run, false)
		return
	}
	status, reason := ended(ev)
	if err := r.log.FinishLog(ctx, user, in.ThreadID, in.RunID, status, reason); err != nil {
		r.onError(err)
	}
	r.signal(key, run, true)
}

// Finish records a run that ended with no terminal frame, the client gone or
// the agent panicked, as failed and interrupted.
func (r *Runs) Finish(ctx context.Context, in aguix.RunInput, end aguix.Event, _ []aguix.Message) {
	if end.Type != "" {
		return
	}
	user, err := r.userID(ctx)
	if err != nil || user == "" {
		return
	}
	key := [2]string{user, in.ThreadID}
	r.mu.Lock()
	run := r.live[key]
	r.mu.Unlock()
	if run == nil || run.runID != in.RunID {
		return
	}
	if err := r.log.FinishLog(ctx, user, in.ThreadID, in.RunID, StatusFailed, "interrupted"); err != nil {
		r.onError(err)
	}
	r.signal(key, run, true)
}

// signal wakes the run's followers, and forgets the run once it is over.
func (r *Runs) signal(key [2]string, run *liveRun, over bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	close(run.changed)
	run.changed = make(chan struct{})
	if over && r.live[key] == run {
		delete(r.live, key)
	}
}

// ended is the status and reason a terminal frame leaves the run in.
func ended(ev aguix.Event) (string, string) {
	if ev.Type == aguix.EventRunError {
		return StatusFailed, cmp.Or(ev.Code, aguix.CodeError)
	}
	if outcome, ok := ev.FinishOutcome(); ok && outcome.Type == "interrupt" {
		return StatusWaiting, ""
	}
	return StatusIdle, ""
}

// withInput adds the run's new turn to RUN_STARTED as its input: the messages
// after the last assistant message the client sent.
func withInput(raw []byte, in aguix.RunInput) []byte {
	turn := in.Messages
	for i := len(turn) - 1; i >= 0; i-- {
		if turn[i].Role == "assistant" {
			turn = turn[i+1:]
			break
		}
	}
	// The messages decoded from the run's input, so they encode again.
	input, _ := json.Marshal(map[string]any{
		"threadId": in.ThreadID, "runId": in.RunID, "messages": nonNil(turn),
		"tools": []any{}, "context": []any{},
	})
	return splice(raw, "input", input)
}
