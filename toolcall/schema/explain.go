package schema

import (
	"slices"
	"strconv"
)

// explanation is what a reference had to say about an object or an array at a path.
type explanation struct {
	path string
	errs []Error
}

// explain returns why v does not fit the schema. It walks the schema again and descends only where a value failed.
func (c *checker) explain(v Value) []Error {
	if c.ok(c.s.root, v) || c.err != nil {
		return nil
	}
	w := &walk{c: c}
	w.schema(c.s.root, v, "")
	if len(w.errs) == 0 {
		w.push("", "schema", "invalid")
	}
	return w.errs
}

// walk collects the errors of one value, or of one branch of a union.
type walk struct {
	c    *checker
	errs []Error
}

func (w *walk) push(path, keyword, message string) {
	w.add(Error{Path: path, Keyword: keyword, Message: message})
}

// maxErrors is how many errors one list holds. The value is not explained any further once a list is full.
const maxErrors = 1000

// full reports whether nothing more can be added, also because the check has to end. A loop that makes a path for each
// member or item stops then.
func (w *walk) full() bool { return len(w.errs) >= maxErrors || w.c.err != nil }

// add takes over errors until the list is full. Each one counts as a step and with its bytes, because the errors of a
// reference are copied into every branch that names it, and a message repeats a literal of the schema, which can be
// long. The limit bounds one list, the counts bound all lists of a check together. The texts count twice, for the list
// and for the text that Message joins.
func (w *walk) add(errs ...Error) {
	for _, err := range errs {
		if w.full() || !w.c.step() || !w.c.take(errorBytes+2*(len(err.Path)+len(err.Message))) {
			return
		}
		w.errs = append(w.errs, err)
	}
}

// apart returns the errors of one schema without adding them.
func (w *walk) apart(schema, v Value, path string) []Error {
	branch := &walk{c: w.c}
	branch.schema(schema, v, path)
	return branch.errs
}

// below explains a member or an item. Paths grow with the depth and with the names of the value, and the walk holds one
// for each level it is in, so each counts until the walk is back. What stays of a path counts with its error or its
// explanation. To make a path takes time in proportion to its length.
func (w *walk) below(schema, v Value, path string) {
	if w.full() || !w.c.work(len(path)/textPiece) || !w.c.take(len(path)) {
		return
	}
	w.schema(schema, v, path)
	w.c.giveBack(len(path))
}

func (w *walk) schema(schema, v Value, path string) {
	if w.full() {
		return
	}
	if schema == false {
		w.push(path, "false", "no value is allowed here")
		return
	}
	node, ok := schema.(*Object)
	if !ok {
		w.c.step() // allOf can be a long list of booleans
		return
	}
	if !w.c.enter() {
		return
	}
	defer w.c.leave()
	if w.c.ok(node, v) || w.c.err != nil {
		return
	}
	start := len(w.errs)
	if arg, ok := node.Get("type"); ok && !w.c.hasType(arg, v) {
		w.push(path, "type", "expected "+w.c.typeList(arg)+", got "+typeName(v))
		return
	}
	if isList(node, "enum") {
		if arg, _ := node.Get("enum"); !w.c.keyword(node, "enum", arg, v, nil) {
			w.push(path, "enum", "expected one of "+w.c.listValues(listOf(node, "enum")))
		}
	}
	if literal, ok := node.Get("const"); ok && !w.c.equal(literal, v) {
		w.push(path, "const", "expected "+w.c.text(literal))
	}
	switch v := v.(type) {
	case string:
		w.text(node, v, path)
	case float64:
		w.number(node, v, path)
	case *Object:
		w.object(node, v, path)
	case *Array:
		w.array(node, v, path)
	}
	for _, branch := range listOf(node, "allOf") {
		w.schema(branch, v, path)
	}
	for _, keyword := range [...]string{"anyOf", "oneOf"} {
		if isList(node, keyword) {
			w.union(node, keyword, v, path)
		}
	}
	if not, ok := node.Get("not"); ok && w.c.ok(not, v) {
		w.push(path, "not", "must not match the schema in not")
	}
	if condition, ok := node.Get("if"); ok {
		branch := "else"
		if w.c.ok(condition, v) {
			branch = "then"
		}
		if schema, ok := node.Get(branch); ok {
			w.schema(schema, v, path)
		}
	}
	if ref, ok := stringOf(node, "$ref"); ok {
		w.reference(node, ref, v, path)
	}
	if len(w.errs) == start {
		w.unevaluated(node, v, path)
	}
	if _, ok := stringOf(node, "$dynamicRef"); ok && len(w.errs) == start {
		w.push(path, "$dynamicRef", "does not match the dynamically referenced schema")
	}
}

