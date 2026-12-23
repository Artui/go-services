package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/Artui/go-services/aguiadk"
)

// mentionSources are what a member may name in a message: any book after @, and
// a loan of their own after #. Each Resolve asks the database what this member
// may see, so another member's loan id reads as one that does not exist.
func mentionSources(db *sql.DB) []aguiadk.MentionSource {
	return []aguiadk.MentionSource{
		{
			Name: "books", Trigger: '@', Label: "Books", Kinds: []string{"book"},
			Search: func(ctx context.Context, _, query string) ([]aguiadk.MentionMatch, error) {
				return matching(ctx, db, "book", `SELECT id, title, 'by ' || author FROM books
					WHERE instr(lower(title || ' ' || author), lower(?)) > 0 ORDER BY title LIMIT 20`, query)
			},
			Resolve: func(ctx context.Context, _ string, refs []aguiadk.MentionRef) (map[aguiadk.MentionKey]string, error) {
				return telling(refs, func(id int64) (string, error) {
					var title, author string
					var available int
					err := db.QueryRowContext(ctx, `SELECT title, author, available FROM books WHERE id = ?`, id).
						Scan(&title, &author, &available)
					return fmt.Sprintf("book %d, %s by %s, %d on the shelf", id, title, author, available), err
				})
			},
		},
		{
			Name: "loans", Trigger: '#', Label: "My loans", Kinds: []string{"loan"},
			Search: func(ctx context.Context, userID, query string) ([]aguiadk.MentionMatch, error) {
				return matching(ctx, db, "loan", `SELECT loans.id, title, 'loan ' || loans.id FROM loans
					JOIN books ON books.id = book_id WHERE member_id = CAST(? AS INTEGER)
					AND instr(lower(title), lower(?)) > 0 ORDER BY due_at DESC LIMIT 20`, userID, query)
			},
			Resolve: func(ctx context.Context, userID string, refs []aguiadk.MentionRef) (map[aguiadk.MentionKey]string, error) {
				return telling(refs, func(id int64) (string, error) {
					var title string
					var due int64
					err := db.QueryRowContext(ctx, `SELECT title, due_at FROM loans JOIN books ON books.id = book_id
						WHERE loans.id = ? AND member_id = CAST(? AS INTEGER)`, id, userID).Scan(&title, &due)
					return fmt.Sprintf("loan %d of %s, due %s", id, title, time.Unix(due, 0).UTC().Format(time.DateOnly)), err
				})
			},
		},
	}
}

func matching(ctx context.Context, db *sql.DB, kind, query string, args ...any) ([]aguiadk.MentionMatch, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var found []aguiadk.MentionMatch
	for rows.Next() {
		m := aguiadk.MentionMatch{Kind: kind}
		if err := rows.Scan(&m.ID, &m.Label, &m.Description); err != nil {
			return nil, err
		}
		found = append(found, m)
	}
	return found, rows.Err()
}

// telling asks tell about each ref, and leaves out an id that is not a number
// or that tell finds no row for.
func telling(refs []aguiadk.MentionRef, tell func(id int64) (string, error)) (map[aguiadk.MentionKey]string, error) {
	told := map[aguiadk.MentionKey]string{}
	for _, ref := range refs {
		id, err := strconv.ParseInt(ref.ID, 10, 64)
		if err != nil {
			continue
		}
		text, err := tell(id)
		if err == nil {
			told[ref.MentionKey] = text
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	return told, nil
}
