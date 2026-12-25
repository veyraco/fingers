package kit

import (
	"encoding/json"
	"reflect"
	"testing"
)

// A page of measurements writes the spread beside each number, so a bound that is lost or swapped would be believed.
func TestMergeGivesTheMedianAndTheBounds(t *testing.T) {
	for name, c := range map[string]struct {
		rounds []string
		want   string
	}{
		"numbers in no order":        {[]string{`3`, `10`, `1`}, `{"median":3,"least":1,"most":10}`},
		"two numbers":                {[]string{`2`, `1`}, `{"median":1,"least":1,"most":2}`},
		"equal numbers stay one":     {[]string{`5`, `5`, `5`}, `5`},
		"member by member":           {[]string{`{"a":1,"b":{"c":4}}`, `{"a":1,"b":{"c":2}}`}, `{"a":1,"b":{"c":{"median":2,"least":2,"most":4}}}`},
		"a member of one round only": {[]string{`{"a":1}`, `{"a":1,"b":7}`}, `{"a":1,"b":7}`},
		"lists place by place":       {[]string{`[1,2]`, `[1,4]`}, `[1,{"median":2,"least":2,"most":4}]`},
		"lists of two lengths":       {[]string{`[1]`, `[1,2]`}, `[[1],[1,2]]`},
		"texts":                      {[]string{`"x"`, `"y"`}, `["x","y"]`},
		"a number and a text":        {[]string{`1`, `"y"`}, `[1,"y"]`},
	} {
		var rounds []any
		for _, text := range c.rounds {
			rounds = append(rounds, read(t, text))
		}
		text, err := json.Marshal(merge(rounds))
		if err != nil {
			t.Fatal(err)
		}
		if got := read(t, string(text)); !reflect.DeepEqual(got, read(t, c.want)) {
			t.Errorf("%s: %s, want %s", name, text, c.want)
		}
	}
}

func read(t *testing.T, text string) (v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// A word that is taken for something else would measure another setting than the one that the page names.
func TestVariantsTellFlagsFromTheEnvironment(t *testing.T) {
	got, err := variantsOf("usual:;half: GOGC=50 -runs=8000 ;tight:GOGC=25+-runs=500")
	want := []variant{
		{name: "usual"}, {name: "half", flags: []string{"-runs=8000"}, env: []string{"GOGC=50"}},
		{name: "tight", flags: []string{"-runs=500"}, env: []string{"GOGC=25"}},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%+v, %v; want %+v", got, err, want)
	}
	for _, text := range []string{"half", ":GOGC=50", "a:;a:", "a:word", "a:;"} {
		if _, err := variantsOf(text); err == nil {
			t.Errorf("%q was taken", text)
		}
	}
}
