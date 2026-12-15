package aguistore

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Artui/go-services/aguix"
)

var (
	_ CheckpointStore = (*Memory)(nil)
	_ CheckpointStore = (*SQL)(nil)
)

// eachCheckpoints runs fn on Memory and on SQL in each dialect whose DSN is set.
func eachCheckpoints(t *testing.T, fn func(t *testing.T, s CheckpointStore)) {
	t.Run("memory", func(t *testing.T) { fn(t, NewMemory(WithClock(newClock().now))) })
	forEachDialect(t, func(t *testing.T, s *SQL) { fn(t, s) }, WithClock(newClock().now))
}

func startCheckpoint(t *testing.T, s CheckpointStore, user, thread, run, parent string) {
	t.Helper()
	if err := s.StartCheckpoint(context.Background(), user, thread, run, parent); err != nil {
		t.Fatal(err)
	}
}

// saveRun starts run on the thread and saves messages as its own.
func saveRun(t *testing.T, s CheckpointStore, user, thread, run string, messages ...aguix.Message) {
	t.Helper()
	startCheckpoint(t, s, user, thread, run, "")
	if err := s.SaveThread(withCheckpointRun(context.Background(), run), user, thread, messages); err != nil {
		t.Fatal(err)
	}
}

// wantPoint checks the run's point is texts, in order, on thread.
func wantPoint(t *testing.T, s CheckpointStore, user, run, thread string, texts ...string) {
	t.Helper()
	got, messages, ok, err := s.LoadCheckpoint(context.Background(), user, run)
	if err != nil || !ok || got != thread {
		t.Errorf("%s: thread %q, %v %v", run, got, ok, err)
		return
	}
	have := make([]string, 0, len(messages))
	for _, m := range messages {
		have = append(have, m.Text())
	}
	if !slices.Equal(have, texts) {
		t.Errorf("%s holds %q, want %q", run, have, texts)
	}
}

func wantNoPoint(t *testing.T, s CheckpointStore, user, run string) {
	t.Helper()
	if thread, messages, ok, err := s.LoadCheckpoint(context.Background(), user, run); ok || err != nil || thread != "" || messages != nil {
		t.Errorf("%s/%s has a point: %q %v %v %v", user, run, thread, messages, ok, err)
	}
}

