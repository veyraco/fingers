package schema

import (
	"math"
	"slices"
	"strings"
)

// coerce runs the three passes over a value:
//
//  1. A null in an optional property whose schema refuses null is dropped, as if it had been left out.
//  2. Conversion by the structure of the schema, the rules of TypeBox's Value.Convert: null becomes "null" for a
//     string, "3.5" becomes 3 for an integer, a single value becomes a list of one, and a union takes the first branch
//     whose conversion fits.
//  3. Coercion of single values by type, as Ajv's coerceTypes does it, for what the second pass left: a list of types,
//     or "" for null.
//
// All passes walk the members of an object the same way: properties, patternProperties, and additionalProperties for
// the names neither covers.
func (c *checker) coerce(v Value) Value {
	return c.coerceTypes(c.s.root, c.convert(c.s.root, c.dropNulls(c.s.root, v)))
}

// put sets the value at place i of a copy of from. changed is that copy, or nil before the first change. When the check
// has to end nothing is copied.
func (c *checker) put(changed, from []Value, i int, v Value) []Value {
	bytes := madeBytes
	if changed == nil {
		bytes += madeBytes + valueBytes*len(from)
	}
	if !c.take(bytes) {
		return changed
	}
	if changed == nil {
		changed = slices.Clone(from)
	}
	changed[i] = v
	return changed
}

// members returns o with every member mapped by the schemas that apply to it, one after the other. A schema of
// additionalProperties applies only when it is an object. drop, when it is given, removes a declared member.
func (c *checker) members(node, o *Object, drop func(name string, schema, v Value) bool, change func(schema, v Value) Value) *Object {
	properties := objectOf(node, "properties")
	patterns := objectOf(node, "patternProperties")
	additional := objectOf(node, "additionalProperties")
	if properties == nil && patterns == nil && additional == nil {
		return o
	}
	if !c.readNames(o) {
		return o
	}
	var values []Value
	var dropped []string
	for i, name := range o.names {
		v, covered := o.values[i], false
		if properties != nil {
			if schema, ok := properties.Get(name); ok {
				if drop != nil && drop(name, schema, v) {
					if c.take(droppedBytes) {
						dropped = append(dropped, name)
					}
					continue
				}
				v, covered = change(schema, v), true
			}
		}
		found, unsure := c.matches(patterns, name, func(schema Value) bool {
			v = change(schema, v)
			return true
		})
		if !covered && !found && !unsure && additional != nil {
			v = change(additional, v)
		}
		if v != o.values[i] {
			values = c.put(values, o.values, i, v)
		}
	}
	if values != nil {
		o = o.replaced(values)
	}
	// Without looks for each name in the whole list.
	if dropped != nil && c.take(madeBytes+memberBytes*len(o.names)) && c.work(len(dropped)*len(o.names)) {
		o = o.Without(dropped...)
	}
	return o
}

// items returns a with every item mapped by the schema at its place.
func (c *checker) items(node *Object, a *Array, change func(schema, v Value) Value) *Array {
	first, rest, hasRest := listOf(node, "prefixItems"), Value(nil), false
	if isList(node, "items") {
		first = listOf(node, "items") // additionalItems is not coerced
	} else {
		rest, hasRest = node.Get("items")
	}
	if !c.work(len(a.items)) {
		return a
	}
	var out []Value
	for i, item := range a.items {
		v := item
		if i < len(first) {
			v = change(first[i], item)
		} else if hasRest {
			v = change(rest, item)
		}
		if v != item {
			out = c.put(out, a.items, i, v)
		}
	}
	if out == nil {
		return a
	}
	return &Array{items: out}
}

// dropNulls is the first pass.
func (c *checker) dropNulls(schema, v Value) Value {
	node, ok := schema.(*Object)
	if !ok {
		return v
	}
	switch v := v.(type) {
	case *Array:
		if c.enter() {
			defer c.leave()
			return c.items(node, v, c.dropNulls)
		}
	case *Object:
		if !c.enter() {
			break
		}
		defer c.leave()
		required := listOf(node, "required")
		return c.members(node, v, func(name string, schema, member Value) bool {
			if member != nil || c.contains(required, name) {
				return false
			}
			if property, ok := schema.(*Object); ok {
				if _, isRef := stringOf(property, "$ref"); isRef {
					return false
				}
			}
			return !c.ok(schema, nil) && c.err == nil
		}, c.dropNulls)
	}
	return v
}

