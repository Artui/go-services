package aguistore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/Artui/go-services/aguix"
)

// Checkpoint is one row of a user's runs: a run that started, and whether the
// store holds the point it ended at.
type Checkpoint struct {
	RunID    string
	ThreadID string
	// ParentRunID is the run this one continues or branches from, or empty.
	ParentRunID string
	StartedAt   time.Time
	// Preview is the user message the run answered, collapsed to one line;
	// empty until the run saves its thread.
	Preview string
	// Continuable reports that LoadCheckpoint has the run's messages.
	Continuable bool
}

// CheckpointStore is a Store that also keeps the messages each run left its
// thread with, so a later retry or edit, which rewrites the thread, does not
// lose them. Both Memory and SQL are one.
//
// A run's row is added when it starts. Its point is written by SaveThread, with
// the thread and never without it, when the context names the run (see
// CheckpointRun) and the row is for that thread. A save that leaves a tool call
// unanswered after the last user message leaves the run no point, since no user
// message can follow it; the run that answers the call gets one. A run that
// fails before its save has a row and no point.
//
// A thread's points last until DeleteThread, which removes them with the
// thread. No other thread's point depends on them.
type CheckpointStore interface {
	Store
	// StartCheckpoint adds runID's row, with no point. parentRunID is the run it
	// continues or branches from, empty for none. A run id the user has used
	// before gives up its earlier row and point.
	StartCheckpoint(ctx context.Context, userID, threadID, runID, parentRunID string) error
	// ListCheckpoints returns at most limit of the user's runs, the most
	// recently started first.
	ListCheckpoints(ctx context.Context, userID string, limit int) ([]Checkpoint, error)
	// LoadCheckpoint returns the run's thread and the messages it left there,
	// and false with no error when the user has no such run or it has no point.
	LoadCheckpoint(ctx context.Context, userID, runID string) (threadID string, messages []aguix.Message, ok bool, err error)
}

type checkpointRunKey struct{}

// CheckpointRun is the run whose point a SaveThread under ctx writes, or empty
// when it writes none. A CheckpointStore of a host's own reads it there.
func CheckpointRun(ctx context.Context) string {
	runID, _ := ctx.Value(checkpointRunKey{}).(string)
	return runID
}

// withCheckpointRun names the run whose point a SaveThread under ctx writes.
func withCheckpointRun(ctx context.Context, runID string) context.Context {
	return context.WithValue(ctx, checkpointRunKey{}, runID)
}

// checkpointMessage is one message of a point: its encoding, and the digest of
// it that the thread stores it under once.
type checkpointMessage struct {
	digest  string
	encoded []byte
}

// digestBytes is how much of the SHA-256 a digest keeps. A point lists one per
// message, so it is what each run costs; messages only meet within a thread.
const digestBytes = 16

// pointOf is the point a run that saved messages leaves, and false when it
// leaves none. The messages have encoded already, as the thread.
func pointOf(messages []aguix.Message) ([]checkpointMessage, bool) {
	if awaitsAnswer(messages) {
		return nil, false
	}
	point := make([]checkpointMessage, 0, len(messages))
	for _, m := range messages {
		encoded, _ := json.Marshal(m)
		sum := sha256.Sum256(encoded)
		point = append(point, checkpointMessage{hex.EncodeToString(sum[:digestBytes]), encoded})
	}
	return point, true
}

// awaitsAnswer reports a tool call made since the last user message that no
// tool message answers: aguiadk resumes no other.
func awaitsAnswer(messages []aguix.Message) bool {
	open := map[string]bool{}
	for _, m := range messages {
		switch m.Role {
		case "user":
			clear(open)
		case "tool":
			delete(open, m.ToolCallID)
		}
		for _, call := range m.ToolCalls {
			open[call.ID] = true
		}
	}
	return len(open) > 0
}

// promptFrom is the last user message's text, the one the run answered, without
// any NUL, which a Postgres text column refuses.
func promptFrom(messages []aguix.Message) string {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "user" {
			text := strings.ReplaceAll(messages[i].Text(), "\x00", "")
			return truncate(strings.Join(strings.Fields(text), " "), previewLimit)
		}
	}
	return ""
}
