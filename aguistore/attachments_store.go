package aguistore

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// memoryFile is one kept attachment.
type memoryFile struct {
	Attachment
	data []byte
}

// PutAttachment keeps a copy of data, so a caller's later changes never reach
// the store.
func (s *Memory) PutAttachment(_ context.Context, userID string, a Attachment, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.files[userID] == nil {
		s.files[userID] = map[string]memoryFile{}
	}
	s.files[userID][a.ID] = memoryFile{Attachment: a, data: bytes.Clone(data)}
	return nil
}

// ReadAttachment returns a copy of the attachment's bytes.
func (s *Memory) ReadAttachment(_ context.Context, userID, id string) (string, []byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, ok := s.files[userID][id]
	if !ok {
		return "", nil, false, nil
	}
	return f.Mime, bytes.Clone(f.data), true, nil
}

// PutAttachment inserts the attachment's row; an id already kept is an error.
func (s *SQL) PutAttachment(ctx context.Context, userID string, a Attachment, data []byte) error {
	if data == nil {
		data = []byte{}
	}
	_, err := s.db.ExecContext(ctx, s.q(`INSERT INTO aguistore_attachments
		(user_id, attachment_id, name, mime, size, data, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`),
		userID, a.ID, columnText(a.Name), a.Mime, a.Size, data, s.cfg.now().UnixMilli())
	if err != nil {
		return fmt.Errorf("aguistore: keeping the attachment: %w", err)
	}
	return nil
}

// ReadAttachment reads the attachment's row.
func (s *SQL) ReadAttachment(ctx context.Context, userID, id string) (string, []byte, bool, error) {
	var (
		mimeType string
		data     []byte
	)
	err := s.db.QueryRowContext(ctx, s.q(`SELECT mime, data FROM aguistore_attachments
		WHERE user_id = ? AND attachment_id = ?`), userID, id).Scan(&mimeType, &data)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", nil, false, nil
	case err != nil:
		return "", nil, false, fmt.Errorf("aguistore: reading the attachment: %w", err)
	}
	return mimeType, data, true, nil
}
