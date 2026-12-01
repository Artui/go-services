package aguistore

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Artui/go-services/aguix"
)

// gated is an agent that streams before, says so on started, waits for open
// or its context, then streams after.
func gated(started chan<- struct{}, open <-chan struct{}, before, after []aguix.Event) aguix.Agent {
	return aguix.AgentFunc(func(ctx context.Context, _ aguix.RunInput, out *aguix.Stream) error {
		for _, ev := range before {
			if err := out.Emit(ev); err != nil {
				return err
			}
		}
		close(started)
		select {
		case <-open:
		case <-ctx.Done():
			return ctx.Err()
		}
		for _, ev := range after {
			if err := out.Emit(ev); err != nil {
				return err
			}
		}
		return nil
	})
}

var halfSaid = []aguix.Event{aguix.TextMessageStart("m1"), aguix.TextMessageContent("m1", "Half")}

// await polls the log until the run is no longer running.
func await(t *testing.T, s RunLog, user, thread string) LogPage {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if page, ok := readLog(t, s, user, thread, 0, 0); ok && page.Status != StatusRunning {
			return page
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("the run never ended")
	return LogPage{}
}

// stream opens a replay and hands back its lines as they arrive.
func (r *rig) stream(t *testing.T, ctx context.Context, user, thread string, after int64) <-chan string {
	t.Helper()
	resp := r.request(t, ctx, http.MethodGet, "/threads/"+thread+"/events/?after="+itoa(after), user, "",
		"Accept", "text/event-stream")
	lines := make(chan string, 256)
	go func() {
		defer close(lines)
		defer func() { _ = resp.Body.Close() }()
		scanner := bufio.NewScanner(resp.Body)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
	}()
	return lines
}

// until reads lines until one contains want, and returns what it read.
func until(t *testing.T, lines <-chan string, want string) []string {
	t.Helper()
	var got []string
	timeout := time.After(5 * time.Second)
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				t.Fatalf("the stream closed before %q:\n%s", want, strings.Join(got, "\n"))
			}
			got = append(got, line)
			if strings.Contains(line, want) {
				return got
			}
		case <-timeout:
			t.Fatalf("no %q in:\n%s", want, strings.Join(got, "\n"))
		}
	}
}

func rest(lines <-chan string) []string {
	var got []string
	for line := range lines {
		got = append(got, line)
	}
	return got
}

func TestAReplayFromAnyPointCarriesTheRunToItsEnd(t *testing.T) {
	eachLog(t, replaysFromAnyPoint)
}

func replaysFromAnyPoint(t *testing.T, s logStore) {
	r := newRig(t, s, story())
	live := r.run(t, "alice", runInput("th1", "r1", askHello))
	page, _ := readLog(t, r.store, "alice", "th1", 0, 0)
	if page.Status != StatusIdle || page.Last != 27 {
		t.Fatalf("%+v", page)
	}
	golden(t, "story.live.sse", live)
	// Every cut, each checked by verify-transcripts.mjs against the live run.
	for after := int64(0); after <= 28; after++ {
		golden(t, fmt.Sprintf("story.after-%02d.sse", after), r.replay(t, "alice", "th1", after))
	}
	golden(t, "story.past-end.sse", r.replay(t, "alice", "th1", 99))
	for _, c := range []struct {
		name  string
		after int64
		head  []string
	}{
		{"after-0", 0, nil},
		{"mid-reasoning", 4, []string{"REASONING_START", "REASONING_MESSAGE_START"}},
		{"mid-text", 8, []string{"TEXT_MESSAGE_START"}},
		{"mid-args", 12, []string{"TOOL_CALL_START", "TOOL_CALL_ARGS"}},
		{"mid-subagent", 21, []string{"SUBAGENT_STARTED", "TEXT_MESSAGE_START"}},
		{"at-terminal", 27, nil},
		{"past-end", 99, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			body := r.replay(t, "alice", "th1", c.after)
			got := types(body)
			want := slices.Concat([]string{"RUN_STARTED", "MESSAGES_SNAPSHOT"}, c.head)
			if !slices.Equal(got[:len(want)], want) {
				t.Errorf("head %v, want %v", got[:len(want)], want)
			}
			cut := max(min(c.after, 26), 1)
			if next := got[len(want)]; next != itoa(cut+1)+":"+strings.SplitN(next, ":", 2)[1] {
				t.Errorf("the tail starts at %s, want %d", next, cut+1)
			}
			if last := got[len(got)-1]; last != "27:RUN_FINISHED" {
				t.Errorf("ends on %s", last)
			}
		})
	}
}

