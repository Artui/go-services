package services

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

type ticketIn struct {
	Title string `json:"title"`
	Note  string `json:"note" services:"hidden"`
}

func hiddenOf(s *jsonschema.Schema) bool {
	if s == nil {
		return false
	}
	v, ok := s.Extra[HiddenKeyword].(bool)
	return ok && v
}

func TestAHiddenFieldIsMarkedAndStaysInTheSchema(t *testing.T) {
	s, err := reflectSchema(reflect.TypeFor[ticketIn]())
	if err != nil {
		t.Fatal(err)
	}
	if !hiddenOf(s.Properties["note"]) {
		t.Errorf("note carries no %s: %+v", HiddenKeyword, s.Properties["note"])
	}
	if hiddenOf(s.Properties["title"]) {
		t.Error("an untagged field was marked")
	}
	if !slices.Contains(s.Required, "note") {
		t.Errorf("hiding a field changed its required-ness: %v", s.Required)
	}
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"note":{"type":"string","x-hidden":true}`) {
		t.Errorf("the marshalled schema does not carry the mark on the property: %s", raw)
	}
}

func TestAHiddenFieldIsOfferedValidatedAndDecoded(t *testing.T) {
	r := newTestRegistry(t)
	err := Register(r, Spec[testDeps, ticketIn, ticketIn]{
		Name: "file_ticket", Kind: Mutation,
		Run: func(_ Ctx[testDeps], in ticketIn) (ticketIn, error) { return in, nil },
	})
	if err != nil {
		t.Fatalf("refused a hidden field: %v", err)
	}
	entry := r.Entries()[0]
	if !hiddenOf(entry.Input.Properties["note"]) {
		t.Error("Entry.Input lost the mark")
	}
	if _, err := r.Dispatch(context.Background(), nil, "file_ticket", []byte(`{"title":"a"}`)); err == nil {
		t.Error("a hidden required field was not enforced")
	}
	res, err := r.Dispatch(context.Background(), nil, "file_ticket", []byte(`{"title":"a","note":"b"}`))
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	if got := res.Value.(ticketIn); got.Note != "b" {
		t.Errorf("the hidden field was not decoded: %+v", got)
	}
}

func TestHiddenReachesNestedFields(t *testing.T) {
	type line struct {
		SKU    string `json:"sku"`
		Secret string `json:"secret" services:"hidden"`
	}
	type in struct {
		Lines  []line           `json:"lines"`
		ByName map[string]*line `json:"by_name"`
		One    *line            `json:"one"`
	}
	s, err := reflectSchema(reflect.TypeFor[in]())
	if err != nil {
		t.Fatal(err)
	}
	for name, got := range map[string]*jsonschema.Schema{
		"slice": s.Properties["lines"].Items,
		"map":   s.Properties["by_name"].AdditionalProperties,
		"ptr":   s.Properties["one"],
	} {
		if !hiddenOf(got.Properties["secret"]) || hiddenOf(got.Properties["sku"]) {
			t.Errorf("%s: want only secret hidden, got %+v", name, got.Properties)
		}
	}
}

func TestHiddenReachesPromotedFields(t *testing.T) {
	type base struct {
		Token string `json:"token" services:"hidden"`
	}
	type in struct {
		base
		Name string `json:"name"`
	}
	s, err := reflectSchema(reflect.TypeFor[in]())
	if err != nil {
		t.Fatal(err)
	}
	if !hiddenOf(s.Properties["token"]) || hiddenOf(s.Properties["name"]) {
		t.Errorf("want only token hidden, got %+v", s.Properties)
	}
}

type minorUnits int

func (minorUnits) JSONSchema() (*jsonschema.Schema, error) {
	return &jsonschema.Schema{Type: "integer", Extra: map[string]any{RenderKeyword: "money-minor"}}, nil
}

func TestHidingOneFieldOfADeclaredTypeLeavesItsSiblingsAlone(t *testing.T) {
	type in struct {
		Price minorUnits `json:"price"`
		Cost  minorUnits `json:"cost" services:"hidden"`
	}
	for range 2 {
		s, err := reflectSchema(reflect.TypeFor[in]())
		if err != nil {
			t.Fatal(err)
		}
		if !hiddenOf(s.Properties["cost"]) {
			t.Error("cost is not hidden")
		}
		if hiddenOf(s.Properties["price"]) {
			t.Error("hiding cost marked price, through the declaration's shared Extra")
		}
		if s.Properties["cost"].Extra[RenderKeyword] != "money-minor" {
			t.Error("the declaration's own keyword was lost")
		}
	}
	declared, _ := minorUnits(0).JSONSchema()
	if hiddenOf(declared) {
		t.Fatal("unreachable: the declaration builds a fresh schema")
	}
}

type declaredWithTaggedField struct {
	Inner string `json:"inner" services:"hidden"`
}

func (declaredWithTaggedField) JSONSchema() (*jsonschema.Schema, error) {
	return &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{
		"inner": {Type: "string"},
	}}, nil
}

func TestADeclaredTypeIsNotDescendedInto(t *testing.T) {
	type named struct {
		Field declaredWithTaggedField `json:"field"`
	}
	s, err := reflectSchema(reflect.TypeFor[named]())
	if err != nil {
		t.Fatal(err)
	}
	if hiddenOf(s.Properties["field"].Properties["inner"]) {
		t.Error("a tag inside a type that declares its own schema was applied")
	}
}

func TestFieldTagErrors(t *testing.T) {
	t.Run("an unknown option", func(t *testing.T) {
		type in struct {
			Note string `json:"note" services:"hiden"`
		}
		_, err := reflectSchema(reflect.TypeFor[in]())
		if err == nil || !strings.Contains(err.Error(), `unknown option "hiden"`) {
			t.Errorf("want an unknown-option error, got %v", err)
		}
	})

	t.Run("an empty tag", func(t *testing.T) {
		type in struct {
			Note string `json:"note" services:""`
		}
		_, err := reflectSchema(reflect.TypeFor[in]())
		if err == nil || !strings.Contains(err.Error(), `unknown option ""`) {
			t.Errorf("want an unknown-option error, got %v", err)
		}
	})

	t.Run("an omitted field", func(t *testing.T) {
		type in struct {
			Note string `json:"-" services:"hidden"`
		}
		_, err := reflectSchema(reflect.TypeFor[in]())
		if err == nil || !strings.Contains(err.Error(), "no property") {
			t.Errorf("want a no-property error, got %v", err)
		}
	})

	t.Run("an unexported field", func(t *testing.T) {
		type in struct {
			note string `services:"hidden"` //nolint:unused // the tag is the point
		}
		_, err := reflectSchema(reflect.TypeFor[in]())
		if err == nil || !strings.Contains(err.Error(), "no property") {
			t.Errorf("want a no-property error, got %v", err)
		}
	})

	t.Run("nested, through Register", func(t *testing.T) {
		type inner struct {
			X string `json:"x" services:"hidden,loud"`
		}
		type in struct {
			Items []inner `json:"items"`
		}
		r := newTestRegistry(t)
		err := Register(r, Spec[testDeps, in, greetIn]{
			Name: "bad", Kind: Query,
			Run: func(_ Ctx[testDeps], _ in) (greetIn, error) { return greetIn{}, nil },
		})
		if err == nil || !strings.Contains(err.Error(), `unknown option "loud"`) {
			t.Errorf("want the nested refusal at registration, got %v", err)
		}
	})
}

func TestJSONNameFollowsEncodingJSON(t *testing.T) {
	type in struct {
		Plain   string
		Renamed string `json:"renamed,omitempty"`
		Dash    string `json:"-,"` //nolint:staticcheck // a property named "-" is the case under test
		Kept    string `json:",omitempty"`
		Omitted string `json:"-"`
	}
	want := []string{"Plain", "renamed", "-", "Kept", ""}
	typ := reflect.TypeFor[in]()
	for i, w := range want {
		if got := jsonName(typ.Field(i)); got != w {
			t.Errorf("field %d: got %q, want %q", i, got, w)
		}
	}
}
