package aguistore

import (
	"context"
	"slices"
	"time"
)

// inboxRow is a thread row of one agent's.
type inboxRow struct {
	threadRow
	AgentID string `json:"agent_id"`

	at time.Time
}

// inbox merges each admitted agent's rows newest first, ties in agent order,
// each agent's share capped at requested when that is under its ListLimit.
func (d *directory) inbox(ctx context.Context, in []admitted, requested int) ([]byte, string, error) {
	rows := []inboxRow{}
	for _, ad := range in {
		a := ad.agent
		if a.Store == nil {
			continue
		}
		limit := a.ListLimit
		if limit <= 0 {
			limit = defaultListLimit
		}
		if requested > 0 && requested < limit {
			limit = requested
		}
		threads, err := a.Store.ListThreads(ctx, ad.user, limit)
		if err != nil {
			return nil, "", err
		}
		_, runs := a.Store.(RunStore)
		for i, row := range threadRows(threads, runs, a.Resumable) {
			rows = append(rows, inboxRow{threadRow: row, AgentID: a.ID, at: threads[i].UpdatedAt})
		}
	}
	slices.SortStableFunc(rows, func(a, b inboxRow) int { return b.at.Compare(a.at) })
	return tagged(map[string]any{"threads": rows})
}
