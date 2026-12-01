package aguistore

import (
	"context"
	"encoding/json"
	"slices"
)

// memoryLog is a thread's run log as Memory keeps it.
type memoryLog struct {
	runID, status, reason string
	entries               []LogEntry
}

// AppendEvent logs a copy of event.
func (s *Memory) AppendEvent(_ context.Context, userID, threadID, runID string, seq int64, event json.RawMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	mine := s.logs[userID]
	if mine == nil {
		mine = map[string]*memoryLog{}
		s.logs[userID] = mine
	}
	log := mine[threadID]
	if seq == 1 {
		log = &memoryLog{runID: runID, status: StatusRunning}
		mine[threadID] = log
	}
	if log == nil || log.runID != runID {
		return nil
	}
	log.entries = append(log.entries, LogEntry{Seq: seq, Event: slices.Clone(event)})
	return nil
}

// FinishLog records how runID ended, unless the thread logs another run.
func (s *Memory) FinishLog(_ context.Context, userID, threadID, runID, status, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if log := s.logs[userID][threadID]; log != nil && log.runID == runID {
		log.status, log.reason = status, reason
	}
	return nil
}

// ReadLog returns the thread's log from after.
func (s *Memory) ReadLog(_ context.Context, userID, threadID string, after int64, limit int) (LogPage, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	log := s.logs[userID][threadID]
	if log == nil {
		return LogPage{}, false, nil
	}
	page := LogPage{RunID: log.runID, Status: log.status, Reason: log.reason, Entries: []LogEntry{}}
	if n := len(log.entries); n > 0 {
		page.Last = log.entries[n-1].Seq
	}
	for _, entry := range log.entries {
		if entry.Seq <= after {
			continue
		}
		if limit > 0 && len(page.Entries) == limit {
			break
		}
		page.Entries = append(page.Entries, LogEntry{Seq: entry.Seq, Event: slices.Clone(entry.Event)})
	}
	return page, true, nil
}
