package services

import (
	"fmt"
	"maps"
	"reflect"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
)

// HiddenKeyword marks a property a readable view leaves out while a raw view,
// and the model, still see it.
//
// A field asks for it with the struct tag `services:"hidden"`. The mark is a
// fact about presentation only: the property stays in the schema, keeps its
// required-ness, and is validated and decoded like any other. It is the
// keyword django-spec-agents stamps for `Field(json_schema_extra={"x-hidden":
// True})`, so a client reads one vocabulary off either producer.
const HiddenKeyword = "x-hidden"

// fieldTag is the struct tag the kernel reads beside `json` and `jsonschema`.
//
// It is a tag of its own because `jsonschema` is taken: jsonschema-go reads
// its whole value as the description and refuses one that begins `WORD=`, so
// there is no room in it for an option.
const fieldTag = "services"

// applyFieldTags writes what `services` struct tags declare into the schema
// reflected for t, walking the schema and the type together.
//
// The schema is the walk's guide, not the type: a field with no property (an
// omitted or unexported one) has nothing to mark, so a tag on it is refused
// rather than silently doing nothing. A type that declares its own schema is
// not descended into, for the reason collectSchemaOverrides gives; a struct
// embedding one declares through it too, since the method is promoted.
func applyFieldTags(
	t reflect.Type,
	s *jsonschema.Schema,
	overrides map[reflect.Type]*jsonschema.Schema,
) error {
	for s != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if s == nil || overrides[t] != nil {
		return nil
	}
	switch t.Kind() {
	case reflect.Slice, reflect.Array:
		return applyFieldTags(t.Elem(), s.Items, overrides)
	case reflect.Map:
		return applyFieldTags(t.Elem(), s.AdditionalProperties, overrides)
	case reflect.Struct:
		return applyStructTags(t, s, overrides)
	}
	return nil
}

func applyStructTags(
	t reflect.Type,
	s *jsonschema.Schema,
	overrides map[reflect.Type]*jsonschema.Schema,
) error {
	for _, f := range reflect.VisibleFields(t) {
		prop := s.Properties[jsonName(f)]
		if tag, ok := f.Tag.Lookup(fieldTag); ok {
			if err := applyTag(t, f, tag, prop); err != nil {
				return err
			}
		}
		if err := applyFieldTags(f.Type, prop, overrides); err != nil {
			return err
		}
	}
	return nil
}

func applyTag(t reflect.Type, f reflect.StructField, tag string, prop *jsonschema.Schema) error {
	for option := range strings.SplitSeq(tag, ",") {
		if option != "hidden" {
			return fmt.Errorf("%s.%s: %s tag %q: unknown option %q (the only one is \"hidden\")",
				t, f.Name, fieldTag, tag, option)
		}
	}
	if prop == nil {
		return fmt.Errorf("%s.%s: %s tag %q on a field the schema has no property for "+
			"(unexported, or omitted with json:\"-\")", t, f.Name, fieldTag, tag)
	}
	// A declared schema is cloned per use; copying Extra keeps a write here off
	// every other field of the same type even if a clone ever shares the map.
	extra := maps.Clone(prop.Extra)
	if extra == nil {
		extra = map[string]any{}
	}
	extra[HiddenKeyword] = true
	prop.Extra = extra
	return nil
}

// jsonName is the property name encoding/json, and so jsonschema-go, gives f;
// empty when the field has no property.
func jsonName(f reflect.StructField) string {
	if !f.IsExported() {
		return ""
	}
	tag, ok := f.Tag.Lookup("json")
	if !ok {
		return f.Name
	}
	name, _, found := strings.Cut(tag, ",")
	if name == "-" && !found {
		return ""
	}
	if name == "" {
		return f.Name
	}
	return name
}
