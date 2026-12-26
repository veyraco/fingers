package openaichat

import (
	"testing"

	"github.com/veyraco/fingers/dialect"
)

// TestTheCostOfTheProvider holds the field "cost" of the usage: it counts only under Switches.CostInUsage, in whole
// millionths of a dollar that are never below what the provider said, and what is no cost is "not reported" (MT10).
func TestTheCostOfTheProvider(t *testing.T) {
	stream := func(cost string) []byte {
		return []byte(`data: {"choices":[{"index":0,"delta":{"content":"a"},"finish_reason":"stop"}],` +
			`"usage":{"prompt_tokens":10,"completion_tokens":2,"cost":` + cost + `,"cost_details":{"cost":9}}}` +
			"\n\ndata: [DONE]\n\n")
	}
	on := dialect.ModelRecord{Switches: dialect.Switches{CostInUsage: true}}
	for _, test := range []struct {
		name, cost string
		want       uint64
		reported   bool
	}{
		{"dollars", "0.000123", 123, true},
		{"part of a millionth goes up", "0.0000012", 2, true},
		{"less than a millionth is not nothing", "0.0000000001", 1, true},
		{"nothing", "0", 0, true},
		{"an exponent", "1.5e-3", 1500, true},
		{"whole dollars", "2", 2_000_000, true},
		{"negative", "-1", 0, false},
		{"a text", `"0.5"`, 0, false},
		{"null", "null", 0, false},
		{"beyond belief", "1e300", 0, false},
		{"infinite", "1e999", 0, false},
	} {
		want := dialect.Usage{Input: 10, Output: 2, CostUSDMicro: test.want, CostReported: test.reported}
		body := stream(test.cost)
		for cut := range len(body) + 1 {
			r := read(on, body[:cut], body[cut:])
			if r.err != nil || r.usage != want {
				t.Errorf("%s, cut at %d: %+v, %v, want %+v", test.name, cut, r.usage, r.err, want)
				break
			}
		}
	}
	if got, want := read(dialect.ModelRecord{}, stream("0.5")).usage, (dialect.Usage{Input: 10, Output: 2}); got != want {
		t.Errorf("without the switch the usage is %+v, want %+v", got, want)
	}
}

// TestALaterCountKeepsTheCost holds a provider that repeats its usage and names the cost only once: the count is
// replaced, and the cost that was reported stays.
func TestALaterCountKeepsTheCost(t *testing.T) {
	body := []byte(`data: {"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":1,"cost":0.001}}` + "\n\n" +
		`data: {"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":2}}` + "\n\n")
	r := read(dialect.ModelRecord{Switches: dialect.Switches{CostInUsage: true}}, body)
	want := dialect.Usage{Input: 10, Output: 2, CostUSDMicro: 1000, CostReported: true}
	if r.usage != want {
		t.Errorf("%+v, want %+v", r.usage, want)
	}
}
