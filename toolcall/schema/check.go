package schema

import (
	"slices"
	"strings"
)

// marks records what a schema looked at, for unevaluatedProperties and unevaluatedItems.
type marks struct {
	names    map[string]bool
	allNames bool
	first    int // the items before this place
	allItems bool
	places   map[int]bool
}

func (m *marks) name(name string) {
	if m.names == nil {
		m.names = map[string]bool{}
	}
	m.names[name] = true
}

func (m *marks) place(i int) {
	if m.places == nil {
		m.places = map[int]bool{}
	}
	m.places[i] = true
}

func (m *marks) add(o *marks) {
	for name := range o.names {
		m.name(name)
	}
	for i := range o.places {
		m.place(i)
	}
	m.allNames = m.allNames || o.allNames
	m.allItems = m.allItems || o.allItems
	m.first = max(m.first, o.first)
}

// ok reports whether a value fits a schema.
func (c *checker) ok(schema, v Value) bool { return c.fits(schema, v, nil) }

// fits reports whether a value fits a schema. With m it also records what the schema looked at; the record counts only
// when the value fits.
func (c *checker) fits(schema, v Value, m *marks) bool {
	switch schema := schema.(type) {
	case bool:
		return schema
	case *Object:
		if !c.step() {
			return false
		}
		if _, ok := schema.Get("unevaluatedProperties"); !ok {
			if _, ok = schema.Get("unevaluatedItems"); !ok {
				return c.keywords(schema, v, m)
			}
		}
		// The unevaluated keywords see what their own schema looked at, and nothing of its neighbours.
		own := &marks{}
		if !c.keywords(schema, v, own) || !c.unevaluated(schema, v, own) {
			return false
		}
		if m != nil {
			m.add(own)
		}
		return true
	}
	if c.err == nil {
		c.err = ErrBadSchema
	}
	return false
}

// keywords checks every keyword of a schema except the unevaluated ones.
func (c *checker) keywords(node *Object, v Value, m *marks) bool {
	for i, keyword := range node.names {
		if !c.keyword(node, keyword, node.values[i], v, m) {
			return false
		}
	}
	return true
}

// keyword checks one keyword. One that is unknown, or holds a value of a kind it cannot have, asks for nothing.
func (c *checker) keyword(node *Object, keyword string, arg, v Value, m *marks) bool {
	switch keyword {
	case "type":
		return c.hasType(arg, v)
	case "enum":
		values, ok := arg.(*Array)
		return !ok || slices.ContainsFunc(values.items, func(member Value) bool { return equal(member, v) })
	case "const":
		return equal(arg, v)
	case "allOf":
		return c.every(arg, func(branch Value) bool { return c.fits(branch, v, m) })
	case "anyOf", "oneOf":
		if branches, ok := arg.(*Array); ok {
			return c.union(branches.items, v, m, keyword == "oneOf")
		}
	case "not":
		return !c.ok(arg, v) && c.err == nil
	case "if":
		then, hasThen := node.Get("then")
		otherwise, hasElse := node.Get("else")
		if !hasThen && !hasElse && m == nil {
			return true
		}
		var own *marks
		if m != nil {
			own = &marks{}
		}
		if c.fits(arg, v, own) {
			if m != nil {
				m.add(own)
			}
			return !hasThen || c.fits(then, v, m)
		}
		return !hasElse || c.fits(otherwise, v, m)
	case "$ref", "$dynamicRef":
		if ref, ok := arg.(string); ok {
			return c.reference(node, ref, v, m)
		}
	case "minLength", "maxLength", "pattern", "format":
		if s, ok := v.(string); ok {
			return c.stringKeyword(keyword, arg, s)
		}
	case "minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum", "multipleOf":
		f, ok := v.(float64)
		limit, bounded := arg.(float64)
		return !ok || !bounded || numberKeyword(keyword, limit, f)
	case "properties", "patternProperties", "additionalProperties", "propertyNames", "required", "minProperties",
		"maxProperties", "dependentRequired", "dependentSchemas", "dependencies":
		if o, ok := v.(*Object); ok {
			return c.objectKeyword(node, keyword, arg, o, m)
		}
	case "items", "prefixItems", "additionalItems", "minItems", "maxItems", "contains", "uniqueItems":
		if a, ok := v.(*Array); ok {
			return c.arrayKeyword(node, keyword, arg, a, m)
		}
	}
	return true
}

// every reports whether all schemas of a list accept something.
func (c *checker) every(list Value, accept func(Value) bool) bool {
	branches, ok := list.(*Array)
	if !ok {
		return true
	}
	for _, branch := range branches.items {
		if !accept(branch) {
			return false
		}
	}
	return true
}

func (c *checker) union(branches []Value, v Value, m *marks, exactlyOne bool) bool {
	n := 0
	for _, branch := range branches {
		var own *marks
		if m != nil {
			own = &marks{}
		}
		if !c.fits(branch, v, own) {
			continue
		}
		n++
		if m != nil {
			m.add(own) // every branch that fits counts
		} else if !exactlyOne {
			return true
		}
		if exactlyOne && n > 1 {
			return false
		}
	}
	return n > 0
}

