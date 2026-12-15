package aguistore

import (
	"bytes"
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/Artui/go-services/aguix"
)

// memoryCheckpoint is a run's row; point lists its messages' digests.
type memoryCheckpoint struct {
	threadID, parentRunID, preview string
	startedAt                      time.Time
	point                          []string
	held                           bool
}

// StartCheckpoint adds the run's row.
func (s *Memory) StartCheckpoint(_ context.Context, userID, threadID, runID, parentRunID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	mine := s.checkpoints[userID]
	if mine == nil {
		mine = map[string]*memoryCheckpoint{}
		s.checkpoints[userID] = mine
	}
	mine[runID] = &memoryCheckpoint{threadID: threadID, parentRunID: parentRunID, startedAt: s.cfg.now()}
	return nil
}

// ListCheckpoints returns the user's runs, newest first.
func (s *Memory) ListCheckpoints(_ context.Context, userID string, limit int) ([]Checkpoint, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Checkpoint, 0, len(s.checkpoints[userID]))
	for runID, c := range s.checkpoints[userID] {
		out = append(out, Checkpoint{
			RunID: runID, ThreadID: c.threadID, ParentRunID: c.parentRunID,
			StartedAt: c.startedAt, Preview: c.preview, Continuable: c.held,
		})
	}
	slices.SortFunc(out, func(a, b Checkpoint) int {
		return cmp.Or(b.StartedAt.Compare(a.StartedAt), cmp.Compare(a.RunID, b.RunID))
	})
	return out[:min(len(out), max(limit, 0))], nil
}

// LoadCheckpoint returns the run's messages, decoded afresh on every call.
func (s *Memory) LoadCheckpoint(_ context.Context, userID, runID string) (string, []aguix.Message, bool, error) {
	s.mu.Lock()
	c := s.checkpoints[userID][runID]
	if c == nil || !c.held {
		s.mu.Unlock()
		return "", nil, false, nil
	}
	threadID, stored := c.threadID, make([][]byte, 0, len(c.point))
	for _, digest := range c.point {
		stored = append(stored, s.messages[userID][threadID][digest])
	}
	s.mu.Unlock()
	messages, err := decodePoint(stored)
	return threadID, messages, err == nil, err
}

// savePoint writes the point of the run a save names; s.mu is held.
func (s *Memory) savePoint(userID, threadID, runID string, messages []aguix.Message) {
	c := s.checkpoints[userID][runID]
	if c == nil || c.threadID != threadID {
		return
	}
	point, held := pointOf(messages)
	c.preview, c.held, c.point = promptFrom(messages), held, nil
	if s.messages[userID] == nil {
		s.messages[userID] = map[string]map[string][]byte{}
	}
	stored := s.messages[userID][threadID]
	if stored == nil {
		stored = map[string][]byte{}
		s.messages[userID][threadID] = stored
	}
	for _, m := range point {
		stored[m.digest] = m.encoded
		c.point = append(c.point, m.digest)
	}
}

// forgetPoints drops the thread's runs and their messages; s.mu is held.
func (s *Memory) forgetPoints(userID, threadID string) {
	for runID, c := range s.checkpoints[userID] {
		if c.threadID == threadID {
			delete(s.checkpoints[userID], runID)
		}
	}
	delete(s.messages[userID], threadID)
}

// decodePoint decodes a point's stored messages, in order.
func decodePoint(stored [][]byte) ([]aguix.Message, error) {
	return decodeMessages(slices.Concat([]byte("["), bytes.Join(stored, []byte(",")), []byte("]")))
}
