package aguistore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Artui/go-services/aguix"
)

// threaded is an agent that keeps threads as aguiadk's bridge does: a run
// starts from the messages it is given, a resume from the stored thread, and
// each saves those and its reply before it finishes. The last user message
// steers it: "fail" fails the run before its save and "ask" parks it on an
// approval.
type threaded struct {
	store Store
	mu    sync.Mutex
	saw   map[string][]string
}

func (a *threaded) Run(ctx context.Context, in aguix.RunInput, out *aguix.Stream) error {
	user, _ := userFromContext(ctx)
	said := in.Messages
	if len(in.Resume) > 0 {
		stored, _, err := a.store.LoadThread(ctx, user, in.ThreadID)
		if err != nil {
			return err
		}
		said = append(stored, answer("c1"))
	}
	var saw []string
	for _, m := range said {
		saw = append(saw, m.Text())
	}
	a.mu.Lock()
	a.saw[in.RunID] = saw
	a.mu.Unlock()
	asked, _ := aguix.RunInput{Messages: said}.LastUserMessage()
	switch {
	case asked.Text() == "fail":
		return errors.New("the model is down")
	case asked.Text() == "ask" && len(in.Resume) == 0:
		if err := a.store.SaveThread(ctx, user, in.ThreadID, append(slices.Clone(said), calls("a-"+in.RunID, "c1"))); err != nil {
			return err
		}
		return out.Finish(aguix.Interrupted(aguix.Interrupt{ID: "int-c1", Reason: "tool_call", ToolCallID: "c1"}))
	}
	id, reply := "a-"+in.RunID, "Re: "+asked.Text()
	for _, ev := range []aguix.Event{
		aguix.TextMessageStart(id), aguix.TextMessageContent(id, reply), aguix.TextMessageEnd(id),
	} {
		if err := out.Emit(ev); err != nil {
			return err
		}
	}
	return a.store.SaveThread(ctx, user, in.ThreadID, append(slices.Clone(said), msg(id, "assistant", reply)))
}

// seen is the text of each message run was given, nil when it did not start.
func (a *threaded) seen(run string) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.saw[run]
}

func (a *threaded) started() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.saw)
}

func newThreadedRig(t *testing.T, s logStore, opts ...RunsOption) (*rig, *threaded) {
	t.Helper()
	agent := &threaded{store: s, saw: map[string][]string{}}
	return newServedRig(t, s, agent, append([]RunsOption{WithCheckpoints()}, opts...)...), agent
}

func prompt(id, text string) string {
	b, _ := json.Marshal(msg(id, "user", text))
	return string(b)
}

// secondTurn is run r2 on th1, sent with the whole conversation as a client does.
var secondTurn = runInput("th1", "r2", prompt("u1", "Plan"),
	`{"id":"a-r1","role":"assistant","content":"Re: Plan"}`, prompt("u2", "Budget"))

// refused posts a run and checks it is answered status with exactly body.
func (r *rig) refused(t *testing.T, path, user, input string, status int, body map[string]string) {
	t.Helper()
	got, header, raw := r.read(t, http.MethodPost, path, user, input)
	var have map[string]string
	_ = json.Unmarshal([]byte(raw), &have)
	if got != status || header.Get("Content-Type") != "application/json" || fmt.Sprint(have) != fmt.Sprint(body) {
		t.Errorf("%s answered %d %s, want %d %v", path, got, raw, status, body)
	}
}

// continued posts a run that must start, and returns its body.
func (r *rig) continued(t *testing.T, path, user, input string) string {
	t.Helper()
	status, _, body := r.read(t, http.MethodPost, path, user, input)
	if status != http.StatusOK || !strings.Contains(body, `"type":"RUN_FINISHED"`) {
		t.Fatalf("%s answered %d %s", path, status, body)
	}
	return body
}

// thread is the text of each message the user's thread holds.
func (r *rig) thread(t *testing.T, user, thread string) []string {
	t.Helper()
	messages, _, err := r.store.LoadThread(context.Background(), user, thread)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, m := range messages {
		texts = append(texts, m.Text())
	}
	return texts
}

