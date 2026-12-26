package openairesponses

import (
	"bytes"
	"encoding/json"
	"slices"
)

// The strict form of a schema, as openaichat/tools.go makes it: both formats take the same part of JSON Schema.

// isObject reports whether raw is one JSON object.
func isObject(raw []byte) bool {
	c := cursor{b: raw}
	return c.peek() == '{' && json.Valid(raw)
}

// looseKeywords are the keywords of a schema that the strict form does not have.
//
//fingers:readonly the list of UNSUPPORTED_STRICT_SCHEMA_KEYS in constrained-sampling.ts
var looseKeywords = [...]string{
	"$ref", "$defs", "definitions", "allOf", "oneOf", "patternProperties", "dependentSchemas", "dependencies",
	"unevaluatedProperties", "propertyNames", "contains", "prefixItems", "not", "if", "then", "else",
}

// appendStrict appends the strict form of a schema: every object is closed and names all its properties as required,
// and a property that was optional may be null instead. ok is false when the schema has no such form. raw is valid
// JSON. The keys keep their order; the two that every object needs go to its end when it has none.
//
// Source: makeStrictJsonSchema in packages/ai/src/api/constrained-sampling.ts of PI v1.6.0.
func appendStrict(dst, raw []byte) (out []byte, ok bool) {
	c := cursor{b: raw}
	if c.peek() != '{' {
		return nil, false // true and false are schemas too
	}
	var kind, anyOf, enum, items, properties, required, additional []byte
	for name, value := range members(raw) {
		if slices.Contains(looseKeywords[:], string(name)) {
			return nil, false
		}
		switch string(name) {
		case "type":
			kind = value
		case "anyOf":
			anyOf = value
		case "enum":
			enum = value
		case "items":
			items = value
		case "properties":
			properties = value
		case "required":
			required = value
		case "additionalProperties":
			additional = value
		}
	}
	object := string(kind) == `"object"`
	switch {
	case kind == nil && anyOf == nil && enum == nil,
		anyOf != nil && !hasElements(anyOf),
		items != nil && items[0] == '[',
		properties != nil && (!object || properties[0] != '{'),
		object && additional != nil && string(additional) != "false",
		object && required != nil && !namesOf(required, properties):
		return nil, false
	}

	dst = append(dst, '{')
	first := true
	put := func(name []byte) {
		if !first {
			dst = append(dst, ',')
		}
		first = false
		dst = append(append(append(dst, '"'), name...), `":`...)
	}
	for name, value := range members(raw) {
		put(name)
		switch key := string(name); {
		case key == "anyOf":
			dst, ok = appendStrictUnion(dst, value)
		case key == "items":
			dst, ok = appendStrict(dst, value)
		case key == "properties":
			dst, ok = appendStrictProperties(dst, value, required)
		case key == "required" && object:
			dst, ok = appendNames(dst, properties), true
		case key == "additionalProperties" && object:
			dst, ok = append(dst, "false"...), true
		default:
			dst, ok = appendCompact(dst, value), true
		}
		if !ok {
			return nil, false
		}
	}
	if object && required == nil {
		put([]byte("required"))
		dst = appendNames(dst, properties)
	}
	if object && additional == nil {
		put([]byte("additionalProperties"))
		dst = append(dst, "false"...)
	}
	return append(dst, '}'), true
}

// appendStrictUnion appends the variants of an anyOf. A variant that is an object or an array has no strict form.
func appendStrictUnion(dst, raw []byte) (out []byte, ok bool) {
	dst = append(dst, '[')
	first := true
	for variant := range elements(raw) {
		if structured(variant) {
			return nil, false
		}
		if !first {
			dst = append(dst, ',')
		}
		first = false
		if dst, ok = appendStrict(dst, variant); !ok {
			return nil, false
		}
	}
	return append(dst, ']'), true
}

// appendStrictProperties appends the properties of an object. One that required does not name may be null.
func appendStrictProperties(dst, raw, required []byte) (out []byte, ok bool) {
	dst = append(dst, '{')
	first := true
	for name, value := range members(raw) {
		if !first {
			dst = append(dst, ',')
		}
		first = false
		dst = append(append(append(dst, '"'), name...), `":`...)
		optional := !names(required, name) && !allowsNull(value)
		if optional {
			dst = append(dst, `{"anyOf":[`...)
		}
		if dst, ok = appendStrict(dst, value); !ok {
			return nil, false
		}
		if optional {
			dst = append(dst, `,{"type":"null"}]}`...)
		}
	}
	return append(dst, '}'), true
}

// appendNames appends the names of all properties as an array.
func appendNames(dst, properties []byte) []byte {
	dst = append(dst, '[')
	first := true
	for name := range members(properties) {
		if !first {
			dst = append(dst, ',')
		}
		first = false
		dst = append(append(append(dst, '"'), name...), '"')
	}
	return append(dst, ']')
}

// hasElements reports whether raw is an array that is not empty.
func hasElements(raw []byte) bool {
	c := cursor{b: raw}
	return c.open('[') && c.peek() != ']'
}

// names reports whether the array raw holds the string name, both as they are written.
func names(raw, name []byte) bool {
	for value := range elements(raw) {
		if len(value) == len(name)+2 && value[0] == '"' && bytes.Equal(value[1:len(value)-1], name) {
			return true
		}
	}
	return false
}

// namesOf reports whether required is an array that names properties of the object only.
func namesOf(required, properties []byte) bool {
	if required[0] != '[' {
		return false
	}
	for value := range elements(required) {
		if value[0] != '"' || member(properties, string(value[1:len(value)-1])) == nil {
			return false
		}
	}
	return true
}

// structured reports whether a schema describes an object or an array.
func structured(raw []byte) bool {
	kind := member(raw, "type")
	return string(kind) == `"object"` || string(kind) == `"array"` ||
		names(kind, []byte("object")) || names(kind, []byte("array")) ||
		member(raw, "properties") != nil || member(raw, "items") != nil
}

// allowsNull reports whether a schema takes null.
func allowsNull(raw []byte) bool {
	kind := member(raw, "type")
	if string(kind) == `"null"` || names(kind, []byte("null")) || string(member(raw, "const")) == "null" {
		return true
	}
	for value := range elements(member(raw, "enum")) {
		if string(value) == "null" {
			return true
		}
	}
	for variant := range elements(member(raw, "anyOf")) {
		if allowsNull(variant) {
			return true
		}
	}
	return false
}