func checkpoints(t *testing.T, s CheckpointStore, user string, limit int) []Checkpoint {
	t.Helper()
	rows, err := s.ListCheckpoints(context.Background(), user, limit)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// storedMessages counts the message rows the user's points are made of.
func storedMessages(t *testing.T, s CheckpointStore, user string) int {
	t.Helper()
	n := 0
	switch s := s.(type) {
	case *Memory:
		for _, thread := range s.messages[user] {
			n += len(thread)
		}
	case *SQL:
		if err := s.db.QueryRow(s.q(`SELECT COUNT(*) FROM aguistore_checkpoint_messages WHERE user_id = ?`), user).Scan(&n); err != nil {
			t.Fatal(err)
		}
	}
	return n
}

func TestAPointSurvivesWhatLaterRunsDoToTheThread(t *testing.T) {
	eachCheckpoints(t, func(t *testing.T, s CheckpointStore) {
		u1, a1 := msg("u1", "user", "Plan."), msg("a1", "assistant", "A plan.")
		u2, a2 := msg("u2", "user", "Budget."), msg("a2", "assistant", "A budget.")
		saveRun(t, s, "alice", "th1", "r1", u1, a1)
		saveRun(t, s, "alice", "th1", "another", u1, a1, u2, a2)
		saveRun(t, s, "alice", "th1", "retry", u1, msg("a3", "assistant", "A better plan."))
		saveRun(t, s, "alice", "th1", "edit", msg("u1", "user", "Plan a launch."), msg("a4", "assistant", "A launch plan."))

		wantPoint(t, s, "alice", "r1", "th1", "Plan.", "A plan.")
		wantPoint(t, s, "alice", "another", "th1", "Plan.", "A plan.", "Budget.", "A budget.")
		wantPoint(t, s, "alice", "retry", "th1", "Plan.", "A better plan.")
		wantPoint(t, s, "alice", "edit", "th1", "Plan a launch.", "A launch plan.")
		if got, _, err := s.LoadThread(context.Background(), "alice", "th1"); err != nil || len(got) != 2 || got[0].Text() != "Plan a launch." {
			t.Errorf("the thread is %+v %v", got, err)
		}
	})
}

func TestAPointKeepsEveryFieldOfItsMessages(t *testing.T) {
	eachCheckpoints(t, func(t *testing.T, s CheckpointStore) {
		said := []aguix.Message{
			{ID: "u1", Role: "user", Content: []byte(`[{"type":"text","text":"Look é <b>"}]`)},
			{ID: "a1", Role: "assistant", ToolCalls: []aguix.ToolCall{{ID: "c1", Type: "function",
				Function: aguix.FunctionCall{Name: "look", Arguments: `{"n":9007199254740993}`}}}},
			{ID: "t1", Role: "tool", ToolCallID: "c1", Content: aguix.TextContent("ok, été"),
				Metadata: []byte(`{"n":9007199254740993}`)},
		}
		saveRun(t, s, "alice", "th1", "r1", said...)
		stored, _, err := s.LoadThread(context.Background(), "alice", "th1")
		if err != nil {
			t.Fatal(err)
		}
		_, got, ok, err := s.LoadCheckpoint(context.Background(), "alice", "r1")
		if err != nil || !ok || fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", stored) || string(got[2].Metadata) != `{"n":9007199254740993}` {
			t.Errorf("point %+v %v %v\nthread %+v", got, ok, err, stored)
		}
	})
}

func TestAMessageManyRunsSaveIsStoredOnce(t *testing.T) {
	eachCheckpoints(t, func(t *testing.T, s CheckpointStore) {
		var said []aguix.Message
		var texts []string
		for i := range 5 {
			text := fmt.Sprintf("turn %d", i)
			said, texts = append(said, msg(fmt.Sprintf("u%d", i), "user", text)), append(texts, text)
			saveRun(t, s, "alice", "th1", fmt.Sprintf("r%d", i), said...)
		}
		if n := storedMessages(t, s, "alice"); n != 5 {
			t.Errorf("%d messages stored, want 5", n)
		}
		wantPoint(t, s, "alice", "r4", "th1", texts...)

		// The same message twice in one point is stored once and read back twice.
		again := msg("x", "user", "again")
		saveRun(t, s, "alice", "th2", "twice", again, again)
		wantPoint(t, s, "alice", "twice", "th2", "again", "again")
		if n := storedMessages(t, s, "alice"); n != 6 {
			t.Errorf("%d messages stored, want 6", n)
		}
	})
}

func calls(id string, ids ...string) aguix.Message {
	m := aguix.Message{ID: id, Role: "assistant"}
	for _, c := range ids {
		m.ToolCalls = append(m.ToolCalls, aguix.ToolCall{ID: c, Type: "function", Function: aguix.FunctionCall{Name: "f", Arguments: "{}"}})
	}
	return m
}

func answer(call string) aguix.Message {
	return aguix.Message{ID: "t-" + call, Role: "tool", ToolCallID: call, Content: aguix.TextContent("done")}
}

