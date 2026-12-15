package aguistore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"path/filepath"
	"strings"
	"testing"
)

// pngBytes opens with the PNG signature, so http.DetectContentType names it.
var pngBytes = append([]byte("\x89PNG\r\n\x1a\n"), 0, 0xff, 0, 1)

// eachAttachments runs fn against both stores.
func eachAttachments(t *testing.T, fn func(t *testing.T, s AttachmentStore)) {
	t.Run("memory", func(t *testing.T) { fn(t, NewMemory()) })
	t.Run("sql", func(t *testing.T) { fn(t, openSQL(t, filepath.Join(t.TempDir(), "threads.db"))) })
}

func TestAnAttachmentReadsBackForItsOwnerOnly(t *testing.T) {
	eachAttachments(t, func(t *testing.T, s AttachmentStore) {
		ctx := context.Background()
		ref := Attachment{ID: "a1", Name: "x.png", Mime: "image/png", Size: int64(len(pngBytes))}
		if err := s.PutAttachment(ctx, "alice", ref, pngBytes); err != nil {
			t.Fatal(err)
		}
		mimeType, data, ok, err := s.ReadAttachment(ctx, "alice", "a1")
		if err != nil || !ok || mimeType != "image/png" || !bytes.Equal(data, pngBytes) {
			t.Errorf("owner: %q %v %v %v", mimeType, data, ok, err)
		}
		for _, who := range [][2]string{{"bob", "a1"}, {"alice", "a2"}} {
			if m, d, ok, err := s.ReadAttachment(ctx, who[0], who[1]); ok || err != nil || m != "" || d != nil {
				t.Errorf("%v: %q %v %v %v", who, m, d, ok, err)
			}
		}
	})
}

func TestAnAttachmentWhoseNameIsNotTextIsKept(t *testing.T) {
	eachLog(t, func(t *testing.T, s logStore) {
		store := s.(AttachmentStore)
		ref := Attachment{ID: "n", Name: "a\x00b\xff.png", Mime: "image/png"}
		if err := store.PutAttachment(context.Background(), "alice", ref, pngBytes); err != nil {
			t.Fatal(err)
		}
		if _, data, ok, err := store.ReadAttachment(context.Background(), "alice", "n"); !ok || err != nil || !bytes.Equal(data, pngBytes) {
			t.Errorf("%q %v %v", data, ok, err)
		}
	})
}

func TestAnEmptyAttachmentReadsBackEmpty(t *testing.T) {
	eachAttachments(t, func(t *testing.T, s AttachmentStore) {
		ctx := context.Background()
		if err := s.PutAttachment(ctx, "alice", Attachment{ID: "e", Mime: "text/plain"}, nil); err != nil {
			t.Fatal(err)
		}
		if _, data, ok, err := s.ReadAttachment(ctx, "alice", "e"); !ok || err != nil || len(data) != 0 {
			t.Errorf("%v %v %v", data, ok, err)
		}
	})
}

func TestTheMemoryStoreKeepsItsOwnAttachmentCopy(t *testing.T) {
	ctx := context.Background()
	s := NewMemory()
	data := bytes.Clone(pngBytes)
	if err := s.PutAttachment(ctx, "alice", Attachment{ID: "a1", Mime: "image/png"}, data); err != nil {
		t.Fatal(err)
	}
	data[0] = 'X'
	_, got, _, _ := s.ReadAttachment(ctx, "alice", "a1")
	got[1] = 'X'
	if _, again, _, _ := s.ReadAttachment(ctx, "alice", "a1"); !bytes.Equal(again, pngBytes) {
		t.Errorf("the store's copy changed: %q", again)
	}
}

func TestEachDialectKeepsAnAttachmentByteForByte(t *testing.T) {
	forEachDialect(t, func(t *testing.T, s *SQL) {
		ctx := context.Background()
		all := make([]byte, 256)
		for i := range all {
			all[i] = byte(i)
		}
		if err := s.PutAttachment(ctx, "alice", Attachment{ID: "a1", Name: "b", Mime: "application/pdf", Size: 256}, all); err != nil {
			t.Fatal(err)
		}
		if err := s.PutAttachment(ctx, "bob", Attachment{ID: "a1", Name: "b", Mime: "image/png"}, pngBytes); err != nil {
			t.Fatal(err)
		}
		mimeType, data, ok, err := s.ReadAttachment(ctx, "alice", "a1")
		if err != nil || !ok || mimeType != "application/pdf" || !bytes.Equal(data, all) {
			t.Errorf("%q %v %v %v", mimeType, data, ok, err)
		}
		if _, _, ok, err := s.ReadAttachment(ctx, "carol", "a1"); ok || err != nil {
			t.Errorf("another user: %v %v", ok, err)
		}
	})
}

