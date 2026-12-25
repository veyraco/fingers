package anthropic

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/texts"
)

// appendTools appends the tools section, or nothing when there is no tool. mark goes to the last tool that is not
// deferred: the provider refuses one on a deferred tool. The tools keep their order.
func appendTools(dst []byte, tools []dialect.ToolDef, s dialect.Switches, mark string) ([]byte, error) {
	if len(tools) == 0 {
		return dst, nil
	}
	last := len(tools) - 1
	for last > 0 && tools[last].Deferred {
		last--
	}
	dst = append(dst, '[')
	for i, t := range tools {
		if i > 0 {
			dst = append(dst, ',')
		}
		var err error
		if dst, err = appendDefinition(dst, t, s.EagerToolInput, s.StrictTools && t.Strict); err != nil {
			return nil, err
		}
		if t.Deferred {
			dst = append(dst, `,"defer_loading":true`...)
		}
		if i == last {
			dst = append(dst, mark...)
		}
		dst = append(dst, '}')
	}
	if s.SystemInMessages && s.ToolsInMessages {
		dst = append(dst, `,{"name":`...)
		dst = dialect.AppendJSONString(dst, texts.Get("deferred_placeholder_name.txt"))
		dst = append(dst, `,"description":`...)
		dst = dialect.AppendJSONString(dst, texts.Get("deferred_placeholder_description.txt"))
		dst = append(dst, `,"input_schema":{"type":"object","properties":{},"required":[]},"defer_loading":true}`...)
	}
	return append(dst, ']'), nil
}

// appendDefinition appends one tool without its closing bracket. eager asks the provider to stream the arguments before
// it has checked them. strict asks it to hold the model to the schema; a schema that has no strict form is sent as it is
// and without that wish, as in the legacy code.
func appendDefinition(dst []byte, t dialect.ToolDef, eager, strict bool) ([]byte, error) {
	if t.Name == "" {
		return nil, fmt.Errorf("%w: a tool has no name", ErrRequest)
	}
	var packed bytes.Buffer
	if err := json.Compact(&packed, t.Schema); err != nil || packed.Bytes()[0] != '{' {
		return nil, fmt.Errorf("%w: the schema of tool %q is not a JSON object", ErrRequest, t.Name)
	}
	schema := packed.Bytes()

	dst = append(dst, `{"name":`...)
	dst = dialect.AppendJSONString(dst, t.Name)
	dst = append(dst, `,"description":`...)
	dst = appendString(dst, dialect.StripLoneSurrogates([]byte(t.Description)))
	if eager {
		dst = append(dst, `,"eager_input_streaming":true`...)
	}
	if strict && string(member(schema, "type")) == `"object"` {
		if strictSchema, ok := appendStrict(nil, schema); ok {
			dst = append(dst, `,"strict":true,"input_schema":`...)
			return append(dst, strictSchema...), nil
		}
	}
	dst = append(dst, `,"input_schema":`...)
	return appendInputSchema(dst, schema), nil
}

// appendInputSchema appends a schema that is not strict. Of the keywords at its root only those go along that the
// provider takes there: it refuses a request with anyOf, oneOf or allOf at the root of a schema.
func appendInputSchema(dst, schema []byte) []byte {
	dst = append(dst, `{"type":"object"`...)
	for _, name := range [...]string{"properties", "required", "additionalProperties", "$defs", "definitions"} {
		value := member(schema, name)
		switch {
		case value != nil:
		case name == "properties":
			value = []byte("{}")
		case name == "required":
			value = []byte("[]")
		default:
			continue
		}
		dst = append(dst, `,"`+name+`":`...)
		dst = append(dst, value...)
	}
	return append(dst, '}')
}

// hasStrictForm reports whether the strict mode of the provider takes a keyword with this value.
//
// Source: UNSUPPORTED_STRICT_SCHEMA_KEYS in packages/ai/src/api/constrained-sampling.ts of PI v1.6.0 and
// isAnthropicStrictUnsupportedKeyword in anthropic-messages.ts beside it.
func hasStrictForm(name, value string) bool {
	switch name {
	case "$ref", "$defs", "definitions", "allOf", "oneOf", "patternProperties", "dependentSchemas", "dependencies",
		"unevaluatedProperties", "propertyNames", "contains", "prefixItems", "not", "if", "then", "else",
		"minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum", "multipleOf", "maxItems", "uniqueItems",
		"minContains", "maxContains", "minProperties", "maxProperties":
		return false
	case "minItems":
		return value == "0" || value == "1"
	case "format":
		switch value {
		case `"date-time"`, `"time"`, `"date"`, `"duration"`, `"email"`, `"hostname"`, `"uri"`, `"ipv4"`, `"ipv6"`, `"uuid"`:
			return true
		}
		return false
	}
	return true
}