func TestAnUnansweredCallLeavesNoPoint(t *testing.T) {
	user := msg("u1", "user", "Do both.")
	for name, c := range map[string]struct {
		messages []aguix.Message
		held     bool
	}{
		"open":                   {[]aguix.Message{user, calls("a1", "c1")}, false},
		"one of two open":        {[]aguix.Message{user, calls("a1", "c1", "c2"), answer("c1")}, false},
		"an id called again":     {[]aguix.Message{user, calls("a1", "c1"), answer("c1"), calls("a2", "c1")}, false},
		"answered":               {[]aguix.Message{user, calls("a1", "c1", "c2"), answer("c2"), answer("c1")}, true},
		"a user message follows": {[]aguix.Message{user, calls("a1", "c1"), msg("u2", "user", "Never mind.")}, true},
	} {
		t.Run(name, func(t *testing.T) {
			eachCheckpoints(t, func(t *testing.T, s CheckpointStore) {
				saveRun(t, s, "alice", "th1", "r1", c.messages...)
				if _, _, ok, err := s.LoadCheckpoint(context.Background(), "alice", "r1"); ok != c.held || err != nil {
					t.Errorf("point %v %v", ok, err)
				}
				if rows := checkpoints(t, s, "alice", 1); rows[0].Continuable != c.held || rows[0].Preview == "" {
					t.Errorf("listed %+v", rows[0])
				}
				if n := storedMessages(t, s, "alice"); !c.held && n != 0 {
					t.Errorf("%d messages stored for no point", n)
				}
			})
		})
	}
}

func TestARunThatSavesTwiceKeepsItsLastSave(t *testing.T) {
	eachCheckpoints(t, func(t *testing.T, s CheckpointStore) {
		ctx := withCheckpointRun(context.Background(), "r1")
		user := msg("u1", "user", "Do it.")
		saveRun(t, s, "alice", "th1", "r1", user)
		mustSaveUnder(t, s, ctx, user, calls("a1", "c1"))
		wantNoPoint(t, s, "alice", "r1")
		mustSaveUnder(t, s, ctx, user, calls("a1", "c1"), answer("c1"))
		wantPoint(t, s, "alice", "r1", "th1", "Do it.", "", "done")
	})
}

func mustSaveUnder(t *testing.T, s CheckpointStore, ctx context.Context, messages ...aguix.Message) {
	t.Helper()
	if err := s.SaveThread(ctx, "alice", "th1", messages); err != nil {
		t.Fatal(err)
	}
}

func TestAnotherUsersRunIsNotFound(t *testing.T) {
	eachCheckpoints(t, func(t *testing.T, s CheckpointStore) {
		saveRun(t, s, "alice", "th1", "r1", msg("u1", "user", "Mine."))
		wantNoPoint(t, s, "bob", "r1")
		wantNoPoint(t, s, "alice", "r2")
		if rows := checkpoints(t, s, "bob", 10); rows == nil || len(rows) != 0 {
			t.Errorf("bob lists %#v", rows)
		}

		// The same run and thread ids under another user are another run.
		saveRun(t, s, "bob", "th1", "r1", msg("u1", "user", "Bob's."))
		wantPoint(t, s, "alice", "r1", "th1", "Mine.")
		wantPoint(t, s, "bob", "r1", "th1", "Bob's.")
		if err := s.DeleteThread(context.Background(), "bob", "th1"); err != nil {
			t.Fatal(err)
		}
		wantPoint(t, s, "alice", "r1", "th1", "Mine.")
	})
}

func TestDeletingAThreadEmptiesItsPointsAndLeavesItsForkWhole(t *testing.T) {
	eachCheckpoints(t, func(t *testing.T, s CheckpointStore) {
		ctx := context.Background()
		u1, a1 := msg("u1", "user", "Plan."), msg("a1", "assistant", "A plan.")
		saveRun(t, s, "alice", "th1", "r1", u1, a1)
		startCheckpoint(t, s, "alice", "th1", "failed", "")
		startCheckpoint(t, s, "alice", "fork", "r2", "r1")
		if err := s.SaveThread(withCheckpointRun(ctx, "r2"), "alice", "fork", []aguix.Message{u1, a1, msg("u2", "user", "Smaller.")}); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteThread(ctx, "alice", "th1"); err != nil {
			t.Fatal(err)
		}
		wantNoPoint(t, s, "alice", "r1")
		wantPoint(t, s, "alice", "r2", "fork", "Plan.", "A plan.", "Smaller.")
		if rows := checkpoints(t, s, "alice", 10); len(rows) != 1 || rows[0].RunID != "r2" || rows[0].ParentRunID != "r1" {
			t.Errorf("listed %+v", rows)
		}
		if n := storedMessages(t, s, "alice"); n != 3 {
			t.Errorf("%d messages stored, want the fork's 3", n)
		}
	})
}