func (r *rig) listed(t *testing.T, user string) []runRow {
	t.Helper()
	status, _, body := r.read(t, http.MethodGet, "/agent/runs/", user, "")
	var got struct {
		Runs []runRow `json:"runs"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil || status != http.StatusOK || got.Runs == nil {
		t.Fatalf("the index answered %d %s", status, body)
	}
	return got.Runs
}

func want(t *testing.T, what string, got []string, texts ...string) {
	t.Helper()
	if !slices.Equal(got, texts) {
		t.Errorf("%s: %q, want %q", what, got, texts)
	}
}

func noRun(run string) map[string]string {
	return map[string]string{"error": "no resumable run", "run_id": run}
}

func TestTheIndexListsTheCallersRunsNewestFirst(t *testing.T) {
	r, _ := newThreadedRig(t, NewMemory(WithClock(newClock().now)))
	r.run(t, "alice", runInput("t1", "r1", prompt("u1", "Plan the launch")))
	r.continued(t, "/agent/resume/r1/", "alice", runInput("t1", "r2", prompt("u2", "Add a budget")))
	r.continued(t, "/agent/fork/r1/", "alice", runInput("t2", "r3", prompt("u3", "Try a smaller launch")))
	r.run(t, "alice", runInput("t3", "r5", prompt("u5", "fail")))
	r.run(t, "bob", runInput("t1", "r1", prompt("u1", "Mine")))

	status, header, body := r.read(t, http.MethodGet, "/agent/runs/", "alice", "")
	if status != http.StatusOK || header.Get("Content-Type") != "application/json" || header.Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("%d %v %s", status, header, body)
	}
	writeDirectoryFixture(t, "runs.json", []byte(body))
	type row struct {
		run, thread, parent, preview string
		continuable                  bool
	}
	var rows []row
	for _, got := range r.listed(t, "alice") {
		if _, err := time.Parse(time.RFC3339Nano, got.StartedAt); err != nil {
			t.Error(err)
		}
		flat := row{run: got.RunID, thread: got.ThreadID, continuable: got.Continuable}
		if got.ParentRunID != nil {
			flat.parent = *got.ParentRunID
		}
		if got.Preview != nil {
			flat.preview = *got.Preview
		}
		rows = append(rows, flat)
	}
	if !slices.Equal(rows, []row{
		{"r5", "t3", "", "", false},
		{"r3", "t2", "r1", "Try a smaller launch", true},
		{"r2", "t1", "r1", "Add a budget", true},
		{"r1", "t1", "", "Plan the launch", true},
	}) {
		t.Errorf("listed %+v", rows)
	}
	if !strings.Contains(body, `"parent_run_id":null,"started_at":"2`) || !strings.Contains(body, `"continuable":false,"preview":null`) {
		t.Errorf("an absent parent or preview is not null: %s", body)
	}
	if rows := r.listed(t, "bob"); len(rows) != 1 || *rows[0].Preview != "Mine" {
		t.Errorf("bob was listed %+v", rows)
	}
	if rows := r.listed(t, "carol"); len(rows) != 0 {
		t.Errorf("carol was listed %+v", rows)
	}
}

func TestTheIndexListsTheNewestFifty(t *testing.T) {
	s := NewMemory(WithClock(newClock().now))
	r, _ := newThreadedRig(t, s)
	for i := range 52 {
		startCheckpoint(t, s, "alice", "th1", fmt.Sprintf("r%d", i), "")
	}
	if rows := r.listed(t, "alice"); len(rows) != 50 || rows[0].RunID != "r51" {
		t.Errorf("listed %d, the first %+v", len(rows), rows[0])
	}
}

func TestTheRunRoutesRefuseAnAnonymousCaller(t *testing.T) {
	r, agent := newThreadedRig(t, NewMemory())
	r.run(t, "alice", runInput("th1", "r1", askHello))
	for user, want := range map[string]int{"": http.StatusUnauthorized, "denied": http.StatusForbidden} {
		for _, path := range []string{"/agent/runs/", "/agent/fork/r1/", "/agent/resume/r1/"} {
			method := http.MethodPost
			if path == "/agent/runs/" {
				method = http.MethodGet
			}
			if status, _, body := r.read(t, method, path, user, runInput("th2", "r2", prompt("u2", "More"))); status != want || !strings.Contains(body, `"error"`) {
				t.Errorf("%s as %q answered %d %s, want %d", path, user, status, body, want)
			}
		}
	}
	if agent.started() != 1 {
		t.Error("a refused run started")
	}
}

func TestAForkStartsFromItsRunAndLeavesTheSourceAsItWas(t *testing.T) {
	eachLog(t, func(t *testing.T, s logStore) {
		r, agent := newThreadedRig(t, s)
		r.run(t, "alice", runInput("th1", "r1", prompt("u1", "Plan")))
		r.run(t, "alice", secondTurn)
		before := fmt.Sprintf("%+v", list(t, s, "alice", 10))
		held := r.thread(t, "alice", "th1")

		body := r.continued(t, "/agent/fork/r1/", "alice", runInput("th2", "r3", prompt("u3", "Smaller")))
		golden(t, "fork.sse", body)
		if !strings.HasPrefix(body, `data: {"type":"RUN_STARTED","threadId":"th2","runId":"r3","parentRunId":"r1"}`) {
			t.Errorf("the fork names no parent:\n%s", body)
		}
		want(t, "the agent was given", agent.seen("r3"), "Plan", "Re: Plan", "Smaller")
		want(t, "the fork's thread", r.thread(t, "alice", "th2"), "Plan", "Re: Plan", "Smaller", "Re: Smaller")
		want(t, "the source's thread", r.thread(t, "alice", "th1"), held...)
		if threads := list(t, s, "alice", 10); fmt.Sprintf("%+v", threads[1:]) != before {
			t.Errorf("the source's row moved: %+v, was %s", threads[1:], before)
		}
		// The source and the fork can each be forked again.
		r.continued(t, "/agent/fork/r1/", "alice", runInput("th3", "r4", prompt("u4", "Bigger")))
		want(t, "a second fork", agent.seen("r4"), "Plan", "Re: Plan", "Bigger")
		r.continued(t, "/agent/fork/r3", "alice", runInput("th4", "r5", prompt("u5", "Smallest")))
		want(t, "a fork's fork", agent.seen("r5"), "Plan", "Re: Plan", "Smaller", "Re: Smaller", "Smallest")
	})
}

