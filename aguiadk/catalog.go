package aguiadk

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	services "github.com/Artui/go-services"
	"github.com/google/jsonschema-go/jsonschema"
)

// catalogEntry is one row of the catalog the web component reads through its
// data-tools-url attribute.
type catalogEntry struct {
	Name        string              `json:"name"`
	Summary     string              `json:"summary"`
	Description string              `json:"description,omitempty"`
	Arguments   map[string]argument `json:"arguments,omitempty"`
}

// argument says how to show one argument of a call, or a field or an element
// inside one, in the keys a tool's input schema itself uses, so a client reads
// one vocabulary off either.
type argument struct {
	Title      string              `json:"title,omitempty"`
	Format     string              `json:"format,omitempty"`
	OneOf      []choice            `json:"oneOf,omitempty"`
	Hidden     bool                `json:"x-hidden,omitempty"`
	Properties map[string]argument `json:"properties,omitempty"`
	Items      *argument           `json:"items,omitempty"`
}

type choice struct {
	Const any     `json:"const"`
	Title *string `json:"title,omitempty"`
}

// How far the projection reads, as django-spec-agents bounds it. The bounds are
// what ends a schema that refers to itself.
const (
	maxLevels = 3 // of fields, the arguments themselves being the first
	maxLists  = 3 // of lists directly inside one another
	maxHops   = 8 // of $refs and nullable unions between a property and its value
)

// ToolCatalog serves the labels of the server's tools, which the browser never
// sees declared, so the web component can name a server call's card.
//
// It answers GET with a JSON array of {name, summary, description?,
// arguments?}; the summary is Metadata["x-summary"] when that is a non-empty
// string, else the name made readable.
//
// arguments maps a property of Entry.Input to what its schema says about
// showing it, as django-spec-agents' build_tool_catalog projects it: a title
// that says more than the property's name, the format, choices as
// oneOf [{const, title}] when some title says more than its value, x-hidden
// (services.HiddenKeyword, which a `services:"hidden"` field carries) so a
// readable tool card leaves the argument out, the same for each field of an
// object under properties, and for a list's elements under items. Fields are
// read three levels deep, the arguments being the first, and lists three deep
// inside one another; a hidden field further down is not marked. A $ref and a
// nullable union are read through. A property with nothing to say at any depth
// is left out, and a row with no such property has no arguments key. The
// model's own schema is untouched.
//
// The projection matches the Python one on what either side emits; it can
// differ only on input neither writes: a list or object const (Go spells it
// [1 2] where Python spells it [1, 2]), a number spelled 1.0 or 1e16, a
// non-ASCII const in a quoted title, and an empty title or format, which Go
// leaves out. Keys come out sorted, not in the schema's order.
//
// It names every operation the agent can run, so mount it behind the same
// authentication as the agent's endpoint.
func ToolCatalog(entries []services.Entry) http.Handler {
	rows := make([]catalogEntry, 0, len(entries))
	for _, e := range entries {
		summary, _ := e.Metadata["x-summary"].(string)
		if strings.TrimSpace(summary) == "" {
			summary = prettify(e.Name)
		}
		rows = append(rows, catalogEntry{
			Name: e.Name, Summary: summary, Description: e.Description,
			Arguments: projectArguments(e.Input),
		})
	}
	// Strings, booleans and const values decoded from JSON, which always encode.
	body, _ := json.Marshal(rows)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	})
}

// prettify turns query_model into "Query model", as django-spec-agents does.
func prettify(name string) string {
	text := strings.Join(strings.FieldsFunc(name, func(r rune) bool {
		return r == '_' || r == '-' || r == ' ' || r == '\t' || r == '\n'
	}), " ")
	if text == "" {
		return ""
	}
	first, size := utf8.DecodeRuneInString(text)
	return string(unicode.ToUpper(first)) + text[size:]
}

func projectArguments(input *jsonschema.Schema) map[string]argument {
	if input == nil {
		return nil
	}
	return projectFields(input, input.Defs, 1)
}

// projectFields projects the properties of an object at level, leaving out one
// with nothing to say.
func projectFields(object *jsonschema.Schema, defs map[string]*jsonschema.Schema, level int) map[string]argument {
	if level > maxLevels {
		return nil
	}
	var out map[string]argument
	for key, prop := range object.Properties {
		arg, ok := project(prop, defs, level, 0,
			prettify(key), pythonTitle(strings.ReplaceAll(key, "_", " ")))
		if !ok {
			continue
		}
		if out == nil {
			out = map[string]argument{}
		}
		out[key] = arg
	}
	return out
}

