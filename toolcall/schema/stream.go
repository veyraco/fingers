package schema

import (
	"slices"
	"strings"
)

// Stream reads the arguments of one call while the model writes them, so that a person sees them grow (GR615). It
// serves one task. The zero value is ready to use.
//
// Every piece is read once, and what Append returns never changes afterwards. Text that is not finished shows what is
// there: a string its characters so far, an object its members so far. Broken text is read leniently and never fails;
// only Finish, which reads the whole text again, decides whether the arguments are valid.
//
// A new value copies the objects and arrays that are still open. Each piece earns credit for such copies by its
// length, and while a copy costs more than the credit the last value is returned again. So the work of a stream grows
// with its length and not with its square, and only the view of a very long open list lags a little behind.
type Stream struct {
	text   strings.Builder
	parser partial
	args   *Object
}

// Append reads the next piece and returns the arguments so far. A value that is no object shows as no arguments.
func (s *Stream) Append(piece string) *Object {
	s.text.WriteString(piece)
	s.parser.append(piece)
	return s.Arguments()
}

// Arguments returns the arguments so far.
func (s *Stream) Arguments() *Object {
	v, _ := s.parser.snapshot()
	if o, ok := v.(*Object); ok {
		s.args = o
	} else {
		s.args = NewObject(nil, nil)
	}
	return s.args
}

// Replace takes the complete text of the arguments, which some providers send at the end. It returns what the text
// adds to the pieces so far; when the text does not continue them, it starts over and continued is false.
func (s *Stream) Replace(text string) (added string, continued bool) {
	added, continued = strings.CutPrefix(text, s.text.String())
	if !continued {
		*s = Stream{}
		added = text
	}
	s.text.WriteString(added)
	s.parser.append(added)
	if !continued {
		return "", false
	}
	return added, true
}

// Text returns the pieces so far as one text.
func (s *Stream) Text() string { return s.text.String() }

// Finish reads the complete text with ParseArguments.
func (s *Stream) Finish() (*Object, error) { return ParseArguments([]byte(s.text.String())) }

// The credit for copies that a piece earns, once and for each byte.
const (
	creditPiece = 256
	creditByte  = 8
)

// maxPending is how long a number may be that is shown before it ends.
const maxPending = 64

// What an open object expects next. An array only uses wantValue and wantComma.
const (
	wantName = iota
	wantColon
	wantValue
	wantComma
)

// open is an object or an array whose end has not come. It holds only members that have ended.
type open struct {
	isArray bool
	dropped bool // it stands where no value can stand
	names   []string
	values  []Value
	name    string // of the member that comes next
	want    int
}

// partial is the tolerant parser behind Stream.
type partial struct {
	stack []*open
	// At most one of the string and the word is unfinished.
	inString bool
	isName   bool
	str      *strings.Builder
	escape   string // the part of an escape that has come, with its backslash
	word     []byte // a number or a literal
	dropped  bool   // the unfinished string or word stands where no value can stand

	root    Value
	hasRoot bool
	done    bool // text after the root value is ignored

	cost    int // what a copy of the open objects and arrays costs
	credit  int
	dirty   bool
	shown   Value
	isShown bool
}

func (p *partial) append(piece string) {
	p.credit += creditPiece + creditByte*len(piece)
	for i := 0; i < len(piece) && !p.done; {
		switch {
		case p.inString:
			i = p.readString(piece, i)
		case len(p.word) > 0:
			i = p.readWord(piece, i)
		default:
			p.structure(piece[i])
			i++
		}
	}
}

// snapshot returns the value so far; ok is false before one has begun.
func (p *partial) snapshot() (v Value, ok bool) {
	if p.dirty && p.cost+1 <= p.credit {
		p.credit -= p.cost + 1
		p.dirty = false
		p.shown, p.isShown = p.copy()
	}
	return p.shown, p.isShown
}

// copy builds the value so far from the inside out.
func (p *partial) copy() (Value, bool) {
	v, ok := p.unfinished()
	if len(p.stack) == 0 {
		if p.hasRoot {
			return p.root, true
		}
		return v, ok
	}
	for i := len(p.stack) - 1; i >= 0; i-- {
		o := p.stack[i]
		names, values := slices.Clone(o.names), slices.Clone(o.values)
		if ok {
			names, values = append(names, o.name), append(values, v) // an array has no use for the names
		}
		if o.isArray {
			v = &Array{items: values}
		} else {
			v = NewObject(names, values)
		}
		ok = !o.dropped
	}
	return v, ok
}

// unfinished returns the string, number or literal that has begun.
func (p *partial) unfinished() (Value, bool) {
	switch {
	case p.dropped || p.inString && p.isName:
		return nil, false
	case p.inString:
		return p.str.String(), true
	case len(p.word) == 0 || len(p.word) > maxPending:
		return nil, false
	}
	word := string(p.word)
	for literal, v := range literals {
		if strings.HasPrefix(literal, word) {
			return v, true
		}
	}
	if v, ok := wordValue(word); ok {
		return v, true
	}
	mantissa := strings.TrimRight(word, "+-") // "1e" and "1e+" show as 1
	if n := len(mantissa); n > 0 && len(word)-n <= 1 && (mantissa[n-1] == 'e' || mantissa[n-1] == 'E') {
		return wordValue(mantissa[:n-1])
	}
	return nil, false
}

