package aguistore

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Artui/go-services/aguix"
)

// parking is an agent whose run with no answers parks on one approval, and
// whose resume says what it was answered.
func parking(answered chan<- []aguix.ResumeEntry) aguix.Agent {
	return aguix.AgentFunc(func(_ context.Context, in aguix.RunInput, out *aguix.Stream) error {
		if len(in.Resume) == 0 {
			return out.Finish(aguix.Interrupted(aguix.Interrupt{ID: "int-c1", Reason: "tool_call", ToolCallID: "c1"}))
		}
		answered <- in.Resume
		for _, ev := range []aguix.Event{
			aguix.TextMessageStart("m2"), aguix.TextMessageContent("m2", "Deleted."), aguix.TextMessageEnd("m2"),
		} {
			if err := out.Emit(ev); err != nil {
				return err
			}
		}
		return nil
	})
}

func resumeInput(thread, run string, interrupts ...string) string {
	var resume []map[string]any
	for _, id := range interrupts {
		resume = append(resume, map[string]any{"interruptId": id, "status": "resolved", "payload": map[string]bool{"approved": true}})
	}
	body, _ := json.Marshal(map[string]any{
		"threadId": thread, "runId": run, "protocolVersion": "1.0", "state": map[string]any{},
		"messages": []any{}, "tools": []any{}, "context": []any{}, "resume": resume,
	})
	return string(body)
}

// parkedRig is a served rig whose thread th1 waits on run r1.
func parkedRig(t *testing.T, opts ...RunsOption) (*rig, chan []aguix.ResumeEntry) {
	t.Helper()
	return parkedIn(t, NewMemory(), opts...)
}

func parkedIn(t *testing.T, s logStore, opts ...RunsOption) (*rig, chan []aguix.ResumeEntry) {
	t.Helper()
	answered := make(chan []aguix.ResumeEntry, 2)
	r := newServedRig(t, s, parking(answered), opts...)
	r.run(t, "alice", runInput("th1", "r1", askHello))
	if page := await(t, r.store, "alice", "th1"); page.Status != StatusWaiting {
		t.Fatalf("%+v", page)
	}
	return r, answered
}

func TestAResumeAnswersTheParkedRunAndNamesItAsItsParent(t *testing.T) {
	eachLog(t, func(t *testing.T, s logStore) { resumeAndName(t, s) })
}

func resumeAndName(t *testing.T, s logStore) {
	r, answered := parkedIn(t, s)
	status, _, body := r.read(t, http.MethodPost, "/agent/resume/r1/", "alice", resumeInput("th1", "r2", "int-c1"))
	if status != http.StatusOK {
		t.Fatalf("%d %s", status, body)
	}
	golden(t, "resume.sse", body)
	if !strings.HasPrefix(body, `data: {"type":"RUN_STARTED","threadId":"th1","runId":"r2","parentRunId":"r1"}`) {
		t.Errorf("the resume's RUN_STARTED names no parent:\n%s", body)
	}
	if got := <-answered; len(got) != 1 || got[0].InterruptID != "int-c1" {
		t.Errorf("the agent was answered %+v", got)
	}
	if page := await(t, r.store, "alice", "th1"); page.RunID != "r2" || page.Status != StatusIdle {
		t.Fatalf("%+v", page)
	}
	if replay := r.replay(t, "alice", "th1", 0); !strings.Contains(replay, `"parentRunId":"r1"`) {
		t.Errorf("the logged RUN_STARTED names no parent:\n%s", replay)
	}
	// The park is answered, so a second answer to it finds nothing to resume.
	if status, _, body := r.read(t, http.MethodPost, "/agent/resume/r1/", "alice", resumeInput("th1", "r3", "int-c1")); status != http.StatusNotFound {
		t.Errorf("a second resume answered %d %s", status, body)
	}
}

func TestADetachedResumeAnswersThePark(t *testing.T) {
	r, answered := parkedRig(t, WithDetach(time.Minute))
	input := strings.TrimSuffix(resumeInput("th1", "r2", "int-c1"), "}") + `,"forwardedProps":{"detach":true}}`
	status, _, body := r.read(t, http.MethodPost, "/agent/resume/r1", "alice", input)
	if status != http.StatusOK || !strings.Contains(body, `"parentRunId":"r1"`) {
		t.Fatalf("%d %s", status, body)
	}
	<-answered
	if page := await(t, r.store, "alice", "th1"); page.RunID != "r2" || page.Status != StatusIdle {
		t.Errorf("%+v", page)
	}
}