// reference explains what a $ref names. The errors of an object or an array are kept, because every branch of a
// recursive union would explain the same children again, exponentially in the depth.
func (w *walk) reference(node *Object, ref string, v Value, path string) {
	target, ok := w.c.resolve(node, ref)
	if !ok {
		w.push(path, "$ref", "unresolved reference "+ref)
		return
	}
	schema, ok := target.(*Object)
	if !ok {
		w.schema(target, v, path)
		return
	}
	at := pair{schema, v}
	if !w.c.read(v) || !w.c.work(len(path)/textPiece) {
		return
	}
	if w.c.explaining[at] {
		w.push(path, "$ref", "the reference "+ref+" leads back to itself")
		return
	}
	known, ok := w.c.explained[at]
	if !ok || known.path != path {
		if w.c.explained == nil {
			w.c.explained, w.c.explaining = map[pair]explanation{}, map[pair]bool{}
		}
		w.c.explaining[at] = true
		known = explanation{path: path, errs: w.apart(schema, v, path)}
		delete(w.c.explaining, at)
		switch v.(type) {
		case *Array, *Object:
			if w.c.take(explainedBytes + len(path)) {
				w.c.explained[at] = known
			}
		}
	}
	w.add(known.errs...)
}

func (w *walk) text(node *Object, v, path string) {
	if !w.c.read(v) {
		return
	}
	length := float64(codePoints(v))
	if limit, ok := numberAt(node, "minLength"); ok && length < limit {
		w.push(path, "minLength", "expected at least "+formatNumber(limit)+" characters")
	}
	if limit, ok := numberAt(node, "maxLength"); ok && length > limit {
		w.push(path, "maxLength", "expected at most "+formatNumber(limit)+" characters")
	}
	if source, ok := stringOf(node, "pattern"); ok && !w.c.stringKeyword("pattern", source, v) {
		w.push(path, "pattern", "expected to match "+source)
	}
	if name, ok := stringOf(node, "format"); ok && !w.c.stringKeyword("format", name, v) {
		w.push(path, "format", "expected format "+name)
	}
}

func (w *walk) number(node *Object, v float64, path string) {
	for _, bound := range [...]struct{ keyword, message string }{
		{"minimum", "expected >= "}, {"maximum", "expected <= "}, {"exclusiveMinimum", "expected > "},
		{"exclusiveMaximum", "expected < "}, {"multipleOf", "expected a multiple of "},
	} {
		if limit, ok := numberAt(node, bound.keyword); ok && !numberKeyword(bound.keyword, limit, v) {
			w.push(path, bound.keyword, bound.message+formatNumber(limit))
		}
	}
}

func (w *walk) object(node, v *Object, path string) {
	for _, name := range listOf(node, "required") {
		name, ok := name.(string)
		if w.full() || !w.c.work(textWork(name)) {
			return
		}
		if ok && v.find(name) < 0 {
			w.push(pointer(path, name), "required", "missing")
		}
	}
	properties := objectOf(node, "properties")
	if properties != nil {
		if !w.c.readNames(properties) {
			return
		}
		for i, name := range properties.names {
			if w.full() {
				return
			}
			if member, ok := v.Get(name); ok {
				w.below(properties.values[i], member, pointer(path, name))
			}
		}
	}
	patterns := objectOf(node, "patternProperties")
	additional, hasAdditional := node.Get("additionalProperties")
	propertyNames, hasPropertyNames := node.Get("propertyNames")
	if patterns != nil || hasAdditional || hasPropertyNames {
		if !w.c.readNames(v) {
			return
		}
		for i, name := range v.names {
			if w.full() {
				return
			}
			found, unsure := w.c.matches(patterns, name, func(schema Value) bool {
				w.below(schema, v.values[i], pointer(path, name))
				return !w.full()
			})
			known := found || unsure || properties != nil && properties.find(name) >= 0
			switch {
			case known || !hasAdditional:
			case additional == false:
				w.push(pointer(path, name), "additionalProperties", "unknown field")
			default:
				w.below(additional, v.values[i], pointer(path, name))
			}
			if hasPropertyNames && !w.c.ok(propertyNames, name) {
				w.push(pointer(path, name), "propertyNames", "invalid property name")
			}
		}
	}
	if limit, ok := numberAt(node, "minProperties"); ok && float64(v.Len()) < limit {
		w.push(path, "minProperties", "expected at least "+formatNumber(limit)+" properties")
	}
	if limit, ok := numberAt(node, "maxProperties"); ok && float64(v.Len()) > limit {
		w.push(path, "maxProperties", "expected at most "+formatNumber(limit)+" properties")
	}
	for _, keyword := range [...]string{"dependentRequired", "dependencies", "dependentSchemas"} {
		named := objectOf(node, keyword)
		if named == nil {
			continue
		}
		if !w.c.readNames(named) {
			return
		}
		for i, name := range named.names {
			if v.find(name) < 0 {
				continue
			}
			names, isNames := named.values[i].(*Array)
			if !isNames {
				if keyword != "dependentRequired" {
					w.schema(named.values[i], v, path)
				}
				continue
			}
			for _, other := range names.items {
				other, ok := other.(string)
				if w.full() || !w.c.work(textWork(other)) {
					return
				}
				if ok && keyword != "dependentSchemas" && v.find(other) < 0 {
					w.push(pointer(path, other), "dependentRequired", "required when "+name+" is present")
				}
			}
		}
	}
}

