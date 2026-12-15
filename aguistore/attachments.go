package aguistore

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"mime"
	"net/http"
	"slices"
	"strings"

	services "github.com/Artui/go-services"
)

// Attachment is a file a user uploaded, as the web component's AttachmentRef
// names it: the reference a sent message carries in its metadata, never the
// bytes.
type Attachment struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Mime string `json:"mime"`
	Size int64  `json:"size"`
}

// AttachmentStore keeps each user's uploaded files. Memory and SQL are one;
// a consumer keeping the bytes in object storage meets these two methods.
//
// Both are scoped to userID: another user's attachment is not found.
// ReadAttachment's signature is the one aguiadk.WithAttachments reads, so a
// store is handed to the agent as it is.
type AttachmentStore interface {
	// PutAttachment keeps data under a.ID, which Attachments makes unique.
	PutAttachment(ctx context.Context, userID string, a Attachment, data []byte) error
	// ReadAttachment returns the attachment's mime and bytes, and false with
	// no error when the user has no such attachment.
	ReadAttachment(ctx context.Context, userID, id string) (mimeType string, data []byte, found bool, err error)
}

// AttachmentOption configures Attachments.
type AttachmentOption func(*attachments)

// DefaultAttachmentSize is the largest upload Attachments takes unless
// WithMaxAttachmentSize says otherwise: 10 MiB, well under MySQL's default
// max_allowed_packet, since every run inlines the file again.
const DefaultAttachmentSize = 10 << 20

// DefaultAttachmentTypes are the media types Attachments takes unless
// WithAttachmentTypes says otherwise: the images and PDF that providers read
// as inline data, as django-spec-agents inlines them.
var DefaultAttachmentTypes = []string{"application/pdf", "image/gif", "image/jpeg", "image/png", "image/webp"}

// WithMaxAttachmentSize sets the largest file, in bytes, an upload may carry;
// a larger one is refused with 413.
func WithMaxAttachmentSize(n int64) AttachmentOption {
	return func(a *attachments) { a.max = n }
}

// WithAttachmentTypes sets the media types an upload may carry, replacing
// DefaultAttachmentTypes; another is refused with 415. Parameters such as
// charset are ignored on both sides.
func WithAttachmentTypes(types ...string) AttachmentOption {
	return func(a *attachments) {
		a.types = make([]string, 0, len(types))
		for _, t := range types {
			a.types = append(a.types, baseType(t))
		}
	}
}

// Attachments serves the upload route the web component's
// data-attachments-url posts to: POST / takes a multipart form whose file
// field is the file, keeps it in store under a new id, and answers 201 with
// {id, name, mime, size}, the AttachmentRef the component puts on the message
// it sends. aguiadk.WithAttachments then gives the agent the bytes.
//
// The mime is the part's declared Content-Type, or the sniffed one when it
// declares none or application/octet-stream. A file over the size cap is 413,
// a mime outside the allowed types 415, a form without a file 400; each error
// answers {"error": ...}, which the component shows on the chip. userID
// resolves the caller as Handler's does.
func Attachments(store AttachmentStore, userID func(context.Context) (string, error), opts ...AttachmentOption) http.Handler {
	a := &attachments{store: store, userID: userID, max: DefaultAttachmentSize, types: DefaultAttachmentTypes}
	for _, opt := range opts {
		opt(a)
	}
	return a
}

type attachments struct {
	store  AttachmentStore
	userID func(context.Context) (string, error)
	max    int64
	types  []string
}

func (a *attachments) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	user, err := a.userID(r.Context())
	if err != nil || user == "" {
		status := http.StatusUnauthorized
		if errors.Is(err, services.ErrPermission) {
			status = http.StatusForbidden
		}
		writeError(w, status, http.StatusText(status))
		return
	}
	if strings.Trim(r.URL.Path, "/") != "" {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	if r.Method != http.MethodPost {
		notAllowed(w, "POST")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, a.max+formSlack)
	name, declared, data, status, problem := a.file(r)
	if problem != "" {
		writeError(w, status, problem)
		return
	}
	kind := baseType(declared)
	if kind == "" || kind == "application/octet-stream" {
		kind = baseType(http.DetectContentType(data))
	}
	if !slices.Contains(a.types, kind) {
		writeError(w, http.StatusUnsupportedMediaType, "unsupported file type "+kind)
		return
	}
	ref := Attachment{ID: rand.Text(), Name: name, Mime: kind, Size: int64(len(data))}
	if err := a.store.PutAttachment(r.Context(), user, ref, data); err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, ref)
}

// file reads the form's file field, at most one byte past the cap, or the
// status and message to refuse the upload with.
func (a *attachments) file(r *http.Request) (name, declared string, data []byte, status int, problem string) {
	form, err := r.MultipartReader()
	if err != nil {
		return "", "", nil, http.StatusBadRequest, "expected a multipart form"
	}
	for {
		part, err := form.NextPart()
		if tooLarge(err) {
			return "", "", nil, http.StatusRequestEntityTooLarge, "the form is larger than the upload limit"
		}
		if err != nil {
			return "", "", nil, http.StatusBadRequest, "the form has no file field"
		}
		if part.FormName() != "file" {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(part, a.max+1))
		switch {
		case tooLarge(err):
			return "", "", nil, http.StatusRequestEntityTooLarge, "the form is larger than the upload limit"
		case err != nil:
			return "", "", nil, http.StatusBadRequest, "the file did not arrive whole"
		case int64(len(data)) > a.max:
			return "", "", nil, http.StatusRequestEntityTooLarge, "the file is larger than the upload limit"
		}
		// FileName strips a / path but not a Windows one.
		name := part.FileName()
		name = cmp.Or(withoutNUL(name[strings.LastIndex(name, `\`)+1:]), "attachment")
		return name, part.Header.Get("Content-Type"), data, 0, ""
	}
}

// formSlack is what a form may hold beyond its file: the boundaries, each part's
// headers and a few small fields.
const formSlack = 64 << 10

// tooLarge reports whether err is the body passing its MaxBytesReader cap.
func tooLarge(err error) bool {
	var limit *http.MaxBytesError
	return errors.As(err, &limit)
}

// baseType is a media type without its parameters, lower-cased.
func baseType(t string) string {
	if base, _, err := mime.ParseMediaType(t); err == nil {
		return base
	}
	return strings.ToLower(strings.TrimSpace(t))
}