// convert is the second pass.
func (c *checker) convert(schema, v Value) Value {
	node, ok := schema.(*Object)
	if !ok {
		c.step() // allOf can be a long list of booleans
		return v
	}
	if !c.enter() {
		return v
	}
	defer c.leave()
	if !c.read(v) {
		return v
	}
	if ref, ok := stringOf(node, "$ref"); ok {
		target, _ := c.resolve(node, ref)
		if target, ok := target.(*Object); ok {
			return c.reenter(target, v, true)
		}
		return v
	}
	if literal, ok := node.Get("const"); ok {
		return convertLiteral(literal, v)
	}
	if isList(node, "enum") {
		return c.convertEnum(node, listOf(node, "enum"), v)
	}
	for _, keyword := range [...]string{"anyOf", "oneOf"} {
		if isList(node, keyword) {
			return c.convertUnion(node, listOf(node, keyword), v)
		}
	}
	if isList(node, "allOf") {
		for _, branch := range listOf(node, "allOf") {
			v = c.convert(branch, v)
		}
		return c.convertMembers(node, v)
	}
	has := func(keyword string) bool { _, ok := node.Get(keyword); return ok }
	kind, isName := stringOf(node, "type")
	if !isName && !has("type") {
		switch {
		case has("properties") || has("patternProperties"):
			kind = "object"
		case has("items") || has("prefixItems"):
			kind = "array"
		}
	}
	switch kind {
	case "string", "number", "boolean", "null":
		if converted, ok := convertScalar(kind, v); ok {
			return converted
		}
	case "integer":
		if converted, ok := convertScalar("number", v); ok {
			return math.Trunc(converted.(float64))
		}
	case "array":
		return c.convertArray(node, v)
	case "object":
		return c.convertObject(node, v)
	}
	return v
}

// reenter converts v by a schema it reaches through a reference or by wrapping v into a list. Only there can a node
// come up again with the same value, and then a recursive schema would convert it without end; the pair that is
// already under way leaves the value as it is. Results are remembered: a recursive union whose branches all convert
// the same children would otherwise convert them once for each branch, exponentially in the depth.
//
// A container stands at one place of the value, so its result does too. Equal scalars are one pair but stand at many
// places, and a scalar only ever becomes lists of one item inside each other. Each use after the first therefore makes
// and counts lists of its own, so that no container stands at two places of the coerced value.
func (c *checker) reenter(node *Object, v Value, remember bool) Value {
	at := pair{node, v}
	if !c.read(v) {
		return v
	}
	if c.converting[at] {
		c.convertCut++
		return v
	}
	if remember {
		if done, ok := c.converted[at]; ok {
			switch v.(type) {
			case *Array, *Object:
				return done
			}
			n, inner := 0, done
			for a, ok := inner.(*Array); ok; a, ok = inner.(*Array) {
				if !c.take(madeBytes + valueBytes) {
					return v
				}
				inner = a.items[0]
				n++
			}
			for range n {
				inner = NewArray(inner)
			}
			return inner
		}
	}
	if c.converting == nil {
		c.converting = map[pair]bool{}
	}
	cuts := c.convertCut
	c.converting[at] = true
	out := c.convert(node, v)
	delete(c.converting, at)
	if remember && c.convertCut == cuts && c.take(convertedBytes) {
		if c.converted == nil {
			c.converted = map[pair]Value{}
		}
		c.converted[at] = out
	}
	return out
}

// convertEnum keeps a member of the list, and otherwise takes the first member the value converts to.
func (c *checker) convertEnum(node *Object, members []Value, v Value) Value {
	if c.contains(members, v) {
		return v
	}
	for _, member := range members {
		if !c.step() || !c.read(v) {
			return v
		}
		if candidate := convertLiteral(member, v); candidate != v && c.ok(node, candidate) {
			return candidate
		}
	}
	return v
}

// convertUnion keeps a value that a branch accepts, and otherwise takes the first conversion by a branch that the
// whole node accepts. Members that the node itself declares are converted into each candidate before it is checked.
func (c *checker) convertUnion(node *Object, branches []Value, v Value) Value {
	for _, branch := range branches {
		if c.ok(branch, v) {
			return c.convertMembers(node, v)
		}
	}
	for _, branch := range branches {
		if candidate := c.convertMembers(node, c.convert(branch, v)); c.ok(node, candidate) {
			return candidate
		}
	}
	return c.convertMembers(node, v)
}

// convertMembers converts the members that a union or an intersection declares beside its branches.
func (c *checker) convertMembers(node *Object, v Value) Value { return c.convertObject(node, v) }

func (c *checker) convertObject(node *Object, v Value) Value {
	if o, ok := v.(*Object); ok {
		return c.members(node, o, nil, c.convert)
	}
	return v
}

func (c *checker) convertArray(node *Object, v Value) Value {
	a, ok := v.(*Array)
	if ok {
		return c.items(node, a, c.convert)
	}
	if isList(node, "items") || isList(node, "prefixItems") {
		return v // a tuple never wraps a single value
	}
	if item := objectOf(node, "items"); item != nil {
		v = c.reenter(item, v, false)
	}
	if !c.take(madeBytes + valueBytes) {
		return v
	}
	return NewArray(v)
}

