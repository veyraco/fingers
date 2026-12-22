package schema

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/veyraco/fingers/conformance/texts"
)

// Schema is a JSON Schema that is ready to check values (GR615). It never changes, so any number of tasks can use it.
type Schema struct {
	root Value
	// bases holds the base URI of each schema object that lies in a resource with an $id of its own.
	bases map[*Object]string
	// documents and anchors are the targets a reference can name besides a JSON Pointer.
	documents map[string]Value
	anchors   map[string]*Object // "document#name"
}

// Error is one reason why a value does not fit (TS6).
type Error struct {
	Path    string // JSON Pointer to the value that fails; empty for the whole value
	Keyword string // the keyword of the schema that failed
	Message string // in words for the model
}

// Compile reads a schema (GR615). It fails when the text is not JSON or neither an object nor a boolean, and with
// ErrSchemaTooLarge when it is above maxSchemaBytes or would keep more than maxCompileBytes. A reference that names
// nothing is no failure: it refuses only the values at its place, so one broken definition of a tool server does not
// make every call of the tool fail.
func Compile(src []byte) (*Schema, error) {
	if len(src) > maxSchemaBytes {
		return nil, ErrSchemaTooLarge
	}
	root, err := Parse(src)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadSchema, err)
	}
	s := &Schema{
		root: root, bases: map[*Object]string{}, documents: map[string]Value{rootBase: root}, anchors: map[string]*Object{},
	}
	switch root := root.(type) {
	case bool:
	case *Object:
		kept := &budget{used: parsedBytes * len(src), limit: maxCompileBytes}
		if !s.collect(root, rootBase, kept) {
			return nil, ErrSchemaTooLarge
		}
	default:
		return nil, fmt.Errorf("%w: it is neither an object nor a boolean", ErrBadSchema)
	}
	return s, nil
}

// Coerce returns v in the form the schema most likely meant. What cannot be coerced stays as it is; v itself is never
// changed and comes back when there is nothing to do.
func (s *Schema) Coerce(v Value) (Value, error) {
	c := s.checker()
	v = c.coerce(v)
	return v, c.err
}

// Validate returns why v does not fit, one entry for each failing keyword, in the order of the schema and the value;
// none means that it fits.
func (s *Schema) Validate(v Value) ([]Error, error) {
	c := s.checker()
	errs := c.explain(v)
	return errs, c.err
}

// Check coerces v and validates the result: what Schema.Coerce and Schema.Validate do, with the work of both counted
// together (TS6).
func (s *Schema) Check(v Value) (Value, []Error, error) {
	c := s.checker()
	v = c.coerce(v)
	errs := c.explain(v)
	return v, errs, c.err
}

func (s *Schema) checker() *checker { return &checker{s: s, kept: budget{limit: maxCheckBytes}} }

// Message returns the text the model reads when the arguments of a call do not fit (TS6, DV-05): the name of the tool
// and one line for each failing path. The arguments are not repeated.
func Message(tool string, errs []Error) string {
	head, _, _ := strings.Cut(texts.Get("loop/validation_failed.txt"), "{{errors}}")
	line := texts.Get("loop/validation_error_line.txt")
	size := len(head) + len(tool)
	for _, e := range errs {
		size += len(line) + len("root\n") + len(e.Path) + len(e.Message)
	}
	var out strings.Builder
	out.Grow(size)
	out.WriteString(strings.ReplaceAll(head, "{{name}}", tool))
	for i, e := range errs {
		if i > 0 {
			out.WriteByte('\n')
		}
		out.WriteString(strings.NewReplacer("{{path}}", dotted(e.Path), "{{message}}", e.Message).Replace(line))
	}
	return out.String()
}

// dotted turns a JSON Pointer into the path the model sees: "/edits/0/oldText" is edits.0.oldText.
func dotted(pointer string) string {
	if pointer == "" {
		return "root"
	}
	segments := strings.Split(pointer[1:], "/")
	for i := range segments {
		segments[i] = unescapePointer(segments[i])
	}
	return strings.Join(segments, ".")
}

func unescapePointer(segment string) string {
	return strings.ReplaceAll(strings.ReplaceAll(segment, "~1", "/"), "~0", "~")
}

func escapePointer(name string) string {
	return strings.ReplaceAll(strings.ReplaceAll(name, "~", "~0"), "/", "~1")
}

// rootBase is the base URI of a schema without an $id.
const rootBase = "https://json-schema.invalid/root.json"

// The keywords that hold schemas. An $id or an anchor anywhere else, for example inside an enum, names nothing.
//
//fingers:readonly the keywords of JSON Schema that hold one schema
var schemaKeywords = [...]string{
	"additionalProperties", "propertyNames", "contains", "not", "if", "then", "else", "unevaluatedProperties",
	"unevaluatedItems", "additionalItems", "contentSchema", "items",
}

//fingers:readonly the keywords of JSON Schema that hold named schemas
var mapKeywords = [...]string{"properties", "patternProperties", "$defs", "definitions", "dependentSchemas", "dependencies"}

//fingers:readonly the keywords of JSON Schema that hold a list of schemas
var listKeywords = [...]string{"allOf", "anyOf", "oneOf", "prefixItems", "items"}