func TestTheSnapshotHoldsTheTurnAndWhatTheRunSaidByTheCut(t *testing.T) {
	r := newRig(t, NewMemory(), story())
	r.run(t, "alice", runInput("th1", "r1",
		`{"id":"u0","role":"user","content":"before"}`,
		`{"id":"a0","role":"assistant","content":"earlier"}`, askHello))
	body := r.replay(t, "alice", "th1", 9)
	var snapshot struct {
		Messages []map[string]any `json:"messages"`
	}
	for line := range strings.SplitSeq(body, "\n") {
		if strings.Contains(line, "MESSAGES_SNAPSHOT") {
			_ = json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &snapshot)
		}
	}
	var got []string
	for _, m := range snapshot.Messages {
		got = append(got, m["id"].(string)+"="+m["role"].(string)+":"+m["content"].(string))
	}
	want := []string{"u1=user:hello", "rm1=reasoning:thinking", "m1=assistant:Looking it up."}
	if !slices.Equal(got, want) {
		t.Errorf("snapshot %v, want %v", got, want)
	}
}

func TestAFollowerSeesTheRunLiveAndToItsEnd(t *testing.T) {
	for _, c := range []struct {
		name string
		opts []HandlerOption
	}{
		{"signalled", nil},
		{"signalled with heartbeats", []HandlerOption{WithWatch(time.Hour, time.Hour, 0)}},
		{"polled", []HandlerOption{WithRuns(nil)}},
	} {
		t.Run(c.name, func(t *testing.T) {
			started, open := make(chan struct{}), make(chan struct{})
			r := newRig(t, NewMemory(), gated(started, open, halfSaid,
				[]aguix.Event{aguix.TextMessageContent("m1", " done"), aguix.TextMessageEnd("m1")}), c.opts...)
			done := make(chan string)
			go func() { done <- r.run(t, "alice", runInput("th1", "r1", askHello)) }()
			<-started
			lines := r.stream(t, context.Background(), "alice", "th1", 0)
			until(t, lines, `"Half"`)
			close(open)
			tail := strings.Join(rest(lines), "\n")
			<-done
			for _, want := range []string{"id: 4\n", `" done"`, "id: 6\n", "RUN_FINISHED"} {
				if !strings.Contains(tail, want) {
					t.Errorf("no %q in the followed tail:\n%s", want, tail)
				}
			}
		})
	}
}

// The follower reads a batch that does not end the run, whatever the machine's
// load, which a run finishing in one read after the gate opens leaves to chance.
func TestAFollowerReadsALiveBatchBeforeTheRunEnds(t *testing.T) {
	started, more, end := make(chan struct{}), make(chan struct{}), make(chan struct{})
	agent := aguix.AgentFunc(func(ctx context.Context, _ aguix.RunInput, out *aguix.Stream) error {
		for _, ev := range halfSaid {
			_ = out.Emit(ev)
		}
		close(started)
		<-more
		_ = out.Emit(aguix.TextMessageContent("m1", " more"))
		select {
		case <-end:
		case <-ctx.Done():
			return ctx.Err()
		}
		return out.Emit(aguix.TextMessageEnd("m1"))
	})
	r := newRig(t, NewMemory(), agent, WithWatch(time.Hour, time.Hour, 0))
	done := make(chan string)
	go func() { done <- r.run(t, "alice", runInput("th1", "r1", askHello)) }()
	<-started
	lines := r.stream(t, context.Background(), "alice", "th1", 0)
	until(t, lines, `"Half"`)
	close(more)
	until(t, lines, `" more"`)
	close(end)
	tail := strings.Join(rest(lines), "\n")
	<-done
	if !strings.Contains(tail, "RUN_FINISHED") {
		t.Errorf("no RUN_FINISHED in the followed tail:\n%s", tail)
	}
}