func TestSQLAttachmentErrorsAreReported(t *testing.T) {
	ctx := context.Background()
	s := openSQL(t, filepath.Join(t.TempDir(), "threads.db"))
	ref := Attachment{ID: "a1", Mime: "image/png"}
	if err := s.PutAttachment(ctx, "alice", ref, pngBytes); err != nil {
		t.Fatal(err)
	}
	if err := s.PutAttachment(ctx, "alice", ref, pngBytes); err == nil || !strings.HasPrefix(err.Error(), "aguistore: keeping the attachment:") {
		t.Errorf("a repeated id: %v", err)
	}
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, err := s.ReadAttachment(ctx, "alice", "a1"); ok || err == nil || !strings.HasPrefix(err.Error(), "aguistore: reading the attachment:") {
		t.Errorf("a closed database: %v %v", ok, err)
	}
}

// upload is the request the web component's uploadAttachment sends: a
// multipart form whose file field carries the file, as FormData builds it.
func upload(t *testing.T, field, filename, contentType string, data []byte) (*bytes.Buffer, string) {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	header := textproto.MIMEHeader{}
	disposition := fmt.Sprintf(`form-data; name=%q`, field)
	if filename != "" {
		disposition += fmt.Sprintf(`; filename=%q`, filename)
	}
	header.Set("Content-Disposition", disposition)
	if contentType != "" {
		header.Set("Content-Type", contentType)
	}
	part, err := form.CreatePart(header)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(data)
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	return &body, form.FormDataContentType()
}

func mountAttachments(s AttachmentStore, opts ...AttachmentOption) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/attachments/", http.StripPrefix("/attachments", Attachments(s, userFromContext, opts...)))
	return byHeader(mux)
}

func post(t *testing.T, h http.Handler, user string, body *bytes.Buffer, contentType string) response {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/attachments/", body)
	r.Header.Set("X-User", user)
	r.Header.Set("Content-Type", contentType)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return response{status: w.Code, header: w.Header(), body: w.Body.String()}
}

func TestAnUploadAnswersTheRefTheWebComponentReads(t *testing.T) {
	s := NewMemory()
	h := mountAttachments(s)
	body, ct := upload(t, "file", "chart.png", "image/png", pngBytes)
	got := post(t, h, "alice", body, ct)
	if got.status != http.StatusCreated || got.header.Get("Content-Type") != "application/json" {
		t.Fatalf("%d %s", got.status, got.body)
	}
	var ref map[string]any
	if err := json.Unmarshal([]byte(got.body), &ref); err != nil {
		t.Fatal(err)
	}
	id, _ := ref["id"].(string)
	if len(ref) != 4 || len(id) < 16 || ref["name"] != "chart.png" || ref["mime"] != "image/png" || ref["size"] != float64(len(pngBytes)) {
		t.Errorf("the ref: %s", got.body)
	}
	mimeType, data, ok, err := s.ReadAttachment(context.Background(), "alice", id)
	if !ok || err != nil || mimeType != "image/png" || !bytes.Equal(data, pngBytes) {
		t.Errorf("kept: %q %v %v %v", mimeType, data, ok, err)
	}
	again := post(t, h, "alice", func() *bytes.Buffer { b, _ := upload(t, "file", "chart.png", "image/png", pngBytes); return b }(), ct)
	if strings.Contains(again.body, id) {
		t.Errorf("a second upload reused the id: %s", again.body)
	}
}

func TestAnUploadTakesTheSniffedTypeOnlyWhenNoneIsDeclared(t *testing.T) {
	for declared, want := range map[string]int{
		"":                         http.StatusCreated,
		"application/octet-stream": http.StatusCreated,
		"image/PNG; x=y":           http.StatusCreated,
		"text/plain":               http.StatusUnsupportedMediaType,
	} {
		body, ct := upload(t, "file", "x", declared, pngBytes)
		got := post(t, mountAttachments(NewMemory()), "alice", body, ct)
		if got.status != want {
			t.Errorf("%q: %d %s", declared, got.status, got.body)
		}
		if want == http.StatusCreated && !strings.Contains(got.body, `"mime":"image/png"`) {
			t.Errorf("%q: %s", declared, got.body)
		}
	}
}