// convertLiteral returns the literal when v converts to exactly it, else v.
func convertLiteral(literal, v Value) Value {
	kind := ""
	switch literal.(type) {
	case string:
		kind = "string"
	case float64:
		kind = "number"
	case bool:
		kind = "boolean"
	default:
		return v
	}
	if converted, ok := convertScalar(kind, v); ok && converted == literal {
		return converted
	}
	return v
}

// convertScalar turns a scalar into another type by the rules of TypeBox.
func convertScalar(kind string, v Value) (Value, bool) {
	if f, ok := v.(float64); ok && !isFinite(f) {
		return nil, false
	}
	switch v.(type) {
	case *Array, *Object:
		return nil, false
	}
	s, isText := v.(string)
	lower := ""
	if isText && len(s) <= len("undefined") {
		lower = strings.ToLower(s)
	}
	switch kind {
	case "string":
		if isText {
			return s, true
		}
		return scalarText(v), true
	case "number":
		switch v := v.(type) {
		case nil:
			return 0.0, true
		case float64:
			return v, true
		case bool:
			if v {
				return 1.0, true
			}
			return 0.0, true
		}
		if f, ok := numberOf(s); ok {
			return f, true
		}
		switch lower {
		case "false":
			return 0.0, true
		case "true":
			return 1.0, true
		}
		if digits, ok := strings.CutSuffix(s, "n"); ok { // the text of a bigint
			unsigned := strings.TrimPrefix(digits, "-")
			if allDigits(unsigned) && (unsigned == "0" || unsigned[0] != '0') {
				if f := parseFloat(digits); math.Abs(f) <= maxSafeInteger {
					return f, true
				}
			}
		}
	case "boolean":
		switch {
		case v == nil || v == false || v == 0.0 || lower == "false" || isText && s == "0":
			return false, true
		case v == true || v == 1.0 || lower == "true" || isText && s == "1":
			return true, true
		}
	case "null":
		if v == nil || v == false || v == 0.0 || lower == "undefined" || lower == "null" || isText && (s == "" || s == "0") {
			return nil, true
		}
	}
	return nil, false
}

// coerceTypes is the third pass.
func (c *checker) coerceTypes(schema, v Value) Value {
	node, ok := schema.(*Object)
	if !ok {
		c.step() // as in convert
		return v
	}
	if !c.enter() {
		return v
	}
	defer c.leave()
	for _, branch := range listOf(node, "allOf") {
		v = c.coerceTypes(branch, v)
	}
	v = c.coerceUnion(listOf(node, "anyOf"), v)
	v = c.coerceUnion(listOf(node, "oneOf"), v)

	types, ok := node.Get("type")
	if !ok {
		return v
	}
	switch container := v.(type) {
	case *Object:
		if c.hasType(types, v) {
			return c.members(node, container, nil, c.coerceTypes)
		}
	case *Array:
		if c.hasType(types, v) {
			return c.items(node, container, c.coerceTypes)
		}
	default:
		if c.hasType(types, v) || !c.read(v) {
			break
		}
		if name, ok := types.(string); ok {
			return coerceScalar(name, v)
		}
		for _, name := range listOf(node, "type") {
			if !c.step() || !c.read(v) {
				return v
			}
			if name, ok := name.(string); ok {
				if candidate := coerceScalar(name, v); candidate != v {
					return candidate
				}
			}
		}
	}
	return v
}

func (c *checker) coerceUnion(branches []Value, v Value) Value {
	for _, branch := range branches {
		if c.ok(branch, v) {
			return v
		}
	}
	for _, branch := range branches {
		if coerced := c.coerceTypes(branch, v); c.ok(branch, coerced) {
			return coerced
		}
	}
	return v
}

// coerceScalar turns a scalar into another type by the rules of Ajv, or returns it unchanged.
func coerceScalar(kind string, v Value) Value {
	switch kind {
	case "number", "integer":
		switch v := v.(type) {
		case nil:
			return 0.0
		case bool:
			if v {
				return 1.0
			}
			return 0.0
		case string:
			if strings.TrimFunc(v, isSpace) == "" {
				break
			}
			if f, ok := numberOf(v); ok && (kind == "number" || isInteger(f)) {
				return f
			}
		}
	case "boolean":
		switch v {
		case nil, "false", 0.0:
			return false
		case "true", 1.0:
			return true
		}
	case "string":
		switch v.(type) {
		case nil:
			return ""
		case float64, bool:
			return scalarText(v)
		}
	case "null":
		if v == "" || v == 0.0 || v == false {
			return nil
		}
	}
	return v
}