func TestAContinuationTakesOnlyTheNewUserMessages(t *testing.T) {
	r, agent := newThreadedRig(t, NewMemory())
	r.run(t, "alice", runInput("th1", "r1", prompt("u1", "Plan")))
	// A client whose fork was never stored sends what was said since again, an
	// older one with the answers it streamed.
	input := strings.TrimSuffix(runInput("th2", "r2", prompt("u1", "Plan"), prompt("u2", "Smaller"),
		`{"id":"x1","role":"assistant","content":"Lost."}`, prompt("u3", "Cheaper")), "}") +
		`,"resume":[{"interruptId":"int-c1","status":"resolved"}]}`
	r.continued(t, "/agent/fork/r1/", "alice", input)
	want(t, "the agent was given", agent.seen("r2"), "Plan", "Re: Plan", "Smaller", "Cheaper")

	// The log's input is the new turn, without the point before it.
	page, _ := readLog(t, r.store, "alice", "th2", 0, 1)
	var first struct {
		Parent string `json:"parentRunId"`
		Input  struct{ Messages []aguix.Message }
	}
	if err := json.Unmarshal(page.Entries[0].Event, &first); err != nil {
		t.Fatal(err)
	}
	if got := first.Input.Messages; first.Parent != "r1" || len(got) != 2 || got[0].ID != "u2" || got[1].ID != "u3" {
		t.Errorf("logged %s", page.Entries[0].Event)
	}
}

func TestAContinuationWithNoNewUserMessageIsRefused(t *testing.T) {
	r, agent := newThreadedRig(t, NewMemory())
	r.run(t, "alice", runInput("th1", "r1", prompt("u1", "Plan")))
	for _, messages := range [][]string{nil, {prompt("u1", "Plan")}, {`{"id":"x1","role":"assistant","content":"Lost."}`}} {
		for path, thread := range map[string]string{"/agent/fork/r1/": "th2", "/agent/resume/r1/": "th1"} {
			r.refused(t, path, "alice", runInput(thread, "r2", messages...), http.StatusBadRequest,
				map[string]string{"error": "the run input holds no new user message"})
		}
	}
	if agent.started() != 1 {
		t.Error("a refused run started")
	}
}

func TestAForkIntoAThreadTheStoreHoldsIsAConflict(t *testing.T) {
	eachLog(t, func(t *testing.T, s logStore) {
		r, agent := newThreadedRig(t, s)
		r.run(t, "alice", runInput("th1", "r1", prompt("u1", "Plan")))
		r.run(t, "alice", runInput("other", "r2", prompt("u2", "Else")))
		for _, thread := range []string{"th1", "other"} {
			r.refused(t, "/agent/fork/r1/", "alice", runInput(thread, "r3", prompt("u3", "Smaller")), http.StatusConflict,
				map[string]string{"error": "forking that run would overwrite this thread", "run_id": "r1", "thread_id": thread})
		}
		want(t, "the thread forked into", r.thread(t, "alice", "other"), "Else", "Re: Else")
		if agent.seen("r3") != nil || len(r.listed(t, "alice")) != 2 {
			t.Error("a refused fork started")
		}
		// The refusal let its claim go, and bob's thread of that id is not alice's.
		r.run(t, "alice", runInput("other", "r4", prompt("u2", "Else"), prompt("u4", "More")))
		r.run(t, "bob", runInput("b1", "b1", prompt("u1", "Mine")))
		r.continued(t, "/agent/fork/b1/", "bob", runInput("th1", "b2", prompt("u2", "Yours")))
		want(t, "alice's thread", r.thread(t, "alice", "th1"), "Plan", "Re: Plan")
	})
}

