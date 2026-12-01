package aguistore

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"google.golang.org/adk/v2/memory"
	"google.golang.org/adk/v2/session"
)

// found is a search's entries as id and text, in the order they came back.
func found(res *memory.SearchResponse) []string {
	var out []string
	for _, e := range res.Memories {
		text := ""
		for _, p := range e.Content.Parts {
			text += p.Text
		}
		out = append(out, e.ID+": "+text)
	}
	return out
}

// againstADK adds sessions to ADK's in-memory service and to aguistore, in
// order, and checks that query finds the same entries in the same order.
func againstADK(t *testing.T, query string, sessions ...fakeSession) {
	t.Helper()
	ctx := context.Background()
	oracle, m := memory.InMemoryService(), openMemory(t)
	for _, s := range sessions {
		if err := oracle.AddSessionToMemory(ctx, s); err != nil {
			t.Fatal(err)
		}
		remember(t, m, s)
	}
	req := &memory.SearchRequest{AppName: "app", UserID: "alice", Query: query}
	want, err := oracle.SearchMemory(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	got, err := m.SearchMemory(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if g, w := found(got), found(want); !slices.Equal(g, w) {
		t.Errorf("%q: aguistore finds %q, ADK %q", query, g, w)
	}
}

func TestMemorySearchMatchesADKsInMemoryService(t *testing.T) {
	cases := []struct{ name, stored, query string }{
		{"a Japanese word inside a sentence", "私は東京に住んでいます", "東京"},
		{"a Latin word inside a Japanese one", "私はPythonを使う", "python"},
		{"the other script of a mixed word", "私はPythonを使う", "私は"},
		{"decomposed against composed", "Un caf\u00e9 au lait.", "cafe\u0301"},
		{"composed against decomposed", "Un cafe\u0301 au lait.", "caf\u00e9"},
		{"a capital beyond ASCII", "ÉCOLE du soir", "école"},
		{"a snake_case name whole", "call load_memory now", "load_memory"},
		{"half a snake_case name", "call load_memory now", "load"},
		{"an ASCII word is not a substring", "bookshelf", "book"},
		{"a non-ASCII word is a substring", "Straßenbahn", "straße"},
		{"a decomposed word inside a composed one", "Une caf\u00e9teria.", "cafe\u0301"},
		{"a composed word inside a decomposed one", "Une cafe\u0301teria.", "caf\u00e9"},
		{"no shared word", "owls in barns", "herons"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			againstADK(t, c.query, fakeSession{"app", "alice", "th1", []*session.Event{said("e1", "user", c.stored, 0)}})
		})
	}
}

// Sessions added in the order of their ids and times, so both services order
// equals alike: by score first, then oldest, across sessions and past the cap.
func TestMemoryRanksAndOrdersAsADKsInMemoryServiceDoes(t *testing.T) {
	var sessions []fakeSession
	minute := 0
	for i, texts := range [][]string{
		{"owl", "heron", "owl and heron", "nothing"},
		{"owl heron crane", "an owl", "a heron"},
		{"owl", "owl owl owl", "crane", "heron owl"},
		{"owl", "owl", "owl", "owl", "owl"},
	} {
		var events []*session.Event
		for j, text := range texts {
			events = append(events, said(fmt.Sprintf("s%d-e%d", i, j), "user", text, minute))
			minute++
		}
		sessions = append(sessions, fakeSession{"app", "alice", fmt.Sprintf("th%d", i), events})
	}
	for _, query := range []string{"owl", "owl heron", "crane heron owl", "Heron?"} {
		againstADK(t, query, sessions...)
	}
}