func TestARunTheClientLeftReplaysAsInterrupted(t *testing.T) {
	started := make(chan struct{})
	r := newRig(t, NewMemory(), gated(started, nil, halfSaid, nil))
	ctx, hangUp := context.WithCancel(context.Background())
	go func() {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, r.server.URL+"/agent/",
			strings.NewReader(runInput("th1", "r1", askHello)))
		req.Header.Set("X-User", "alice")
		if resp, err := r.server.Client().Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
	<-started
	hangUp()
	page := await(t, r.store, "alice", "th1")
	if page.Status != StatusFailed || page.Reason != "interrupted" {
		t.Fatalf("%+v", page)
	}
	for _, after := range []int64{0, 2, 9} {
		body := r.replay(t, "alice", "th1", after)
		if after == 0 {
			golden(t, "interrupted.sse", body)
		}
		last := types(body)[len(types(body))-1]
		if last != "RUN_ERROR" || !strings.Contains(body, `"code":"interrupted"`) {
			t.Errorf("after %d ends on %s:\n%s", after, last, body)
		}
	}
}

func TestARunWhoseAgentPanickedReplaysAsInterrupted(t *testing.T) {
	r := newRig(t, NewMemory(), aguix.AgentFunc(func(_ context.Context, _ aguix.RunInput, out *aguix.Stream) error {
		for _, ev := range halfSaid {
			_ = out.Emit(ev)
		}
		panic("the agent broke")
	}))
	// net/http recovers the panic and drops the connection; aguix's finish hook still runs.
	req, _ := http.NewRequest(http.MethodPost, r.server.URL+"/agent/", strings.NewReader(runInput("th1", "r1", askHello)))
	req.Header.Set("X-User", "alice")
	if resp, err := r.server.Client().Do(req); err == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	page := await(t, r.store, "alice", "th1")
	body := r.replay(t, "alice", "th1", 0)
	if page.Status != StatusFailed || page.Reason != "interrupted" || !strings.HasSuffix(strings.TrimSpace(body),
		`data: {"code":"interrupted","message":"the run ended without finishing","type":"RUN_ERROR"}`) {
		t.Errorf("%+v\n%s", page, body)
	}
}

func TestCancelStopsALiveRunAndClosesWhatItLeftOpen(t *testing.T) {
	started := make(chan struct{})
	r := newRig(t, NewMemory(), gated(started, nil, []aguix.Event{
		aguix.TextMessageStart("m1"), aguix.TextMessageContent("m1", "Half"),
		aguix.ToolCallStart("c1", "lookup", "m1"), aguix.ToolCallArgs("c1", json.RawMessage(`{"q"`)),
		aguix.SubagentStarted("sa1", "helper", "c1"),
		aguix.ReasoningStart("rs1").WithSubagentRunID("sa1"),
		aguix.ReasoningMessageStart("rm1").WithSubagentRunID("sa1"),
	}, nil))
	if status, _, body := r.read(t, http.MethodPost, "/threads/th1/cancel/", "alice", ""); status != http.StatusNotFound ||
		!strings.Contains(body, "no run in progress") {
		t.Errorf("a cancel with no run: %d %s", status, body)
	}
	done := make(chan string)
	go func() { done <- r.run(t, "alice", runInput("th1", "r1", askHello)) }()
	<-started
	if status, _, _ := r.read(t, http.MethodPost, "/threads/th1/cancel/", "bob", ""); status != http.StatusNotFound {
		t.Errorf("bob cancelled alice's run: %d", status)
	}
	status, _, body := r.read(t, http.MethodPost, "/threads/th1/cancel/", "alice", "")
	if status != http.StatusAccepted || strings.TrimSpace(body) != `{"cancel_requested":true,"thread_id":"th1"}` {
		t.Errorf("cancel: %d %s", status, body)
	}
	live := <-done
	if got := types(live); !slices.Equal(got[len(got)-6:], []string{
		"REASONING_MESSAGE_END", "REASONING_END", "SUBAGENT_ERROR", "TOOL_CALL_END", "TEXT_MESSAGE_END", "RUN_FINISHED",
	}) || !strings.Contains(live, `"cancelled"`) {
		t.Errorf("the cancelled run streamed %v:\n%s", got, live)
	}
	if page, _ := readLog(t, r.store, "alice", "th1", 0, 0); page.Status != StatusIdle {
		t.Errorf("%+v", page)
	}
	golden(t, "cancelled.sse", r.replay(t, "alice", "th1", 3))
	if status, _, _ := r.read(t, http.MethodPost, "/threads/th1/cancel/", "alice", ""); status != http.StatusNotFound {
		t.Errorf("a second cancel: %d", status)
	}
}