func TestAForkThatWasNeverStoredCanBeForkedAgain(t *testing.T) {
	r, agent := newThreadedRig(t, NewMemory())
	r.run(t, "alice", runInput("th1", "r1", prompt("u1", "Plan")))
	if _, _, body := r.read(t, http.MethodPost, "/agent/fork/r1/", "alice", runInput("th2", "r2", prompt("u2", "fail"))); !strings.Contains(body, "RUN_ERROR") {
		t.Fatal(body)
	}
	r.continued(t, "/agent/fork/r1/", "alice", runInput("th2", "r3", prompt("u2", "fail"), prompt("u3", "Again")))
	want(t, "the agent was given", agent.seen("r3"), "Plan", "Re: Plan", "fail", "Again")
}

// slowCheck holds the first look at whether the store has a thread open.
type slowCheck struct {
	*Memory
	thread         string
	looked         *atomic.Bool
	checking, open chan struct{}
}

func (s slowCheck) LoadThread(ctx context.Context, userID, threadID string) ([]aguix.Message, bool, error) {
	if threadID == s.thread && s.looked.CompareAndSwap(false, true) {
		close(s.checking)
		<-s.open
	}
	return s.Memory.LoadThread(ctx, userID, threadID)
}

func TestOfTwoForksIntoOneThreadOneStarts(t *testing.T) {
	s := slowCheck{NewMemory(), "th2", new(atomic.Bool), make(chan struct{}), make(chan struct{})}
	r, agent := newThreadedRig(t, s)
	r.run(t, "alice", runInput("th1", "r1", prompt("u1", "Plan")))
	first := make(chan int, 1)
	go func() {
		status, _, _ := r.read(t, http.MethodPost, "/agent/fork/r1/", "alice", runInput("th2", "r2", prompt("u2", "Smaller")))
		first <- status
	}()
	select {
	case <-s.checking:
	case status := <-first:
		t.Fatalf("the first fork answered %d without a look at its thread", status)
	}
	r.refused(t, "/agent/fork/r1/", "alice", runInput("th2", "r3", prompt("u3", "Bigger")), http.StatusConflict,
		map[string]string{"error": "the thread has a run in progress", "thread_id": "th2", "run_id": "r2"})
	close(s.open)
	if status := <-first; status != http.StatusOK {
		t.Errorf("the first fork answered %d", status)
	}
	if agent.seen("r3") != nil {
		t.Error("both forks started")
	}
	want(t, "the fork's thread", r.thread(t, "alice", "th2"), "Plan", "Re: Plan", "Smaller", "Re: Smaller")
}

func TestOfManyForksAtOnceOneStarts(t *testing.T) {
	eachLog(t, func(t *testing.T, s logStore) {
		if s, ok := s.(*SQL); ok && s.cfg.dialect == SQLite {
			s.db.SetMaxOpenConns(1) // SQLite refuses a second connection while one writes
		}
		r, agent := newThreadedRig(t, s)
		r.run(t, "alice", runInput("th1", "r1", prompt("u1", "Plan")))
		var wg sync.WaitGroup
		var ok, conflict atomic.Int32
		for i := range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				status, _, _ := r.read(t, http.MethodPost, "/agent/fork/r1/", "alice",
					runInput("th2", fmt.Sprintf("f%d", i), prompt("u2", "Smaller")))
				switch status {
				case http.StatusOK:
					ok.Add(1)
				case http.StatusConflict:
					conflict.Add(1)
				}
			}()
		}
		wg.Wait()
		if ok.Load() != 1 || conflict.Load() != 7 || agent.started() != 2 {
			t.Errorf("%d started, %d refused, the agent ran %d", ok.Load(), conflict.Load(), agent.started())
		}
	})
}

func TestAResumeOfAFinishedRunCutsItsThreadToIt(t *testing.T) {
	eachLog(t, func(t *testing.T, s logStore) {
		r, agent := newThreadedRig(t, s)
		r.run(t, "alice", runInput("th1", "r1", prompt("u1", "Plan")))
		r.run(t, "alice", secondTurn)
		body := r.continued(t, "/agent/resume/r1/", "alice", runInput("th1", "r3", prompt("u3", "Smaller")))
		if !strings.Contains(body, `"runId":"r3","parentRunId":"r1"`) {
			t.Errorf("the resume names no parent:\n%s", body)
		}
		want(t, "the agent was given", agent.seen("r3"), "Plan", "Re: Plan", "Smaller")
		want(t, "the thread", r.thread(t, "alice", "th1"), "Plan", "Re: Plan", "Smaller", "Re: Smaller")
		// The run the cut left behind is still there to fork.
		r.continued(t, "/agent/fork/r2/", "alice", runInput("th2", "r4", prompt("u4", "More")))
		want(t, "a fork of the run cut off", agent.seen("r4"), "Plan", "Re: Plan", "Budget", "Re: Budget", "More")
	})
}

