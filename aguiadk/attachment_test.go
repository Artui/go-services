package aguiadk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/Artui/go-services/aguix"
	"google.golang.org/adk/v2/agent/llmagent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

type storedFile struct {
	mime string
	data []byte
}

// fileReader is an AttachmentReader over a map of user to id to file.
type fileReader struct {
	files map[string]map[string]storedFile
	err   error
}

func (r fileReader) ReadAttachment(_ context.Context, userID, id string) (string, []byte, bool, error) {
	if r.err != nil {
		return "", nil, false, r.err
	}
	f, ok := r.files[userID][id]
	return f.mime, f.data, ok, nil
}

var aliceFiles = fileReader{files: map[string]map[string]storedFile{"alice": {
	// The client declared image/png; the store's mime is the one sent.
	"file-1": {mime: "image/jpeg", data: []byte("JPEG")},
	"file-2": {mime: "application/pdf", data: []byte("%PDF")},
}}}

// contentsLLM records every request's contents, inline data included.
type contentsLLM struct {
	mu       sync.Mutex
	requests [][]string
}

func (m *contentsLLM) Name() string { return "contents" }

func (*contentsLLM) Capabilities() model.Capabilities { return model.Capabilities{} }

func (m *contentsLLM) GenerateContent(_ context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	var contents []string
	for _, c := range req.Contents {
		var parts []string
		for _, p := range c.Parts {
			if p.InlineData != nil {
				parts = append(parts, fmt.Sprintf("inline(%s,%s)", p.InlineData.MIMEType, p.InlineData.Data))
				continue
			}
			parts = append(parts, "text("+p.Text+")")
		}
		contents = append(contents, c.Role+":"+strings.Join(parts, " "))
	}
	m.mu.Lock()
	m.requests = append(m.requests, contents)
	m.mu.Unlock()
	return func(yield func(*model.LLMResponse, error) bool) {
		yield(&model.LLMResponse{Content: genai.NewContentFromText("seen", genai.RoleModel)}, nil)
	}
}

