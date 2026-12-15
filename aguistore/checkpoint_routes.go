package aguistore

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/Artui/go-services/aguix"
)

// WithCheckpoints keeps the messages each run leaves its thread with, and has
// Runs.Handler list the runs, fork one and resume a finished one. The log given
// NewRuns must be a CheckpointStore, as Memory and SQL are, and the one the
// agent saves its threads to: with aguiadk, the store WithThreadStore names. A
// run saved elsewhere is listed and cannot be continued. A run posted under an
// id the user's earlier run had takes over that run's row.
func WithCheckpoints() RunsOption {
	return func(r *Runs) { r.keepPoints = true }
}

// runsListed is how many runs the index answers.
const runsListed = 50

// continuation is the run a resume or a fork continues from.
type continuation struct {
	parent string
	// point and turn are the messages parent left and the new user messages
	// after them; turn is nil for an approval's answer, which the agent rebuilds
	// from the stored thread.
	point, turn []aguix.Message
}

type continuationKey struct{}

// continued is what the run under ctx continues from, zero for a run that
// starts on its own.
func continued(ctx context.Context) continuation {
	from, _ := ctx.Value(continuationKey{}).(continuation)
	return from
}

// The run routes, by the path segment that names each.
const (
	routeResume = "resume"
	routeFork   = "fork"
	routeRuns   = "runs"
)

// runRoute reads the route an escaped path ends in, with the run id that
// resume/<run_id>/ and fork/<run_id>/ name; a path ending in none of them is the
// endpoint's own. The path is split before it is unescaped, as an id may hold a
// slash and a run posted to no route starts from the messages posted alone.
func runRoute(escaped string) (route, runID string) {
	parts := strings.Split(strings.TrimSuffix(escaped, "/"), "/")
	for i, part := range parts {
		parts[i], _ = url.PathUnescape(part) // URL.EscapedPath answers a valid escaping
	}
	n := len(parts)
	if n >= 2 && parts[n-1] != "" && (parts[n-2] == routeResume || parts[n-2] == routeFork) {
		return parts[n-2], parts[n-1]
	}
	if parts[n-1] == routeRuns {
		return routeRuns, ""
	}
	return "", ""
}

// runRow is one row of the runs index.
type runRow struct {
	RunID       string  `json:"run_id"`
	ThreadID    string  `json:"thread_id"`
	ParentRunID *string `json:"parent_run_id"`
	StartedAt   string  `json:"started_at"`
	Continuable bool    `json:"continuable"`
	Preview     *string `json:"preview"`
}

// index answers the user's runs, newest first.
func (r *Runs) index(w http.ResponseWriter, ctx context.Context, userID string) {
	checkpoints, err := r.checkpoints.ListCheckpoints(ctx, userID, runsListed)
	if err != nil {
		r.fail(w, err)
		return
	}
	rows := make([]runRow, 0, len(checkpoints))
	for _, c := range checkpoints {
		rows = append(rows, runRow{
			RunID: c.RunID, ThreadID: c.ThreadID, ParentRunID: orNull(c.ParentRunID),
			StartedAt: c.StartedAt.UTC().Format(time.RFC3339Nano), Continuable: c.Continuable, Preview: orNull(c.Preview),
		})
	}
	w.Header().Set("Cache-Control", "private, no-cache")
	writeJSON(w, http.StatusOK, map[string]any{"runs": rows})
}

// orNull is text, or nil when it is empty.
func orNull(text string) *string {
	if text == "" {
		return nil
	}
	return &text
}

// continues checks that in may continue runID by route, answering the client
// when it may not. A resume that answers interrupts, or names the run its
// thread is parked on, is the park's alone: it never falls through to the run's
// point, so an answer sent twice does not start a second run.
func (r *Runs) continues(
	w http.ResponseWriter, ctx context.Context, userID string, in aguix.RunInput, route, runID string,
) (continuation, bool) {
	if route == routeResume {
		parked, err := r.parked(ctx, userID, in.ThreadID, runID)
		if err != nil {
			r.fail(w, err)
			return continuation{}, false
		}
		if parked != nil || len(in.Resume) > 0 {
			return continuation{parent: runID}, answersPark(w, parked, in, runID)
		}
	}
	if r.checkpoints == nil {
		noResumableRun(w, runID)
		return continuation{}, false
	}
	threadID, point, ok, err := r.checkpoints.LoadCheckpoint(ctx, userID, runID)
	if err != nil {
		r.fail(w, err)
		return continuation{}, false
	}
	if !ok || route == routeResume && threadID != in.ThreadID {
		noResumableRun(w, runID)
		return continuation{}, false
	}
	if in.RunID == runID {
		// Starting it would give up the point it continues from.
		writeJSON(w, http.StatusConflict, map[string]string{"error": "that run id was used before", "run_id": runID})
		return continuation{}, false
	}
	turn := newTurn(point, in.Messages)
	if len(turn) == 0 {
		writeError(w, http.StatusBadRequest, "the run input holds no new user message")
		return continuation{}, false
	}
	return continuation{parent: runID, point: point, turn: turn}, true
}

// newTurn is each user message of posted that point does not hold. The server
// has the rest, and a client that forks again sends what was said since.
func newTurn(point, posted []aguix.Message) []aguix.Message {
	held := map[string]bool{}
	for _, m := range point {
		held[m.ID] = true
	}
	return slices.DeleteFunc(slices.Clone(posted), func(m aguix.Message) bool {
		return m.Role != "user" || held[m.ID]
	})
}

// forkable checks that the thread a fork of runID starts is not one the store
// holds, whose messages the fork would write over, answering the client when it
// is. The caller holds the thread's claim, so no other fork into it starts.
func (r *Runs) forkable(w http.ResponseWriter, ctx context.Context, userID, threadID, runID string) bool {
	_, held, err := r.checkpoints.LoadThread(ctx, userID, threadID)
	if err != nil {
		r.fail(w, err)
		return false
	}
	if held {
		writeJSON(w, http.StatusConflict, map[string]string{
			"error": "forking that run would overwrite this thread", "run_id": runID, "thread_id": threadID,
		})
	}
	return !held
}

// startFrom adds the run's checkpoint row, names the run on ctx for the save
// that writes its point, and puts the messages it continues from before its own.
func (r *Runs) startFrom(ctx context.Context, userID string, in aguix.RunInput) (context.Context, aguix.RunInput) {
	from := continued(ctx)
	if from.turn != nil {
		in.Messages, in.Resume = slices.Concat(from.point, from.turn), nil
	}
	// A run the agent starts under ctx is not this continuation.
	ctx = context.WithValue(ctx, continuationKey{}, continuation{})
	if r.checkpoints == nil || userID == "" {
		return ctx, in
	}
	err := r.checkpoints.StartCheckpoint(context.WithoutCancel(ctx), userID, in.ThreadID, in.RunID, from.parent)
	if err != nil {
		// An earlier run's row may stand under this id, so the save names no run.
		r.onError(err)
		return ctx, in
	}
	return withCheckpointRun(ctx, in.RunID), in
}

// noResumableRun answers a resume or a fork of a run the server holds nothing for.
func noResumableRun(w http.ResponseWriter, runID string) {
	writeJSON(w, http.StatusNotFound, map[string]string{"error": "no resumable run", "run_id": runID})
}

// fail reports err and answers 500.
func (r *Runs) fail(w http.ResponseWriter, err error) {
	r.onError(err)
	writeError(w, http.StatusInternalServerError, "internal error")
}
