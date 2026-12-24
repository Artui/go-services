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
	if len(want) != 6 {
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

type attendeeIn struct {
	Name  string `json:"name"`
	Token string `json:"token" services:"hidden"`
}

type bookIn struct {
	Room struct {
		Label string `json:"label"`
		Code  string `json:"code" services:"hidden"`
	} `json:"room"`
	Attendees []attendeeIn   `json:"attendees"`
	Backup    *attendeeIn    `json:"backup,omitempty"`
	Rows      [][]attendeeIn `json:"rows"`
	Plain     struct {
		Tags []string `json:"tags"`
	} `json:"plain"`
}

func TestToolCatalogMarksAHiddenFieldInsideAnObjectAndAList(t *testing.T) {
	reg := services.New(func(context.Context, any) (struct{}, error) { return struct{}{}, nil })
	services.MustRegister(reg, services.Spec[struct{}, bookIn, struct{}]{
		Name: "book", Kind: services.Mutation,
		Run: func(services.Ctx[struct{}], bookIn) (struct{}, error) { return struct{}{}, nil },
	})
	body, _ := catalogRows(t, reg.Entries())
	want := `[{"name":"book","summary":"Book","arguments":{` +
		`"attendees":{"items":{"properties":{"token":{"x-hidden":true}}}},` +
		`"backup":{"properties":{"token":{"x-hidden":true}}},` +
		`"room":{"properties":{"code":{"x-hidden":true}}},` +
		`"rows":{"items":{"items":{"properties":{"token":{"x-hidden":true}}}}}}}]`
	if got := strings.TrimSpace(body); got != want {
		t.Errorf("catalog:\n got %s\nwant %s", got, want)
	}
}

func parsedArguments(t *testing.T, schema string) string {
	t.Helper()
	var input jsonschema.Schema
	if err := json.Unmarshal([]byte(schema), &input); err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(projectArguments(&input))
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestToolCatalogKeepsTheBytesOfAFlatSchema(t *testing.T) {
	var input jsonschema.Schema
	if err := json.Unmarshal([]byte(`{"properties":{
		"a":{"title":"Shown","format":"date","x-hidden":true,"oneOf":[{"const":1,"title":"One"},{"const":2}]},
		"b":{"type":"object","properties":{"c":{"type":"string"}}},
		"d":{"type":"array","items":{"type":"string"}}}}`), &input); err != nil {
		t.Fatal(err)
	}
	body, _ := catalogRows(t, []services.Entry{{Name: "flat", Input: &input}})
	want := `[{"name":"flat","summary":"Flat","arguments":{"a":{"title":"Shown","format":"date",` +
		`"oneOf":[{"const":1,"title":"One"},{"const":2}],"x-hidden":true}}}]`
	if got := strings.TrimSpace(body); got != want {
		t.Errorf("catalog:\n got %s\nwant %s", got, want)
	}
}

// Each bound is met from both sides: what it still reads, and what it does not.
func TestProjectArgumentsNested(t *testing.T) {
	nest := func(n int, open, inner, end string) string {
		return strings.Repeat(open, n) + inner + strings.Repeat(end, n)
	}
	const (
		object, date = `{"properties":{"in":`, `{"format":"date"}`
		list         = `{"items":`
		nullable     = `{"anyOf":[{"type":"null"},`
	)
	for name, c := range map[string]struct{ schema, want string }{
		"a third level of fields is read": {
			nest(3, object, date, "}}"),
			`{"in":{"properties":{"in":{"properties":{"in":{"format":"date"}}}}}}`,
		},
		"a fourth level of fields is not": {nest(4, object, date, "}}"), `null`},
		"a third list is read": {
			`{"properties":{"in":` + nest(3, list, date, "}") + `}}`,
			`{"in":{"items":{"items":{"items":{"format":"date"}}}}}`,
		},
		"a fourth list is not": {`{"properties":{"in":` + nest(4, list, date, "}") + `}}`, `null`},
		"an object's fields count their lists afresh": {
			`{"properties":{"in":` + nest(3, list, `{"properties":{"in":`+nest(3, list, date, "}")+`}}`, "}") + `}}`,
			`{"in":{"items":{"items":{"items":{"properties":{"in":{"items":{"items":{"items":{"format":"date"}}}}}}}}}}`,
		},
		"a list stays on its own level": {
			`{"properties":{"in":{"items":` + nest(2, object, date, "}}") + `}}}`,
			`{"in":{"items":{"properties":{"in":{"properties":{"in":{"format":"date"}}}}}}}`,
		},
		"seven hops are followed": {
			`{"properties":{"in":` + nest(7, nullable, date, "]}") + `}}`, `{"in":{"format":"date"}}`,
		},
		"eight hops are not": {`{"properties":{"in":` + nest(8, nullable, date, "]}") + `}}`, `null`},
		"a $ref to a nullable union to a $ref is read through": {
			`{"properties":{"in":{"$ref":"#/$defs/A"}},"$defs":{` +
				`"A":{"anyOf":[{"$ref":"#/$defs/B"},{"type":"null"}]},"B":` + date + `}}`,
			`{"in":{"format":"date"}}`,
		},
		"a $ref to itself says nothing": {
			`{"properties":{"in":{"$ref":"#/$defs/A"}},"$defs":{"A":{"$ref":"#/$defs/A"}}}`, `null`,
		},
		"a union that comes back to itself says nothing": {
			`{"properties":{"in":{"$ref":"#/$defs/A"}},"$defs":{` +
				`"A":{"anyOf":[{"$ref":"#/$defs/A"},{"type":"null"}]}}}`,
			`null`,
		},
		"a list of itself ends at the third": {
			`{"properties":{"in":{"$ref":"#/$defs/A"}},"$defs":{"A":{"format":"x","items":{"$ref":"#/$defs/A"}}}}`,
			`{"in":{"format":"x","items":{"format":"x","items":{"format":"x","items":{"format":"x"}}}}}`,
		},
		"an element keeps a title that a field would drop": {
			`{"properties":{"in":{"title":"In","items":{"title":"In"}}}}`, `{"in":{"items":{"title":"In"}}}`,
		},
		"x-hidden is read beside a $ref, not behind it": {
			`{"properties":{"a":{"$ref":"#/$defs/A"},"b":{"$ref":"#/$defs/B","x-hidden":true}},` +
				`"$defs":{"A":{"x-hidden":true},"B":{}}}`,
			`{"b":{"x-hidden":true}}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := parsedArguments(t, c.schema); got != c.want {
				t.Errorf("got  %s\nwant %s", got, c.want)
			}
		})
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
			got, ok := projectArguments(&jsonschema.Schema{
				Properties: map[string]*jsonschema.Schema{"due_date": c.prop}, Defs: c.defs,
			})["due_date"]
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
	if projectArguments(&jsonschema.Schema{
		Properties: map[string]*jsonschema.Schema{"élan_vital": {Title: "Élan vital"}},
	}) != nil {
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