func TestRunsListNewestFirst(t *testing.T) {
	eachCheckpoints(t, func(t *testing.T, s CheckpointStore) {
		saveRun(t, s, "alice", "th1", "r1", msg("u0", "user", "Older."),
			aguix.Message{ID: "u1", Role: "user", Content: []byte(`[{"type":"text","text":"Plan\n  the "},{"type":"text","text":"launch"}]`)},
			msg("a1", "assistant", "A plan."))
		startCheckpoint(t, s, "alice", "th2", "r2", "r1")
		rows := checkpoints(t, s, "alice", 10)
		if len(rows) != 2 {
			t.Fatalf("listed %+v", rows)
		}
		// The clock ticks for the first start, its save and the second start.
		at := rows[1].StartedAt
		if got, want := rows[0], (Checkpoint{RunID: "r2", ThreadID: "th2", ParentRunID: "r1", StartedAt: at.Add(2 * time.Second)}); got != want {
			t.Errorf("got %+v want %+v", got, want)
		}
		if at.Before(newClock().at) || at.Location() != time.UTC {
			t.Errorf("started at %v", at)
		}
		if got, want := rows[1], (Checkpoint{RunID: "r1", ThreadID: "th1", StartedAt: at, Preview: "Plan the launch", Continuable: true}); got != want {
			t.Errorf("got %+v want %+v", got, want)
		}
		if rows := checkpoints(t, s, "alice", 1); len(rows) != 1 || rows[0].RunID != "r2" {
			t.Errorf("one row: %+v", rows)
		}
		if rows := checkpoints(t, s, "alice", -1); len(rows) != 0 {
			t.Errorf("a negative limit: %+v", rows)
		}
	})
}

func TestRunsThatStartTogetherListByIDByteForByte(t *testing.T) {
	tie := WithClock(func() time.Time { return newClock().at })
	want := []string{"A", "B", "a", "b", "é"}
	check := func(t *testing.T, s CheckpointStore) {
		for _, id := range []string{"b", "é", "B", "a", "A"} {
			startCheckpoint(t, s, "alice", "th1", id, "")
		}
		var got []string
		for _, row := range checkpoints(t, s, "alice", 10) {
			got = append(got, row.RunID)
		}
		if !slices.Equal(got, want) {
			t.Errorf("listed %v", got)
		}
	}
	t.Run("memory", func(t *testing.T) { check(t, NewMemory(tie)) })
	forEachDialect(t, func(t *testing.T, s *SQL) { check(t, s) }, tie)
}

func TestARunIDUsedAgainGivesUpItsEarlierRow(t *testing.T) {
	eachCheckpoints(t, func(t *testing.T, s CheckpointStore) {
		saveRun(t, s, "alice", "th1", "r1", msg("u1", "user", "First."))
		startCheckpoint(t, s, "alice", "th2", "r1", "r0")
		wantNoPoint(t, s, "alice", "r1")
		if rows := checkpoints(t, s, "alice", 10); len(rows) != 1 || rows[0].ThreadID != "th2" || rows[0].ParentRunID != "r0" ||
			rows[0].Preview != "" || rows[0].Continuable {
			t.Errorf("listed %+v", rows)
		}
	})
}