func TestAnUploadOfAnotherTypeIsRefusedWith415(t *testing.T) {
	s := NewMemory()
	body, ct := upload(t, "file", "notes.txt", "text/plain", []byte("hello"))
	got := post(t, mountAttachments(s), "alice", body, ct)
	if got.status != http.StatusUnsupportedMediaType || got.body != `{"error":"unsupported file type text/plain"}` {
		t.Errorf("%d %s", got.status, got.body)
	}
	if len(s.files) != 0 {
		t.Errorf("a refused file was kept: %v", s.files)
	}
	body, ct = upload(t, "file", "notes.txt", "text/plain", []byte("hello"))
	allowed := mountAttachments(s, WithAttachmentTypes("TEXT/plain; charset=utf-8"))
	if got := post(t, allowed, "alice", body, ct); got.status != http.StatusCreated || !strings.Contains(got.body, `"mime":"text/plain"`) {
		t.Errorf("an allowed type: %d %s", got.status, got.body)
	}
	body, ct = upload(t, "file", "x.png", "image/png", pngBytes)
	if got := post(t, allowed, "alice", body, ct); got.status != http.StatusUnsupportedMediaType {
		t.Errorf("the allow-list replaces the default: %d %s", got.status, got.body)
	}
}

func TestAnUploadOverTheCapIsRefusedWith413(t *testing.T) {
	s := NewMemory()
	h := mountAttachments(s, WithMaxAttachmentSize(int64(len(pngBytes))))
	body, ct := upload(t, "file", "x.png", "image/png", pngBytes)
	if got := post(t, h, "alice", body, ct); got.status != http.StatusCreated {
		t.Errorf("at the cap: %d %s", got.status, got.body)
	}
	body, ct = upload(t, "file", "x.png", "image/png", append(bytes.Clone(pngBytes), 0))
	if got := post(t, h, "alice", body, ct); got.status != http.StatusRequestEntityTooLarge || !strings.Contains(got.body, `"error":`) {
		t.Errorf("past the cap: %d %s", got.status, got.body)
	}
	if n := len(s.files["alice"]); n != 1 {
		t.Errorf("kept %d files", n)
	}
}

func TestTheDefaultCapIsTenMebibytes(t *testing.T) {
	big := append(bytes.Clone(pngBytes), make([]byte, DefaultAttachmentSize-len(pngBytes)+1)...)
	body, ct := upload(t, "file", "x.png", "image/png", big)
	if got := post(t, mountAttachments(NewMemory()), "alice", body, ct); got.status != http.StatusRequestEntityTooLarge {
		t.Errorf("%d %s", got.status, got.body)
	}
}

func TestAnUploadWithoutAFileIsRefusedWith400(t *testing.T) {
	h := mountAttachments(NewMemory())
	body, ct := upload(t, "other", "x.png", "image/png", pngBytes)
	if got := post(t, h, "alice", body, ct); got.status != http.StatusBadRequest || got.body != `{"error":"the form has no file field"}` {
		t.Errorf("no file field: %d %s", got.status, got.body)
	}
	if got := post(t, h, "alice", bytes.NewBufferString(`{}`), "application/json"); got.status != http.StatusBadRequest || got.body != `{"error":"expected a multipart form"}` {
		t.Errorf("not a form: %d %s", got.status, got.body)
	}
	body, ct = upload(t, "file", "x.png", "image/png", pngBytes)
	cut := bytes.NewBuffer(body.Bytes()[:body.Len()-20])
	if got := post(t, h, "alice", cut, ct); got.status != http.StatusBadRequest || got.body != `{"error":"the file did not arrive whole"}` {
		t.Errorf("a cut body: %d %s", got.status, got.body)
	}
}

func TestAnUploadsNameIsOneEveryStoreKeeps(t *testing.T) {
	eachLog(t, func(t *testing.T, s logStore) {
		for sent, want := range map[string]string{
			"filename*=UTF-8''a%00b.png": "ab.png",
			"filename*=UTF-8''a%ffb.png": "a\uFFFDb.png",
			"filename=\"caf\xe9.png\"":   "caf\uFFFD.png",
		} {
			body, ct := upload(t, "file", "a.png", "image/png", pngBytes)
			named := bytes.NewBufferString(strings.Replace(body.String(), `filename="a.png"`, sent, 1))
			if got := post(t, mountAttachments(s.(AttachmentStore)), "alice", named, ct); got.status != http.StatusCreated ||
				!strings.Contains(got.body, `"name":"`+want+`"`) {
				t.Errorf("%q answered %d %s", sent, got.status, got.body)
			}
		}
	})
}

