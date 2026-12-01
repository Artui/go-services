package aguistore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"
)

var errLost = errors.New("connection lost")

// dropping is a driver whose call number fail fails, and whose results go wrong
// as mode says: "result" for a row count it cannot give, "scan" for an event
// row of the wrong type, "stream" for rows that drop after the first.
type dropping struct {
	fail  int
	calls *int
	mode  string
}

func (f dropping) step() error {
	*f.calls++
	if *f.calls == f.fail {
		return errLost
	}
	return nil
}

func (f dropping) Connect(context.Context) (driver.Conn, error) { return f, nil }
func (f dropping) Driver() driver.Driver                        { return nil }
func (f dropping) Close() error                                 { return nil }
func (f dropping) Begin() (driver.Tx, error)                    { return f, f.step() }
func (f dropping) Commit() error                                { return f.step() }
func (f dropping) Rollback() error                              { return nil }
func (f dropping) Prepare(query string) (driver.Stmt, error) {
	return droppingStmt{f, query}, nil
}

type droppingStmt struct {
	dropping
	query string
}

func (s droppingStmt) NumInput() int { return -1 }

func (s droppingStmt) Exec([]driver.Value) (driver.Result, error) {
	if s.mode == "result" {
		return driver.RowsAffected(0), s.step()
	}
	return driver.RowsAffected(1), s.step()
}

func (s droppingStmt) Query([]driver.Value) (driver.Rows, error) {
	if err := s.step(); err != nil {
		return nil, err
	}
	if strings.Contains(s.query, "FROM aguistore_logs") {
		return &droppingRows{columns: []string{"run_id", "status", "reason", "last_seq"},
			rows: [][]driver.Value{{"r1", StatusRunning, "", int64(2)}}}, nil
	}
	rows := &droppingRows{columns: []string{"seq", "event"}, rows: [][]driver.Value{{int64(1), "{}"}, {int64(2), "{}"}}}
	switch s.mode {
	case "scan":
		rows.rows[0][0] = "one"
	case "stream":
		rows.drop = true
	}
	return rows, nil
}

type droppingRows struct {
	columns []string
	rows    [][]driver.Value
	drop    bool
}

func (r *droppingRows) Columns() []string { return r.columns }
func (r *droppingRows) Close() error      { return nil }
func (r *droppingRows) Next(dest []driver.Value) error {
	if len(r.rows) == 0 || r.drop && len(r.rows) == 1 {
		if r.drop {
			return io.ErrUnexpectedEOF
		}
		return io.EOF
	}
	copy(dest, r.rows[0])
	r.rows = r.rows[1:]
	return nil
}

func droppingSQL(fail int, mode string) *SQL {
	return &SQL{db: sql.OpenDB(dropping{fail: fail, calls: new(int), mode: mode})}
}

// countlessResult is a row count the driver cannot give.
type countlessResult struct{}

func (countlessResult) LastInsertId() (int64, error) { return 0, nil }
func (countlessResult) RowsAffected() (int64, error) { return 0, errLost }

func TestEveryLogWriteReportsTheStoreFailing(t *testing.T) {
	ctx := context.Background()
	// Calls: begin, then for the first frame two execs, the insert, the commit;
	// for a later frame one exec, the insert, the commit.
	for _, c := range []struct {
		seq  int64
		fail int
	}{{1, 1}, {1, 2}, {1, 3}, {1, 4}, {1, 5}, {2, 2}, {2, 3}, {2, 4}} {
		err := droppingSQL(c.fail, "").AppendEvent(ctx, "alice", "th1", "r1", c.seq, []byte(`{}`))
		if !errors.Is(err, errLost) || !strings.HasPrefix(err.Error(), "aguistore: logging the run:") {
			t.Errorf("frame %d failing at call %d: %v", c.seq, c.fail, err)
		}
	}
	if err := droppingSQL(0, "result").AppendEvent(ctx, "alice", "th1", "r1", 2, []byte(`{}`)); err != nil {
		t.Errorf("a frame of another run: %v", err)
	}
	s := &SQL{db: sql.OpenDB(countless{dropping{calls: new(int)}})}
	if err := s.AppendEvent(ctx, "alice", "th1", "r1", 2, []byte(`{}`)); !errors.Is(err, errLost) {
		t.Errorf("a row count the driver cannot give: %v", err)
	}
	if err := droppingSQL(1, "").FinishLog(ctx, "alice", "th1", "r1", StatusIdle, ""); !errors.Is(err, errLost) ||
		!strings.HasPrefix(err.Error(), "aguistore: finishing the run's log:") {
		t.Errorf("finish: %v", err)
	}
}

// countless answers every exec with a row count it cannot give.
type countless struct{ dropping }

func (c countless) Connect(context.Context) (driver.Conn, error) { return c, nil }

func (c countless) Prepare(query string) (driver.Stmt, error) {
	return countlessStmt{droppingStmt{c.dropping, query}}, nil
}

type countlessStmt struct{ droppingStmt }

func (countlessStmt) Exec([]driver.Value) (driver.Result, error) { return countlessResult{}, nil }

func TestEveryLogReadReportsTheStoreFailing(t *testing.T) {
	for _, c := range []struct {
		fail int
		mode string
	}{{1, ""}, {2, ""}, {0, "scan"}, {0, "stream"}} {
		_, ok, err := droppingSQL(c.fail, c.mode).ReadLog(context.Background(), "alice", "th1", 0, 0)
		if err == nil || ok || !strings.HasPrefix(err.Error(), "aguistore: reading the run's log:") {
			t.Errorf("%d %q: %v %v", c.fail, c.mode, ok, err)
		}
	}
	page, ok, err := droppingSQL(0, "").ReadLog(context.Background(), "alice", "th1", 0, 1)
	if err != nil || !ok || page.RunID != "r1" || len(page.Entries) != 2 {
		t.Errorf("%+v %v %v", page, ok, err)
	}
}