func TestASaveWritesNoPointForARunNotStartedOnItsThread(t *testing.T) {
	eachCheckpoints(t, func(t *testing.T, s CheckpointStore) {
		startCheckpoint(t, s, "alice", "th1", "r1", "")
		for run, thread := range map[string]string{"": "th1", "unknown": "th1", "r1": "th2"} {
			if err := s.SaveThread(withCheckpointRun(context.Background(), run), "alice", thread, []aguix.Message{msg("u1", "user", "Hi.")}); err != nil {
				t.Fatal(err)
			}
			if _, ok, err := s.LoadThread(context.Background(), "alice", thread); !ok || err != nil {
				t.Errorf("run %q: the thread is not saved: %v %v", run, ok, err)
			}
		}
		if rows := checkpoints(t, s, "alice", 10); len(rows) != 1 || rows[0].Continuable || rows[0].Preview != "" {
			t.Errorf("listed %+v", rows)
		}
		if n := storedMessages(t, s, "alice"); n != 0 {
			t.Errorf("%d messages stored", n)
		}
	})
}

func TestAPointIsWrittenWithItsThreadOrNotAtAll(t *testing.T) {
	forEachDialect(t, func(t *testing.T, s *SQL) {
		saveRun(t, s, "alice", "th1", "r1", msg("u1", "user", "Before."))
		startCheckpoint(t, s, "alice", "th1", "r2", "")
		if _, err := s.db.Exec(`DROP TABLE aguistore_checkpoint_messages`); err != nil {
			t.Fatal(err)
		}
		err := s.SaveThread(withCheckpointRun(context.Background(), "r2"), "alice", "th1", []aguix.Message{msg("u2", "user", "After.")})
		if err == nil || !strings.HasPrefix(err.Error(), "aguistore: saving the thread:") {
			t.Fatalf("saved without its messages table: %v", err)
		}
		if got, _, err := s.LoadThread(context.Background(), "alice", "th1"); err != nil || len(got) != 1 || got[0].Text() != "Before." {
			t.Errorf("the thread moved on alone: %+v %v", got, err)
		}
		if row := checkpoints(t, s, "alice", 1)[0]; row.RunID != "r2" || row.Continuable {
			t.Errorf("the run is continuable from nothing: %+v", row)
		}
	}, WithClock(newClock().now))
}

func TestAThreadIsDeletedWithItsPointsOrNotAtAll(t *testing.T) {
	forEachDialect(t, func(t *testing.T, s *SQL) {
		saveRun(t, s, "alice", "th1", "r1", msg("u1", "user", "Keep me."))
		if _, err := s.db.Exec(`DROP TABLE aguistore_checkpoint_messages`); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteThread(context.Background(), "alice", "th1"); err == nil {
			t.Fatal("deleted without its messages table")
		}
		if _, ok, err := s.LoadThread(context.Background(), "alice", "th1"); !ok || err != nil {
			t.Errorf("the thread went alone: %v %v", ok, err)
		}
		if rows := checkpoints(t, s, "alice", 1); len(rows) != 1 || !rows[0].Continuable {
			t.Errorf("the run's row went alone: %+v", rows)
		}
	}, WithClock(newClock().now))
}

func TestARunThatSavesAfterItsThreadIsDeletedLeavesNoPoint(t *testing.T) {
	eachCheckpoints(t, func(t *testing.T, s CheckpointStore) {
		startCheckpoint(t, s, "alice", "th1", "r1", "")
		if err := s.DeleteThread(context.Background(), "alice", "th1"); err != nil {
			t.Fatal(err)
		}
		mustSaveUnder(t, s, withCheckpointRun(context.Background(), "r1"), msg("u1", "user", "Late."))
		wantNoPoint(t, s, "alice", "r1")
		if rows, n := checkpoints(t, s, "alice", 1), storedMessages(t, s, "alice"); len(rows) != 0 || n != 0 {
			t.Errorf("left %+v and %d messages", rows, n)
		}
	})
}

