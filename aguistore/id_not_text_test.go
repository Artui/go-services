package aguistore

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/Artui/go-services/aguix"
)

var echoed = map[string]string{"a NUL": "a\x00b", "invalid UTF-8": "a\ufffdb"}

var untextIDs = map[string]string{"a NUL": "a%00b", "invalid UTF-8": "a%ffb"}

func TestAThreadIDATextColumnRefusesIsOneTheStoreDoesNotHold(t *testing.T) {
	eachLog(t, func(t *testing.T, s logStore) {
		h := mount(s, WithRuns(NewRuns(s, userFromContext)))
		for name, id := range untextIDs {
			for _, c := range []struct {
				method, path, body string
				want               int
			}{
				{http.MethodGet, "/threads/" + id + "/", "", 404},
				{http.MethodDelete, "/threads/" + id + "/", "", 204},
				{http.MethodPatch, "/threads/" + id + "/", `{"title":"x"}`, 404},
				{http.MethodPost, "/threads/" + id + "/read", "", 404},
				{http.MethodGet, "/threads/" + id + "/events", "", 404},
			} {
				if got := do(t, h, c.method, c.path, "alice", c.body); got.status != c.want {
					t.Errorf("%s %s with %s answered %d %s, want %d", c.method, c.path, name, got.status, got.body, c.want)
				}
			}
		}
	})
}

func TestARunIDATextColumnRefusesIsOneNoRunHolds(t *testing.T) {
	eachLog(t, func(t *testing.T, s logStore) {
		r, _ := newThreadedRig(t, s)
		r.run(t, "alice", runInput("th1", "r1", prompt("u1", "Plan")))
		for name, id := range untextIDs {
			for _, route := range []string{"fork", "resume"} {
				path := "/agent/" + route + "/" + id + "/"
				r.refused(t, path, "alice", runInput("th2", "r2", prompt("u2", "More")), 404,
					map[string]string{"error": "no resumable run", "run_id": echoed[name]})
			}
		}
	})
}

func TestARunWhoseIDsAreNotTextIsRefusedWith400(t *testing.T) {
	eachLog(t, func(t *testing.T, s logStore) {
		r, agent := newThreadedRig(t, s)
		for _, input := range []string{
			runInput(`a\u0000b`, "r1", prompt("u1", "Plan")),
			runInput("th1", `a\u0000b`, prompt("u1", "Plan")),
			runInput("th1\xff", "r1", prompt("u1", "Plan")),
			runInput("th1", "r1\xff", prompt("u1", "Plan")),
			strings.Replace(runInput("th1", "r1", prompt("u1", "PXn")), "X", "\xff", 1),
		} {
			for _, user := range []string{"alice", ""} {
				status, _, body := r.read(t, http.MethodPost, "/agent/", user, input)
				if status != http.StatusBadRequest || !strings.Contains(body, "must be UTF-8") {
					t.Errorf("%q as %q answered %d %s, want 400 naming UTF-8", input, user, status, body)
				}
			}
		}
		if agent.started() != 0 {
			t.Error("a refused run started")
		}
	})
}

func TestAnAnonymousRunOverTheCapIsRefusedLikeASignedInOne(t *testing.T) {
	r, agent := newThreadedRig(t, NewMemory(), WithMaxBodyBytes(200))
	input := runInput("th1", "r1", prompt("u1", "Plan")) + strings.Repeat(" ", 300)
	for _, user := range []string{"alice", ""} {
		if status, _, body := r.read(t, http.MethodPost, "/agent/", user, input); status != http.StatusBadRequest {
			t.Errorf("as %q answered %d %s, want 400", user, status, body)
		}
	}
	if agent.started() != 0 {
		t.Error("a refused run started")
	}
}

func TestSavingAThreadUnderAnIDThatIsNotTextFailsOnEveryStore(t *testing.T) {
	eachLog(t, func(t *testing.T, s logStore) {
		for name, id := range map[string]string{"a NUL": "a\x00b", "invalid UTF-8": "a\xffb"} {
			if err := s.SaveThread(context.Background(), "alice", id, []aguix.Message{msg("u1", "user", "Plan")}); !errors.Is(err, errNotText) {
				t.Errorf("%s as a thread id: SaveThread answered %v, want errNotText", name, err)
			}
			if _, ok, err := s.LoadThread(context.Background(), "alice", "th1"); ok || err != nil {
				t.Errorf("%s: a refused save left a thread: %v %v", name, ok, err)
			}
		}
	})
}

func TestADirectMountEndsARunUnderAnIDThatIsNotTextTheSameOnEveryStore(t *testing.T) {
	eachLog(t, func(t *testing.T, s logStore) {
		agent := &threaded{store: s, saw: map[string][]string{}}
		r := newRig(t, s, agent)
		for _, input := range []string{runInput(`a\u0000b`, "r1", prompt("u1", "Plan")), runInput("th1", `a\u0000b`, prompt("u1", "Plan"))} {
			status, _, body := r.read(t, http.MethodPost, "/agent/", "alice", input)
			if status != http.StatusOK || !strings.Contains(body, `"type":"RUN_ERROR"`) || strings.Contains(body, `"type":"RUN_FINISHED"`) {
				t.Errorf("%s answered %d %s, want a run that ends in RUN_ERROR", input, status, body)
			}
		}
		if agent.started() != 0 {
			t.Error("a refused run started")
		}
	})
}
