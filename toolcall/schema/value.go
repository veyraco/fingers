package schema

import (
	"errors"
	"math"
	"slices"
	"strconv"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
)

// Value is one JSON value (GR615). It holds nil, bool, float64, string, *Array or *Object, and nothing else. Two
// values that compare equal with == are the same scalar or the same container.
//
// A string can hold half of a surrogate pair as three bytes, the way dialect.AppendJSONString describes it.
type Value = any

// Array is a JSON array (GR615). It never changes once it exists.
type Array struct{ items []Value }

// Items returns the elements. The caller must not change them.
func (a *Array) Items() []Value { return a.items }

// NewArray returns an array over items, which the caller gives away (GR625).
func NewArray(items ...Value) *Array { return &Array{items: items} }

// Object is a JSON object (GR615). It never changes once it exists. Its members have the order JavaScript gives them:
// names that are array indices first, by number, then the others as they were written. Error lines follow that order.
type Object struct {
	names  []string
	values []Value
	index  map[string]int // only for objects with many members
}

// indexFrom is the number of members from which on an object gets an index.
const indexFrom = 12

// NewObject returns an object with the given members (GR625). Of two members with one name the last value counts, at
// the place of the first.
func NewObject(names []string, values []Value) *Object {
	o := &Object{names: names, values: values}
	o.dedupe()
	indices := 0
	for _, name := range o.names {
		if _, ok := arrayIndex(name); ok {
			indices++
		}
	}
	if indices > 0 {
		o.sortIndices()
	}
	if len(o.names) >= indexFrom {
		o.index = make(map[string]int, len(o.names))
		for i, name := range o.names {
			o.index[name] = i
		}
	}
	return o
}

// dedupe keeps the last value of a name that appears more than once.
func (o *Object) dedupe() {
	if len(o.names) < indexFrom {
		for i := 1; i < len(o.names); i++ {
			if j := slices.Index(o.names[:i], o.names[i]); j >= 0 {
				o.values[j] = o.values[i]
				o.names, o.values = slices.Delete(o.names, i, i+1), slices.Delete(o.values, i, i+1)
				i--
			}
		}
		return
	}
	at := make(map[string]int, len(o.names))
	n := 0
	for i, name := range o.names {
		if j, ok := at[name]; ok {
			o.values[j] = o.values[i]
			continue
		}
		at[name] = n
		o.names[n], o.values[n] = name, o.values[i]
		n++
	}
	o.names, o.values = o.names[:n], o.values[:n]
}

// sortIndices puts the names that are array indices first.
func (o *Object) sortIndices() {
	order := make([]int, len(o.names))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		x, xok := arrayIndex(o.names[a])
		y, yok := arrayIndex(o.names[b])
		switch {
		case xok && yok:
			return int(int64(x) - int64(y))
		case xok:
			return -1
		case yok:
			return 1
		}
		return 0
	})
	names, values := make([]string, len(order)), make([]Value, len(order))
	for to, from := range order {
		names[to], values[to] = o.names[from], o.values[from]
	}
	o.names, o.values = names, values
}

// arrayIndex reports whether a name is an array index as ECMAScript defines it: a number below 2^32-1 in its shortest
// form.
func arrayIndex(name string) (uint32, bool) {
	if name == "" || len(name) > 10 || name[0] == '0' && len(name) > 1 {
		return 0, false
	}
	var n uint64
	for i := range len(name) {
		if name[i] < '0' || name[i] > '9' {
			return 0, false
		}
		n = n*10 + uint64(name[i]-'0')
	}
	return uint32(n), n < math.MaxUint32
}

// Len returns the number of members.
func (o *Object) Len() int { return len(o.names) }

// Names returns the names of the members in order. The caller must not change them.
func (o *Object) Names() []string { return o.names }

// At returns the member at a place in the order.
func (o *Object) At(i int) (string, Value) { return o.names[i], o.values[i] }

// find returns the place of a member, or -1.
func (o *Object) find(name string) int {
	if o.index != nil {
		if i, ok := o.index[name]; ok {
			return i
		}
		return -1
	}
	return slices.Index(o.names, name)
}

// Get returns the value of a member and whether there is one.
func (o *Object) Get(name string) (Value, bool) {
	if i := o.find(name); i >= 0 {
		return o.values[i], true
	}
	return nil, false
}

