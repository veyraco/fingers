package schema

import (
	"errors"
	"fmt"
)

// A schema comes from the owner of a tool and a value from a model, so neither may decide how much time or memory a
// check takes. A check has one count of visits and one count of bytes, and Compile has one count of bytes. Everything
// that a check or a compiled schema keeps is counted there before it is made (GR615). The table in docs/built/FX-17.md
// names each growing field and the charge that bounds it; a new field needs a charge and a row.

// maxSteps is how many visits one check may make: of a schema node, of a member or an item that a keyword walks, of a
// name or a place that is marked, and of an error that is added. Work inside a visit that grows with the schema or the
// value counts as visits in proportion to its length: each element of a list that is compared or looked up is one, a text
// is one for each textPiece, and a text that is matched against a pattern counts with the size of the pattern
// (matchWork). The largest arguments that are allowed (65,536 values) need far fewer against any schema people write; a
// schema built to explode stops here.
const maxSteps = 5_000_000

// What counts as one visit when a check walks something long.
const (
	textPiece    = 1 << 10 // bytes of a text that is compared, converted or looked up
	keywordPiece = 16      // keywords of one schema node; people write fewer, and unknown ones are walked too
)

// maxOpen is how many visits of schema nodes may be open inside each other. References and nested allOf lists can go
// deeper than the value does, and a stack above 512 MiB ends the process. Arguments nested 512 levels deep, the most
// that is allowed, leave 19 schema nodes for each level.
const maxOpen = 10_000

// maxCheckBytes is how many bytes one check may keep. The largest arguments that are allowed, with every value in the
// wrong type and behind a reference, use a quarter of it.
const maxCheckBytes = 64 << 20

// maxSchemaBytes is how long the text of one schema may be. The largest schema under conformance/ has 809 bytes.
const maxSchemaBytes = 256 << 10

// maxCompileBytes is how many bytes one compiled schema may keep.
const maxCompileBytes = 16 << 20

// What counts how much, rounded up. An entry of a map counts with its share of the free places.
const (
	parsedBytes    = 40   // Compile: one byte of the text, once it is parsed; the worst text is a list of empty objects
	targetBytes    = 96   // Compile: one document or anchor, without its text
	baseBytes      = 64   // Compile: the base of one schema object
	levelBytes     = 4096 // one open visit: its part of the stack, and its entries in active, converting and explaining
	resultBytes    = 96   // the result of one reference
	markBytes      = 64   // one name or place that a schema looked at
	valueBytes     = 16   // one value in the copy of a list
	memberBytes    = 96   // one member in a new object: its name, its value and its place in the index
	madeBytes      = 64   // a new scalar with its text, or a new container without its values
	convertedBytes = 144  // the conversion behind one reference, with a new scalar
	droppedBytes   = 32   // the name of one dropped member
	explainedBytes = 160  // the explanation of one reference, without its path and its errors
	errorBytes     = 96   // one entry in a list of errors, without its texts
	seenBytes      = 64   // one item that uniqueItems compares, without its text
)

// ErrTooMuchWork means a check was given up because schema and value together would take too long or too much
// memory (GR615).
var ErrTooMuchWork = errors.New("the arguments take too long to check against the schema of the tool")

// ErrBadSchema means a schema holds something that is no schema at a place the value reached (GR615).
var ErrBadSchema = errors.New("the schema of the tool is malformed")

// ErrSchemaTooLarge means the text of a schema is too long, or its identifiers would take too much memory (GR615). It
// is an ErrBadSchema too.
var ErrSchemaTooLarge = fmt.Errorf("%w: it is too large", ErrBadSchema)

// budget counts the bytes that one check or one compiled schema keeps.
type budget struct{ used, limit int }

// take counts bytes that are about to be kept. It returns false when they do not fit.
func (b *budget) take(bytes int) bool {
	b.used += bytes
	return b.used <= b.limit
}

// take counts bytes that the check is about to keep. It returns false when the check has to end.
func (c *checker) take(bytes int) bool {
	if c.err != nil {
		return false
	}
	if !c.kept.take(bytes) {
		c.err = ErrTooMuchWork
		return false
	}
	return true
}

// giveBack uncounts bytes that the check holds no longer.
func (c *checker) giveBack(bytes int) { c.kept.used -= bytes }

// step counts one visit. It returns false when the check has to end.
func (c *checker) step() bool { return c.work(1) }

// work counts n visits at once.
func (c *checker) work(n int) bool {
	if c.err != nil {
		return false
	}
	if c.steps += n; c.steps > maxSteps {
		c.err = ErrTooMuchWork
		return false
	}
	return true
}

// textWork is how many visits reading a text counts as: one for each KiB, rounded up, and one for an empty text.
func textWork(s string) int { return max(1, (len(s)+textPiece-1)/textPiece) }

// matchWork is how many visits a match of a text against a pattern counts as: Go's time grows with the length of the text
// times the instructions of the pattern. The text counts with one byte more than it has, because Go goes through the start
// of every alternative before the first character, also when there is none.
func matchWork(s string, instructions int) int { return 1 + (len(s)+1)*instructions/textPiece }

// read counts the reading of v when it is a text; no other scalar is long. It returns false when the check has to end.
func (c *checker) read(v Value) bool {
	if s, ok := v.(string); ok {
		return c.work(textWork(s))
	}
	return c.err == nil
}

// readNames counts a walk over the members of o that looks up each name.
func (c *checker) readNames(o *Object) bool {
	n := 0
	for _, name := range o.names {
		n += textWork(name)
	}
	return c.work(n)
}

// enter counts the visit of a schema node that stays open until leave. When it returns false the check has to end, and
// nothing is open.
func (c *checker) enter() bool {
	if !c.step() {
		return false
	}
	if c.open == maxOpen {
		c.err = ErrTooMuchWork
		return false
	}
	if !c.take(levelBytes) {
		return false
	}
	c.open++
	return true
}

func (c *checker) leave() {
	c.open--
	c.giveBack(levelBytes)
}
