package main

import (
	"bytes"
	"context"
	"encoding/json"
	"iter"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"testing"

	"github.com/Artui/go-services/aguiadk"
	"github.com/Artui/go-services/aguistore"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

// aguiadk reads what aguistore keeps without either module importing the other,
// so only a module that imports both can hold the two signatures together.
var (
	_ aguiadk.AttachmentReader = (*aguistore.Memory)(nil)
	_ aguiadk.AttachmentReader = (*aguistore.SQL)(nil)
	_ aguiadk.AttachmentReader = aguistore.AttachmentStore(nil)
)

// seeing answers with the media types of the inline data its last user turn holds.
type seeing struct{ saw *[]string }

func (seeing) Name() string { return "seeing" }

func (seeing) Capabilities() model.Capabilities { return model.Capabilities{} }

func (s seeing) GenerateContent(_ context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	for _, p := range req.Contents[len(req.Contents)-1].Parts {
		if p.InlineData != nil {
			*s.saw = append(*s.saw, p.InlineData.MIMEType+":"+string(p.InlineData.Data))
		}
	}
	return func(yield func(*model.LLMResponse, error) bool) {
		yield(&model.LLMResponse{Content: genai.NewContentFromText("A picture.", genai.RoleModel), TurnComplete: true}, nil)
	}
}

// An upload through the page's attach control reaches the model on the next turn.
func TestAnUploadedFileReachesTheModel(t *testing.T) {
	var saw []string
	h, err := newServer(seeing{&saw}, newDB(t))
	if err != nil {
		t.Fatal(err)
	}
	png := []byte("\x89PNG\r\n\x1a\nbody")
	var form bytes.Buffer
	w := multipart.NewWriter(&form)
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", `form-data; name="file"; filename="cover.png"`)
	header.Set("Content-Type", "image/png")
	part, _ := w.CreatePart(header)
	_, _ = part.Write(png)
	_ = w.Close()
	r := httptest.NewRequest(http.MethodPost, "/attachments/", &form)
	r.Header.Set("Content-Type", w.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body)
	}
	var ref map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &ref); err != nil {
		t.Fatal(err)
	}
	message, _ := json.Marshal(map[string]any{
		"id": "u", "role": "user", "content": "What is this?", "metadata": map[string]any{"attachments": []any{ref}},
	})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/agent/",
		bytes.NewReader([]byte(`{"threadId":"t","runId":"r","messages":[`+string(message)+`]}`))))
	if len(saw) != 1 || saw[0] != "image/png:"+string(png) {
		t.Errorf("the model saw %q; response %s", saw, rec.Body)
	}
}
