package aguistore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/Artui/go-services/aguix"
)

// scripted is a driver that answers the checkpoint statements with one row
// each, and fails the statement, or the part of it, that fail names: "begin",
// "commit", or "exec", "query", "scan" or "stream" and the table it is on. It
// keeps the steps it ran in ran, and answers digest where one is asked for.
type scripted struct {
	fail, digest string
	ran          *[]string
}

func (d scripted) ranStep(step string) error {
	*d.ran = append(*d.ran, step)
	return d.failing(step)
}

func (d scripted) failing(step string) error {
	if d.fail == step {
		return errLost
	}
	return nil
}

func (d scripted) Connect(context.Context) (driver.Conn, error) { return d, nil }
func (d scripted) Driver() driver.Driver                        { return nil }
func (d scripted) Close() error                                 { return nil }
func (d scripted) Begin() (driver.Tx, error)                    { return d, d.ranStep("begin") }
func (d scripted) Commit() error                                { return d.ranStep("commit") }
func (d scripted) Rollback() error                              { return nil }
func (d scripted) Prepare(query string) (driver.Stmt, error)    { return scriptedStmt{d, query}, nil }

type scriptedStmt struct {
	scripted
	query string
}

func (s scriptedStmt) NumInput() int { return -1 }

func (s scriptedStmt) table() string {
	for _, table := range []string{"checkpoint_messages", "checkpoints", "threads", "runs"} {
		if strings.Contains(s.query, "aguistore_"+table) {
			return table
		}
	}
	return ""
}

func (s scriptedStmt) Exec([]driver.Value) (driver.Result, error) {
	return driver.RowsAffected(1), s.ranStep("exec " + s.table())
}

func (s scriptedStmt) Query([]driver.Value) (driver.Rows, error) {
	if err := s.ranStep("query " + s.table()); err != nil {
		return nil, err
	}
	list, _, _ := strings.Cut(strings.TrimPrefix(s.query, "SELECT "), "FROM")
	row := &scriptedRow{columns: strings.Split(list, ",")}
	for range row.columns {
		row.values = append(row.values, "th1")
	}
	if len(row.columns) == 6 { // the list's started_at and continuable
		row.values[3], row.values[5] = int64(1), int64(1)
	}
	if strings.HasPrefix(list, "digest") && s.digest != "" {
		row.values[0] = s.digest
	}
	if strings.Contains(list, "message") {
		row.values[1] = "{}"
	}
	if s.failing("scan "+s.table()) != nil {
		row.values[0] = nil
	}
	if s.failing("stream "+s.table()) != nil {
		row.end = errLost
	}
	return row, nil
}

type scriptedRow struct {
	columns []string
	values  []driver.Value
	end     error
}

func (r *scriptedRow) Columns() []string { return r.columns }
func (r *scriptedRow) Close() error      { return nil }
func (r *scriptedRow) Next(dest []driver.Value) error {
	if r.values == nil {
		if r.end != nil {
			return r.end
		}
		return io.EOF
	}
	copy(dest, r.values)
	r.values = nil
	return nil
}

func scriptedSQL(fail string) *SQL {
	return &SQL{db: sql.OpenDB(scripted{fail: fail, ran: new([]string)}), cfg: configure(nil)}
}

func TestEveryCheckpointStatementReportsTheStoreFailing(t *testing.T) {
	ctx := context.Background()
	calls := map[string]struct {
		prefix string
		run    func(s *SQL) error
		steps  []string
	}{
		"start": {"starting the checkpoint", func(s *SQL) error {
			return s.StartCheckpoint(ctx, "alice", "th1", "r1", "")
		}, []string{"exec checkpoints"}},
		"list": {"listing checkpoints", func(s *SQL) error {
			_, err := s.ListCheckpoints(ctx, "alice", 1)
			return err
		}, []string{"query checkpoints", "scan checkpoints", "stream checkpoints"}},
		"load": {"loading the checkpoint", func(s *SQL) error {
			_, _, _, err := s.LoadCheckpoint(ctx, "alice", "r1")
			return err
		}, []string{"query checkpoints", "query checkpoint_messages", "stream checkpoint_messages"}},
		"save": {"saving the thread", func(s *SQL) error {
			return s.SaveThread(withCheckpointRun(ctx, "r1"), "alice", "th1", []aguix.Message{msg("u1", "user", "Hi.")})
		}, []string{"begin", "exec threads", "query checkpoints", "exec checkpoints", "query checkpoint_messages",
			"stream checkpoint_messages", "exec checkpoint_messages", "commit"}},
		"delete": {"deleting the thread", func(s *SQL) error {
			return s.DeleteThread(ctx, "alice", "th1")
		}, []string{"begin", "exec threads", "exec checkpoints", "exec checkpoint_messages", "commit", "exec runs"}},
	}
	for name, c := range calls {
		if err := c.run(scriptedSQL("")); err != nil {
			t.Errorf("%s with nothing failing: %v", name, err)
		}
		for _, step := range c.steps {
			err := c.run(scriptedSQL(step))
			if !errors.Is(err, errLost) && !strings.HasPrefix(step, "scan") || err == nil || !strings.HasPrefix(err.Error(), "aguistore: "+c.prefix+":") {
				t.Errorf("%s failing at %s: %v", name, step, err)
			}
		}
	}
}

// A column that is not text fails the two digest reads.
func TestAMessageRowThatDoesNotScanIsAnError(t *testing.T) {
	ctx := context.Background()
	s := scriptedSQL("scan checkpoint_messages")
	_, _, ok, load := s.LoadCheckpoint(ctx, "alice", "r1")
	save := s.SaveThread(withCheckpointRun(ctx, "r1"), "alice", "th1", []aguix.Message{msg("u1", "user", "Hi.")})
	for doing, err := range map[string]error{"loading the checkpoint": load, "saving the thread": save} {
		if ok || err == nil || !strings.HasPrefix(err.Error(), fmt.Sprintf("aguistore: %s:", doing)) {
			t.Errorf("%s: %v", doing, err)
		}
	}
}

func TestASaveRunsNoMoreStatementsThanItNeeds(t *testing.T) {
	hi, more := msg("u1", "user", "Hi."), msg("u2", "user", "More.")
	point, _ := pointOf([]aguix.Message{hi})
	for name, c := range map[string]struct {
		run  string
		want []string
	}{
		"no run": {"", []string{"exec threads"}},
		"a run, one message of two stored": {"r1", []string{"begin", "exec threads", "query checkpoints", "exec checkpoints",
			"query checkpoint_messages", "exec checkpoint_messages", "commit"}},
	} {
		var ran []string
		s := &SQL{db: sql.OpenDB(scripted{digest: point[0].digest, ran: &ran}), cfg: configure(nil)}
		if err := s.SaveThread(withCheckpointRun(context.Background(), c.run), "alice", "th1", []aguix.Message{hi, more}); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(ran, c.want) {
			t.Errorf("%s ran %q, want %q", name, ran, c.want)
		}
	}
}
