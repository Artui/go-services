package aguistore

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"

	"github.com/Artui/go-services/aguix"
)

// resumable checks that the thread's log ends on runID parked and that in
// answers every interrupt it parked on, answering the client when it does not.
func (r *Runs) resumable(w http.ResponseWriter, ctx context.Context, userID string, in aguix.RunInput, runID string) bool {
	page, ok, err := r.log.ReadLog(ctx, userID, in.ThreadID, 0, 1)
	if err == nil && ok && page.RunID == runID && page.Status == StatusWaiting {
		var last LogPage
		if last, _, err = r.log.ReadLog(ctx, userID, in.ThreadID, page.Last-1, 1); err == nil {
			var parked []string
			for _, entry := range last.Entries {
				parked = parkedOn(entry.Event)
			}
			unanswered := slices.DeleteFunc(parked, func(id string) bool {
				return slices.ContainsFunc(in.Resume, func(e aguix.ResumeEntry) bool { return e.InterruptID == id })
			})
			if len(unanswered) == 0 {
				return true
			}
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": "the resume leaves interrupts unanswered", "unanswered": unanswered,
			})
			return false
		}
	}
	if err != nil {
		r.onError(err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return false
	}
	writeError(w, http.StatusNotFound, "the thread has no run parked under that id")
	return false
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
