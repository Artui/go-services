package aguistore

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"

	"github.com/Artui/go-services/aguix"
)

// runRows reads a thread's run row: the run it names, that run's status and
// the interrupts it parked on, and false when the thread has none. Memory and
// SQL are one.
type runRows interface {
	runRow(ctx context.Context, userID, threadID string) (runID, status string, interrupts []byte, ok bool, err error)
}

// parked is the interrupts the thread is parked on under runID, nil when it is
// not parked there. A run row that names a run decides, since the inbox
// advertises the row's run; without one the thread's log does.
func (r *Runs) parked(ctx context.Context, userID, threadID, runID string) ([]string, error) {
	parked, found, err := r.parkedRow(ctx, userID, threadID, runID)
	if err == nil && !found {
		parked, err = r.parkedLog(ctx, userID, threadID, runID)
	}
	return parked, err
}

// answersPark checks that in answers every interrupt the thread is parked on
// under runID, answering the client when it does not or parked is nil.
func answersPark(w http.ResponseWriter, parked []string, in aguix.RunInput, runID string) bool {
	if parked == nil {
		noResumableRun(w, runID)
		return false
	}
	unanswered := slices.DeleteFunc(parked, func(id string) bool {
		return slices.ContainsFunc(in.Resume, func(e aguix.ResumeEntry) bool { return e.InterruptID == id })
	})
	if len(unanswered) > 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "the resume leaves interrupts unanswered", "unanswered": unanswered,
		})
		return false
	}
	return true
}

// parkedRow is the interrupts the thread's run row parks runID on, nil when it
// parks another run or none, and false when the row names no run.
func (r *Runs) parkedRow(ctx context.Context, userID, threadID, runID string) ([]string, bool, error) {
	rows, ok := r.log.(runRows)
	if !ok {
		return nil, false, nil
	}
	named, status, interrupts, ok, err := rows.runRow(ctx, userID, threadID)
	if err != nil || !ok || named == "" {
		return nil, false, err
	}
	if named != runID || status != StatusWaiting {
		return nil, true, nil
	}
	var stored []struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(interrupts, &stored) != nil {
		return nil, true, nil
	}
	parked := []string{}
	for _, i := range stored {
		parked = append(parked, i.ID)
	}
	return parked, true, nil
}

// parkedLog is the interrupts the thread's log parks runID on, nil when its
// log ends on another run or on runID not waiting.
func (r *Runs) parkedLog(ctx context.Context, userID, threadID, runID string) ([]string, error) {
	page, ok, err := r.log.ReadLog(ctx, userID, threadID, 0, 1)
	if err != nil || !ok || page.RunID != runID || page.Status != StatusWaiting {
		return nil, err
	}
	last, _, err := r.log.ReadLog(ctx, userID, threadID, page.Last-1, 1)
	if err != nil {
		return nil, err
	}
	parked := []string{}
	for _, entry := range last.Entries {
		parked = append(parked, parkedOn(entry.Event)...)
	}
	return parked, nil
}

// parkedOn lists the interrupt ids a RUN_FINISHED parked on.
func parkedOn(frame json.RawMessage) []string {
	var finished struct {
		Outcome struct {
			Interrupts []struct {
				ID string `json:"id"`
			} `json:"interrupts"`
		} `json:"outcome"`
	}
	_ = json.Unmarshal(frame, &finished)
	var ids []string
	for _, i := range finished.Outcome.Interrupts {
		ids = append(ids, i.ID)
	}
	return ids
}
