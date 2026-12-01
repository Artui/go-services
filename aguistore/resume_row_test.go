package aguistore

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/Artui/go-services/aguix"
)

// cutOff leaves th1 as a resume cut off before it ran a call leaves it: the
// row parks r2 on r1's interrupt again, while the log has r2 failed.
func cutOff(t *testing.T, s logStore) {
	t.Helper()
	ctx, runs := context.Background(), s.(RunStore)
	parked := json.RawMessage(`[{"id":"int-c1","reason":"tool_call"}]`)
	appendEvent(t, s, "alice", "th1", "r1", 1, `{"type":"RUN_STARTED","threadId":"th1","runId":"r1"}`)
	appendEvent(t, s, "alice", "th1", "r1", 2, `{"type":"RUN_FINISHED","outcome":{"type":"interrupt","interrupts":[{"id":"int-c1"}]}}`)
	must(t, s.FinishLog(ctx, "alice", "th1", "r1", StatusWaiting, ""))
	if _, _, err := runs.StartRun(ctx, "alice", "th1", "r1", nil); err != nil {
		t.Fatal(err)
	}
	must(t, runs.FinishRun(ctx, "alice", "th1", "r1", StatusWaiting, "", parked))
	if _, won, err := runs.StartRun(ctx, "alice", "th1", "r2", []string{"int-c1"}); err != nil || !won {
		t.Fatal(won, err)
	}
	appendEvent(t, s, "alice", "th1", "r2", 1, `{"type":"RUN_STARTED","threadId":"th1","runId":"r2"}`)
	must(t, s.FinishLog(ctx, "alice", "th1", "r2", StatusFailed, "interrupted"))
	must(t, runs.FinishRun(ctx, "alice", "th1", "r2", StatusWaiting, "", parked))
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestAResumeAnswersTheRunTheRowParksAfterACutOffResume(t *testing.T) {
	eachLog(t, func(t *testing.T, s logStore) {
		answered := make(chan []aguix.ResumeEntry, 1)
		r := newServedRig(t, s, parking(answered))
		cutOff(t, s)
		if page, _ := readLog(t, s, "alice", "th1", 0, 0); page.RunID != "r2" || page.Status == StatusWaiting {
			t.Fatalf("the log should not park r2: %+v", page)
		}
		if status, _, body := r.read(t, http.MethodPost, "/agent/resume/r1/", "alice", resumeInput("th1", "r3", "int-c1")); status != http.StatusNotFound {
			t.Errorf("the run the row replaced answered %d %s", status, body)
		}
		status, _, body := r.read(t, http.MethodPost, "/agent/resume/r2/", "alice", resumeInput("th1", "r3", "int-c1"))
		if status != http.StatusOK {
			t.Fatalf("%d %s", status, body)
		}
		if got := <-answered; len(got) != 1 || got[0].InterruptID != "int-c1" {
			t.Errorf("the agent was answered %+v", got)
		}
	})
}

func TestARowThatParksRunsDecidesOverTheLog(t *testing.T) {
	eachLog(t, func(t *testing.T, s logStore) {
		r, _ := parkedIn(t, s)
		ctx, runs := context.Background(), s.(RunStore)
		if _, _, err := runs.StartRun(ctx, "alice", "th1", "r5", nil); err != nil {
			t.Fatal(err)
		}
		must(t, runs.FinishRun(ctx, "alice", "th1", "r5", StatusIdle, "", nil))
		if status, _, body := r.read(t, http.MethodPost, "/agent/resume/r1/", "alice", resumeInput("th1", "r2", "int-c1")); status != http.StatusNotFound {
			t.Errorf("a park the row no longer holds answered %d %s", status, body)
		}
	})
}

func TestAResumeNamesWhatTheRowLeavesUnanswered(t *testing.T) {
	r := newServedRig(t, NewMemory(), emit())
	cutOff(t, r.store)
	status, _, body := r.read(t, http.MethodPost, "/agent/resume/r2/", "alice", resumeInput("th1", "r3", "int-other"))
	var got struct {
		Unanswered []string `json:"unanswered"`
	}
	_ = json.Unmarshal([]byte(body), &got)
	if status != http.StatusBadRequest || len(got.Unanswered) != 1 || got.Unanswered[0] != "int-c1" {
		t.Errorf("%d %s", status, body)
	}
}

func TestARowWhoseRunNoLongerWaitsParksNothing(t *testing.T) {
	m := NewMemory()
	r, _ := parkedIn(t, m)
	if _, _, err := m.StartRun(context.Background(), "alice", "th1", "r1", nil); err != nil {
		t.Fatal(err)
	}
	must(t, m.FinishRun(context.Background(), "alice", "th1", "r1", StatusWaiting, "", json.RawMessage(`[{"id":"int-c1"}]`)))
	m.runs["alice"]["th1"].status = StatusIdle
	if status, _, body := r.read(t, http.MethodPost, "/agent/resume/r1/", "alice", resumeInput("th1", "r2", "int-c1")); status != http.StatusNotFound {
		t.Errorf("%d %s", status, body)
	}
}

func TestARowThatNamesNoRunLeavesTheLogToDecide(t *testing.T) {
	r, answered := parkedRig(t)
	must(t, r.store.SaveThread(context.Background(), "alice", "th1", nil))
	must(t, r.store.(RunStore).MarkRead(context.Background(), "alice", "th1"))
	if status, _, body := r.read(t, http.MethodPost, "/agent/resume/r1/", "alice", resumeInput("th1", "r2", "int-c1")); status != http.StatusOK {
		t.Fatalf("%d %s", status, body)
	}
	<-answered
}

func TestARowWhoseInterruptsDoNotDecodeParksNothing(t *testing.T) {
	m := NewMemory()
	r := newServedRig(t, m, emit())
	cutOff(t, m)
	m.runs["alice"]["th1"].interrupts = []byte(`[{`)
	if status, _, body := r.read(t, http.MethodPost, "/agent/resume/r2/", "alice", resumeInput("th1", "r3", "int-c1")); status != http.StatusNotFound {
		t.Errorf("%d %s", status, body)
	}
}

// unreadableRow fails reading the run row.
type unreadableRow struct{ *Memory }

func (unreadableRow) runRow(context.Context, string, string) (string, string, []byte, bool, error) {
	return "", "", nil, false, errLost
}

func TestAResumeReportsTheRowFailing(t *testing.T) {
	var reported error
	r := newServedRig(t, unreadableRow{NewMemory()}, emit(), WithLogErrors(func(err error) { reported = err }))
	if status, _, body := r.read(t, http.MethodPost, "/agent/resume/r1/", "alice", resumeInput("th1", "r2", "int-c1")); status != http.StatusInternalServerError {
		t.Errorf("%d %s", status, body)
	}
	if !errors.Is(reported, errLost) {
		t.Errorf("reported %v", reported)
	}
}

func TestTheSQLRowReadReportsItsError(t *testing.T) {
	s := openSQL(t, filepath.Join(t.TempDir(), "threads.db"))
	_ = s.db.Close()
	if _, _, _, _, err := s.runRow(context.Background(), "alice", "th1"); err == nil {
		t.Error("a closed database read a row")
	}
}

// logOnly is a store whose run rows Runs cannot read.
type logOnly struct {
	Store
	RunLog
}

func TestAStoreWithoutRunRowsIsResumedFromItsLog(t *testing.T) {
	m := NewMemory()
	r, answered := parkedIn(t, logOnly{m, m})
	if status, _, body := r.read(t, http.MethodPost, "/agent/resume/r1/", "alice", resumeInput("th1", "r2", "int-c1")); status != http.StatusOK {
		t.Fatalf("%d %s", status, body)
	}
	<-answered
}