//fingers:readonly the three literals of JSON
var literals = map[string]Value{"true": true, "false": false, "null": nil}

// wordValue returns the value of a complete number or literal. Every other word is dropped.
func wordValue(word string) (Value, bool) {
	if v, ok := literals[word]; ok {
		return v, true
	}
	if n := numberLength(word); n == 0 || n != len(word) {
		return nil, false
	}
	return parseFloat(word), true
}

func (p *partial) top() *open {
	if len(p.stack) == 0 {
		return nil
	}
	return p.stack[len(p.stack)-1]
}

// takesValue reports whether a value can begin here. A missing colon is forgiven.
func (p *partial) takesValue() bool {
	o := p.top()
	return o == nil && !p.hasRoot || o != nil && (o.isArray || o.want == wantValue || o.want == wantColon)
}

// structure reads one byte outside strings, numbers and literals.
func (p *partial) structure(c byte) {
	o := p.top()
	switch c {
	case ' ', '\t', '\n', '\r':
	case '"':
		p.inString, p.str, p.escape = true, new(strings.Builder), ""
		// A missing comma is forgiven.
		p.isName = o != nil && !o.isArray && (o.want == wantName || o.want == wantComma)
		p.dropped = !p.isName && !p.takesValue()
		p.dirty = p.dirty || !p.isName && !p.dropped
	case '{', '[':
		if len(p.stack) >= maxDepth {
			p.done = true // the complete text will be refused
			return
		}
		next := &open{isArray: c == '[', dropped: !p.takesValue()}
		if next.isArray {
			next.want = wantValue
		}
		p.stack = append(p.stack, next)
		p.cost++
		p.dirty = true
	case '}', ']':
		if o == nil {
			return
		}
		p.stack = p.stack[:len(p.stack)-1]
		p.cost -= len(o.values) + 1
		var v Value = &Array{items: o.values}
		if !o.isArray {
			v = NewObject(o.names, o.values)
		}
		p.end(v, !o.dropped)
	case ':':
		if o != nil && !o.isArray && o.want == wantColon {
			o.want = wantValue
		}
	case ',':
		if o != nil && !o.isArray {
			o.want = wantName
		}
	default:
		p.word = append(p.word[:0], c)
		p.dropped = !p.takesValue()
		p.dirty = p.dirty || !p.dropped
	}
}

// end puts a finished value where it belongs; ok is false for one that is dropped.
func (p *partial) end(v Value, ok bool) {
	p.dirty = true
	o := p.top()
	if o == nil {
		if ok {
			p.root, p.hasRoot = v, true
		}
		p.done = p.hasRoot
		return
	}
	if ok {
		o.values = append(o.values, v)
		p.cost++
	}
	if !o.isArray {
		if ok {
			o.names = append(o.names, o.name)
		}
		o.want = wantComma
	}
}

// readWord reads a number or a literal up to the next delimiter and returns the place of that.
func (p *partial) readWord(piece string, from int) int {
	n := strings.IndexAny(piece[from:], " \t\n\r,:{}[]\"")
	if n < 0 {
		p.word = append(p.word, piece[from:]...)
		p.dirty = p.dirty || !p.dropped
		return len(piece)
	}
	word := string(append(p.word, piece[from:from+n]...))
	p.word = p.word[:0]
	v, ok := wordValue(word)
	p.end(v, ok && !p.dropped)
	return from + n
}

// readString reads up to the end of the string or of the piece and returns the place after what it read.
func (p *partial) readString(piece string, from int) int {
	p.dirty = p.dirty || !p.isName && !p.dropped
	for i := from; i < len(piece); {
		if p.escape != "" {
			if p.continueEscape(piece[i]) {
				i++
			}
			continue
		}
		n := strings.IndexAny(piece[i:], `"\`)
		if n < 0 {
			p.str.WriteString(piece[i:])
			break
		}
		p.str.WriteString(piece[i : i+n])
		i += n + 1
		if piece[i-1] == '\\' {
			p.escape = `\`
			continue
		}
		p.inString = false
		text := joinHalves(p.str.String())
		if p.isName {
			o := p.top()
			o.name, o.want = text, wantColon
		} else {
			p.end(text, !p.dropped)
		}
		return i
	}
	return len(piece)
}

// continueEscape reads one byte of an escape. It returns false when the byte is no part of it: then what looked like
// an escape is text, as Repair has it, and the byte is read again.
func (p *partial) continueEscape(c byte) bool {
	switch {
	case p.escape == `\` && c == 'u':
		p.escape = `\u`
		return true
	case p.escape == `\` && simpleEscape(c) != 0:
		p.str.WriteByte(simpleEscape(c))
	case len(p.escape) > 1 && hexDigit(c) >= 0:
		p.escape += string([]byte{c})
		if len(p.escape) < len(`\u0000`) {
			return true
		}
		p.str.Write(appendUnit(nil, hex4(p.escape[2:])))
	default:
		p.str.WriteString(p.escape)
		p.escape = ""
		return false
	}
	p.escape = ""
	return true
}
