package main

import (
	"bytes"
	"context"
	"encoding/json"
	"iter"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

// instructed answers once and keeps the system instruction it was given.
type instructed struct{ told *string }

func (instructed) Name() string { return "instructed" }

func (instructed) Capabilities() model.Capabilities { return model.Capabilities{} }

func (m instructed) GenerateContent(_ context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	if req.Config != nil && req.Config.SystemInstruction != nil {
		for _, p := range req.Config.SystemInstruction.Parts {
			*m.told += p.Text
		}
	}
	return func(yield func(*model.LLMResponse, error) bool) {
		yield(&model.LLMResponse{Content: genai.NewContentFromText("None overdue.", genai.RoleModel), TurnComplete: true}, nil)
	}
}

func TestThePaletteListsTheEmbeddedSkillWithoutItsInstructions(t *testing.T) {
	h, err := newServer(instructed{new(string)}, newDB(t))
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/skills/", nil))
	var rows []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &rows); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("%d %s %v", rec.Code, rec.Body, err)
	}
	want := map[string]any{
		"name": "overdue-loans", "title": "overdue-loans",
		"description": "List the member's overdue loans with the fine each one owes.",
	}
	if len(rows) != 1 || len(rows[0]) != len(want) {
		t.Fatalf("catalog %s", rec.Body)
	}
	for k, v := range want {
		if rows[0][k] != v {
			t.Errorf("%s = %v, want %v", k, rows[0][k], v)
		}
	}
}

func TestPickingTheSkillGivesTheModelItsInstructions(t *testing.T) {
	var told string
	h, err := newServer(instructed{&told}, newDB(t))
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/agent/", bytes.NewReader([]byte(
		`{"threadId":"t","runId":"r","messages":[{"id":"u","role":"user","content":"/overdue-loans"}]}`))))
	if !strings.Contains(told, "# Skill: overdue-loans") || !strings.Contains(told, "oldest first") {
		t.Errorf("the model was told %q; response %s", told, rec.Body)
	}
}