// collect records the identifiers of a schema and of everything below it. Each one is kept with its full URI, which
// nested identifiers make longer, so their size can grow with the square of the size of the schema. collect returns
// false when they do not fit into kept.
func (s *Schema) collect(node *Object, base string, kept *budget) bool {
	anchor := func(name string) bool {
		if !kept.take(targetBytes + len(base) + len("#") + len(name)) {
			return false
		}
		s.anchors[base+"#"+name] = node
		return true
	}
	if id, ok := stringOf(node, "$id"); ok {
		document, fragment := resolveURI(id, base)
		if !kept.take(targetBytes + len(document)) {
			return false
		}
		base = document
		s.documents[base] = node
		if fragment != "" && !anchor(fragment) {
			return false
		}
	}
	if base != rootBase {
		if !kept.take(baseBytes) {
			return false
		}
		s.bases[node] = base
	}
	for _, keyword := range [...]string{"$anchor", "$dynamicAnchor"} {
		if name, ok := stringOf(node, keyword); ok && !anchor(name) {
			return false
		}
	}
	for _, keyword := range schemaKeywords {
		if child := objectOf(node, keyword); child != nil && !s.collect(child, base, kept) {
			return false
		}
	}
	for _, keyword := range mapKeywords {
		if named := objectOf(node, keyword); named != nil {
			for _, child := range named.values {
				if child, ok := child.(*Object); ok && !s.collect(child, base, kept) {
					return false
				}
			}
		}
	}
	for _, keyword := range listKeywords {
		for _, child := range listOf(node, keyword) {
			if child, ok := child.(*Object); ok && !s.collect(child, base, kept) {
				return false
			}
		}
	}
	return true
}

// resolve returns the schema a reference inside node names. It reads the reference and its base each time, so they count
// by their length.
func (c *checker) resolve(node *Object, ref string) (target Value, ok bool) {
	base := rootBase
	if b, ok := c.s.bases[node]; ok {
		base = b
	}
	if !c.work(textWork(ref) + len(base)/textPiece) {
		return nil, false
	}
	document, fragment := resolveURI(ref, base)
	root, ok := c.s.documents[document]
	if !ok {
		return nil, false
	}
	if fragment == "" {
		return root, true
	}
	if fragment[0] != '/' {
		target, ok := c.s.anchors[document+"#"+fragment]
		return target, ok
	}
	for _, segment := range strings.Split(fragment[1:], "/") {
		segment = unescapePointer(segment)
		switch at := root.(type) {
		case *Object:
			if root, ok = at.Get(segment); !ok {
				return nil, false
			}
		case *Array:
			i, isIndex := arrayIndex(segment)
			if !isIndex || int(i) >= len(at.items) {
				return nil, false
			}
			root = at.items[i]
		default:
			return nil, false
		}
	}
	return root, true
}

// resolveURI resolves a reference against a base and splits the result into the document and the decoded fragment.
func resolveURI(ref, base string) (document, fragment string) {
	if name, ok := strings.CutPrefix(ref, "#"); ok {
		document, fragment = base, name
	} else {
		document, fragment, _ = strings.Cut(ref, "#")
		if b, err := url.Parse(base); err == nil {
			if u, err := b.Parse(document); err == nil {
				document = u.String()
			}
		}
	}
	if decoded, err := url.PathUnescape(fragment); err == nil {
		fragment = decoded
	}
	return document, fragment
}

// objectOf returns the object a keyword holds, or nil.
func objectOf(node *Object, keyword string) *Object {
	v, _ := node.Get(keyword)
	o, _ := v.(*Object)
	return o
}

// listOf returns the elements of the array a keyword holds.
func listOf(node *Object, keyword string) []Value {
	v, _ := node.Get(keyword)
	if a, ok := v.(*Array); ok {
		return a.items
	}
	return nil
}

// isList reports whether a keyword holds an array.
func isList(node *Object, keyword string) bool {
	v, _ := node.Get(keyword)
	_, ok := v.(*Array)
	return ok
}

func stringOf(node *Object, keyword string) (string, bool) {
	v, _ := node.Get(keyword)
	s, ok := v.(string)
	return s, ok
}

func numberAt(node *Object, keyword string) (float64, bool) {
	v, _ := node.Get(keyword)
	f, ok := v.(float64)
	return f, ok
}

// checker is one check of one value. It counts the work and remembers results; it is never shared. Whatever it keeps is
// counted in kept (budget.go).
type checker struct {
	s     *Schema
	steps int
	open  int // the visits that are open inside each other
	kept  budget
	err   error
	// active holds the references being checked. One that comes up again with the same value while it is active would
	// never end; it counts as not passed.
	active map[pair]bool
	passed map[pair]bool // results of references for objects and arrays
	cuts   int           // how often a reference was cut short; a result across a cut is not remembered

	patterns map[string]compiledPattern

	converting map[pair]bool // the pairs being converted through a reference or a wrap
	convertCut int
	converted  map[pair]Value

	explained  map[pair]explanation
	explaining map[pair]bool // the references being explained
}

// pair is a schema node and a value. Two equal scalars are one value, a container is itself.
type pair struct {
	node *Object
	v    Value
}

// compiledPattern is a pattern in the form of Go. re is nil when Go cannot express it or it is too large; such a pattern
// is not checked.
type compiledPattern struct {
	re           *regexp.Regexp
	instructions int
}

// pattern returns the compiled form of a pattern. It has no re either when the check has to end.
func (c *checker) pattern(source string) compiledPattern {
	if !c.work(len(source) / textPiece) { // to find it in the map
		return compiledPattern{}
	}
	if p, ok := c.patterns[source]; ok {
		return p
	}
	text, bytes, instructions, state := readPattern(source)
	if !c.take(patternBytes + bytes) {
		return compiledPattern{}
	}
	p := compiledPattern{instructions: instructions}
	if state == patternOK {
		p.re, _ = regexp.Compile(text) // it was parsed already, and nothing else can fail
	}
	if c.patterns == nil {
		c.patterns = map[string]compiledPattern{}
	}
	c.patterns[source] = p
	return p
}
