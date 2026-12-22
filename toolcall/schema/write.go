package schema

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/veyraco/fingers/dialect"
)

// ErrInfinite means a number is too large for a double, so that it has no JSON form (DV-21, GR612).
var ErrInfinite = errors.New("a number is outside the range of a double")

// ErrTooLong means the text of a value would be longer than its limit (DV-21, GR612).
var ErrTooLong = errors.New("the text of the value is longer than its limit")

// Append appends v as JSON without white space to dst, with the bytes JSON.stringify writes (GR622). It also returns how
// many JSON values v is made of: every object, array, string, number, true, false and null is one; the names of members
// are none (GR612, DV-21). It fails with ErrTooLong before it has appended more than limit bytes, and with ErrInfinite
// when v holds a number that is not finite. A value has at least one byte, so limit bounds the count and the time too.
func Append(dst []byte, v Value, limit int) (text []byte, values int, err error) {
	w := writer{text: dst, room: limit}
	switch {
	case !w.value(v):
		return nil, 0, ErrTooLong
	case w.infinite:
		return nil, 0, ErrInfinite
	}
	return w.text, w.values, nil
}

// writer is the only way in which this package turns a value into text. A container can stand at many places of a value,
// and the text then holds it once for each, so a small value can have a text without an end. The writer therefore stops
// before the text is longer than its limit, whatever the value is made of. The functions that write return false when
// they have stopped, and the text is not complete then.
type writer struct {
	text     []byte
	room     int  // how many bytes may still be appended
	values   int  // how many values were written
	infinite bool // a number that is not finite was written as null, as JavaScript does
	// compare is set for a text that stands for its value in a comparison: two values share it exactly when they are
	// equal. The members of an object then have the order of their names, an infinite number is no null, and each value
	// counts as a visit of the check.
	compare *checker
}

// raw writes s as it is.
func (w *writer) raw(s string) bool {
	if len(s) > w.room {
		return false
	}
	w.text, w.room = append(w.text, s...), w.room-len(s)
	return true
}

// quoted writes s as a JSON string. Its length is only looked up when the longest form could be too long.
func (w *writer) quoted(s string) bool {
	if w.room < len(`""`)+len(`\u0000`)*len(s) && w.room < quotedLength(s) {
		return false
	}
	before := len(w.text)
	w.text = dialect.AppendJSONString(w.text, s)
	w.room -= len(w.text) - before
	return true
}

// quotedLength returns how many bytes dialect.AppendJSONString writes for s.
func quotedLength(s string) int {
	n := len(`""`)
	for i := 0; i < len(s); {
		switch c := s[i]; {
		case c == '"' || c == '\\' || c == '\b' || c == '\t' || c == '\n' || c == '\f' || c == '\r':
			n, i = n+len(`\n`), i+1
		case c < ' ':
			n, i = n+len(`\u0000`), i+1
		case c < utf8.RuneSelf:
			n, i = n+1, i+1
		default:
			if _, size := utf8.DecodeRuneInString(s[i:]); size > 1 {
				n, i = n+size, i+size
				continue
			}
			high, ok := half(s[i:])
			if !ok {
				n, i = n+utf8.RuneLen(utf8.RuneError), i+1
				continue
			}
			i += 3
			low, _ := half(s[i:])
			if r := utf16.DecodeRune(high, low); r != utf8.RuneError {
				n, i = n+utf8.RuneLen(r), i+3
			} else {
				n += len(`\ud800`)
			}
		}
	}
	return n
}

// value writes v as JSON.
func (w *writer) value(v Value) bool {
	w.values++
	if c := w.compare; c != nil && (!c.step() || !c.read(v)) {
		return false
	}
	switch v := v.(type) {
	case string:
		return w.quoted(v)
	case float64:
		if !isFinite(v) && w.compare == nil {
			w.infinite = true
			return w.raw("null")
		}
	case *Array:
		return w.raw("[") && w.list(v.items) && w.raw("]")
	case *Object:
		return w.raw("{") && w.members(v) && w.raw("}")
	}
	return w.raw(scalarText(v))
}

// list writes values with commas between them.
func (w *writer) list(items []Value) bool {
	for i, item := range items {
		if i > 0 && !w.raw(",") || !w.value(item) {
			return false
		}
	}
	return true
}

func (w *writer) members(o *Object) bool {
	var order []int // nil for the order that the object has
	if w.compare != nil {
		if !w.compare.readNames(o) {
			return false
		}
		order = make([]int, len(o.names))
		for i := range order {
			order[i] = i
		}
		slices.SortFunc(order, func(a, b int) int { return strings.Compare(o.names[a], o.names[b]) })
	}
	for i := range o.names {
		at := i
		if order != nil {
			at = order[i]
		}
		if i > 0 && !w.raw(",") || !w.quoted(o.names[at]) || !w.raw(":") || !w.value(o.values[at]) {
			return false
		}
	}
	return true
}

// scalarText returns null, a boolean or a number as JavaScript's String() does: at most 25 bytes.
func scalarText(v Value) string {
	switch v := v.(type) {
	case bool:
		return strconv.FormatBool(v)
	case float64:
		return formatNumber(v)
	}
	return "null"
}

// message returns the text that write makes for an error. It may take what is left of the budget of the check; when that
// is too small the check has to end.
func (c *checker) message(write func(w *writer) bool) string {
	w := writer{room: c.kept.limit - c.kept.used}
	if !c.written(write(&w)) {
		return ""
	}
	return string(w.text)
}

// text returns v as JSON for a message.
func (c *checker) text(v Value) string {
	return c.message(func(w *writer) bool { return w.value(v) })
}

// sameText returns a text that two values share exactly when they are equal, as long as what is left of the budget. It
// returns false when the check has to end.
func (c *checker) sameText(v Value) (string, bool) {
	w := writer{room: c.kept.limit - c.kept.used, compare: c}
	if !c.written(w.value(v)) {
		return "", false
	}
	return string(w.text), true
}

// written ends the check when a writer has stopped at the budget.
func (c *checker) written(whole bool) bool {
	if !whole && c.err == nil {
		c.err = ErrTooMuchWork
	}
	return c.err == nil
}
