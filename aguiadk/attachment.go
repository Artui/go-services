package aguiadk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Artui/go-services/aguix"
	"google.golang.org/genai"
)

// AttachmentReader reads the files a user uploaded. The aguistore module's
// stores are one, and so is any aguistore.AttachmentStore; a store over object
// storage only has to meet this method.
//
// It is keyed by the run's user, the id WithUserID resolves: a reader must
// never answer one user with another's file.
type AttachmentReader interface {
	// ReadAttachment returns the attachment's mime and bytes, and false with
	// no error when the user has no such attachment.
	ReadAttachment(ctx context.Context, userID, id string) (mimeType string, data []byte, found bool, err error)
}

// WithAttachments gives the agent the files a user message carries.
//
// The web component puts the refs its uploads answered on the user message it
// sends, in metadata under attachments, as {id, name, mime, size}. Every run
// reads each ref of each user turn from reader and puts the bytes on that turn
// as inline data, under the mime the reader keeps rather than the one the
// client declared, after the turn's text. A ref the reader does not find, the
// user's own deleted file or another user's id, becomes a line of text naming
// the file, so a thread outlives its files; a reader's error fails the run. A
// ref without an id, or one that does not decode, is skipped, and a run reads
// each id once, however many turns carry it.
//
// Every run sends every file in the conversation again, so cap the uploads
// (aguistore.WithMaxAttachmentSize). Without this option the refs are ignored.
func WithAttachments(reader AttachmentReader) Option {
	return func(b *bridge) {
		if reader == nil {
			b.optErr = errors.New("aguiadk: WithAttachments needs a reader")
			return
		}
		b.attachments = reader
	}
}

// attachmentRef is the web component's AttachmentRef, as much of it as a run
// reads.
type attachmentRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// refs are the well-formed attachment refs in a message's metadata.
func refs(m aguix.Message) []attachmentRef {
	var meta struct {
		Attachments []json.RawMessage `json:"attachments"`
	}
	if json.Unmarshal(m.Metadata, &meta) != nil {
		return nil
	}
	var out []attachmentRef
	for _, raw := range meta.Attachments {
		var ref attachmentRef
		if json.Unmarshal(raw, &ref) == nil && ref.ID != "" {
			out = append(out, ref)
		}
	}
	return out
}

// attachParts reads a user message's attachments as parts.
type attachParts func(aguix.Message) ([]*genai.Part, error)

// filesOf is the bridge's attachParts for userID, nil without WithAttachments.
func (b *bridge) filesOf(ctx context.Context, userID string) attachParts {
	if b.attachments == nil {
		return nil
	}
	read := map[string]*genai.Part{}
	return func(m aguix.Message) ([]*genai.Part, error) {
		var parts []*genai.Part
		for _, ref := range refs(m) {
			part, seen := read[ref.ID]
			if !seen {
				mimeType, data, found, err := b.attachments.ReadAttachment(ctx, userID, ref.ID)
				if err != nil {
					return nil, fmt.Errorf("aguiadk: reading attachment %q: %w", ref.ID, err)
				}
				if found {
					part = genai.NewPartFromBytes(data, mimeType)
				}
				read[ref.ID] = part
			}
			if part == nil {
				part = genai.NewPartFromText(fmt.Sprintf("[The attached file %q is no longer available.]", ref.Name))
			}
			parts = append(parts, part)
		}
		return parts, nil
	}
}
