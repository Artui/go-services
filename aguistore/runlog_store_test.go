package aguistore

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
)

var (
	_ RunLog = (*Memory)(nil)
	_ RunLog = (*SQL)(nil)
)

type logStore interface {
	Store
	RunLog
}

func eachLog(t *testing.T, fn func(t *testing.T, s logStore)) {
	t.Run("memory", func(t *testing.T) { fn(t, NewMemory()) })
	forEachDialect(t, func(t *testing.T, s *SQL) { fn(t, s) })
}

func appendEvent(t *testing.T, s RunLog, user, thread, run string, seq int64, event string) {
	t.Helper()
	if err := s.AppendEvent(context.Background(), user, thread, run, seq, json.RawMessage(event)); err != nil {
		t.Fatal(err)
	}
}

func readLog(t *testing.T, s RunLog, user, thread string, after int64, limit int) (LogPage, bool) {
	t.Helper()
	page, ok, err := s.ReadLog(context.Background(), user, thread, after, limit)
	if err != nil {
		t.Fatal(err)
	}
	return page, ok
}

func seqs(page LogPage) string {
	out := ""
	for _, e := range page.Entries {
		out += fmt.Sprintf("%d=%s ", e.Seq, e.Event)
	}
	return out
}

func TestEveryStoreLogsARunAndPagesIt(t *testing.T) {
	eachLog(t, func(t *testing.T, s logStore) {
		for seq, event := range []string{`{"type":"RUN_STARTED"}`, `{"n":9007199254740993}`, `{"type":"RUN_FINISHED"}`} {
			appendEvent(t, s, "alice", "th1", "r1", int64(seq+1), event)
		}
		page, ok := readLog(t, s, "alice", "th1", 0, 0)
		if !ok || page.RunID != "r1" || page.Status != StatusRunning || page.Reason != "" || page.Last != 3 ||
			seqs(page) != `1={"type":"RUN_STARTED"} 2={"n":9007199254740993} 3={"type":"RUN_FINISHED"} ` {
			t.Errorf("%+v %v %s", page, ok, seqs(page))
		}
		if page, _ := readLog(t, s, "alice", "th1", 1, 1); seqs(page) != `2={"n":9007199254740993} ` || page.Last != 3 {
			t.Errorf("a page after 1 of 1: %s %d", seqs(page), page.Last)
		}
		if page, _ := readLog(t, s, "alice", "th1", 3, 0); len(page.Entries) != 0 || page.Entries == nil {
			t.Errorf("a page past the end: %#v", page.Entries)
		}
		if err := s.FinishLog(context.Background(), "alice", "th1", "r1", StatusFailed, "interrupted"); err != nil {
			t.Fatal(err)
		}
		if page, _ := readLog(t, s, "alice", "th1", 0, 1); page.Status != StatusFailed || page.Reason != "interrupted" {
			t.Errorf("finished: %+v", page)
		}
	})
}

func TestEveryStoreKeepsOnlyTheThreadsLatestRun(t *testing.T) {
	eachLog(t, func(t *testing.T, s logStore) {
		ctx := context.Background()
		appendEvent(t, s, "alice", "th1", "r1", 1, `{"run":1}`)
		appendEvent(t, s, "alice", "th1", "r1", 2, `{"run":1,"n":2}`)
		appendEvent(t, s, "alice", "th1", "r2", 1, `{"run":2}`)
		appendEvent(t, s, "alice", "th1", "r1", 3, `{"run":1,"n":3}`)
		if err := s.FinishLog(ctx, "alice", "th1", "r1", StatusIdle, ""); err != nil {
			t.Fatal(err)
		}
		page, _ := readLog(t, s, "alice", "th1", 0, 0)
		if page.RunID != "r2" || page.Status != StatusRunning || page.Last != 1 || seqs(page) != `1={"run":2} ` {
			t.Errorf("%+v %s", page, seqs(page))
		}
		appendEvent(t, s, "alice", "th2", "r9", 2, `{"orphan":true}`)
		if _, ok := readLog(t, s, "alice", "th2", 0, 0); ok {
			t.Error("a frame after the first started a log")
		}
	})
}

func TestEveryStoreScopesALogToItsUserAndDeletesItWithTheThread(t *testing.T) {
	eachLog(t, func(t *testing.T, s logStore) {
		ctx := context.Background()
		appendEvent(t, s, "alice", "th1", "r1", 1, `{}`)
		appendEvent(t, s, "bob", "th1", "r1", 1, `{"bob":true}`)
		if _, ok := readLog(t, s, "carol", "th1", 0, 0); ok {
			t.Error("carol read alice's log")
		}
		if err := s.DeleteThread(ctx, "alice", "th1"); err != nil {
			t.Fatal(err)
		}
		if _, ok := readLog(t, s, "alice", "th1", 0, 0); ok {
			t.Error("the log outlived its thread")
		}
		if db, ok := s.(*SQL); ok {
			var left int
			row := db.db.QueryRowContext(ctx, db.q(`SELECT COUNT(*) FROM aguistore_log_events WHERE user_id = ? AND thread_id = ?`), "alice", "th1")
			if err := row.Scan(&left); err != nil || left != 0 {
				t.Errorf("%d of the log's frames outlived its thread: %v", left, err)
			}
		}
		if page, ok := readLog(t, s, "bob", "th1", 0, 0); !ok || seqs(page) != `1={"bob":true} ` {
			t.Errorf("bob's log went with alice's thread: %s", seqs(page))
		}
		appendEvent(t, s, "alice", "th1", "r2", 1, `{"again":true}`)
		if page, _ := readLog(t, s, "alice", "th1", 0, 0); seqs(page) != `1={"again":true} ` {
			t.Errorf("a log after the delete: %s", seqs(page))
		}
	})
}

func TestTheMemoryLogKeepsItsOwnCopies(t *testing.T) {
	s := NewMemory()
	event := []byte(`{"a":1}`)
	if err := s.AppendEvent(context.Background(), "alice", "th1", "r1", 1, event); err != nil {
		t.Fatal(err)
	}
	event[2] = 'b'
	page, _ := readLog(t, s, "alice", "th1", 0, 0)
	page.Entries[0].Event[2] = 'c'
	if again, _ := readLog(t, s, "alice", "th1", 0, 0); string(again.Entries[0].Event) != `{"a":1}` {
		t.Errorf("the store shares its bytes: %s", again.Entries[0].Event)
	}
}