func TestAFollowerOfAReplacedRunEndsItAsInterrupted(t *testing.T) {
	started := make(chan struct{})
	open := make(chan struct{})
	r := newRig(t, NewMemory(), gated(started, open, halfSaid, nil), WithRuns(nil))
	done := make(chan string)
	go func() { done <- r.run(t, "alice", runInput("th1", "r1", askHello)) }()
	<-started
	lines := r.stream(t, context.Background(), "alice", "th1", 0)
	until(t, lines, `"Half"`)
	appendEvent(t, r.store, "alice", "th1", "r2", 1, `{"type":"RUN_STARTED"}`)
	tail := strings.Join(rest(lines), "\n")
	close(open)
	<-done
	if !strings.Contains(tail, `"code":"interrupted"`) {
		t.Errorf("%s", tail)
	}
}

func TestAQuietFollowerGetsHeartbeatsUntilTheWatchEnds(t *testing.T) {
	started := make(chan struct{})
	open := make(chan struct{})
	r := newRig(t, NewMemory(), gated(started, open, halfSaid, nil), WithWatch(time.Hour, time.Millisecond, 40*time.Millisecond))
	done := make(chan string)
	go func() { done <- r.run(t, "alice", runInput("th1", "r1", askHello)) }()
	<-started
	tail := strings.Join(rest(r.stream(t, context.Background(), "alice", "th1", 0)), "\n")
	close(open)
	<-done
	if !strings.Contains(tail, ": heartbeat") || strings.Contains(tail, "RUN_") && strings.Count(tail, "RUN_") > 1 {
		t.Errorf("%s", tail)
	}
}

func TestAFollowerLeavesWhenItsClientDoes(t *testing.T) {
	started := make(chan struct{})
	open := make(chan struct{})
	r := newRig(t, NewMemory(), gated(started, open, halfSaid, nil))
	done := make(chan string)
	go func() { done <- r.run(t, "alice", runInput("th1", "r1", askHello)) }()
	<-started
	ctx, leave := context.WithCancel(context.Background())
	lines := r.stream(t, ctx, "alice", "th1", 0)
	until(t, lines, `"Half"`)
	leave()
	rest(lines)
	close(open)
	<-done
}

func TestTheEventsPage(t *testing.T) {
	r := newRig(t, NewMemory(), story())
	r.run(t, "alice", runInput("th1", "r1", askHello))
	status, header, body := r.read(t, http.MethodGet, "/threads/th1/events/?after=25&limit=1", "alice", "")
	var page struct {
		ThreadID, RunID, Status string `json:"-"`
		Events                  []struct {
			Seq   int64           `json:"seq"`
			Event json.RawMessage `json:"event"`
		} `json:"events"`
		After int64 `json:"after"`
		Done  bool  `json:"done"`
	}
	_ = json.Unmarshal([]byte(body), &page)
	if status != http.StatusOK || len(page.Events) != 1 || page.Events[0].Seq != 26 || page.After != 26 || page.Done ||
		!strings.Contains(body, `"run_id":"r1","status":"idle","thread_id":"th1"`) {
		t.Errorf("%d %s", status, body)
	}
	etag := header.Get("ETag")
	if status, _, _ := r.read(t, http.MethodGet, "/threads/th1/events/?after=25&limit=1", "alice", "", "If-None-Match", etag); status != http.StatusNotModified {
		t.Errorf("a matching tag: %d", status)
	}
	status, _, body = r.read(t, http.MethodGet, "/threads/th1/events/?after=26", "alice", "")
	if status != http.StatusOK || !strings.Contains(body, `"after":27,"done":true`) {
		t.Errorf("the last page: %d %s", status, body)
	}
	status, _, body = r.read(t, http.MethodGet, "/threads/th1/events/?after=40", "alice", "")
	if status != http.StatusOK || !strings.Contains(body, `"after":40,"done":true,"events":[]`) {
		t.Errorf("past the end: %d %s", status, body)
	}
	appendEvent(t, r.store, "alice", "th3", "r9", 1, `{"type":"RUN_STARTED","threadId":"th3","runId":"r9"}`)
	status, _, body = r.read(t, http.MethodGet, "/threads/th3/events/", "alice", "")
	if status != http.StatusOK || !strings.Contains(body, `"after":1,"done":false`) {
		t.Errorf("a short page of a running run: %d %s", status, body)
	}
	for _, query := range []string{"after=-1", "after=x", "limit=0", "limit=501", "limit=x"} {
		if status, _, _ := r.read(t, http.MethodGet, "/threads/th1/events/?"+query, "alice", ""); status != http.StatusBadRequest {
			t.Errorf("%s: %d", query, status)
		}
	}
	for _, c := range []struct{ method, path, accept string }{
		{http.MethodGet, "/threads/th2/events/", ""},
		{http.MethodGet, "/threads/th2/events/", "text/event-stream"},
		{http.MethodGet, "/threads/th1/nothing/", ""},
	} {
		if status, _, _ := r.read(t, c.method, c.path, "alice", "", "Accept", c.accept); status != http.StatusNotFound {
			t.Errorf("%s %s: %d", c.path, c.accept, status)
		}
	}
	if status, header, _ := r.read(t, http.MethodPost, "/threads/th1/events/", "alice", ""); status != http.StatusMethodNotAllowed || header.Get("Allow") != "GET" {
		t.Errorf("POST events: %d", status)
	}
	if status, header, _ := r.read(t, http.MethodGet, "/threads/th1/cancel/", "alice", ""); status != http.StatusMethodNotAllowed || header.Get("Allow") != "POST" {
		t.Errorf("GET cancel: %d", status)
	}
}