func (w *walk) array(node *Object, v *Array, path string) {
	first, rest, hasRest := itemSchemas(node)
	if len(first) > 0 || hasRest {
		for i, item := range v.items {
			if w.full() {
				return
			}
			if i < len(first) {
				w.below(first[i], item, place(path, i))
			} else if hasRest {
				w.below(rest, item, place(path, i))
			}
		}
	}
	if limit, ok := numberAt(node, "minItems"); ok && float64(len(v.items)) < limit {
		w.push(path, "minItems", "expected at least "+formatNumber(limit)+" items")
	}
	if limit, ok := numberAt(node, "maxItems"); ok && float64(len(v.items)) > limit {
		w.push(path, "maxItems", "expected at most "+formatNumber(limit)+" items")
	}
	if only, _ := node.Get("uniqueItems"); only == true && !w.c.unique(v.items) && w.c.err == nil {
		w.push(path, "uniqueItems", "expected unique items")
	}
	if schema, ok := node.Get("contains"); ok && !w.c.arrayKeyword(node, "contains", schema, v, nil) {
		w.push(path, "contains", containsMessage(containsBounds(node)))
	}
}

func containsMessage(least, most float64) string {
	items := func(n float64) string {
		if n == 1 {
			return formatNumber(n) + " matching item"
		}
		return formatNumber(n) + " matching items"
	}
	switch {
	case most < 0:
		return "expected at least " + items(least)
	case least == 0:
		return "expected at most " + items(most)
	}
	return "expected between " + formatNumber(least) + " and " + formatNumber(most) + " matching items"
}

// union explains the branch the value was most likely meant for: the one its tag selects, else the one that declares
// most of its members, else the one whose first error is deepest.
func (w *walk) union(node *Object, keyword string, v Value, path string) {
	branches := listOf(node, keyword)
	matches := 0
	for _, branch := range branches {
		if w.c.ok(branch, v) {
			matches++
		}
	}
	switch {
	case w.c.err != nil || matches == 1 || matches > 1 && keyword == "anyOf":
		return
	case matches > 1:
		w.push(path, keyword, "matches more than one alternative")
		return
	}
	o, isObject := v.(*Object)
	if isObject {
		if tag, values := w.tagOf(branches); tag != "" {
			given, present := o.Get(tag)
			if i := slices.IndexFunc(values, func(value Value) bool { return w.c.equal(value, given) }); present && i >= 0 {
				w.schema(branches[i], v, path)
			} else {
				w.push(pointer(path, tag), keyword, "expected one of "+w.c.listValues(values))
			}
			return
		}
	}
	var best []Error
	declared := -1
	for _, branch := range branches {
		errs := w.apart(branch, v, path)
		if len(errs) == 0 {
			continue
		}
		n := 0
		if isObject {
			n = w.declared(branch, o)
		}
		if n > declared || n == declared && len(errs[0].Path) > len(best[0].Path) {
			best, declared = errs, n
		}
	}
	if best == nil {
		w.push(path, keyword, "matches no alternative")
		return
	}
	w.add(best...)
}

