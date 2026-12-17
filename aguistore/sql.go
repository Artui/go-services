package aguistore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	services "github.com/Artui/go-services"
	"github.com/Artui/go-services/aguix"
)

// SQL is a RunStore, a RunLog, an AttachmentStore and a CheckpointStore over
// database/sql tables: aguistore_threads for the messages, aguistore_runs for
// the run status, aguistore_logs and aguistore_log_events for each thread's run
// log, aguistore_attachments for uploaded files, bytes and all, and
// aguistore_checkpoints and aguistore_checkpoint_messages for what each run left
// its thread with. OpenSQL creates any that is missing, so a database an earlier
// aguistore made gains the newer ones.
//
// It speaks SQLite unless WithDialect names Postgres or MySQL. A save is one
// statement, or one transaction when it also writes a run's point, so concurrent
// runs on a thread each land whole, the later one winning. A list is ordered by the query alone: newest first, then by thread
// id byte for byte, as the Memory store orders it.
type SQL struct {
	db  *sql.DB
	cfg config
}

// schema is the threads table in SQLite, the one table aguistore v0.1.0 made.
var schema = schemas(SQLite)[0]

// schemas are the store's tables in d's column types.
func schemas(d Dialect) []string {
	key, text, blob := d.keyType(), d.textType(), d.blobType()
	return []string{`CREATE TABLE IF NOT EXISTS aguistore_threads (
	user_id ` + key + ` NOT NULL,
	thread_id ` + key + ` NOT NULL,
	title ` + text + ` NOT NULL,
	preview ` + text + ` NOT NULL,
	messages ` + text + ` NOT NULL,
	updated_at BIGINT NOT NULL,
	PRIMARY KEY (user_id, thread_id)
)`, `CREATE TABLE IF NOT EXISTS aguistore_runs (
	user_id ` + key + ` NOT NULL,
	thread_id ` + key + ` NOT NULL,
	run_id ` + text + ` NOT NULL,
	status ` + text + ` NOT NULL,
	reason ` + text + ` NOT NULL,
	interrupts ` + text + ` NOT NULL,
	last_read_at BIGINT,
	PRIMARY KEY (user_id, thread_id)
)`, `CREATE TABLE IF NOT EXISTS aguistore_logs (
	user_id ` + key + ` NOT NULL,
	thread_id ` + key + ` NOT NULL,
	run_id ` + key + ` NOT NULL,
	status ` + text + ` NOT NULL,
	reason ` + text + ` NOT NULL,
	last_seq BIGINT NOT NULL,
	PRIMARY KEY (user_id, thread_id)
)`, `CREATE TABLE IF NOT EXISTS aguistore_log_events (
	user_id ` + key + ` NOT NULL,
	thread_id ` + key + ` NOT NULL,
	seq BIGINT NOT NULL,
	event ` + text + ` NOT NULL,
	PRIMARY KEY (user_id, thread_id, seq)
)`, `CREATE TABLE IF NOT EXISTS aguistore_attachments (
	user_id ` + key + ` NOT NULL,
	attachment_id ` + key + ` NOT NULL,
	name ` + text + ` NOT NULL,
	mime ` + text + ` NOT NULL,
	size BIGINT NOT NULL,
	data ` + blob + ` NOT NULL,
	created_at BIGINT NOT NULL,
	PRIMARY KEY (user_id, attachment_id)
)`, `CREATE TABLE IF NOT EXISTS aguistore_checkpoints (
	user_id ` + key + ` NOT NULL,
	run_id ` + key + ` NOT NULL,
	thread_id ` + key + ` NOT NULL,
	parent_run_id ` + text + ` NOT NULL,
	started_at BIGINT NOT NULL,
	preview ` + text + ` NOT NULL,
	point ` + text + `,
	PRIMARY KEY (user_id, run_id)
)`, `CREATE TABLE IF NOT EXISTS aguistore_checkpoint_messages (
	user_id ` + key + ` NOT NULL,
	thread_id ` + key + ` NOT NULL,
	digest ` + key + ` NOT NULL,
	message ` + text + ` NOT NULL,
	PRIMARY KEY (user_id, thread_id, digest)
)`}
}

// OpenSQL returns a store over db, creating its tables if need be.
func OpenSQL(ctx context.Context, db *sql.DB, opts ...Option) (*SQL, error) {
	cfg := configure(opts)
	for _, create := range schemas(cfg.dialect) {
		if _, err := db.ExecContext(ctx, create); err != nil {
			return nil, fmt.Errorf("aguistore: creating the tables: %w", err)
		}
	}
	return &SQL{db: db, cfg: cfg}, nil
}

// execer is the database, or a transaction on it.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// q renders a statement in the store's dialect.
func (s *SQL) q(query string) string { return s.cfg.dialect.rebind(query) }