func filesAgent(t *testing.T, user string, opts ...Option) (aguix.Agent, *contentsLLM) {
	t.Helper()
	llm := &contentsLLM{}
	root, err := llmagent.New(llmagent.Config{Name: agentName, Model: llm, Instruction: "help"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := New(root, append([]Option{WithUserID(func(context.Context) (string, error) { return user, nil })}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return b, llm
}

func TestTheAgentSeesAnUploadedFileAsInlineData(t *testing.T) {
	a, llm := filesAgent(t, "alice", WithAttachments(aliceFiles))
	s := serve(t, a, inbound(t, "attachments"))
	if len(s.errs) > 0 || s.last()["type"] != "RUN_FINISHED" {
		t.Fatalf("run: %v %v", s.errs, s.types())
	}
	want := []string{
		"user:inline(image/jpeg,JPEG)",
		"model:text(A bar chart.)",
		`user:text(Compare it with this.) inline(application/pdf,%PDF) text([The attached file "old.png" is no longer available.])`,
	}
	if len(llm.requests) != 1 || !reflect.DeepEqual(llm.requests[0], want) {
		t.Errorf("the model received:\n got %q\nwant %q", llm.requests, want)
	}
}

func TestAnotherUsersFileIsNamedNotSent(t *testing.T) {
	a, llm := filesAgent(t, "bob", WithAttachments(aliceFiles))
	if s := serve(t, a, inbound(t, "attachments")); len(s.errs) > 0 {
		t.Fatal(s.errs)
	}
	got := strings.Join(llm.requests[0], "\n")
	if strings.Contains(got, "inline(") || !strings.Contains(got, `"chart.png" is no longer available`) {
		t.Errorf("bob's run saw: %s", got)
	}
}

func TestWithoutAReaderTheRefsAreIgnored(t *testing.T) {
	a, llm := filesAgent(t, "alice")
	if s := serve(t, a, inbound(t, "attachments")); len(s.errs) > 0 {
		t.Fatal(s.errs)
	}
	// ADK drops the first turn, an empty text, from what the model sees.
	want := []string{"model:text(A bar chart.)", "user:text(Compare it with this.)"}
	if !reflect.DeepEqual(llm.requests[0], want) {
		t.Errorf("got %q", llm.requests[0])
	}
}

func TestAReaderErrorFailsTheRun(t *testing.T) {
	broken := fileReader{err: errors.New("bucket unreachable")}
	a, llm := filesAgent(t, "alice", WithAttachments(broken))
	s := serve(t, a, inbound(t, "attachments"))
	if len(llm.requests) != 0 || len(s.errs) != 1 || !strings.Contains(s.errs[0].Error(), `aguiadk: reading attachment "file-1": bucket unreachable`) {
		t.Errorf("requests %q, errors %v", llm.requests, s.errs)
	}
}

func TestWithAttachmentsRefusesANilReader(t *testing.T) {
	root, err := llmagent.New(llmagent.Config{Name: agentName, Model: &contentsLLM{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New(root, WithUserID(Anonymous), WithAttachments(nil)); err == nil || err.Error() != "aguiadk: WithAttachments needs a reader" {
		t.Errorf("%v", err)
	}
}

func TestMalformedRefsAreSkipped(t *testing.T) {
	for metadata, want := range map[string]string{
		``:                         "user:text(look)",
		`"text"`:                   "user:text(look)",
		`{"attachments":"file-1"}`: "user:text(look)",
		`{"attachments":[5,{"name":"x"},{"id":""},{"id":7},{"id":"file-1","name":7},{"id":"file-2","name":"r.pdf"}]}`: "user:text(look) inline(application/pdf,%PDF)",
	} {
		a, llm := filesAgent(t, "alice", WithAttachments(aliceFiles))
		in := aguix.RunInput{ThreadID: "t", RunID: "r", Messages: []aguix.Message{
			{ID: "u1", Role: "user", Content: aguix.TextContent("look"), Metadata: json.RawMessage(metadata)},
		}}
		if s := serve(t, a, in); len(s.errs) > 0 {
			t.Fatalf("%s: %v", metadata, s.errs)
		}
		if got := llm.requests[0]; len(got) != 1 || got[0] != want {
			t.Errorf("%s: %q", metadata, got)
		}
	}
}

// countingReader counts the reads of each id.
type countingReader struct {
	fileReader
	reads map[string]int
}

func (r countingReader) ReadAttachment(ctx context.Context, userID, id string) (string, []byte, bool, error) {
	r.reads[id]++
	return r.fileReader.ReadAttachment(ctx, userID, id)
}

func TestARunReadsEachAttachmentOnce(t *testing.T) {
	reader := countingReader{aliceFiles, map[string]int{}}
	a, llm := filesAgent(t, "alice", WithAttachments(reader))
	twice := json.RawMessage(`{"attachments":[{"id":"file-2","name":"r.pdf"},{"id":"file-2","name":"r.pdf"}]}`)
	in := aguix.RunInput{ThreadID: "t", RunID: "r", Messages: []aguix.Message{
		{ID: "u1", Role: "user", Content: aguix.TextContent("look"), Metadata: twice},
		{ID: "a1", Role: "assistant", Content: aguix.TextContent("A report.")},
		{ID: "u2", Role: "user", Content: aguix.TextContent("again"), Metadata: twice},
	}}
	if s := serve(t, a, in); len(s.errs) > 0 {
		t.Fatal(s.errs)
	}
	pdf := "inline(application/pdf,%PDF)"
	want := "user:text(look) " + pdf + " " + pdf
	if got := llm.requests[0]; reader.reads["file-2"] != 1 || len(got) != 3 || got[0] != want {
		t.Errorf("%d reads; contents %q", reader.reads["file-2"], got)
	}
}
