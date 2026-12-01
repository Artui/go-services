package aguistore

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"google.golang.org/adk/v2/session"
)

// eachMemoryStore runs fn on every RunStore, each made with WithMemory over an
// empty memory table in the same database, or in a SQLite file beside Memory.
func eachMemoryStore(t *testing.T, fn func(t *testing.T, s RunStore, m *ADKMemory)) {
	t.Run("memory", func(t *testing.T) {
		m := openMemory(t)
		fn(t, NewMemory(WithMemory(m, "app")), m)
	})
	forEachMemoryDialect(t, func(t *testing.T, m *ADKMemory) {
		s, err := OpenSQL(context.Background(), m.db, WithDialect(m.d), WithMemory(m, "app"))
		if err != nil {
			t.Fatal(err)
		}
		fn(t, s, m)
	})
}

func TestDeletingAThreadForgetsItsMemoryInEveryStore(t *testing.T) {
	eachMemoryStore(t, func(t *testing.T, s RunStore, m *ADKMemory) {
		ctx := context.Background()
		for _, th := range []string{"th1", "th2"} {
			mustSave(t, s, "alice", th, msg("u1", "user", "owl"))
			remember(t, m, fakeSession{"app", "alice", th, []*session.Event{said(th, "user", "owl in "+th, 0)}})
		}
		remember(t, m, fakeSession{"other", "alice", "th1", []*session.Event{said("o1", "user", "owl elsewhere", 0)}})
		remember(t, m, fakeSession{"app", "bob", "th1", []*session.Event{said("b1", "user", "owl of bob", 0)}})
		if err := s.DeleteThread(ctx, "alice", "th1"); err != nil {
			t.Fatal(err)
		}
		if got := recall(t, m, "app", "alice", "owl"); !slices.Equal(got, []string{"owl in th2"}) {
			t.Errorf("after deleting th1 alice recalls %q", got)
		}
		if got := recall(t, m, "other", "alice", "owl"); len(got) != 1 {
			t.Errorf("another app's memory of th1 went with it: %q", got)
		}
		if got := recall(t, m, "app", "bob", "owl"); len(got) != 1 {
			t.Errorf("bob's th1 went with alice's: %q", got)
		}
	})
}

func TestAStoreWithoutWithMemoryLeavesMemoryAlone(t *testing.T) {
	m := openMemory(t)
	s := NewMemory()
	mustSave(t, s, "alice", "th1", msg("u1", "user", "owl"))
	remember(t, m, fakeSession{"app", "alice", "th1", []*session.Event{said("e1", "user", "owl", 0)}})
	if err := s.DeleteThread(context.Background(), "alice", "th1"); err != nil {
		t.Fatal(err)
	}
	if got := recall(t, m, "app", "alice", "owl"); len(got) != 1 {
		t.Errorf("a store not told of the memory forgot it: %q", got)
	}
}

func TestAForgetThatFailsKeepsTheThread(t *testing.T) {
	ctx := context.Background()
	for name, open := range map[string]func(m *ADKMemory) RunStore{
		"memory": func(m *ADKMemory) RunStore { return NewMemory(WithMemory(m, "app")) },
		"sql": func(m *ADKMemory) RunStore {
			return openSQL(t, filepath.Join(t.TempDir(), "threads.db"), WithMemory(m, "app"))
		},
	} {
		m := openMemory(t)
		s := open(m)
		mustSave(t, s, "alice", "th1", msg("u1", "user", "owl"))
		if err := m.db.Close(); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteThread(ctx, "alice", "th1"); err == nil ||
			!strings.HasPrefix(err.Error(), "aguistore: forgetting the thread's memory:") {
			t.Errorf("%s: %v", name, err)
		}
		if got := list(t, s, "alice", 10); len(got) != 1 {
			t.Errorf("%s: the thread went though its memory stayed: %+v", name, got)
		}
	}
}
