package aguiadk

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	services "github.com/Artui/go-services"
	"github.com/google/jsonschema-go/jsonschema"
)

func catalogRows(t *testing.T, entries []services.Entry) (string, []any) {
	t.Helper()
	rec := httptest.NewRecorder()
	ToolCatalog(entries).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	var rows []any
	if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
		t.Fatalf("catalog %s: %v", rec.Body, err)
	}
	return rec.Body.String(), rows
}

// testdata/catalog/fixture.json is django-spec-agents' build_tool_catalog
// output beside the input schema it projected; generate.py regenerates it.
func TestToolCatalogProjectsAsBuildToolCatalogDoes(t *testing.T) {
	raw, err := os.ReadFile("testdata/catalog/fixture.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture []struct {
		Input json.RawMessage `json:"input"`
		Row   map[string]any  `json:"row"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	var entries []services.Entry
	var want []any
	for _, f := range fixture {
		var input jsonschema.Schema
		if err := json.Unmarshal(f.Input, &input); err != nil {
			t.Fatal(err)
		}
		e := services.Entry{Name: f.Row["name"].(string), Input: &input, Metadata: map[string]any{}}
		e.Description, _ = f.Row["description"].(string)
		if summary, ok := input.Extra["x-summary"]; ok {
			e.Metadata["x-summary"] = summary
		}
		entries = append(entries, e)
		want = append(want, f.Row)
	}
	if len(want) != 3 {
		t.Fatalf("fixture has %d tools", len(want))
	}
	_, got := catalogRows(t, entries)
	for i := range want {
		if !reflect.DeepEqual(got[i], want[i]) {
			g, _ := json.Marshal(got[i])
			w, _ := json.Marshal(want[i])
			t.Errorf("row %d:\n got %s\nwant %s", i, g, w)
		}
	}
}

type fileTicketIn struct {
	Title string `json:"title"`
	Note  string `json:"note" services:"hidden"`
}

func TestToolCatalogCarriesAHiddenFieldAndOmitsArgumentsOtherwise(t *testing.T) {
	reg := services.New(func(context.Context, any) (struct{}, error) { return struct{}{}, nil })
	services.MustRegister(reg, services.Spec[struct{}, fileTicketIn, fileTicketIn]{
		Name: "file_ticket", Kind: services.Mutation,
		Run: func(_ services.Ctx[struct{}], in fileTicketIn) (fileTicketIn, error) { return in, nil },
	})
	services.MustRegister(reg, services.Spec[struct{}, struct {
		Title string `json:"title"`
	}, struct{}]{
		Name: "plain", Kind: services.Query,
		Run: func(services.Ctx[struct{}], struct {
			Title string `json:"title"`
		}) (struct{}, error) {
			return struct{}{}, nil
		},
	})
	body, _ := catalogRows(t, reg.Entries())
	want := `[{"name":"file_ticket","summary":"File ticket","arguments":{"note":{"x-hidden":true}}},` +
		`{"name":"plain","summary":"Plain"}]`
	if got := strings.TrimSpace(body); got != want {
		t.Errorf("catalog:\n got %s\nwant %s", got, want)
	}
	model, err := json.Marshal(reg.Entries()[0].Input)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(model), `"note":{"type":"string","x-hidden":true}`) ||
		!strings.Contains(string(model), `"required":["title","note"]`) {
		t.Errorf("the schema the model is offered lost the hidden argument: %s", model)
	}
}

func TestProjectEdges(t *testing.T) {
	ptr := func(v any) *any { return &v }
	str := func(s string) *string { return &s }
	cases := map[string]struct {
		prop *jsonschema.Schema
		defs map[string]*jsonschema.Schema
		want argument
		ok   bool
	}{
		"nothing to say":      {prop: &jsonschema.Schema{Type: "string"}},
		"a prettified title":  {prop: &jsonschema.Schema{Title: "Due date"}},
		"a str.title() title": {prop: &jsonschema.Schema{Title: "Due Date"}},
		"a real title": {
			prop: &jsonschema.Schema{Title: "When it is due"},
			want: argument{Title: "When it is due"}, ok: true,
		},
		"a missing $def": {prop: &jsonschema.Schema{Ref: "#/$defs/Gone"}},
		"a missing $def hides what sits beside the $ref": {
			prop: &jsonschema.Schema{Ref: "#/$defs/Gone", Format: "date"},
		},
		"a nil union branch": {prop: &jsonschema.Schema{AnyOf: []*jsonschema.Schema{nil}}},
		"a null const is a choice": {
			prop: &jsonschema.Schema{OneOf: []*jsonschema.Schema{
				{Const: ptr(nil), Title: "Nobody"}, {Const: ptr("a"), Title: "A"},
			}},
			want: argument{OneOf: []choice{
				{Const: nil, Title: str("Nobody")}, {Const: "a", Title: str("A")},
			}},
			ok: true,
		},
		"a $ref with labels": {
			prop: &jsonschema.Schema{Ref: "#/$defs/Level"},
			defs: map[string]*jsonschema.Schema{"Level": {OneOf: []*jsonschema.Schema{
				{Const: ptr(1.0), Title: "Low"}, {Const: ptr(2.0)},
			}}},
			want: argument{OneOf: []choice{{Const: 1.0, Title: str("Low")}, {Const: 2.0}}}, ok: true,
		},
		"a union of two values is not read through": {
			prop: &jsonschema.Schema{AnyOf: []*jsonschema.Schema{
				{Type: "string", Format: "date"}, {Type: "integer"},
			}},
		},
		"a nullable const is not read through, and its labels are": {
			prop: &jsonschema.Schema{AnyOf: []*jsonschema.Schema{
				{Const: ptr("a"), Title: "Alpha"}, {Type: "null"},
			}},
			want: argument{OneOf: []choice{{Const: "a", Title: str("Alpha")}, {Const: nil}}}, ok: true,
		},
		"labels that repeat their values": {
			prop: &jsonschema.Schema{OneOf: []*jsonschema.Schema{
				{Const: ptr(true), Title: "True"}, {Const: ptr(false), Title: "false"},
				{Const: ptr(nil), Title: "None"}, {Const: ptr(1.5), Title: "1.5"},
				{Const: ptr("x"), Title: `"x"`}, {Type: "string"}, nil,
			}},
		},
		"a truthy non-bool hidden mark": {
			prop: &jsonschema.Schema{Extra: map[string]any{services.HiddenKeyword: "yes"}},
			want: argument{Hidden: true}, ok: true,
		},
		"a falsy hidden mark": {
			prop: &jsonschema.Schema{Extra: map[string]any{services.HiddenKeyword: false}},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			got, ok := project("due_date", c.prop, c.defs)
			if ok != c.ok || !reflect.DeepEqual(got, c.want) {
				t.Errorf("got %+v, %v; want %+v, %v", got, ok, c.want, c.ok)
			}
		})
	}
}

func TestProjectArgumentsSkipsANilSchema(t *testing.T) {
	if got := projectArguments(nil); got != nil {
		t.Errorf("nil input: %v", got)
	}
	in := &jsonschema.Schema{Properties: map[string]*jsonschema.Schema{"gone": nil}}
	if got := projectArguments(in); got != nil {
		t.Errorf("nil property: %v", got)
	}
}

func TestPrettifyUpperCasesTheFirstRune(t *testing.T) {
	if got := prettify("élan_vital"); got != "Élan vital" {
		t.Errorf("prettify = %q", got)
	}
	if _, ok := project("élan_vital", &jsonschema.Schema{Title: "Élan vital"}, nil); ok {
		t.Error("a title that only repeats a non-ASCII key was kept")
	}
}

func TestPythonSpellings(t *testing.T) {
	for in, want := range map[string]string{
		"due date": "Due Date", "x2y": "X2Y", "ALL CAPS": "All Caps", "": "",
	} {
		if got := pythonTitle(in); got != want {
			t.Errorf("pythonTitle(%q) = %q, want %q", in, got, want)
		}
	}
	for _, c := range []struct {
		v          any
		str, jsonS string
	}{
		{nil, "None", "null"}, {true, "True", "true"}, {false, "False", "false"},
		{"a<b", "a<b", `"a<b"`}, {3.0, "3", "3"}, {2.5, "2.5", "2.5"},
		{[]any{1.0}, "[1]", "[1]"}, {make(chan int), "", ""},
	} {
		if got := pythonStr(c.v); c.str != "" && got != c.str {
			t.Errorf("pythonStr(%v) = %q, want %q", c.v, got, c.str)
		}
		if got := pythonJSON(c.v); got != c.jsonS {
			t.Errorf("pythonJSON(%v) = %q, want %q", c.v, got, c.jsonS)
		}
	}
	for v, want := range map[any]bool{
		nil: false, true: true, false: false, "": false, "x": true, 0.0: false, 1.0: true, 7: true,
	} {
		if truthy(v) != want {
			t.Errorf("truthy(%v) != %v", v, want)
		}
	}
	if truthy([]any{}) || !truthy([]any{1}) || truthy(map[string]any{}) || !truthy(map[string]any{"a": 1}) {
		t.Error("truthy of a container follows its length")
	}
}