func TestAResumeNamesWhatItLeftUnanswered(t *testing.T) {
	r, _ := parkedRig(t)
	status, _, body := r.read(t, http.MethodPost, "/agent/resume/r1/", "alice", resumeInput("th1", "r2", "int-other"))
	var got struct {
		Error      string   `json:"error"`
		Unanswered []string `json:"unanswered"`
	}
	_ = json.Unmarshal([]byte(body), &got)
	if status != http.StatusBadRequest || got.Error == "" || len(got.Unanswered) != 1 || got.Unanswered[0] != "int-c1" {
		t.Errorf("%d %s", status, body)
	}
	if page, _ := readLog(t, r.store, "alice", "th1", 0, 0); page.RunID != "r1" || page.Status != StatusWaiting {
		t.Errorf("a refused resume moved the park: %+v", page)
	}
}

func TestAResumeAnswersOnlyTheParkItNames(t *testing.T) {
	r, _ := parkedRig(t)
	for _, c := range []struct {
		name, path, user, body string
		want                   int
	}{
		{"another run", "/agent/resume/r9/", "alice", resumeInput("th1", "r2", "int-c1"), http.StatusNotFound},
		{"another user", "/agent/resume/r1/", "bob", resumeInput("th1", "r2", "int-c1"), http.StatusNotFound},
		{"another thread", "/agent/resume/r1/", "alice", resumeInput("th2", "r2", "int-c1"), http.StatusNotFound},
		{"anonymous", "/agent/resume/r1/", "", resumeInput("th1", "r2", "int-c1"), http.StatusUnauthorized},
		{"refused", "/agent/resume/r1/", "denied", resumeInput("th1", "r2", "int-c1"), http.StatusForbidden},
		{"a get", "/agent/resume/r1/", "alice", "", http.StatusMethodNotAllowed},
		{"no run id", "/agent/resume/r1/", "alice", `{"threadId":"th1"}`, http.StatusBadRequest},
	} {
		method := http.MethodPost
		if c.body == "" {
			method = http.MethodGet
		}
		if status, _, body := r.read(t, method, c.path, c.user, c.body); status != c.want {
			t.Errorf("%s answered %d, want %d: %s", c.name, status, c.want, body)
		}
	}
}

func TestAResumeWhileTheThreadIsHeldIsAConflict(t *testing.T) {
	r, _ := parkedRig(t)
	run, ok := r.runs.claim("alice", "th1", "r5", "")
	if !ok {
		t.Fatal("the thread was held")
	}
	defer r.runs.release([2]string{"alice", "th1"}, run)
	status, _, body := r.read(t, http.MethodPost, "/agent/resume/r1/", "alice", resumeInput("th1", "r2", "int-c1"))
	if status != http.StatusConflict || !strings.Contains(body, `"run_id":"r5"`) {
		t.Errorf("%d %s", status, body)
	}
}

func TestAResumeReportsTheLogFailing(t *testing.T) {
	for _, s := range []logStore{unreadableLog{NewMemory(), 1}, unreadableLog{NewMemory(), 2}} {
		parked := s.(unreadableLog).Memory
		_ = parked.AppendEvent(context.Background(), "alice", "th1", "r1", 1, json.RawMessage(`{"type":"RUN_STARTED"}`))
		_ = parked.AppendEvent(context.Background(), "alice", "th1", "r1", 2, json.RawMessage(`{"type":"RUN_FINISHED"}`))
		_ = parked.FinishLog(context.Background(), "alice", "th1", "r1", StatusWaiting, "")
		r := newServedRig(t, s, emit())
		if status, _, body := r.read(t, http.MethodPost, "/agent/resume/r1/", "alice", resumeInput("th1", "r2", "int-c1")); status != http.StatusInternalServerError {
			t.Errorf("%d %s", status, body)
		}
	}
}

// unreadableLog fails its read number fail.
type unreadableLog struct {
	*Memory
	fail int
}

func (s unreadableLog) ReadLog(ctx context.Context, userID, threadID string, after int64, limit int) (LogPage, bool, error) {
	if after > 0 || s.fail == 1 {
		return LogPage{}, false, errLost
	}
	return s.Memory.ReadLog(ctx, userID, threadID, after, limit)
}

func TestParkedReadsTheInterruptsOfTheLastFrame(t *testing.T) {
	for _, frame := range []string{`{`, `{"type":"RUN_FINISHED"}`, `{"type":"RUN_FINISHED","outcome":{"type":"interrupt"}}`} {
		if got := parkedOn(json.RawMessage(frame)); len(got) != 0 {
			t.Errorf("%s parks on %v", frame, got)
		}
	}
}

func TestAResumeOfARunThatDidNotParkIsNotFound(t *testing.T) {
	r := newServedRig(t, NewMemory(), emit())
	r.run(t, "alice", runInput("th1", "r1", askHello))
	if page := await(t, r.store, "alice", "th1"); page.Status != StatusIdle {
		t.Fatalf("%+v", page)
	}
	if status, _, body := r.read(t, http.MethodPost, "/agent/resume/r1/", "alice", resumeInput("th1", "r2")); status != http.StatusNotFound {
		t.Errorf("%d %s", status, body)
	}
}