func TestAnUploadWithoutAFilenameIsNamedAttachment(t *testing.T) {
	body, ct := upload(t, "file", "", "image/png", pngBytes)
	if got := post(t, mountAttachments(NewMemory()), "alice", body, ct); got.status != http.StatusCreated || !strings.Contains(got.body, `"name":"attachment"`) {
		t.Errorf("%d %s", got.status, got.body)
	}
	body, ct = upload(t, "file", `C:\Users\x\scan.pdf`, "image/png", pngBytes)
	if got := post(t, mountAttachments(NewMemory()), "alice", body, ct); !strings.Contains(got.body, `"name":"scan.pdf"`) {
		t.Errorf("a path: %s", got.body)
	}
}

type failingAttachments struct{ AttachmentStore }

func (failingAttachments) PutAttachment(context.Context, string, Attachment, []byte) error {
	return errors.New("disk full at db.internal")
}

func TestTheUploadRouteRefusesWhatItDoesNotServe(t *testing.T) {
	h := mountAttachments(NewMemory())
	for _, c := range []struct {
		method, path, user string
		status             int
	}{
		{http.MethodPost, "/attachments/", "", http.StatusUnauthorized},
		{http.MethodPost, "/attachments/", "broken", http.StatusUnauthorized},
		{http.MethodPost, "/attachments/", "denied", http.StatusForbidden},
		{http.MethodGet, "/attachments/", "alice", http.StatusMethodNotAllowed},
		{http.MethodGet, "/attachments/a1/", "alice", http.StatusNotFound},
	} {
		if got := do(t, h, c.method, c.path, c.user, ""); got.status != c.status {
			t.Errorf("%s %s as %q: %d %s", c.method, c.path, c.user, got.status, got.body)
		}
	}
	if got := do(t, h, http.MethodGet, "/attachments/", "alice", ""); got.header.Get("Allow") != "POST" {
		t.Errorf("Allow: %q", got.header.Get("Allow"))
	}
	body, ct := upload(t, "file", "x.png", "image/png", pngBytes)
	got := post(t, mountAttachments(failingAttachments{NewMemory()}), "alice", body, ct)
	if got.status != http.StatusInternalServerError || got.body != `{"error":"internal error"}` {
		t.Errorf("a failing store: %d %s", got.status, got.body)
	}
}

// countedBody counts the bytes the handler reads of a request body.
type countedBody struct {
	io.Reader
	read *int64
}

func (c countedBody) Read(p []byte) (int, error) {
	n, err := c.Reader.Read(p)
	*c.read += int64(n)
	return n, err
}

func (countedBody) Close() error { return nil }

func TestAFormLargerThanTheCapIsRefusedBeforeItIsRead(t *testing.T) {
	const limit = 1 << 20
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	junk, _ := form.CreateFormField("junk")
	_, _ = junk.Write(bytes.Repeat([]byte("j"), 8*limit))
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", `form-data; name="file"; filename="x.png"`)
	header.Set("Content-Type", "image/png")
	file, _ := form.CreatePart(header)
	_, _ = file.Write(pngBytes)
	_ = form.Close()
	var read int64
	r := httptest.NewRequest(http.MethodPost, "/attachments/", nil)
	r.Body = countedBody{&body, &read}
	r.Header.Set("X-User", "alice")
	r.Header.Set("Content-Type", form.FormDataContentType())
	w := httptest.NewRecorder()
	mountAttachments(NewMemory(), WithMaxAttachmentSize(limit)).ServeHTTP(w, r)
	if w.Code != http.StatusRequestEntityTooLarge || !strings.Contains(w.Body.String(), `"error":`) || read > 2*limit {
		t.Errorf("%d %s after reading %d bytes", w.Code, w.Body, read)
	}
}

func TestAFileThatCrossesTheFormsCapIsRefusedWith413(t *testing.T) {
	const limit = 1 << 10
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	junk, _ := form.CreateFormField("junk")
	_, _ = junk.Write(bytes.Repeat([]byte("j"), formSlack))
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", `form-data; name="file"; filename="x.png"`)
	header.Set("Content-Type", "image/png")
	file, _ := form.CreatePart(header)
	_, _ = file.Write(append(bytes.Clone(pngBytes), bytes.Repeat([]byte{0}, limit-len(pngBytes))...))
	_ = form.Close()
	got := post(t, mountAttachments(NewMemory(), WithMaxAttachmentSize(limit)), "alice", &body, form.FormDataContentType())
	if got.status != http.StatusRequestEntityTooLarge || !strings.Contains(got.body, "form is larger") {
		t.Errorf("%d %s", got.status, got.body)
	}
}
