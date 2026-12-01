package aguistore

import (
	"context"
	"encoding/json"
)

// LogEntry is one frame of a run's log: its sequence number in the run,
// counting from 1, and the frame as the client received it.
type LogEntry struct {
	Seq   int64
	Event json.RawMessage
}

// LogPage is a thread's run log as ReadLog finds it: the run it holds, that
// run's status (StatusRunning until FinishLog records another), the reason it
// ended, the highest sequence number logged, and the entries asked for.
type LogPage struct {
	RunID   string
	Status  string
	Reason  string
	Last    int64
	Entries []LogEntry
}

// RunLog keeps the frames of each thread's latest run, which Runs writes and
// Handler replays from GET /<id>/events/. Memory and SQL are both one; a store
// that is not serves no events route.
type RunLog interface {
	// AppendEvent logs event as frame seq of runID. Seq 1 starts runID's log,
	// running, and drops the thread's earlier one; a later frame of a run the
	// thread no longer logs is dropped without an error.
	AppendEvent(ctx context.Context, userID, threadID, runID string, seq int64, event json.RawMessage) error
	// FinishLog records the status runID ended in and why, unless the thread
	// logs another run by then.
	FinishLog(ctx context.Context, userID, threadID, runID, status, reason string) error
	// ReadLog returns the thread's log with its entries after after, at most
	// limit of them, or all when limit is zero or less; false with no error
	// when the user's thread has no log.
	ReadLog(ctx context.Context, userID, threadID string, after int64, limit int) (LogPage, bool, error)
}