func TestARunThatCannotBeContinuedIsNotFound(t *testing.T) {
	eachLog(t, func(t *testing.T, s logStore) {
		r, agent := newThreadedRig(t, s)
		r.run(t, "alice", runInput("th1", "r1", prompt("u1", "Plan")))
		r.run(t, "alice", runInput("th1", "failed", prompt("u1", "Plan"), prompt("u2", "fail")))
		r.run(t, "alice", runInput("parked", "asked", prompt("u1", "ask")))
		more := prompt("u9", "More")
		for _, c := range []struct{ name, path, user, thread, run string }{
			{"a missing run", "/agent/fork/r-missing/", "alice", "new", "r-missing"},
			{"a missing run", "/agent/resume/r-missing/", "alice", "th1", "r-missing"},
			{"a run that failed", "/agent/fork/failed/", "alice", "new", "failed"},
			{"a run that failed", "/agent/resume/failed/", "alice", "th1", "failed"},
			{"a parked run", "/agent/fork/asked/", "alice", "new", "asked"},
			{"another user's run", "/agent/fork/r1/", "bob", "new", "r1"},
			{"another user's run", "/agent/resume/r1/", "bob", "th1", "r1"},
			{"another thread", "/agent/resume/r1/", "alice", "new", "r1"},
		} {
			t.Run(c.name+" "+c.path, func(t *testing.T) {
				r.refused(t, c.path, c.user, runInput(c.thread, "r9", more), http.StatusNotFound, noRun(c.run))
			})
		}
		if agent.seen("r9") != nil {
			t.Error("a refused run started")
		}
		want(t, "alice's thread", r.thread(t, "alice", "th1"), "Plan", "Re: Plan")
	})
}

func TestARefusalForAMissingRunIsTheContracts(t *testing.T) {
	r, _ := newThreadedRig(t, NewMemory())
	_, _, body := r.read(t, http.MethodPost, "/agent/resume/r-missing/", "alice", runInput("t1", "r1", prompt("u1", "Plan")))
	writeDirectoryFixture(t, "runs-missing.json", []byte(body))
}

func TestARunIDHoldingASlashIsContinued(t *testing.T) {
	r, agent := newThreadedRig(t, NewMemory())
	r.run(t, "alice", runInput("th1", "team/r1", prompt("u1", "Plan")))
	r.refused(t, "/agent/fork/team%2Fr0/", "alice", runInput("th2", "r2", prompt("u2", "More")),
		http.StatusNotFound, noRun("team/r0"))
	body := r.continued(t, "/agent/fork/team%2Fr1/", "alice", runInput("th2", "r2", prompt("u2", "More")))
	if !strings.Contains(body, `"parentRunId":"team/r1"`) {
		t.Errorf("the fork names another parent:\n%s", body)
	}
	want(t, "the fork was given", agent.seen("r2"), "Plan", "Re: Plan", "More")
	r.continued(t, "/agent/resume/team%2Fr1/", "alice", runInput("th1", "r3", prompt("u3", "Less")))
	want(t, "the resumed thread", r.thread(t, "alice", "th1"), "Plan", "Re: Plan", "Less", "Re: Less")
}

func TestTheRoutesAreReadFromThePathsEnd(t *testing.T) {
	for path, want := range map[string][2]string{
		"/agent/runs/": {"runs"}, "/runs": {"runs"}, "runs/": {"runs"},
		"/agent/fork/r1/": {"fork", "r1"}, "fork/r1": {"fork", "r1"}, "/resume/a%2Fb%20c/": {"resume", "a/b c"},
		"/fork/runs/": {"fork", "runs"}, "/agent/": {}, "/": {}, "": {}, "/fork/": {}, "/fork//": {}, "/r1/fork/": {},
	} {
		if route, runID := runRoute(path); route != want[0] || runID != want[1] {
			t.Errorf("%q reads as %q %q, want %q", path, route, runID, want)
		}
	}
}

// subRuns is an agent that hands a question of its own to another Runs's agent.
type subRuns struct{ inner aguix.Agent }

func (a subRuns) Run(ctx context.Context, _ aguix.RunInput, out *aguix.Stream) error {
	return a.inner.Run(ctx, aguix.RunInput{
		ThreadID: "sub", RunID: "s1", Messages: []aguix.Message{msg("s1", "user", "Sub question")},
	}, out)
}

func TestARunInsideAForkIsNotSeededFromIt(t *testing.T) {
	s, inner := NewMemory(), NewMemory()
	saveRun(t, s, "alice", "th1", "r1", msg("u1", "user", "Plan"), msg("a1", "assistant", "A plan."))
	agent := &threaded{store: inner, saw: map[string][]string{}}
	r := newServedRig(t, s, subRuns{NewRuns(inner, userFromContext, WithCheckpoints()).Agent(agent)}, WithCheckpoints())
	r.continued(t, "/agent/fork/r1/", "alice", runInput("th2", "r2", prompt("u2", "More")))
	want(t, "the inner agent was given", agent.seen("s1"), "Sub question")
	if got, err := inner.ListCheckpoints(context.Background(), "alice", 10); err != nil || len(got) != 1 || got[0].ParentRunID != "" {
		t.Errorf("the inner runs %+v %v", got, err)
	}
}

