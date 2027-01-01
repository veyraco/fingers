package port

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestRunSettingsCheck(t *testing.T) {
	form := json.RawMessage(`{"type":"object"}`)
	for name, s := range map[string]RunSettings{
		"none": {}, "every one": {Effort: "low", EffortAfterReturn: "max", StepLimit: 1, OutputSchema: form, CoreTools: []string{"x"}},
	} {
		if err := s.Check(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, s := range map[string]RunSettings{
		"effort": {Effort: "loud"}, "effort after a return": {EffortAfterReturn: "High"},
		"a form that is no object": {OutputSchema: json.RawMessage(`[1]`)}, "an empty form": {OutputSchema: json.RawMessage{}},
	} {
		if s.Check() == nil {
			t.Errorf("%s was taken", name)
		}
	}
}

func TestWithCore(t *testing.T) {
	names := func(tools []ToolDef) (out []string) {
		for _, tool := range tools {
			out = append(out, tool.Name)
		}
		return out
	}
	c := ToolCatalogue{
		Core:     []ToolDef{{Name: "a", Description: "A"}, {Name: "b", Description: "B"}},
		Deferred: []ToolDef{{Name: "c", Description: "C"}},
		Index:    []byte("- c: C"),
	}
	same, err := c.WithCore(nil)
	if err != nil || !slices.Equal(names(same.Core), []string{"a", "b"}) || string(same.Index) != "- c: C" {
		t.Errorf("without names: %+v, %v", same, err)
	}
	got, err := c.WithCore([]string{"c", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names(got.Core), []string{"b", "c"}) || !slices.Equal(names(got.Deferred), []string{"a"}) {
		t.Errorf("core %q, deferred %q", names(got.Core), names(got.Deferred))
	}
	if string(got.Index) != "- c: C\n- a: A\n" {
		t.Errorf("the index is %q", got.Index)
	}
	if !slices.Equal(names(c.Core), []string{"a", "b"}) || string(c.Index) != "- c: C" {
		t.Errorf("the input was changed: %+v", c)
	}
	if _, err := c.WithCore([]string{"a", "d"}); err == nil || !strings.Contains(err.Error(), `"d"`) {
		t.Errorf("an unknown name: %v", err)
	}
}
