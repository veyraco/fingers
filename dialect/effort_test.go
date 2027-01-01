package dialect_test

import (
	"bytes"
	"maps"
	"testing"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/anthropic"
	"github.com/veyraco/fingers/dialect/geminigenerate"
	"github.com/veyraco/fingers/dialect/openaichat"
	"github.com/veyraco/fingers/dialect/openairesponses"
)

// request is what a family sends for a step with the level: the body, and the headers where the family writes them.
func request(t *testing.T, f dialect.Family, s dialect.Switches, level string) ([]byte, map[string]string) {
	t.Helper()
	model := dialect.ModelRecord{Family: f.Name(), Model: "m", Window: 100_000, MaxOutput: 32_000, Switches: s}
	prefix, err := f.EncodePrefix(dialect.StableParts{}, nil, model)
	if err != nil {
		t.Fatal(err)
	}
	o := dialect.CallOptions{Model: "m", Switches: s}
	o.Reasoning, o.MaxOutput = level, model.MaxOutput
	content := f.Assemble(prefix, nil)
	headers := map[string]string{}
	if _, ok := f.(anthropic.Family); ok {
		anthropic.Headers(o, content, func(name, value string) { headers[name] = value })
	}
	return bytes.Join(f.Frame(o, nil, content), nil), headers
}

// A route that takes no effort gets the request of a step without one, whatever level the step was due: a provider may
// refuse a request that carries it.
func TestARouteWithoutEffort(t *testing.T) {
	for name, c := range map[string]struct {
		family   dialect.Family
		switches dialect.Switches
	}{
		"chat, the plain form":      {openaichat.Family{}, dialect.Switches{}},
		"chat, a router":            {openaichat.Family{}, dialect.Switches{ThinkingFormat: "openrouter"}},
		"chat, a thinking switch":   {openaichat.Family{}, dialect.Switches{ThinkingFormat: "qwen"}},
		"chat, a template":          {openaichat.Family{}, dialect.Switches{ThinkingFormat: "qwen-chat-template"}},
		"responses":                 {openairesponses.Family{}, dialect.Switches{}},
		"messages, a budget":        {anthropic.Family{}, dialect.Switches{}},
		"messages, an effort":       {anthropic.Family{}, dialect.Switches{AdaptiveThinking: true}},
		"messages, effort in place": {anthropic.Family{}, dialect.Switches{AdaptiveThinking: true, EffortInMessages: true}},
		"gemini, a budget":          {geminigenerate.Family{}, dialect.Switches{}},
		"gemini, a level":           {geminigenerate.Family{}, dialect.Switches{AdaptiveThinking: true}},
	} {
		without := c.switches
		without.NoEffort = true
		plain := c.switches
		plain.EffortInMessages = false
		want, wantHeaders := request(t, c.family, plain, "")
		for _, level := range []string{"high", "off"} {
			got, headers := request(t, c.family, without, level)
			if !bytes.Equal(got, want) || !maps.Equal(headers, wantHeaders) {
				t.Errorf("%s, %s: got %s %v, want %s %v", name, level, got, headers, want, wantHeaders)
			}
			if with, _ := request(t, c.family, c.switches, level); bytes.Equal(with, want) {
				t.Errorf("%s, %s: the level changes nothing without the switch either", name, level)
			}
		}
	}
}