// panicsOnce is a store whose first LoadThread panics.
type panicsOnce struct {
	*Memory
	panicked *atomic.Bool
}

func (s panicsOnce) LoadThread(ctx context.Context, userID, threadID string) ([]aguix.Message, bool, error) {
	if s.panicked.CompareAndSwap(false, true) {
		panic(http.ErrAbortHandler)
	}
	return s.Memory.LoadThread(ctx, userID, threadID)
}

func TestAForkWhoseStorePanicsLetsItsThreadGo(t *testing.T) {
	r, agent := newThreadedRig(t, panicsOnce{NewMemory(), new(atomic.Bool)})
	r.run(t, "alice", runInput("th1", "r1", prompt("u1", "Plan")))
	fork := runInput("th2", "r2", prompt("u2", "More"))
	req, err := http.NewRequest(http.MethodPost, r.server.URL+"/agent/fork/r1/", strings.NewReader(fork))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-User", "alice")
	if resp, err := r.server.Client().Do(req); err == nil {
		_ = resp.Body.Close()
		t.Fatalf("the panic answered %d", resp.StatusCode)
	}
	r.continued(t, "/agent/fork/r1/", "alice", fork)
	want(t, "the agent was given", agent.seen("r2"), "Plan", "Re: Plan", "More")
}

func TestAContinuationUnderItsSourcesIDIsAConflict(t *testing.T) {
	r, agent := newThreadedRig(t, NewMemory())
	r.run(t, "alice", runInput("th1", "r1", prompt("u1", "Plan")))
	for path, thread := range map[string]string{"/agent/fork/r1/": "th2", "/agent/resume/r1/": "th1"} {
		r.refused(t, path, "alice", runInput(thread, "r1", prompt("u2", "More")), http.StatusConflict,
			map[string]string{"error": "that run id was used before", "run_id": "r1"})
	}
	r.continued(t, "/agent/fork/r1/", "alice", runInput("th2", "r2", prompt("u2", "More")))
	want(t, "the agent was given", agent.seen("r2"), "Plan", "Re: Plan", "More")
}

func TestAParkedRunIsResumedByItsAnswersAlone(t *testing.T) {
	r, agent := newThreadedRig(t, NewMemory())
	r.run(t, "alice", runInput("th1", "r1", prompt("u1", "ask")))
	status, _, body := r.read(t, http.MethodPost, "/agent/resume/r1/", "alice", runInput("th1", "r2", prompt("u2", "Go on")))
	if status != http.StatusBadRequest || !strings.Contains(body, `"unanswered":["int-c1"]`) {
		t.Errorf("a resume that answers nothing answered %d %s", status, body)
	}
	r.continued(t, "/agent/resume/r1/", "alice", resumeInput("th1", "r3", "int-c1"))
	want(t, "the agent was given", agent.seen("r3"), "ask", "", "done")
	// The run that answered the call has the point, and names the run it answered.
	rows := r.listed(t, "alice")
	if len(rows) != 2 || rows[0].RunID != "r3" || !rows[0].Continuable || *rows[0].ParentRunID != "r1" || rows[1].Continuable {
		t.Errorf("listed %+v", rows)
	}
}

func TestAnApprovalSentTwiceRunsOnce(t *testing.T) {
	eachLog(t, func(t *testing.T, s logStore) {
		r, agent := newThreadedRig(t, s)
		r.run(t, "alice", runInput("th1", "r1", prompt("u1", "ask")))
		// A point under the parked run, which a store of a host's own may keep: the
		// answer must not reach it even so, nor with a user message to continue from.
		saveRun(t, s.(CheckpointStore), "alice", "th1", "r1", msg("u1", "user", "ask"), calls("a1", "c1"), answer("c1"))
		answers := func(run string) string {
			return strings.Replace(resumeInput("th1", run, "int-c1"), `"messages":[]`, `"messages":[`+prompt("u2", "Yes")+`]`, 1)
		}
		r.continued(t, "/agent/resume/r1/", "alice", answers("r2"))
		r.refused(t, "/agent/resume/r1/", "alice", answers("r3"), http.StatusNotFound, noRun("r1"))
		if agent.seen("r3") != nil || agent.started() != 2 {
			t.Error("the approval ran twice")
		}
	})
}