// With returns a copy in which a member has a new value; a new member comes last.
func (o *Object) With(name string, v Value) *Object {
	names, values := slices.Clone(o.names), slices.Clone(o.values)
	if i := o.find(name); i >= 0 {
		values[i] = v
	} else {
		names, values = append(names, name), append(values, v)
	}
	return NewObject(names, values)
}

// Without returns a copy that lacks the named members.
func (o *Object) Without(drop ...string) *Object {
	names, values := make([]string, 0, len(o.names)), make([]Value, 0, len(o.names))
	for i, name := range o.names {
		if !slices.Contains(drop, name) {
			names, values = append(names, name), append(values, o.values[i])
		}
	}
	return NewObject(names, values)
}

// replaced returns a copy with the same names and other values.
func (o *Object) replaced(values []Value) *Object {
	return &Object{names: o.names, values: values, index: o.index}
}

// Count returns how many JSON values v is made of: every object, array, string, number, true, false and null is one;
// the names of members are none (GR612, DV-21).
func Count(v Value) int {
	n := 1
	switch v := v.(type) {
	case *Array:
		for _, item := range v.items {
			n += Count(item)
		}
	case *Object:
		for _, member := range v.values {
			n += Count(member)
		}
	}
	return n
}

// ErrInfinite means a number is too large for a double, so that it has no JSON form (DV-21, GR612).
var ErrInfinite = errors.New("a number is outside the range of a double")

// Append appends v as JSON without white space to dst, with the bytes JSON.stringify writes (GR622). It fails with
// ErrInfinite when v holds a number that is not finite.
func Append(dst []byte, v Value) ([]byte, error) {
	dst, ok := appendValue(dst, v)
	if !ok {
		return nil, ErrInfinite
	}
	return dst, nil
}

// appendValue writes null for a number that is not finite, as JavaScript does, and reports it.
func appendValue(dst []byte, v Value) (_ []byte, finite bool) {
	finite = true
	switch v := v.(type) {
	case bool:
		return strconv.AppendBool(dst, v), true
	case float64:
		if math.IsInf(v, 0) || math.IsNaN(v) {
			return append(dst, "null"...), false
		}
		return append(dst, formatNumber(v)...), true
	case string:
		return dialect.AppendJSONString(dst, v), true
	case *Array:
		dst = append(dst, '[')
		for i, item := range v.items {
			if i > 0 {
				dst = append(dst, ',')
			}
			var ok bool
			dst, ok = appendValue(dst, item)
			finite = finite && ok
		}
		return append(dst, ']'), finite
	case *Object:
		dst = append(dst, '{')
		for i, name := range v.names {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = append(dialect.AppendJSONString(dst, name), ':')
			var ok bool
			dst, ok = appendValue(dst, v.values[i])
			finite = finite && ok
		}
		return append(dst, '}'), finite
	}
	return append(dst, "null"...), true
}

// text returns v as JSON for a message.
func text(v Value) string {
	out, _ := appendValue(nil, v)
	return string(out)
}

// maxSafeInteger is the largest integer up to which a double holds every integer.
const maxSafeInteger = 1<<53 - 1

// formatNumber writes a number the way ECMAScript turns it into a string: "1e+21", "0" for -0.
func formatNumber(f float64) string {
	switch {
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	case f == math.Trunc(f) && math.Abs(f) <= maxSafeInteger:
		return strconv.FormatInt(int64(f), 10)
	}
	// The canonical form of RFC 8785 is defined as this very conversion.
	out, err := core.CanonicalJSON(strconv.AppendFloat(nil, f, 'e', -1, 64))
	if err != nil {
		return "NaN"
	}
	return string(out)
}

// equal compares two values as const, enum and uniqueItems do: the order of members does not count.
func equal(a, b Value) bool {
	if a == b {
		return true
	}
	switch a := a.(type) {
	case *Array:
		b, ok := b.(*Array)
		return ok && slices.EqualFunc(a.items, b.items, equal)
	case *Object:
		b, ok := b.(*Object)
		if !ok || len(a.names) != len(b.names) {
			return false
		}
		for i, name := range a.names {
			other, ok := b.Get(name)
			if !ok || !equal(a.values[i], other) {
				return false
			}
		}
		return true
	}
	return false
}