// reference checks what a $ref names. A $dynamicRef counts as a $ref.
func (c *checker) reference(node *Object, ref string, v Value, m *marks) bool {
	target, ok := c.s.resolve(node, ref)
	if !ok {
		return false
	}
	schema, ok := target.(*Object)
	if !ok {
		return c.fits(target, v, m)
	}
	at := pair{schema, v}
	if c.active[at] {
		c.cuts++
		return false
	}
	container := false
	switch v.(type) {
	case *Array, *Object:
		container = m == nil
	}
	if container {
		if passed, known := c.passed[at]; known {
			return passed
		}
	}
	if c.active == nil {
		c.active, c.passed = map[pair]bool{}, map[pair]bool{}
	}
	cuts := c.cuts
	c.active[at] = true
	passed := c.fits(schema, v, m)
	delete(c.active, at)
	if container && c.cuts == cuts && c.err == nil {
		c.passed[at] = passed
	}
	return passed
}

// hasType reports whether v has one of the types a type keyword names.
func (c *checker) hasType(arg, v Value) bool {
	switch arg := arg.(type) {
	case string:
		return isType(arg, v)
	case *Array:
		return slices.ContainsFunc(arg.items, func(name Value) bool {
			s, ok := name.(string)
			return ok && isType(s, v)
		})
	}
	return false
}

func isType(name string, v Value) bool {
	switch v := v.(type) {
	case nil:
		return name == "null"
	case bool:
		return name == "boolean"
	case float64:
		return name == "number" && isFinite(v) || name == "integer" && isInteger(v)
	case string:
		return name == "string"
	case *Array:
		return name == "array"
	case *Object:
		return name == "object"
	}
	return false
}

// codePoints counts the characters of s as JSON Schema does. Half of a surrogate pair is one.
func codePoints(s string) int {
	n := 0
	for i := 0; i < len(s); n++ {
		if _, ok := half(s[i:]); ok {
			i += 3
			continue
		}
		for i++; i < len(s) && s[i]&0xC0 == 0x80; i++ {
		}
	}
	return n
}

func (c *checker) stringKeyword(keyword string, arg Value, s string) bool {
	switch arg := arg.(type) {
	case float64:
		switch keyword {
		case "minLength":
			return float64(codePoints(s)) >= arg
		case "maxLength":
			return float64(len(s)) <= arg || float64(codePoints(s)) <= arg
		}
	case string:
		switch keyword {
		case "pattern":
			re := c.pattern(arg)
			return re == nil || re.MatchString(s)
		case "format":
			return hasFormat(arg, s)
		}
	}
	return true
}

func numberKeyword(keyword string, limit, f float64) bool {
	switch keyword {
	case "minimum":
		return f >= limit
	case "maximum":
		return f <= limit
	case "exclusiveMinimum":
		return f > limit
	case "exclusiveMaximum":
		return f < limit
	}
	return isMultiple(f, limit)
}

// matches returns the schemas of patternProperties that apply to a name, and whether a pattern stands there that Go
// cannot express: the name may then be meant by it, so it does not count as unknown.
func (c *checker) matches(patterns *Object, name string) (schemas []Value, unsure bool) {
	if patterns == nil {
		return nil, false
	}
	for i, source := range patterns.names {
		switch re := c.pattern(source); {
		case re == nil:
			unsure = true
		case re.MatchString(name):
			schemas = append(schemas, patterns.values[i])
		}
	}
	return schemas, unsure
}

// undeclared reports whether neither properties nor patternProperties of a node name a member.
func (c *checker) undeclared(node *Object, name string) bool {
	if properties := objectOf(node, "properties"); properties != nil && properties.find(name) >= 0 {
		return false
	}
	schemas, unsure := c.matches(objectOf(node, "patternProperties"), name)
	return len(schemas) == 0 && !unsure
}

func (c *checker) objectKeyword(node *Object, keyword string, arg Value, o *Object, m *marks) bool {
	named, _ := arg.(*Object)
	switch keyword {
	case "properties":
		if named == nil {
			return true
		}
		for i, name := range named.names {
			if member, ok := o.Get(name); ok {
				if !c.ok(named.values[i], member) {
					return false
				}
				if m != nil {
					m.name(name)
				}
			}
		}
	case "patternProperties":
		for i, name := range o.names {
			schemas, _ := c.matches(named, name)
			for _, schema := range schemas {
				if !c.ok(schema, o.values[i]) {
					return false
				}
				if m != nil {
					m.name(name)
				}
			}
		}
	case "additionalProperties":
		if arg == true && m == nil {
			return true
		}
		for i, name := range o.names {
			if c.undeclared(node, name) {
				if !c.ok(arg, o.values[i]) {
					return false
				}
				if m != nil {
					m.name(name)
				}
			}
		}
	case "propertyNames":
		for _, name := range o.names {
			if !c.ok(arg, name) {
				return false
			}
		}
	case "required":
		return hasNames(o, arg)
	case "minProperties":
		limit, ok := arg.(float64)
		return !ok || float64(o.Len()) >= limit
	case "maxProperties":
		limit, ok := arg.(float64)
		return !ok || float64(o.Len()) <= limit
	default: // dependentRequired, dependentSchemas, dependencies
		if named == nil {
			return true
		}
		for i, name := range named.names {
			if o.find(name) < 0 {
				continue
			}
			if _, isNames := named.values[i].(*Array); isNames && keyword != "dependentSchemas" {
				if !hasNames(o, named.values[i]) {
					return false
				}
			} else if keyword != "dependentRequired" && !c.fits(named.values[i], o, m) {
				return false
			}
		}
	}
	return true
}