func TestAThreadOverTheBodyCapCanBeContinued(t *testing.T) {
	s := NewMemory()
	const limit = 1 << 10
	r, agent := newThreadedRig(t, s, WithMaxBodyBytes(limit))
	long := strings.Repeat("x", 4*limit)
	saveRun(t, s, "alice", "th1", "r1", msg("u1", "user", long), msg("a1", "assistant", "Read."))
	if status, _, _ := r.read(t, http.MethodPost, "/agent/", "alice", runInput("th1", "r2", prompt("u1", long), prompt("u2", "More"))); status != http.StatusBadRequest {
		t.Fatalf("the cap let the whole thread through: %d", status)
	}
	r.continued(t, "/agent/fork/r1/", "alice", runInput("th2", "r3", prompt("u2", "More")))
	want(t, "the fork was given", agent.seen("r3"), long, "Read.", "More")
	r.continued(t, "/agent/resume/r1/", "alice", runInput("th1", "r4", prompt("u2", "More")))
	want(t, "the resume was given", agent.seen("r4"), long, "Read.", "More")
}

func TestADetachedForkStartsFromItsRun(t *testing.T) {
	r, agent := newThreadedRig(t, NewMemory(), WithDetach(time.Minute))
	r.run(t, "alice", runInput("th1", "r1", prompt("u1", "Plan")))
	body := r.continued(t, "/agent/fork/r1/", "alice", detachedInput("th2", "r2", prompt("u2", "Smaller")))
	if !strings.Contains(body, `"parentRunId":"r1"`) {
		t.Errorf("the fork names no parent:\n%s", body)
	}
	want(t, "the agent was given", agent.seen("r2"), "Plan", "Re: Plan", "Smaller")
}

func TestAContinuationKeepsItsPointWhenItsUserStopsResolving(t *testing.T) {
	s := NewMemory()
	saveRun(t, s, "alice", "th1", "r1", msg("u1", "user", "Plan"), msg("a1", "assistant", "A plan."))
	var calls atomic.Int32
	firstOnly := func(context.Context) (string, error) {
		if calls.Add(1) == 1 {
			return "alice", nil
		}
		return "", errLost
	}
	agent := &threaded{store: s, saw: map[string][]string{}}
	r := newServedRigWith(t, s, agent, firstOnly, nil, WithCheckpoints())
	r.continued(t, "/agent/fork/r1/", "alice", runInput("th2", "r2", prompt("u2", "More")))
	want(t, "the agent was given", agent.seen("r2"), "Plan", "A plan.", "More")
}

func TestWithoutCheckpointsNothingIsKeptListedOrForked(t *testing.T) {
	s := NewMemory()
	agent := &threaded{store: s, saw: map[string][]string{}}
	r := newServedRig(t, s, agent)
	r.run(t, "alice", runInput("th1", "r1", prompt("u1", "Plan")))
	if rows := checkpoints(t, s, "alice", 10); len(rows) != 0 || storedMessages(t, s, "alice") != 0 {
		t.Errorf("kept %+v", rows)
	}
	if status, _, body := r.read(t, http.MethodGet, "/agent/runs/", "alice", ""); status != http.StatusMethodNotAllowed {
		t.Errorf("the index answered %d %s", status, body)
	}
	r.refused(t, "/agent/fork/r1/", "alice", runInput("th2", "r2", prompt("u2", "More")), http.StatusNotFound, noRun("r1"))
	r.refused(t, "/agent/resume/r1/", "alice", runInput("th1", "r2", prompt("u2", "More")), http.StatusNotFound, noRun("r1"))
	if agent.started() != 1 {
		t.Error("a refused run started")
	}
}

func TestOnlyAGetReadsTheIndexAndOnlyAPostContinues(t *testing.T) {
	r, agent := newThreadedRig(t, NewMemory())
	// An endpoint of a host's own may end in runs/, so a run posted there starts.
	if status, _, body := r.read(t, http.MethodPost, "/agent/runs/", "alice", runInput("th1", "r1", prompt("u1", "Plan"))); status != http.StatusOK {
		t.Errorf("%d %s", status, body)
	}
	want(t, "the agent was given", agent.seen("r1"), "Plan")
	for _, path := range []string{"/agent/fork/r1/", "/agent/resume/r1/", "/agent/fork/runs/", "/agent/"} {
		if status, _, body := r.read(t, http.MethodGet, path, "alice", ""); status != http.StatusMethodNotAllowed {
			t.Errorf("GET %s answered %d %s", path, status, body)
		}
	}
}

// failingPoints fails the checkpoint call it names, and LoadThread when asked.
type failingPoints struct {
	*Memory
	fail string
}

func (s failingPoints) failing(call string) error {
	if s.fail == call {
		return errLost
	}
	return nil
}

func (s failingPoints) StartCheckpoint(ctx context.Context, userID, threadID, runID, parentRunID string) error {
	if err := s.failing("start"); err != nil {
		return err
	}
	return s.Memory.StartCheckpoint(ctx, userID, threadID, runID, parentRunID)
}