// target returns the node a branch stands for, through one reference, or nil.
func (w *walk) target(branch Value) *Object {
	node, ok := branch.(*Object)
	if !ok {
		return nil
	}
	if ref, ok := stringOf(node, "$ref"); ok {
		target, _ := w.c.resolve(node, ref)
		node, _ = target.(*Object)
	}
	return node
}

// properties returns the declared properties of a branch, or nil.
func (w *walk) properties(branch Value) *Object {
	if node := w.target(branch); node != nil {
		return objectOf(node, "properties")
	}
	return nil
}

// declared counts the members of o that a branch declares.
func (w *walk) declared(branch Value, o *Object) int {
	properties, n := w.properties(branch), 0
	if properties == nil || !w.c.readNames(o) {
		return 0
	}
	for _, name := range o.names {
		if properties.find(name) >= 0 {
			n++
		}
	}
	return n
}

// tagOf returns the property that has another constant in every branch, and those constants; "" when there is none.
func (w *walk) tagOf(branches []Value) (tag string, values []Value) {
	declared := make([]*Object, len(branches))
	for i, branch := range branches {
		if declared[i] = w.properties(branch); declared[i] == nil {
			return "", nil
		}
	}
	if len(branches) == 0 {
		return "", nil
	}
next:
	for _, name := range declared[0].names {
		values = values[:0]
		for _, properties := range declared {
			if !w.c.work(textWork(name)) {
				return "", nil
			}
			property := objectOf(properties, name)
			if property == nil {
				continue next
			}
			literal, ok := property.Get("const")
			switch literal.(type) {
			case *Array, *Object:
				continue next
			}
			if !ok || w.c.contains(values, literal) {
				continue next
			}
			values = append(values, literal)
		}
		return name, values
	}
	return "", nil
}

func (w *walk) unevaluated(node *Object, v Value, path string) {
	own := &marks{}
	defer func() { w.c.giveBack(own.bytes()) }()
	w.c.keywords(node, v, own)
	if schema, ok := node.Get("unevaluatedProperties"); ok && !own.allNames {
		if o, isObject := v.(*Object); isObject {
			if !w.c.readNames(o) {
				return
			}
			for i, name := range o.names {
				switch {
				case w.full():
					return
				case own.names[name]:
				case schema == false:
					w.push(pointer(path, name), "unevaluatedProperties", "unknown field")
				default:
					w.below(schema, o.values[i], pointer(path, name))
				}
			}
		}
	}
	if schema, ok := node.Get("unevaluatedItems"); ok && !own.allItems {
		if a, isArray := v.(*Array); isArray {
			if !w.c.work(len(a.items)) {
				return
			}
			for i := own.first; i < len(a.items); i++ {
				switch {
				case w.full():
					return
				case own.places[i]:
				case schema == false:
					w.push(place(path, i), "unevaluatedItems", "unexpected item")
				default:
					w.below(schema, a.items[i], place(path, i))
				}
			}
		}
	}
}

// listedValues is how many values of a list a message names, so that a list of thousands stays readable.
const listedValues = 20

// listValues returns the first values of a list as JSON, then how many more there are.
func (c *checker) listValues(values []Value) string {
	return c.message(func(w *writer) bool {
		if len(values) <= listedValues {
			return w.raw("[") && w.list(values) && w.raw("]")
		}
		return w.raw("[") && w.list(values[:listedValues]) &&
			w.raw(", ... and "+strconv.Itoa(len(values)-listedValues)+" more]")
	})
}

// typeList returns the names of a type keyword for a message.
func (c *checker) typeList(arg Value) string {
	names, ok := arg.(*Array)
	if !ok {
		names = NewArray(arg)
	}
	return c.message(func(w *writer) bool {
		for i, name := range names.items {
			if i > 0 && !w.raw(" or ") {
				return false
			}
			if s, ok := name.(string); ok && !w.raw(s) || !ok && !w.value(name) {
				return false
			}
		}
		return true
	})
}

func typeName(v Value) string {
	switch v := v.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case float64:
		switch {
		case !isFinite(v):
			return formatNumber(v)
		case isInteger(v):
			return "integer"
		}
		return "number"
	case *Array:
		return "array"
	}
	return "object"
}

func pointer(path, name string) string { return path + "/" + escapePointer(name) }

func place(path string, i int) string { return path + "/" + strconv.Itoa(i) }