// project says how to show one property or, with lists above zero, the elements
// of a list that many deep. A title in autoTitles only repeats the property's
// name; an element has no name to repeat.
func project(
	prop *jsonschema.Schema, defs map[string]*jsonschema.Schema, level, lists int, autoTitles ...string,
) (argument, bool) {
	var arg argument
	if prop == nil {
		return arg, false
	}
	if !slices.Contains(autoTitles, prop.Title) {
		arg.Title = prop.Title
	}
	value := valueSchema(prop, defs)
	arg.Format = value.Format
	arg.OneOf = labels(value)
	arg.Hidden = truthy(prop.Extra[services.HiddenKeyword])
	arg.Properties = projectFields(value, defs, level+1)
	if lists < maxLists {
		if items, ok := project(value.Items, defs, level, lists+1); ok {
			arg.Items = &items
		}
	}
	return arg, arg.Title != "" || arg.Format != "" || arg.OneOf != nil || arg.Hidden ||
		arg.Properties != nil || arg.Items != nil
}

// valueSchema is the schema behind each $ref and each nullable union's one
// non-null branch, or an empty one past maxHops of them.
func valueSchema(prop *jsonschema.Schema, defs map[string]*jsonschema.Schema) *jsonschema.Schema {
	for range maxHops {
		if prop.Ref != "" {
			prop = defs[prop.Ref[strings.LastIndex(prop.Ref, "/")+1:]]
			if prop == nil {
				break
			}
			continue
		}
		var branches []*jsonschema.Schema
		for _, b := range prop.AnyOf {
			if b != nil && !isNullType(b) {
				branches = append(branches, b)
			}
		}
		if len(branches) != 1 || branches[0].Const != nil {
			return prop
		}
		prop = branches[0]
	}
	return &jsonschema.Schema{}
}

func isNullType(s *jsonschema.Schema) bool {
	raw, err := json.Marshal(s)
	return err == nil && string(raw) == `{"type":"null"}`
}

// labels are the {const, title} choices, nil unless some title says more than
// its value.
func labels(value *jsonschema.Schema) []choice {
	options := value.OneOf
	if len(options) == 0 {
		options = value.AnyOf
	}
	var choices []choice
	namesMore := false
	for _, o := range options {
		var c choice
		switch {
		case o == nil:
			continue
		case o.Const != nil:
			c.Const = *o.Const
		case o.Type == "null":
			c.Const = nil
		default:
			continue
		}
		if o.Title != "" {
			title := o.Title
			c.Title = &title
			namesMore = namesMore || (title != pythonStr(c.Const) && title != pythonJSON(c.Const))
		}
		choices = append(choices, c)
	}
	if !namesMore {
		return nil
	}
	return choices
}

// pythonStr is Python's str() of a decoded JSON value, which is what a
// redundant label repeats on the producer's side.
func pythonStr(v any) string {
	switch v := v.(type) {
	case nil:
		return "None"
	case bool:
		if v {
			return "True"
		}
		return "False"
	case string:
		return v
	case float64:
		if v == float64(int64(v)) {
			return strconv.FormatInt(int64(v), 10)
		}
		return strconv.FormatFloat(v, 'g', -1, 64)
	}
	return fmt.Sprint(v)
}

// pythonJSON is json.dumps of a decoded JSON value, the other spelling a
// redundant label can take.
func pythonJSON(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return ""
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

// pythonTitle is Python's str.title(), which pydantic uses for a field's
// default title: every letter after a non-letter is upper case, the rest lower.
func pythonTitle(s string) string {
	var b strings.Builder
	prevLetter := false
	for _, r := range s {
		if prevLetter {
			b.WriteRune(unicode.ToLower(r))
		} else {
			b.WriteRune(unicode.ToUpper(r))
		}
		prevLetter = unicode.IsLetter(r)
	}
	return b.String()
}

// truthy is Python's bool() of a decoded JSON value, as the producer tests
// x-hidden.
func truthy(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case float64:
		return v != 0
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	}
	return true
}
