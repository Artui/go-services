package aguistore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Artui/go-services/aguix"
)

// StartCheckpoint adds the run's row.
func (s *SQL) StartCheckpoint(ctx context.Context, userID, threadID, runID, parentRunID string) error {
	if _, err := s.db.ExecContext(ctx, s.q(`INSERT INTO aguistore_checkpoints
		(user_id, run_id, thread_id, parent_run_id, started_at, preview, point) VALUES (?, ?, ?, ?, ?, '', NULL)`+
		s.cfg.dialect.upsert("user_id", "run_id")+`thread_id = excluded.thread_id,
		parent_run_id = excluded.parent_run_id, started_at = excluded.started_at, preview = '', point = NULL`),
		userID, runID, threadID, parentRunID, s.cfg.now().UnixMicro()); err != nil {
		return fmt.Errorf("aguistore: starting the checkpoint: %w", err)
	}
	return nil
}

// ListCheckpoints returns the user's runs, newest first.
func (s *SQL) ListCheckpoints(ctx context.Context, userID string, limit int) ([]Checkpoint, error) {
	rows, err := s.db.QueryContext(ctx, s.q(`SELECT run_id, thread_id, parent_run_id, started_at, preview,
		CASE WHEN point IS NULL THEN 0 ELSE 1 END FROM aguistore_checkpoints
		WHERE user_id = ? ORDER BY started_at DESC, run_id LIMIT ?`), userID, max(limit, 0))
	if err != nil {
		return nil, fmt.Errorf("aguistore: listing checkpoints: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []Checkpoint{}
	for rows.Next() {
		var (
			c        Checkpoint
			at, held int64
		)
		if err := rows.Scan(&c.RunID, &c.ThreadID, &c.ParentRunID, &at, &c.Preview, &held); err != nil {
			return nil, fmt.Errorf("aguistore: listing checkpoints: %w", err)
		}
		c.StartedAt, c.Continuable = time.UnixMicro(at).UTC(), held == 1
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("aguistore: listing checkpoints: %w", err)
	}
	return out, nil
}

// LoadCheckpoint reads the run's row, then its thread's stored messages.
func (s *SQL) LoadCheckpoint(ctx context.Context, userID, runID string) (string, []aguix.Message, bool, error) {
	var (
		threadID string
		point    sql.NullString
	)
	err := s.db.QueryRowContext(ctx, s.q(`SELECT thread_id, point FROM aguistore_checkpoints
		WHERE user_id = ? AND run_id = ?`), userID, runID).Scan(&threadID, &point)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !point.Valid {
		return "", nil, false, nil
	}
	if err != nil {
		return "", nil, false, fmt.Errorf("aguistore: loading the checkpoint: %w", err)
	}
	stored, err := s.pointMessages(ctx, userID, threadID)
	if err != nil {
		return "", nil, false, fmt.Errorf("aguistore: loading the checkpoint: %w", err)
	}
	digests := strings.Fields(point.String)
	encoded := make([][]byte, 0, len(digests))
	for _, digest := range digests {
		message, ok := stored[digest]
		if !ok {
			// A point and its messages are written together, so the thread was
			// deleted between the two reads.
			return "", nil, false, nil
		}
		encoded = append(encoded, message)
	}
	messages, err := decodePoint(encoded)
	if err != nil {
		return "", nil, false, err
	}
	return threadID, messages, true, nil
}

// pointMessages reads the messages the thread's points are made of, by digest.
func (s *SQL) pointMessages(ctx context.Context, userID, threadID string) (map[string][]byte, error) {
	rows, err := s.db.QueryContext(ctx, s.q(`SELECT digest, message FROM aguistore_checkpoint_messages
		WHERE user_id = ? AND thread_id = ?`), userID, threadID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	stored := map[string][]byte{}
	for rows.Next() {
		var (
			digest  string
			message []byte
		)
		if err := rows.Scan(&digest, &message); err != nil {
			return nil, err
		}
		stored[digest] = message
	}
	return stored, rows.Err()
}

// savePoint writes the point of the run a save names, in the save's
// transaction. The thread's row is written first, so two saves of one thread
// take turns, and the second sees the messages the first stored. The run's row
// is locked, so a run that moves to another thread meanwhile does so before the
// save reads it, which then stores nothing, or after the save.
func (s *SQL) savePoint(ctx context.Context, tx *sql.Tx, userID, threadID, runID string, messages []aguix.Message) error {
	var started string
	err := tx.QueryRowContext(ctx, s.q(`SELECT thread_id FROM aguistore_checkpoints
		WHERE user_id = ? AND run_id = ?`+s.cfg.dialect.forUpdate()), userID, runID).Scan(&started)
	if errors.Is(err, sql.ErrNoRows) || err == nil && started != threadID {
		return nil
	}
	if err != nil {
		return err
	}
	point, held := pointOf(messages)
	digests := make([]string, 0, len(point))
	for _, m := range point {
		digests = append(digests, m.digest)
	}
	if _, err := tx.ExecContext(ctx, s.q(`UPDATE aguistore_checkpoints SET preview = ?, point = ?
		WHERE user_id = ? AND run_id = ? AND thread_id = ?`), promptFrom(messages),
		sql.NullString{String: strings.Join(digests, " "), Valid: held}, userID, runID, threadID); err != nil {
		return err
	}
	if len(point) == 0 {
		return nil
	}
	stored, err := s.storedDigests(ctx, tx, userID, threadID)
	if err != nil {
		return err
	}
	insert := s.q(`INSERT INTO aguistore_checkpoint_messages (user_id, thread_id, digest, message) VALUES (?, ?, ?, ?)` +
		s.cfg.dialect.upsert("user_id", "thread_id", "digest") + `message = excluded.message`)
	for _, m := range point {
		if stored[m.digest] {
			continue
		}
		stored[m.digest] = true
		if _, err := tx.ExecContext(ctx, insert, userID, threadID, m.digest, string(m.encoded)); err != nil {
			return err
		}
	}
	return nil
}

// storedDigests reads which messages the thread's points already hold.
func (s *SQL) storedDigests(ctx context.Context, tx *sql.Tx, userID, threadID string) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, s.q(`SELECT digest FROM aguistore_checkpoint_messages
		WHERE user_id = ? AND thread_id = ?`), userID, threadID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	stored := map[string]bool{}
	for rows.Next() {
		var digest string
		if err := rows.Scan(&digest); err != nil {
			return nil, err
		}
		stored[digest] = true
	}
	return stored, rows.Err()
}