// appendStrict appends the strict form of a schema: every object is closed and names all its properties as required, and
// a property that was optional may be null instead. ok is false when the schema has no such form. raw is JSON without
// spaces. The keys keep their order; those that every object needs go to its end when it has none.
//
// Source: makeStrictJsonSchema in packages/ai/src/api/constrained-sampling.ts of PI v1.6.0.
func appendStrict(dst, raw []byte) (out []byte, ok bool) {
	if raw[0] != '{' {
		return nil, false // true and false are schemas too
	}
	var kind, anyOf, enum, properties, required, additional []byte
	o := members(raw)
	for name, value, ok := o.next(); ok; name, value, ok = o.next() {
		if !hasStrictForm(string(name), string(value)) {
			return nil, false
		}
		switch string(name) {
		case "type":
			kind = value
		case "anyOf":
			anyOf = value
		case "enum":
			enum = value
		case "properties":
			properties = value
		case "required":
			required = value
		case "additionalProperties":
			additional = value
		}
	}
	isObject := string(kind) == `"object"`
	switch {
	case kind == nil && anyOf == nil && enum == nil,
		properties != nil && (!isObject || properties[0] != '{'),
		isObject && additional != nil && string(additional) != "false",
		isObject && required != nil && !namesOf(required, properties):
		return nil, false
	}

	dst = append(dst, '{')
	comma := false
	put := func(name string) {
		if comma {
			dst = append(dst, ',')
		}
		comma = true
		dst = append(dst, `"`+name+`":`...)
	}
	o = members(raw)
	for name, value, more := o.next(); more; name, value, more = o.next() {
		put(string(name))
		switch key := string(name); {
		case key == "anyOf":
			dst, ok = appendStrictUnion(dst, value)
		case key == "items":
			dst, ok = appendStrict(dst, value)
		case key == "properties":
			dst, ok = appendStrictProperties(dst, value, required)
		case key == "required" && isObject:
			dst, ok = appendNames(dst, properties), true
		default:
			dst, ok = append(dst, value...), true
		}
		if !ok {
			return nil, false
		}
	}
	if isObject && required == nil {
		put("required")
		dst = appendNames(dst, properties)
	}
	if isObject && additional == nil {
		put("additionalProperties")
		dst = append(dst, "false"...)
	}
	if isObject && properties == nil {
		put("properties")
		dst = append(dst, "{}"...)
	}
	return append(dst, '}'), true
}

// appendStrictUnion appends the variants of an anyOf. A variant that is an object or an array has no strict form.
func appendStrictUnion(dst, raw []byte) (out []byte, ok bool) {
	variants, _ := elements(raw)
	if len(variants) == 0 {
		return nil, false
	}
	for i, variant := range variants {
		if isStructured(variant) {
			return nil, false
		}
		dst = append(dst, "[,"[min(i, 1)])
		if dst, ok = appendStrict(dst, variant); !ok {
			return nil, false
		}
	}
	return append(dst, ']'), true
}

// appendStrictProperties appends the properties of an object. One that required does not name may be null.
func appendStrictProperties(dst, raw, required []byte) (out []byte, ok bool) {
	dst = append(dst, '{')
	comma := ""
	o := members(raw)
	for name, value, more := o.next(); more; name, value, more = o.next() {
		dst = append(dst, comma+`"`...)
		comma = ","
		dst = append(append(dst, name...), `":`...)
		optional := !hasName(required, name) && !takesNull(value)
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
	comma := ""
	o := members(properties)
	for name, _, ok := o.next(); ok; name, _, ok = o.next() {
		dst = append(dst, comma+`"`...)
		comma = ","
		dst = append(append(dst, name...), '"')
	}
	return append(dst, ']')
}

// hasName reports whether the array raw holds the string name, both as they are written.
func hasName(raw, name []byte) bool {
	list, _ := elements(raw)
	return slices.ContainsFunc(list, func(value []byte) bool {
		text, ok := inside(value)
		return ok && bytes.Equal(text, name)
	})
}

// namesOf reports whether required is an array that names properties of the object only.
func namesOf(required, properties []byte) bool {
	list, ok := elements(required)
	return ok && !slices.ContainsFunc(list, func(value []byte) bool {
		text, isText := inside(value)
		return !isText || member(properties, string(text)) == nil
	})
}

// isStructured reports whether a schema describes an object or an array.
func isStructured(raw []byte) bool {
	kind := member(raw, "type")
	return string(kind) == `"object"` || string(kind) == `"array"` ||
		hasName(kind, []byte("object")) || hasName(kind, []byte("array")) ||
		member(raw, "properties") != nil || member(raw, "items") != nil
}

// takesNull reports whether a schema allows null.
func takesNull(raw []byte) bool {
	kind := member(raw, "type")
	if string(kind) == `"null"` || hasName(kind, []byte("null")) || string(member(raw, "const")) == "null" {
		return true
	}
	enum, _ := elements(member(raw, "enum"))
	anyOf, _ := elements(member(raw, "anyOf"))
	return slices.ContainsFunc(enum, func(value []byte) bool { return string(value) == "null" }) ||
		slices.ContainsFunc(anyOf, takesNull)
}
