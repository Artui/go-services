package aguistore

import (
	"strconv"
	"strings"
)

// Dialect is the SQL a database/sql store speaks: its placeholders, its
// upsert, and column types under which keys compare and sort byte for byte,
// as Go's strings do.
//
// SQLite is the zero value. Pick another with WithDialect; the store's
// statements are written once, with ? placeholders and an upsert whose update
// reads the new row as excluded, and each dialect renders them as its own.
type Dialect struct {
	name     string
	key      string
	text     string
	blob     string
	numbered bool
	mysql    bool
}

var (
	// SQLite is tested with modernc.org/sqlite, at the version go.mod requires.
	SQLite = Dialect{}
	// Postgres keys are collated "C"; CI tests it on PostgreSQL 17 with
	// github.com/jackc/pgx/v5/stdlib.
	Postgres = Dialect{name: "postgres", key: `TEXT COLLATE "C"`, text: "TEXT", blob: "BYTEA", numbered: true}
	// MySQL keys are VARCHAR(255) in utf8mb4_bin, so a user or thread id is at
	// most 255 characters; CI tests it on MySQL 8.4 with
	// github.com/go-sql-driver/mysql.
	MySQL = Dialect{
		name: "mysql", key: "VARCHAR(255) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin",
		text: "LONGTEXT CHARACTER SET utf8mb4 COLLATE utf8mb4_bin", blob: "LONGBLOB", mysql: true,
	}
)

// WithDialect sets the SQL dialect OpenSQL speaks; the default is SQLite.
func WithDialect(d Dialect) Option {
	return func(c *config) { c.dialect = d }
}

// String names the dialect.
func (d Dialect) String() string {
	if d.name == "" {
		return "sqlite"
	}
	return d.name
}

// keyType is the column type of a user, thread or other key.
func (d Dialect) keyType() string {
	if d.key == "" {
		return "TEXT"
	}
	return d.key
}

// textType is the column type of any other text.
func (d Dialect) textType() string {
	if d.text == "" {
		return "TEXT"
	}
	return d.text
}

// blobType is the column type of an attachment's bytes.
func (d Dialect) blobType() string {
	if d.blob == "" {
		return "BLOB"
	}
	return d.blob
}

// rebind renders a statement's ? placeholders as the dialect's; no statement
// here holds a ? inside a literal.
func (d Dialect) rebind(query string) string {
	if !d.numbered {
		return query
	}
	var b strings.Builder
	n := 0
	for _, r := range query {
		if r != '?' {
			b.WriteRune(r)
			continue
		}
		n++
		b.WriteString("$" + strconv.Itoa(n))
	}
	return b.String()
}

// upsert is what follows an INSERT's VALUES (...) to update the row whose keys
// collide, the SET list after it reading the new row as excluded.
func (d Dialect) upsert(keys ...string) string {
	if d.mysql {
		return " AS excluded ON DUPLICATE KEY UPDATE "
	}
	return " ON CONFLICT (" + strings.Join(keys, ", ") + ") DO UPDATE SET "
}

// forUpdate ends a SELECT that locks the rows it reads until its transaction
// ends. SQLite has no such clause, and one writer at a time.
func (d Dialect) forUpdate() string {
	if d.name == "" {
		return ""
	}
	return " FOR UPDATE"
}
