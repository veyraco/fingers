package schema

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
)

// corpus reads a file of the conformance corpus.
func corpus[T any](t *testing.T, name string) T {
	t.Helper()
	data, err := os.ReadFile("../../conformance/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var out T
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func parsed(t *testing.T, src []byte) Value {
	t.Helper()
	v, err := Parse(src)
	if err != nil {
		t.Fatalf("%s: %v", src, err)
	}
	return infinite(v)
}

// infinite replaces the marks with which a corpus writes numbers that JSON cannot hold.
func infinite(v Value) Value {
	switch v := v.(type) {
	case string:
		switch v {
		case "<Infinity>":
			return math.Inf(1)
		case "<-Infinity>":
			return math.Inf(-1)
		}
	case *Array:
		items := slices.Clone(v.items)
		for i := range items {
			items[i] = infinite(items[i])
		}
		return &Array{items: items}
	case *Object:
		values := slices.Clone(v.values)
		for i := range values {
			values[i] = infinite(values[i])
		}
		return v.replaced(values)
	}
	return v
}

// same reports whether two values are the same, the order of their members included.
func same(a, b Value) bool {
	c := (&Schema{}).checker()
	x, xok := c.sameText(a)
	y, yok := c.sameText(b)
	return text(a) == text(b) && xok && yok && x == y
}

// text returns v as JSON. A number that is not finite is null.
func text(v Value) string { return (&Schema{}).checker().text(v) }

func compiled(t *testing.T, src []byte) *Schema {
	t.Helper()
	s, err := Compile(src)
	if err != nil {
		t.Fatalf("%s: %v", src, err)
	}
	return s
}

type corpusError struct{ Path, Keyword, Message string }

type coerceCase struct {
	Name    string
	Schema  json.RawMessage
	Value   json.RawMessage
	Coerced json.RawMessage
	Valid   bool
	Errors  []corpusError
}

func checkCoercion(t *testing.T, s *Schema, c coerceCase) {
	t.Helper()
	value := parsed(t, c.Value)
	before := text(value)
	coerced, errs, err := s.Check(value)
	if err != nil {
		t.Errorf("%s %s: %v", c.Name, c.Value, err)
		return
	}
	if want := parsed(t, c.Coerced); !same(coerced, want) {
		t.Errorf("%s: %s became %s, want %s", c.Name, c.Value, text(coerced), text(want))
	}
	if text(value) != before {
		t.Errorf("%s: %s was changed in place to %s", c.Name, before, text(value))
	}
	if (len(errs) == 0) != c.Valid {
		t.Errorf("%s: %s gave the errors %v, valid is %v", c.Name, c.Value, errs, c.Valid)
	}
	if c.Errors != nil && !slices.EqualFunc(errs, c.Errors, func(e Error, want corpusError) bool { return corpusError(e) == want }) {
		t.Errorf("%s: %s gave\n  %v, want\n  %v", c.Name, c.Value, errs, c.Errors)
	}
}

func TestCoercionTable(t *testing.T) {
	for _, c := range corpus[struct{ Cases []coerceCase }](t, "schema/coerce.json").Cases {
		checkCoercion(t, compiled(t, c.Schema), c)
	}
}

func TestCoercionGrid(t *testing.T) {
	tables := corpus[struct {
		Tables []struct {
			Schema json.RawMessage
			Cases  []coerceCase
		}
	}](t, "schema/coerce-grid.json").Tables
	n := 0
	for _, table := range tables {
		s := compiled(t, table.Schema)
		for _, c := range table.Cases {
			c.Name = string(table.Schema)
			checkCoercion(t, s, c)
			n++
		}
	}
	if n < 500 {
		t.Errorf("the grid has only %d cases", n)
	}
}

// The conversion alone has to be TypeBox's: a later pass must not hide a difference.
func TestConversionTable(t *testing.T) {
	for _, c := range corpus[struct {
		Cases []struct {
			Name                     string
			Schema, Value, Converted json.RawMessage
		}
	}](t, "schema/convert.json").Cases {
		s := compiled(t, c.Schema)
		checker := s.checker()
		got := checker.convert(s.root, parsed(t, c.Value))
		if want := parsed(t, c.Converted); checker.err != nil || !same(got, want) {
			t.Errorf("%s: %s with %s became %s, want %s (%v)", c.Name, c.Value, c.Schema, text(got), text(want), checker.err)
		}
	}
}

func TestValidationTable(t *testing.T) {
	for _, c := range corpus[struct {
		Cases []struct {
			Name                      string
			Schema, Arguments, Result json.RawMessage
			Error                     string
			FailingPaths              []string `json:"failing_paths"`
			ArgumentsError            string   `json:"arguments_error"`
		}
	}](t, "schema/validate.json").Cases {
		if c.ArgumentsError != "" {
			continue // the text of package toolcall
		}
		got, errs, err := compiled(t, c.Schema).Check(parsed(t, c.Arguments))
		if err != nil {
			t.Errorf("%s: %v", c.Name, err)
			continue
		}
		if c.Result != nil {
			if len(errs) > 0 || !same(got, parsed(t, c.Result)) {
				t.Errorf("%s: got %s and %v, want %s", c.Name, text(got), errs, c.Result)
			}
			continue
		}
		// DV-05: the same text without the arguments.
		want, _, _ := strings.Cut(c.Error, "\n\nReceived arguments:")
		if message := Message("echo", errs); message != want {
			t.Errorf("%s: got %q, want %q", c.Name, message, want)
		}
		var paths []string
		for _, e := range errs {
			paths = append(paths, dotted(e.Path))
		}
		if !slices.Equal(paths, c.FailingPaths) {
			t.Errorf("%s: failing paths %q, want %q", c.Name, paths, c.FailingPaths)
		}
	}
}

// The largest schema of the corpus is far below the limits of Compile: 300 copies of it fit into one schema.
func TestLargeSchemasCompile(t *testing.T) {
	var largest json.RawMessage
	for _, c := range corpus[struct {
		Vectors []struct {
			Expect struct{ Parameters json.RawMessage }
		}
	}](t, "prompt/tools.json").Vectors {
		var short bytes.Buffer
		if c.Expect.Parameters == nil {
			continue
		}
		if err := json.Compact(&short, c.Expect.Parameters); err != nil {
			t.Fatal(err)
		}
		if short.Len() > len(largest) {
			largest = short.Bytes()
		}
	}
	if len(largest) < 800 {
		t.Fatalf("the largest schema has %d bytes", len(largest))
	}
	var properties, values strings.Builder
	for i := range 300 {
		fmt.Fprintf(&properties, `,"p%d":%s`, i, largest)
		fmt.Fprintf(&values, `,"p%d":{"pattern":7}`, i)
	}
	v, errs, err := compiled(t, []byte(`{"properties":{`+properties.String()[1:]+`}}`)).Check(parsed(t, []byte(`{`+values.String()[1:]+`}`)))
	if err != nil || len(errs) > 0 {
		t.Fatalf("got %v and %v", errs, err)
	}
	if got := strings.Count(text(v), `{"pattern":"7"}`); got != 300 {
		t.Errorf("%d of 300 objects were coerced", got)
	}
}

func TestRepairTable(t *testing.T) {
	for _, c := range corpus[struct {
		Cases []struct{ Input, Output string }
	}](t, "json/repair.json").Cases {
		if got := Repair(c.Input); got != c.Output {
			t.Errorf("%q became %q, want %q", c.Input, got, c.Output)
		}
	}
}

func TestFinalArguments(t *testing.T) {
	for _, c := range corpus[struct {
		Cases []struct {
			Input     string
			Arguments json.RawMessage
			Error     *string
		}
	}](t, "json/arguments-final.json").Cases {
		got, err := ParseArguments([]byte(c.Input))
		if c.Error == nil {
			if err != nil || !same(got, parsed(t, c.Arguments)) {
				t.Errorf("%q: got %v and %v, want %s", c.Input, got, err, c.Arguments)
			}
			continue
		}
		want, _, _ := strings.Cut(*c.Error, "\n\nReceived arguments:")
		switch {
		case err == nil:
			t.Errorf("%q was accepted", c.Input)
		case want != "<JSON error of the engine>" && err.Error() != want:
			t.Errorf("%q: got %q, want %q", c.Input, err, want)
		case strings.HasPrefix(want, "<") && !strings.Contains(err.Error(), "at byte "):
			t.Errorf("%q: %q does not name the place", c.Input, err)
		}
	}
}

type partialCase struct {
	Name, Input string
	Value       json.RawMessage
	NoValue     bool `json:"no_value"`
}

// checkPartial feeds a text at once and byte by byte, which has to show the same value.
func checkPartial(t *testing.T, c partialCase) {
	t.Helper()
	var whole, bytes partial
	whole.append(c.Input)
	for i := range len(c.Input) {
		bytes.append(c.Input[i : i+1])
		bytes.snapshot()
	}
	for _, p := range []*partial{&whole, &bytes} {
		got, ok := p.snapshot()
		if ok == c.NoValue || ok && !same(got, parsed(t, c.Value)) {
			t.Errorf("%s %.80q shows %s (%v), want %s", c.Name, c.Input, text(got), ok, c.Value)
		}
	}
}

func TestIncompleteTexts(t *testing.T) {
	for _, c := range corpus[struct{ Cases []partialCase }](t, "json/incomplete.json").Cases {
		checkPartial(t, c)
	}
}

// The files of JSONTestSuite say with their first letter whether a parser must accept or refuse a text. The tolerant
// parser shows a value for each.
func TestJSONTestSuite(t *testing.T) {
	for _, c := range corpus[struct{ Cases []partialCase }](t, "json/suite.json").Cases {
		checkPartial(t, c)
		v, err := Parse([]byte(c.Input))
		switch c.Name[0] {
		case 'y':
			if err != nil || !same(v, parsed(t, c.Value)) {
				t.Errorf("%s: got %s and %v, want %s", c.Name, text(v), err, c.Value)
			}
		case 'n':
			if err == nil {
				t.Errorf("%s: %.80q was accepted", c.Name, c.Input)
			}
		}
	}
}

func TestStreamedArguments(t *testing.T) {
	for _, c := range corpus[struct {
		Cases []struct {
			Input string
			Steps []struct {
				Characters int
				Arguments  json.RawMessage
			}
			Final struct{ Arguments json.RawMessage }
		}
	}](t, "json/arguments-streamed.json").Cases {
		want := map[int]Value{}
		for _, step := range c.Steps {
			want[step.Characters] = parsed(t, step.Arguments)
		}
		var s Stream
		var shown Value = NewObject(nil, nil)
		for i, r := range []rune(c.Input) {
			got := s.Append(string(r))
			if next, ok := want[i+1]; ok {
				shown = next
			}
			if !same(got, shown) {
				t.Errorf("%q after %d characters shows %s, want %s", c.Input, i+1, text(got), text(shown))
			}
		}
		if got, err := s.Finish(); err != nil || !same(got, parsed(t, c.Final.Arguments)) {
			t.Errorf("%q: got %v and %v at the end, want %s", c.Input, got, err, c.Final.Arguments)
		}
	}
}