// SQLite has one writer, so there the run cannot move while a save is open.
func TestARunMovedToAnotherThreadMidSaveGetsNoPoint(t *testing.T) {
	forEachDialect(t, func(t *testing.T, s *SQL) {
		if s.cfg.dialect == SQLite {
			t.Skip("one writer")
		}
		startCheckpoint(t, s, "alice", "th1", "r1", "")
		move, err := s.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = move.Rollback() }()
		if _, err := move.Exec(`UPDATE aguistore_checkpoints SET thread_id = 'th2'`); err != nil {
			t.Fatal(err)
		}
		saved := make(chan error, 1)
		go func() {
			saved <- s.SaveThread(withCheckpointRun(context.Background(), "r1"), "alice", "th1", []aguix.Message{msg("u1", "user", "Hi.")})
		}()
		select {
		case err := <-saved:
			t.Fatalf("the save did not wait for the move: %v", err)
		case <-time.After(300 * time.Millisecond):
		}
		if err := move.Commit(); err != nil {
			t.Fatal(err)
		}
		if err := <-saved; err != nil {
			t.Fatal(err)
		}
		if row := checkpoints(t, s, "alice", 1)[0]; row.ThreadID != "th2" || row.Continuable || row.Preview != "" {
			t.Errorf("another thread's run took the point: %+v", row)
		}
		if n := storedMessages(t, s, "alice"); n != 0 {
			t.Errorf("%d messages stored that no point refers to", n)
		}
	})
}

func TestAPromptWithANULSaves(t *testing.T) {
	eachCheckpoints(t, func(t *testing.T, s CheckpointStore) {
		saveRun(t, s, "alice", "th1", "r1", msg("u1", "user", "Hi."), msg("u2", "user", "a\x00b"), msg("a1", "assistant", "Hello."))
		wantPoint(t, s, "alice", "r1", "th1", "Hi.", "a\x00b", "Hello.")
		if row := checkpoints(t, s, "alice", 1)[0]; row.Preview != "ab" {
			t.Errorf("preview %q", row.Preview)
		}
	})
}

func TestAThreadWhoseTitleOrPreviewHasANULSaves(t *testing.T) {
	eachCheckpoints(t, func(t *testing.T, s CheckpointStore) {
		said := []aguix.Message{msg("u1", "user", "a\x00b"), msg("a1", "assistant", "c\x00d")}
		if err := s.SaveThread(context.Background(), "alice", "th1", said); err != nil {
			t.Fatal(err)
		}
		if row := list(t, s, "alice", 1)[0]; row.Title != "ab" || row.Preview != "cd" {
			t.Errorf("titled %q, previewed %q", row.Title, row.Preview)
		}
		if got, _, err := s.LoadThread(context.Background(), "alice", "th1"); err != nil || got[0].Text() != "a\x00b" {
			t.Errorf("the thread lost its NUL: %+v %v", got, err)
		}
	})
}

func TestConcurrentSavesOfOneThreadEachLeaveTheirPoint(t *testing.T) {
	eachCheckpoints(t, func(t *testing.T, s CheckpointStore) {
		if s, ok := s.(*SQL); ok && s.cfg.dialect == SQLite {
			s.db.SetMaxOpenConns(1) // SQLite refuses a second writer rather than queue it
		}
		const runs = 12
		for i := range runs {
			startCheckpoint(t, s, "alice", "th1", fmt.Sprintf("r%d", i), "")
		}
		shared := []aguix.Message{msg("u1", "user", "Plan."), msg("a1", "assistant", "A plan.")}
		var wg sync.WaitGroup
		for i := range runs {
			wg.Go(func() {
				own := msg(fmt.Sprintf("o%d", i), "user", fmt.Sprintf("own %d", i))
				err := s.SaveThread(withCheckpointRun(context.Background(), fmt.Sprintf("r%d", i)), "alice", "th1", append(slices.Clone(shared), own))
				if err != nil {
					t.Errorf("run %d: %v", i, err)
				}
			})
		}
		wg.Wait()
		for i := range runs {
			wantPoint(t, s, "alice", fmt.Sprintf("r%d", i), "th1", "Plan.", "A plan.", fmt.Sprintf("own %d", i))
		}
		if n := storedMessages(t, s, "alice"); n != 2+runs {
			t.Errorf("%d messages stored, want %d", n, 2+runs)
		}
	})
}