// hasNames reports whether an object has every member a list names.
func hasNames(o *Object, list Value) bool {
	names, ok := list.(*Array)
	if !ok {
		return true
	}
	for _, name := range names.items {
		if s, ok := name.(string); ok && o.find(s) < 0 {
			return false
		}
	}
	return true
}

// itemSchemas returns the schemas of the first items of an array and the one of those after them; hasRest is false
// when nothing is said about those.
func itemSchemas(node *Object) (first []Value, rest Value, hasRest bool) {
	if isList(node, "items") {
		rest, hasRest = node.Get("additionalItems")
		return listOf(node, "items"), rest, hasRest
	}
	rest, hasRest = node.Get("items")
	return listOf(node, "prefixItems"), rest, hasRest
}

func (c *checker) arrayKeyword(node *Object, keyword string, arg Value, a *Array, m *marks) bool {
	limit, isNumber := arg.(float64)
	switch keyword {
	case "items", "prefixItems":
		if _, ok := node.Get("items"); ok && keyword == "prefixItems" {
			return true // checked with items
		}
		first, rest, hasRest := itemSchemas(node)
		for i, item := range a.items {
			switch {
			case i < len(first):
				if !c.ok(first[i], item) {
					return false
				}
			case hasRest && !c.ok(rest, item):
				return false
			}
		}
		if m != nil {
			m.first = max(m.first, min(len(first), len(a.items)))
			m.allItems = m.allItems || hasRest
		}
	case "minItems":
		return !isNumber || float64(len(a.items)) >= limit
	case "maxItems":
		return !isNumber || float64(len(a.items)) <= limit
	case "uniqueItems":
		return arg != true || unique(a.items)
	case "contains":
		n := 0
		for i, item := range a.items {
			if c.ok(arg, item) {
				n++
				if m != nil {
					m.place(i)
				}
			}
		}
		least, most := containsBounds(node)
		return float64(n) >= least && (most < 0 || float64(n) <= most)
	}
	return true
}

// containsBounds returns how many items must match contains, and how many may; -1 is no upper limit.
func containsBounds(node *Object) (least, most float64) {
	least, most = 1, -1
	if f, ok := numberAt(node, "minContains"); ok {
		least = f
	}
	if f, ok := numberAt(node, "maxContains"); ok {
		most = max(f, 0)
	}
	return least, most
}

// unique reports whether no two items are equal. Long lists are compared by their text, so that the time does not grow
// with the square of the length.
func unique(items []Value) bool {
	if len(items) <= 16 {
		for i := range items {
			for j := range i {
				if equal(items[i], items[j]) {
					return false
				}
			}
		}
		return true
	}
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		key := string(appendSorted(nil, item))
		if seen[key] {
			return false
		}
		seen[key] = true
	}
	return true
}

// appendSorted appends a text that two values share exactly when they are equal.
func appendSorted(dst []byte, v Value) []byte {
	switch v := v.(type) {
	case *Array:
		dst = append(dst, '[')
		for _, item := range v.items {
			dst = append(appendSorted(dst, item), ',')
		}
		return append(dst, ']')
	case *Object:
		order := make([]int, len(v.names))
		for i := range order {
			order[i] = i
		}
		slices.SortFunc(order, func(a, b int) int { return strings.Compare(v.names[a], v.names[b]) })
		dst = append(dst, '{')
		for _, i := range order {
			dst, _ = appendValue(dst, v.names[i])
			dst = append(appendSorted(append(dst, ':'), v.values[i]), ',')
		}
		return append(dst, '}')
	case float64:
		return append(dst, formatNumber(v)...) // an infinite number is no null
	}
	dst, _ = appendValue(dst, v)
	return dst
}

// unevaluated checks unevaluatedProperties and unevaluatedItems of a node against what its other keywords looked at.
func (c *checker) unevaluated(node *Object, v Value, own *marks) bool {
	if schema, ok := node.Get("unevaluatedProperties"); ok && !own.allNames {
		if o, isObject := v.(*Object); isObject {
			for i, name := range o.names {
				if !own.names[name] && !c.ok(schema, o.values[i]) {
					return false
				}
			}
			own.allNames = true
		}
	}
	if schema, ok := node.Get("unevaluatedItems"); ok && !own.allItems {
		if a, isArray := v.(*Array); isArray {
			for i := own.first; i < len(a.items); i++ {
				if !own.places[i] && !c.ok(schema, a.items[i]) {
					return false
				}
			}
			own.allItems = true
		}
	}
	return true
}