func TestTheRoutesNeedWhatServesThem(t *testing.T) {
	plain := mount(plainStore{NewMemory()})
	for _, path := range []string{"/threads/th1/events/", "/threads/th1/cancel/"} {
		if got := do(t, plain, http.MethodGet, path, "alice", ""); got.status != http.StatusNotFound {
			t.Errorf("%s with no log: %d", path, got.status)
		}
	}
}

// plainStore is a Store with no run log.
type plainStore struct{ Store }

func TestAnAnonymousRunIsNotLogged(t *testing.T) {
	r := newRig(t, NewMemory(), story())
	r.run(t, "", runInput("th1", "r1", askHello))
	r.run(t, "broken", runInput("th1", "r2", askHello))
	if _, ok := readLog(t, r.store, "", "th1", 0, 0); ok {
		t.Error("an anonymous run was logged")
	}
	r.runs.Finish(context.Background(), aguix.RunInput{ThreadID: "th1"}, aguix.Event{}, nil)
}

// brokenLog is a log whose writes fail.
type brokenLog struct{ *Memory }

var errDisk = errors.New("disk full")

func (brokenLog) AppendEvent(context.Context, string, string, string, int64, json.RawMessage) error {
	return errDisk
}

func (brokenLog) FinishLog(context.Context, string, string, string, string, string) error {
	return errDisk
}

func TestALogErrorNeverFailsTheRun(t *testing.T) {
	var mu sync.Mutex
	var errs []error
	runs := NewRuns(brokenLog{NewMemory()}, userFromContext, WithLogErrors(func(err error) {
		mu.Lock()
		errs = append(errs, err)
		mu.Unlock()
	}))
	in := aguix.RunInput{ThreadID: "th1", RunID: "r1"}
	ctx := context.WithValue(context.Background(), ctxUser{}, "alice")
	runs.Observe(ctx, in, aguix.RunStarted("th1", "r1"))
	runs.Finish(ctx, in, aguix.Event{}, nil)
	runs.Observe(ctx, in, aguix.RunStarted("th1", "r1"))
	runs.Observe(ctx, in, aguix.RunFinished("th1", "r1"))
	runs.Finish(ctx, in, aguix.RunFinished("th1", "r1"), nil)
	runs.Finish(ctx, in, aguix.Event{}, nil)
	if len(errs) != 5 {
		t.Errorf("%d errors: %v", len(errs), errs)
	}
}

func TestEndedReadsTheTerminalFrame(t *testing.T) {
	for _, c := range []struct {
		ev             aguix.Event
		status, reason string
	}{
		{aguix.RunError("boom"), StatusFailed, aguix.CodeError},
		{aguix.RunError("boom").WithCode("budget"), StatusFailed, "budget"},
		{aguix.RunFinishedWith("th1", "r1", aguix.Interrupted()), StatusWaiting, ""},
		{aguix.RunFinished("th1", "r1"), StatusIdle, ""},
	} {
		if status, reason := ended(c.ev); status != c.status || reason != c.reason {
			t.Errorf("%+v: %s %s", c.ev, status, reason)
		}
	}
}
