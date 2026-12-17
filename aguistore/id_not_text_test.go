package aguistore

import (
	"net/http"
	"testing"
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
		} {
			if status, _, body := r.read(t, http.MethodPost, "/agent/", "alice", input); status != http.StatusBadRequest {
				t.Errorf("%q answered %d %s, want 400", input, status, body)
			}
		}
		if agent.started() != 0 {
			t.Error("a refused run started")
		}
	})
}