// LoadThread returns the thread's messages.
func (s *SQL) LoadThread(ctx context.Context, userID, threadID string) ([]aguix.Message, bool, error) {
	var raw string
	err := s.db.QueryRowContext(ctx,
		s.q(`SELECT messages FROM aguistore_threads WHERE user_id = ? AND thread_id = ?`), userID, threadID,
	).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("aguistore: loading the thread: %w", err)
	}
	messages, err := decodeMessages([]byte(raw))
	return messages, err == nil, err
}

// SaveThread upserts the thread, leaving a stored title as it is, and writes
// the point of the run ctx names, if it names one, in the same transaction.
func (s *SQL) SaveThread(ctx context.Context, userID, threadID string, messages []aguix.Message) error {
	if unstorable(userID) || unstorable(threadID) || unstorable(CheckpointRun(ctx)) {
		return errNotText
	}
	encoded, err := json.Marshal(messages)
	if err != nil {
		return fmt.Errorf("aguistore: encoding the thread: %w", err)
	}
	upsert := s.q(`INSERT INTO aguistore_threads
		(user_id, thread_id, title, preview, messages, updated_at) VALUES (?, ?, ?, ?, ?, ?)` +
		s.cfg.dialect.upsert("user_id", "thread_id") +
		`preview = excluded.preview, messages = excluded.messages, updated_at = excluded.updated_at`)
	row := []any{userID, threadID, titleFrom(messages), previewFrom(messages), string(encoded), s.cfg.now().UnixMicro()}
	runID := CheckpointRun(ctx)
	if runID == "" {
		_, err = s.db.ExecContext(ctx, upsert, row...)
	} else {
		err = s.inTx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, upsert, row...); err != nil {
				return err
			}
			return s.savePoint(ctx, tx, userID, threadID, runID, messages)
		})
	}
	if err != nil {
		return fmt.Errorf("aguistore: saving the thread: %w", err)
	}
	return nil
}

// inTx runs fn in one transaction, rolled back when it fails.
func (s *SQL) inTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// ListThreads returns the user's threads, newest first.
func (s *SQL) ListThreads(ctx context.Context, userID string, limit int) ([]Thread, error) {
	rows, err := s.db.QueryContext(ctx, s.q(`SELECT t.thread_id, t.title, t.preview, t.updated_at,
		COALESCE(r.run_id, ''), COALESCE(r.status, ''), COALESCE(r.reason, ''), COALESCE(r.interrupts, ''), r.last_read_at
		FROM aguistore_threads t LEFT JOIN aguistore_runs r ON r.user_id = t.user_id AND r.thread_id = t.thread_id
		WHERE t.user_id = ? ORDER BY t.updated_at DESC, t.thread_id LIMIT ?`), userID, max(limit, 0))
	if err != nil {
		return nil, fmt.Errorf("aguistore: listing threads: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []Thread{}
	for rows.Next() {
		var (
			t          Thread
			at         int64
			interrupts string
			read       sql.NullInt64
		)
		if err := rows.Scan(&t.ID, &t.Title, &t.Preview, &at, &t.RunID, &t.Status, &t.Reason, &interrupts, &read); err != nil {
			return nil, fmt.Errorf("aguistore: listing threads: %w", err)
		}
		t.UpdatedAt = time.UnixMicro(at).UTC()
		if interrupts != "" {
			t.Interrupts = json.RawMessage(interrupts)
		}
		if read.Valid {
			t.LastReadAt = time.UnixMicro(read.Int64).UTC()
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("aguistore: listing threads: %w", err)
	}
	return out, nil
}

// runRow reads the thread's run row.
func (s *SQL) runRow(ctx context.Context, userID, threadID string) (string, string, []byte, bool, error) {
	var runID, status, interrupts string
	err := s.db.QueryRowContext(ctx, s.q(`SELECT run_id, status, interrupts FROM aguistore_runs
		WHERE user_id = ? AND thread_id = ?`), userID, threadID).Scan(&runID, &status, &interrupts)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil, false, nil
	}
	if err != nil {
		return "", "", nil, false, fmt.Errorf("aguistore: reading the run: %w", err)
	}
	return runID, status, []byte(interrupts), true, nil
}

// RenameThread sets the thread's title. An update that touched no row is
// checked against the table, since MySQL counts only the rows it changed.
func (s *SQL) RenameThread(ctx context.Context, userID, threadID, title string) error {
	res, err := s.db.ExecContext(ctx, s.q(`UPDATE aguistore_threads SET title = ?
		WHERE user_id = ? AND thread_id = ?`), columnText(title), userID, threadID)
	if err != nil {
		return fmt.Errorf("aguistore: renaming the thread: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		if err != nil {
			return fmt.Errorf("aguistore: renaming the thread: %w", err)
		}
		return nil
	}
	return s.exists(ctx, userID, threadID, "renaming the thread")
}

// exists answers nil when the user has the thread, else an ErrNotFound.
func (s *SQL) exists(ctx context.Context, userID, threadID, doing string) error {
	var one int
	err := s.db.QueryRowContext(ctx, s.q(`SELECT 1 FROM aguistore_threads WHERE user_id = ? AND thread_id = ?`),
		userID, threadID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: thread %q", services.ErrNotFound, threadID)
	}
	if err != nil {
		return fmt.Errorf("aguistore: %s: %w", doing, err)
	}
	return nil
}

// DeleteThread removes the thread, its points, its run status and its run log,
// after its memory when WithMemory names one. The thread and its points go
// together or not at all. A run still going can save the thread again after,
// with no point, since its row is gone.
func (s *SQL) DeleteThread(ctx context.Context, userID, threadID string) error {
	if err := s.cfg.forget(ctx, userID, threadID); err != nil {
		return err
	}
	remove := func(db execer, tables ...string) error {
		for _, table := range tables {
			if _, err := db.ExecContext(ctx,
				s.q(`DELETE FROM `+table+` WHERE user_id = ? AND thread_id = ?`), userID, threadID); err != nil {
				return err
			}
		}
		return nil
	}
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		return remove(tx, "aguistore_threads", "aguistore_checkpoints", "aguistore_checkpoint_messages")
	})
	if err == nil {
		err = remove(s.db, "aguistore_runs", "aguistore_logs", "aguistore_log_events")
	}
	if err != nil {
		return fmt.Errorf("aguistore: deleting the thread: %w", err)
	}
	return nil
}

