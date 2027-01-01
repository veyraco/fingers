package engine

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/toolcall"
)

// The rule that an answer asks for every call: code of the sandbox does not run, a read runs, a change becomes a card whose
// arguments are the canonical bytes of its digest, and nothing runs behind a card.
func TestAnswerRule(t *testing.T) {
	a := &actor{e: &Engine{c: Config{Turns: 200}}, rc: port.RunContext{OrderKind: core.OrderKindAnswer}}
	a.loop.turn = 1
	planned := func(effect core.EffectKind, sandbox, script bool) toolcall.Planned {
		return toolcall.Planned{Plan: port.ToolPlan{
			Tool: "set", Effect: effect, Sandbox: sandbox, Script: script, Canonical: []byte(`{"id":"<a&b>"}`),
			Approval: port.ApprovalNone,
		}}
	}
	notRun := texts.Get("engine/answer_not_run.txt")
	for name, p := range map[string]toolcall.Planned{
		"sandbox": planned(core.EffectReads, true, false), "script": planned(core.EffectReads, false, true),
	} {
		if got := a.answerRule(p); got == nil || got.Text != notRun || got.details != nil {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if got := a.answerRule(planned(core.EffectReads, false, false)); got != nil {
		t.Errorf("a read: %+v", got)
	}
	asks := planned(core.EffectReads, false, false)
	asks.Plan.Approval = port.ApprovalAskPerson
	if got := a.answerRule(asks); got == nil || got.Text != notRun || got.EndRun || got.details != nil {
		t.Errorf("a read that needs a yes: %+v", got)
	}
	got := a.answerRule(planned(core.EffectNotRepeatable, false, false))
	if got == nil || got.Text != texts.Get("engine/answer_card.txt") || !got.EndRun {
		t.Fatalf("a change: %+v", got)
	}
	var card Card
	if err := json.Unmarshal(got.details, &card); err != nil || string(card.Arguments) != `{"id":"<a&b>"}` {
		t.Errorf("the card is %s, %v", got.details, err)
	}
	if got := a.answerRule(planned(core.EffectReads, false, false)); got == nil || got.Text != notRun {
		t.Errorf("a read behind a card: %+v", got)
	}
}

// A result of an answer is cut at 8 KiB between two characters, over its body and its texts together, and never makes the
// run wait for an order.
func TestAnswerResult(t *testing.T) {
	long := bytes.Repeat([]byte("ü"), answerResultBytes)
	got := answerResult(port.ToolResult{Body: append([]byte("a"), long...), WaitFor: core.OrderID{1}})
	if len(got.Body) != answerResultBytes-1 || !got.Truncated || got.WaitFor != (core.OrderID{}) {
		t.Errorf("%d bytes, cut %v, waits for %v", len(got.Body), got.Truncated, got.WaitFor)
	}
	content := []dialect.ContentPart{
		{Kind: dialect.ContentText, Text: long[:answerResultBytes]}, {Kind: dialect.ContentText, Text: long[:10]},
	}
	got = answerResult(port.ToolResult{Content: content})
	if len(got.Content[0].Text) != answerResultBytes || len(got.Content[1].Text) != 0 || !got.Truncated {
		t.Errorf("the texts have %d and %d bytes", len(got.Content[0].Text), len(got.Content[1].Text))
	}
	if len(content[1].Text) != 10 {
		t.Error("the parts of the tool were changed")
	}
	if got := answerResult(port.ToolResult{Body: []byte("short")}); got.Truncated || string(got.Body) != "short" {
		t.Errorf("a short result: %+v", got)
	}
}