func (s failingPoints) ListCheckpoints(ctx context.Context, userID string, limit int) ([]Checkpoint, error) {
	if err := s.failing("list"); err != nil {
		return nil, err
	}
	return s.Memory.ListCheckpoints(ctx, userID, limit)
}

func (s failingPoints) LoadCheckpoint(ctx context.Context, userID, runID string) (string, []aguix.Message, bool, error) {
	if err := s.failing("load"); err != nil {
		return "", nil, false, err
	}
	return s.Memory.LoadCheckpoint(ctx, userID, runID)
}

func (s failingPoints) LoadThread(ctx context.Context, userID, threadID string) ([]aguix.Message, bool, error) {
	if err := s.failing("thread"); err != nil {
		return nil, false, err
	}
	return s.Memory.LoadThread(ctx, userID, threadID)
}

func TestTheRunRoutesReportTheStoreFailing(t *testing.T) {
	for _, c := range []struct{ fail, method, path, thread string }{
		{"list", http.MethodGet, "/agent/runs/", ""},
		{"load", http.MethodPost, "/agent/fork/r1/", "th2"},
		{"load", http.MethodPost, "/agent/resume/r1/", "th1"},
		{"thread", http.MethodPost, "/agent/fork/r1/", "th2"},
	} {
		s := failingPoints{NewMemory(), c.fail}
		saveRun(t, s.Memory, "alice", "th1", "r1", msg("u1", "user", "Plan"))
		var reported []error
		r, agent := newThreadedRig(t, s, WithLogErrors(func(err error) { reported = append(reported, err) }))
		status, _, body := r.read(t, c.method, c.path, "alice", runInput(c.thread, "r2", prompt("u2", "More")))
		if status != http.StatusInternalServerError || body != `{"error":"internal error"}` || agent.started() != 0 {
			t.Errorf("%s failing: %s answered %d %s", c.fail, c.path, status, body)
		}
		if len(reported) != 1 || !errors.Is(reported[0], errLost) {
			t.Errorf("%s failing was reported as %v", c.fail, reported)
		}
		if _, ok := r.runs.claim("alice", "th2", "r3", ""); !ok {
			t.Errorf("%s failing kept the thread held", c.fail)
		}
	}
}

func TestARunWhoseRowIsNotAddedStillRuns(t *testing.T) {
	s := failingPoints{NewMemory(), "start"}
	// The row of an earlier run under the same id must not take this run's point.
	saveRun(t, s.Memory, "alice", "th1", "r1", msg("u0", "user", "Before"))
	var reported []error
	r, _ := newThreadedRig(t, s, WithLogErrors(func(err error) { reported = append(reported, err) }))
	r.run(t, "alice", runInput("th1", "r1", prompt("u1", "Plan")))
	want(t, "the thread", r.thread(t, "alice", "th1"), "Plan", "Re: Plan")
	wantPoint(t, s.Memory, "alice", "r1", "th1", "Before")
	if len(reported) != 1 || !errors.Is(reported[0], errLost) {
		t.Errorf("reported %v", reported)
	}
}

func TestARunWhoseClientLeftFirstStillGetsItsRow(t *testing.T) {
	eachLog(t, func(t *testing.T, s logStore) {
		ctx, leave := context.WithCancel(context.WithValue(context.Background(), ctxUser{}, "alice"))
		leave()
		runs := NewRuns(s, userFromContext, WithCheckpoints(), WithLogErrors(func(err error) { t.Error(err) }))
		agent := runs.Agent(aguix.AgentFunc(func(context.Context, aguix.RunInput, *aguix.Stream) error { return nil }))
		if err := agent.Run(ctx, aguix.RunInput{ThreadID: "th1", RunID: "r1"}, nil); err != nil {
			t.Fatal(err)
		}
		if got, err := s.(CheckpointStore).ListCheckpoints(context.Background(), "alice", 10); err != nil || len(got) != 1 {
			t.Errorf("listed %v %v", got, err)
		}
	})
}

func TestAnAnonymousRunGetsNoRow(t *testing.T) {
	r, agent := newThreadedRig(t, NewMemory())
	r.run(t, "", runInput("th1", "r1", prompt("u1", "Plan")))
	if agent.seen("r1") == nil {
		t.Fatal("the run did not start")
	}
	if got, err := r.store.(CheckpointStore).ListCheckpoints(context.Background(), "", 10); err != nil || len(got) != 0 {
		t.Errorf("listed %v %v", got, err)
	}
}

func TestWithCheckpointsNeedsAStoreThatKeepsThem(t *testing.T) {
	_, err := NewRuns(struct{ RunLog }{NewMemory()}, userFromContext, WithCheckpoints()).Handler(emit())
	if err == nil || !strings.Contains(err.Error(), "CheckpointStore") {
		t.Errorf("%v", err)
	}
}