// TestADatabaseOfAnEarlierReleaseOpens starts from the tables aguistore v0.5.1
// made, in testdata as its own schemas function wrote them.
func TestADatabaseOfAnEarlierReleaseOpens(t *testing.T) {
	forEachDialect(t, func(t *testing.T, s *SQL) {
		ctx := context.Background()
		for _, table := range []string{"aguistore_threads", "aguistore_runs", "aguistore_logs", "aguistore_log_events",
			"aguistore_attachments", "aguistore_checkpoints", "aguistore_checkpoint_messages"} {
			if _, err := s.db.Exec(`DROP TABLE ` + table); err != nil {
				t.Fatal(err)
			}
		}
		old, err := os.ReadFile(filepath.Join("testdata", "v0.5.1", s.cfg.dialect.String()+".sql"))
		if err != nil {
			t.Fatal(err)
		}
		for _, create := range strings.Split(string(old), ";\n") {
			if _, err := s.db.Exec(create); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.db.Exec(s.q(`INSERT INTO aguistore_threads (user_id, thread_id, title, preview, messages, updated_at)
			VALUES (?, ?, ?, ?, ?, ?)`), "alice", "old", "Old", "Hi.", `[{"id":"u1","role":"user","content":"Hi."}]`, 1); err != nil {
			t.Fatal(err)
		}

		again, err := OpenSQL(ctx, s.db, WithDialect(s.cfg.dialect))
		if err != nil {
			t.Fatal(err)
		}
		mustSave(t, again, "alice", "new", msg("u1", "user", "No run."))
		for _, table := range []string{"aguistore_checkpoints", "aguistore_checkpoint_messages"} {
			var n int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil || n != 0 {
				t.Errorf("a save with no run left %d rows in %s: %v", n, table, err)
			}
		}
		got, ok, err := again.LoadThread(ctx, "alice", "old")
		if err != nil || !ok || got[0].Text() != "Hi." {
			t.Fatalf("the old thread: %+v %v %v", got, ok, err)
		}
		saveRun(t, again, "alice", "old", "r1", append(got, msg("a1", "assistant", "Hello."))...)
		wantPoint(t, again, "alice", "r1", "old", "Hi.", "Hello.")
	})
}

func TestAPointWhoseMessagesAreGoneOrCorruptDoesNotLoad(t *testing.T) {
	forEachDialect(t, func(t *testing.T, s *SQL) {
		saveRun(t, s, "alice", "th1", "r1", msg("u1", "user", "Hi."))
		exec := func(query string) {
			t.Helper()
			if _, err := s.db.Exec(query); err != nil {
				t.Fatal(err)
			}
		}
		exec(`UPDATE aguistore_checkpoint_messages SET message = '{'`)
		if _, _, ok, err := s.LoadCheckpoint(context.Background(), "alice", "r1"); ok || err == nil || !strings.HasPrefix(err.Error(), "aguistore: decoding") {
			t.Errorf("corrupt: %v %v", ok, err)
		}
		exec(`DELETE FROM aguistore_checkpoint_messages`)
		wantNoPoint(t, s, "alice", "r1")
	})
}

func TestAPromptIsTheLastUserMessage(t *testing.T) {
	long := strings.Repeat("word ", 40)
	for want, messages := range map[string][]aguix.Message{
		"":       {msg("a1", "assistant", "Hello.")},
		"Second": {msg("u1", "user", "First"), msg("u2", "user", " Second\n"), msg("a1", "assistant", "Hello.")},
		strings.TrimSpace(strings.Repeat("word ", 24)[:119]) + "…": {msg("u1", "user", long)},
	} {
		if got := promptFrom(messages); got != want {
			t.Errorf("got %q want %q", got, want)
		}
	}
}
