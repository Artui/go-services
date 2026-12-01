package aguistore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
)

// AppendEvent logs event in one transaction: a first frame replaces the
// thread's log, a later one lands only while the thread logs runID.
func (s *SQL) AppendEvent(ctx context.Context, userID, threadID, runID string, seq int64, event json.RawMessage) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("aguistore: logging the run: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	logged, err := s.logStep(ctx, tx, userID, threadID, runID, seq)
	if err != nil || !logged {
		return err
	}
	if _, err := tx.ExecContext(ctx, s.q(`INSERT INTO aguistore_log_events
		(user_id, thread_id, seq, event) VALUES (?, ?, ?, ?)`), userID, threadID, seq, string(event)); err != nil {
		return fmt.Errorf("aguistore: logging the run: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("aguistore: logging the run: %w", err)
	}
	return nil
}

// logStep moves the thread's log row to seq, starting it afresh at 1, and
// reports false when the thread logs another run.
func (s *SQL) logStep(ctx context.Context, tx *sql.Tx, userID, threadID, runID string, seq int64) (bool, error) {
	if seq == 1 {
		if _, err := tx.ExecContext(ctx, s.q(`DELETE FROM aguistore_log_events WHERE user_id = ? AND thread_id = ?`),
			userID, threadID); err != nil {
			return false, fmt.Errorf("aguistore: logging the run: %w", err)
		}
		if _, err := tx.ExecContext(ctx, s.q(`INSERT INTO aguistore_logs
			(user_id, thread_id, run_id, status, reason, last_seq) VALUES (?, ?, ?, ?, '', 1)`+
			s.cfg.dialect.upsert("user_id", "thread_id")+
			`run_id = excluded.run_id, status = excluded.status, reason = '', last_seq = 1`),
			userID, threadID, runID, StatusRunning); err != nil {
			return false, fmt.Errorf("aguistore: logging the run: %w", err)
		}
		return true, nil
	}
	res, err := tx.ExecContext(ctx, s.q(`UPDATE aguistore_logs SET last_seq = ?
		WHERE user_id = ? AND thread_id = ? AND run_id = ?`), seq, userID, threadID, runID)
	if err != nil {
		return false, fmt.Errorf("aguistore: logging the run: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("aguistore: logging the run: %w", err)
	}
	return n == 1, nil
}

// FinishLog records how runID ended, unless the thread logs another run.
func (s *SQL) FinishLog(ctx context.Context, userID, threadID, runID, status, reason string) error {
	if _, err := s.db.ExecContext(ctx, s.q(`UPDATE aguistore_logs SET status = ?, reason = ?
		WHERE user_id = ? AND thread_id = ? AND run_id = ?`), status, reason, userID, threadID, runID); err != nil {
		return fmt.Errorf("aguistore: finishing the run's log: %w", err)
	}
	return nil
}

// ReadLog reads the log's row before its entries, so a run read as ended has
// every entry it logged in them.
func (s *SQL) ReadLog(ctx context.Context, userID, threadID string, after int64, limit int) (LogPage, bool, error) {
	var page LogPage
	err := s.db.QueryRowContext(ctx, s.q(`SELECT run_id, status, reason, last_seq FROM aguistore_logs
		WHERE user_id = ? AND thread_id = ?`), userID, threadID).Scan(&page.RunID, &page.Status, &page.Reason, &page.Last)
	if errors.Is(err, sql.ErrNoRows) {
		return LogPage{}, false, nil
	}
	if err != nil {
		return LogPage{}, false, fmt.Errorf("aguistore: reading the run's log: %w", err)
	}
	query := `SELECT seq, event FROM aguistore_log_events WHERE user_id = ? AND thread_id = ? AND seq > ? ORDER BY seq`
	if limit > 0 {
		query += " LIMIT " + strconv.Itoa(limit)
	}
	rows, err := s.db.QueryContext(ctx, s.q(query), userID, threadID, after)
	if err != nil {
		return LogPage{}, false, fmt.Errorf("aguistore: reading the run's log: %w", err)
	}
	defer func() { _ = rows.Close() }()
	page.Entries = []LogEntry{}
	for rows.Next() {
		var (
			entry LogEntry
			event string
		)
		if err := rows.Scan(&entry.Seq, &event); err != nil {
			return LogPage{}, false, fmt.Errorf("aguistore: reading the run's log: %w", err)
		}
		entry.Event = json.RawMessage(event)
		page.Entries = append(page.Entries, entry)
	}
	if err := rows.Err(); err != nil {
		return LogPage{}, false, fmt.Errorf("aguistore: reading the run's log: %w", err)
	}
	return page, true, nil
}
