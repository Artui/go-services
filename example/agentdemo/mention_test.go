package main

import (
	"context"
	"iter"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

// overheard answers "Done." and keeps the instruction it was given.
type overheard struct{ instruction *string }

func (overheard) Name() string { return "overheard" }

func (overheard) Capabilities() model.Capabilities { return model.Capabilities{} }

func (o overheard) GenerateContent(
	_ context.Context, req *model.LLMRequest, _ bool,
) iter.Seq2[*model.LLMResponse, error] {
	for _, p := range req.Config.SystemInstruction.Parts {
		*o.instruction += p.Text
	}
	return func(yield func(*model.LLMResponse, error) bool) {
		yield(&model.LLMResponse{Content: genai.NewContentFromText("Done.", genai.RoleModel), TurnComplete: true}, nil)
	}
}

func TestAMentionedLoanIsToldOnlyToItsMember(t *testing.T) {
	db := newDB(t)
	if _, err := db.Exec(`INSERT INTO loans (id, book_id, member_id, due_at) VALUES (9, 10, 2, 0)`); err != nil {
		t.Fatal(err)
	}
	var told string
	runBody(t, overheard{&told}, db, `{"threadId":"t","runId":"r","messages":[{"id":"u","role":"user",
		"content":"Compare @The Mythical Man-Month, #mine and #theirs","metadata":{"mentions":[
		{"id":"10","kind":"book","label":"The Mythical Man-Month","text":"@The Mythical Man-Month"},
		{"id":"1","kind":"loan","label":"mine","text":"#mine"},
		{"id":"9","kind":"loan","label":"theirs","text":"#theirs"},
		{"id":"x","kind":"loan","label":"forged","text":"#forged"}]}}]}`)
	for _, want := range []string{
		"(kind: book, id: 10): book 10, The Mythical Man-Month by Brooks, 2 on the shelf",
		"(kind: loan, id: 1): loan 1 of Structure and Interpretation, due ",
		"- not found or not permitted: #theirs\n- not found or not permitted: #forged",
	} {
		if !strings.Contains(told, want) {
			t.Errorf("missing %q in\n%s", want, told)
		}
	}
}

func TestTheMenuAndTheDocumentAreServed(t *testing.T) {
	h, err := newServer(scripted{}, newDB(t))
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		"/mentions/":                        `[{"name":"books","trigger":"@","label":"Books"},{"name":"loans","trigger":"#","label":"My loans"}]`,
		"/mentions/?trigger=books&q=brooks": `[{"id":"10","kind":"book","label":"The Mythical Man-Month","description":"by Brooks"}]`,
		"/mentions/?trigger=loans&q=struct": `[{"id":"1","kind":"loan","label":"Structure and Interpretation","description":"loan 1"}]`,
		"/capabilities/":                    `{"contractVersion":1,"surfaces":["threads","thread-runs","runs","attachments","skills","mentions"]}`,
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK || rec.Body.String() != want {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	for _, attribute := range []string{`data-mentions-url="/mentions/"`, `data-capabilities-url="/capabilities/"`} {
		if !strings.Contains(html, attribute) {
			t.Errorf("the page lacks %s", attribute)
		}
	}
}

// A fork and a resume post only the next message, so what the run is told comes
// from the conversation it continues.
func TestAForkAndAResumeAreToldWhatTheirConversationMentions(t *testing.T) {
	db := newDB(t)
	var told string
	h, err := newServer(overheard{&told}, db)
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range []struct{ path, thread, id, metadata string }{
		{"/agent/", "t1", "r1", `,"metadata":{"mentions":[{"id":"10","kind":"book","label":"b","text":"@b"}]}`},
		{"/agent/fork/r1/", "t2", "r2", ""},
		{"/agent/resume/r1/", "t1", "r3", ""},
	} {
		told = ""
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, run.path, strings.NewReader(
			`{"threadId":"`+run.thread+`","runId":"`+run.id+`","messages":[{"id":"u-`+run.id+
				`","role":"user","content":"and now?"`+run.metadata+`}]}`)))
		if rec.Code != http.StatusOK || !strings.Contains(told, "2 on the shelf") {
			t.Errorf("%s: %d, told\n%s", run.path, rec.Code, told)
		}
		if strings.Contains(rec.Body.String(), "2 on the shelf") {
			t.Errorf("%s streamed it", run.path)
		}
	}
}
