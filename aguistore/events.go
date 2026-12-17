package aguistore

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Artui/go-services/aguix"
)

const (
	pageLimit    = 100
	maxPageLimit = 500
	unfinished   = "the run ended without finishing"
)

// WithRuns names the Runs logging the store's runs, so a live run's events
// are followed as it logs them rather than polled, and POST /<id>/cancel/
// stops it.
func WithRuns(runs *Runs) HandlerOption {
	return func(h *handler) { h.live = runs }
}

// events serves GET /<id>/events/: the thread's run log replayed then followed
// as SSE, or one JSON page of it.
func (h *handler) events(w http.ResponseWriter, r *http.Request, user, id string) {
	if r.Method != http.MethodGet {
		notAllowed(w, "GET")
		return
	}
	after, ok := whole(r.URL.Query().Get("after"), "0", 0)
	if !ok {
		writeError(w, http.StatusBadRequest, "after must be a whole number")
		return
	}
	if unstorable(id) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "the thread has no run", "thread_id": id})
		return
	}
	if strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
		if f, ok := w.(http.Flusher); ok {
			h.replay(w, f, r, user, id, after)
			return
		}
	}
	limit, ok := whole(r.URL.Query().Get("limit"), strconv.Itoa(pageLimit), 1)
	if !ok || limit > maxPageLimit {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("limit must be a whole number from 1 to %d", maxPageLimit))
		return
	}
	page, found, err := h.log.ReadLog(r.Context(), user, id, after, int(limit))
	if err != nil {
		storeError(w, err)
		return
	}
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "the thread has no run", "thread_id": id})
		return
	}
	last := after
	events := make([]map[string]any, 0, len(page.Entries))
	for _, entry := range page.Entries {
		events = append(events, map[string]any{"seq": entry.Seq, "event": entry.Event})
		last = entry.Seq
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%d\x00%s", page.RunID, last, page.Status))
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Add("Vary", "Accept")
	if matches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"thread_id": id, "run_id": page.RunID, "status": page.Status, "events": events, "after": last,
		"done": page.Status != StatusRunning && len(page.Entries) < int(limit),
	})
}

// whole reads raw, or fallback when it is empty, as an integer of at least lowest.
func whole(raw, fallback string, lowest int64) (int64, bool) {
	n, err := strconv.ParseInt(cmp.Or(raw, fallback), 10, 64)
	return n, err == nil && n >= lowest
}

// replay streams the run: its head from after, then every logged frame past
// the head with its sequence number as the SSE id, until the run's terminal
// frame. A run that ended without one closes on a RUN_ERROR coded with the
// reason its log records. A store error or the watch's duration ends the
// stream quietly, for the client to reconnect from the last id it read.
func (h *handler) replay(w http.ResponseWriter, f http.Flusher, r *http.Request, user, id string, after int64) {
	ctx := r.Context()
	// The conversation before the log: a run that ends between the reads is then in its log.
	stored, _, err := h.store.LoadThread(ctx, user, id)
	if err != nil {
		storeError(w, err)
		return
	}
	page, found, err := h.log.ReadLog(ctx, user, id, 0, 0)
	if err != nil {
		storeError(w, err)
		return
	}
	if !found || len(page.Entries) == 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "the thread has no run", "thread_id": id})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Add("Vary", "Accept")
	w.WriteHeader(http.StatusOK)

	head, cursor := replayHead(page.Entries, storedFrames(stored), after)
	for _, event := range head {
		if _, err := fmt.Fprintf(w, "data: %s\n\n", event); err != nil {
			return
		}
	}
	f.Flush()
	for _, entry := range page.Entries {
		if entry.Seq > cursor {
			if done, err := h.send(w, entry); done || err != nil {
				f.Flush()
				return
			}
			cursor = entry.Seq
		}
	}
	f.Flush()
	h.follow(w, f, ctx, user, id, page.RunID, cursor)
}

// follow sends what the run logs after cursor until it ends, waiting on the
// owner's signal when this process serves the run and polling otherwise.
func (h *handler) follow(w http.ResponseWriter, f http.Flusher, ctx context.Context, user, id, runID string, cursor int64) {
	end := time.NewTimer(h.watchFor)
	defer end.Stop()
	poll := time.NewTicker(h.poll)
	defer poll.Stop()
	quiet := time.NewTimer(h.heartbeat)
	defer quiet.Stop()
	if h.heartbeat <= 0 {
		quiet.Stop()
	}
	for {
		// The signal before the read, so a frame logged between them still wakes the wait.
		changed := h.live.changes(user, id, runID)
		page, found, err := h.log.ReadLog(ctx, user, id, cursor, 0)
		if err != nil {
			return
		}
		if !found || page.RunID != runID {
			page = LogPage{Status: StatusFailed, Reason: "interrupted", Entries: []LogEntry{}}
		}
		for _, entry := range page.Entries {
			done, err := h.send(w, entry)
			if done || err != nil {
				f.Flush()
				return
			}
			cursor = entry.Seq
		}
		if len(page.Entries) == 0 && page.Status != StatusRunning {
			body, _ := json.Marshal(map[string]string{
				"type": "RUN_ERROR", "message": unfinished, "code": cmp.Or(page.Reason, page.Status),
			})
			_, _ = fmt.Fprintf(w, "data: %s\n\n", body)
			f.Flush()
			return
		}
		f.Flush()
		if len(page.Entries) > 0 && h.heartbeat > 0 {
			quiet.Reset(h.heartbeat)
		}
		select {
		case <-ctx.Done():
			return
		case <-end.C:
			return
		case <-changed:
		case <-poll.C:
		case <-quiet.C:
			if _, err := fmt.Fprint(w, ": heartbeat\n\n"); err != nil {
				return
			}
			f.Flush()
			quiet.Reset(h.heartbeat)
		}
	}
}

// send writes one logged frame with its sequence number, and reports whether
// it ended the run.
func (h *handler) send(w http.ResponseWriter, entry LogEntry) (bool, error) {
	if _, err := fmt.Fprintf(w, "id: %d\ndata: %s\n\n", entry.Seq, entry.Event); err != nil {
		return false, err
	}
	return terminal(decodeFrame(entry.Event).str("type")), nil
}

// storedFrames is the stored conversation as the snapshot carries it.
func storedFrames(messages []aguix.Message) []wireEvent {
	encoded, _ := json.Marshal(nonNil(messages)) // decoded from the store a moment ago
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	var out []wireEvent
	_ = decoder.Decode(&out)
	return out
}

// cancel serves POST /<id>/cancel/.
func (h *handler) cancel(w http.ResponseWriter, r *http.Request, user, id string) {
	if r.Method != http.MethodPost {
		notAllowed(w, "POST")
		return
	}
	if !h.live.Cancel(user, id) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "the thread has no run in progress", "thread_id": id})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"thread_id": id, "cancel_requested": true})
}