// StartRun marks the thread running. A resume's claim is a conditional update
// on the run it parked under, so of two resumes of one park only one wins.
func (s *SQL) StartRun(
	ctx context.Context, userID, threadID, runID string, resumes []string,
) (json.RawMessage, bool, error) {
	if len(resumes) == 0 {
		_, err := s.db.ExecContext(ctx, s.q(`INSERT INTO aguistore_runs
			(user_id, thread_id, run_id, status, reason, interrupts) VALUES (?, ?, ?, ?, '', '')`+
			s.cfg.dialect.upsert("user_id", "thread_id")+
			`run_id = excluded.run_id, status = excluded.status, reason = '', interrupts = ''`),
			userID, threadID, runID, StatusRunning)
		if err != nil {
			return nil, false, fmt.Errorf("aguistore: starting the run: %w", err)
		}
		return nil, true, nil
	}
	var parkedRun, status, interrupts string
	err := s.db.QueryRowContext(ctx, s.q(`SELECT run_id, status, interrupts FROM aguistore_runs
		WHERE user_id = ? AND thread_id = ?`), userID, threadID).Scan(&parkedRun, &status, &interrupts)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("aguistore: claiming the run: %w", err)
	}
	if !claimable(status, []byte(interrupts), resumes) {
		return nil, false, nil
	}
	won, err := s.take(ctx, userID, threadID, runID, parkedRun)
	if !won {
		return nil, false, err
	}
	return json.RawMessage(interrupts), true, nil
}

// take moves the park of parkedRun to runID, unless another run took it since.
func (s *SQL) take(ctx context.Context, userID, threadID, runID, parkedRun string) (bool, error) {
	res, err := s.db.ExecContext(ctx, s.q(`UPDATE aguistore_runs SET run_id = ?, status = ?, reason = '', interrupts = ''
		WHERE user_id = ? AND thread_id = ? AND run_id = ? AND status = ?`),
		runID, StatusRunning, userID, threadID, parkedRun, StatusWaiting)
	if err != nil {
		return false, fmt.Errorf("aguistore: claiming the run: %w", err)
	}
	won, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("aguistore: claiming the run: %w", err)
	}
	return won == 1, nil
}

// FinishRun records how runID ended, unless another run has replaced it.
func (s *SQL) FinishRun(
	ctx context.Context, userID, threadID, runID, status, reason string, interrupts json.RawMessage,
) error {
	if err := checkFinish(status, interrupts); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, s.q(`UPDATE aguistore_runs SET status = ?, reason = ?, interrupts = ?
		WHERE user_id = ? AND thread_id = ? AND run_id = ?`),
		status, reason, string(interrupts), userID, threadID, runID); err != nil {
		return fmt.Errorf("aguistore: finishing the run: %w", err)
	}
	return nil
}

// MarkRead stamps the thread read.
func (s *SQL) MarkRead(ctx context.Context, userID, threadID string) error {
	if err := s.exists(ctx, userID, threadID, "marking the thread read"); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, s.q(`INSERT INTO aguistore_runs
		(user_id, thread_id, run_id, status, reason, interrupts, last_read_at) VALUES (?, ?, '', ?, '', '', ?)`+
		s.cfg.dialect.upsert("user_id", "thread_id")+`last_read_at = excluded.last_read_at`),
		userID, threadID, StatusIdle, s.cfg.now().UnixMicro()); err != nil {
		return fmt.Errorf("aguistore: marking the thread read: %w", err)
	}
	return nil
}
