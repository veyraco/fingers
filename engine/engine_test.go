package engine

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/toolcall"
)

// The table of the state machine in docs/architecture/turn.md.
func TestPhases(t *testing.T) {
	want := map[phase][]phase{
		phaseStart:   {phaseCheck, phaseAnswer},
		phaseCheck:   {phaseBuild},
		phaseBuild:   {phaseSend, phaseAnswer},
		phaseSend:    {phaseSend, phaseRead},
		phaseRead:    {phaseSend, phaseAnswer},
		phaseAnswer:  {phaseTools, phaseResults},
		phaseTools:   {phaseResults},
		phaseResults: {phaseCheck, phaseAnswer, phaseDone},
		phaseDone:    {phaseCheck},
		phaseOver:    {},
	}
	for from := phaseStart; from <= phaseOver; from++ {
		var got []phase
		for to := phaseStart; to < phaseOver; to++ {
			if from.follows(to) {
				got = append(got, to)
			}
		}
		if len(got)+len(want[from]) > 0 && !reflect.DeepEqual(got, want[from]) {
			t.Errorf("from %s the run goes to %v, want %v", from, got, want[from])
		}
		if !from.follows(phaseOver) {
			t.Errorf("%s has no way to the end", from)
		}
	}
}

// An answer without an error can still say that the conversation did not fit (FG26, GR672).
func TestFinishedAnswers(t *testing.T) {
	data := must(os.ReadFile("../conformance/dialect/errors.json"))
	var file struct {
		Finished []struct {
			About       string
			StopReason  string
			Input       uint64
			CacheRead   uint64
			CacheWrite  uint64
			Output      uint64
			Window      uint32
			Wanted      uint32
			Overflow    bool
			Recoverable *bool
		} `json:"finished_answers"`
	}
	check(json.Unmarshal(data, &file))
	if len(file.Finished) == 0 {
		t.Fatal("the corpus has no finished answers")
	}
	// The corpus has no case whose tokens were written to the cache.
	written := file.Finished[0]
	written.About, written.StopReason, written.Recoverable, written.Overflow = "a full window, most of it written to the cache", "length", nil, true
	written.Input, written.CacheRead, written.CacheWrite, written.Output, written.Window = 58, 1000, 98_942, 0, 100_000
	file.Finished = append(file.Finished, written)
	stops := map[string]dialect.StopReason{"stop": dialect.StopEnd, "length": dialect.StopMaxOutput, "toolUse": dialect.StopToolCalls}
	for _, c := range file.Finished {
		stop := stops[c.StopReason]
		if stop == 0 {
			t.Errorf("%s: unknown reason %q", c.About, c.StopReason)
		}
		a := &actor{model: dialect.ModelRecord{Window: c.Window}}
		usage := port.Usage{Input: c.Input, CachedInput: c.CacheRead, CacheWrite: c.CacheWrite, Output: c.Output}
		if got := a.overflowed(&answer{stop: stop, usage: usage}); got != c.Overflow {
			t.Errorf("%s: too long is %t, want %t", c.About, got, c.Overflow)
		}
		if got := cutShort(stop, c.Output, c.Wanted); c.Recoverable != nil && got != *c.Recoverable {
			t.Errorf("%s: a compaction helps is %t, want %t", c.About, got, *c.Recoverable)
		}
	}
}

// The waits between two tries grow to a minute, and two copies that fail together do not come back together (RC74).
func TestBackoff(t *testing.T) {
	low, high := bytes.Repeat([]byte{0}, 4), bytes.Repeat([]byte{255}, 4)
	for try, most := range map[int]time.Duration{0: time.Second, 1: time.Second, 2: 2 * time.Second, 6: 32 * time.Second, 7: time.Minute, 200: time.Minute} {
		if d := Backoff(bytes.NewReader(low), try); d != most/2 {
			t.Errorf("try %d waits at least %v, want %v", try, d, most/2)
		}
		if d := Backoff(bytes.NewReader(high), try); d > most || d < most-most/100 {
			t.Errorf("try %d waits at most %v, want %v", try, d, most)
		}
	}
}

// The cursor in front of a run is what the store needs to give exactly this run.
func TestCursorBeforeRun(t *testing.T) {
	org := core.OrgID{7}
	for run, want := range map[core.RunID]core.RunID{
		{0: 5, 15: 3}: {0: 5, 15: 2},
		{0: 5, 14: 1}: {0: 5, 15: 255},
	} {
		if got := before(journal.Ref{Org: org, Run: run}); got.Run != want || got.Org != org {
			t.Errorf("before %v comes %v, want %v", run, got.Run, want)
		}
	}
}

// What a run adds to its conversation is what the next holder reads from the journal, block for block (FG18, FG27).
func TestHistory(t *testing.T) {
	image := dialect.ImageRef{MediaType: "image/png", Size: 3, Hash: [32]byte{1}, Locator: "org/x/images/1"}
	parts := []dialect.ContentPart{{Kind: dialect.ContentText, Text: []byte("a picture")}, {Kind: dialect.ContentImage, Image: image}}
	an := &answer{
		author: dialect.Author{Family: dialect.OpenAIChat, Model: "small-1", Reasoning: "high"}, stop: dialect.StopToolCalls,
		usage: port.Usage{Input: 7, CachedInput: 5, CacheWrite: 3, Output: 2},
		parts: []dialect.AnswerPart{
			{Kind: dialect.AnswerReasoning, Text: []byte("hm"), Opaque: []byte("sealed")},
			{Kind: dialect.AnswerReasoning, Opaque: []byte("hidden"), Redacted: true},
			{Kind: dialect.AnswerText, Text: []byte("I look.")},
			{Kind: dialect.AnswerToolCall, CallID: "c1", Tool: "look", Arguments: []byte(`{"id":"a"}`)},
			{Kind: dialect.AnswerToolCall, CallID: "c2", Tool: "set", Arguments: []byte(`{"id":"b"}`)},
		},
	}
	call := core.CallID{9}
	planned := []toolcall.Planned{{
		Call: port.ToolCall{Number: 2, ProviderID: "c2", Tool: "set"},
		Plan: port.ToolPlan{Tool: "set", Effect: core.EffectRepeatableWithKey, Scope: core.ScopeInside},
	}}
	results := []callResult{
		{ToolCall: port.ToolCall{Number: 1, ProviderID: "c1", Tool: "look"}, result: port.ToolResult{Status: port.ToolOK, Label: port.LabelInside, Content: parts}},
		{ToolCall: port.ToolCall{Number: 2, ProviderID: "c2", Tool: "set"}, result: port.ToolResult{Status: port.ToolOK, Label: port.LabelInside, Body: []byte("ok")}},
	}
	notice := dialect.Block{Kind: dialect.BlockNotice, Text: []byte("a notice")}
	bodies := []plainEntry{
		{journal.KindOpen, &journalv1.Open{Start: &journalv1.StartContext{OrderMessage: []byte("Do it."), MemoryCore: []byte("facts")}}},
		{journal.KindAnswer, answerBody(1, an, call, port.ConnectionRef{Connection: port.ConnectionID{4}, Model: "small"}, planned, nil)},
		{journal.KindResults, &journalv1.Results{
			Turn: 1, Results: []*journalv1.CallResult{resultBody(&results[0]), resultBody(&results[1])}, PrivateRead: true, Hosts: []string{"example.com"},
			Notices: []*journalv1.Notice{{Text: []byte("a notice")}},
		}},
		{journal.KindSteer, &journalv1.Steer{Signals: []*journalv1.AppliedSignal{{SignalId: make([]byte, 16), Kind: uint32(journal.SignalSteer), Text: []byte("Faster.")}}}},
	}
	var entries []journal.Entry
	for i, b := range bodies {
		entries = append(entries, journal.Entry{Pos: journal.Pos{Epoch: 1, Number: core.Number(i + 1)}, Kind: b.kind, Body: must(journal.EncodeBody(b.kind, b.message))})
	}
	p := must(history(entries, nil))
	want := []dialect.Block{
		{Kind: dialect.BlockOrder, Text: []byte("Do it.")}, *an.block(),
		{Kind: dialect.BlockResults, Results: []dialect.CallResult{
			{CallID: "c1", Tool: "look", Content: parts}, {CallID: "c2", Tool: "set", Body: []byte("ok")},
		}},
		notice, {Kind: dialect.BlockSteer, Text: []byte("Faster.")},
	}
	if len(p.blocks) != len(want) {
		t.Fatalf("%d blocks, want %d", len(p.blocks), len(want))
	}
	for i := range want {
		if !reflect.DeepEqual(p.blocks[i], want[i]) {
			t.Errorf("block %d is %+v, want %+v", i, p.blocks[i], want[i])
		}
	}
	if p.turn != 1 || p.call != call || string(p.core) != "facts" || !p.private || len(p.hosts) != 1 || p.open() != nil {
		t.Errorf("the journal says %+v", p)
	}
	if p.answer.usage.AICredits.Known {
		t.Errorf("a step that said nothing about credits used %v", p.answer.usage.AICredits)
	}
	if got := p.totals; got.GetTurns() != 1 || got.GetToolCalls() != 2 || got.GetChanges() != 1 || got.GetInput() != 7 {
		t.Errorf("the run used %v", got)
	}
	// Without its results the turn is open, and with one of them too.
	if p := must(history(entries[:2], nil)); p.open() == nil || !p.waits() {
		t.Error("an answer without results is not open")
	}
}

// What stands beside the conversation comes back from the journal too: the flags that the order had at the start and those of the
// calls that code made (FG51, TL18), the AI credits of a step (K7), the order that a result waits for (FG49), and that the
// engine itself wrote a result. Only its mark says so: the second call gave the same text. Each of them has used its yes (GR667).
func TestHistoryBesideTheConversation(t *testing.T) {
	an := &answer{
		author: dialect.Author{Family: dialect.OpenAIChat, Model: "small-1"}, stop: dialect.StopToolCalls,
		usage: port.Usage{Input: 7, AICredits: port.AICredits{Known: true}},
	}
	var planned []toolcall.Planned
	var results []callResult
	for n := range uint16(2) {
		c := port.ToolCall{Number: n + 1, ProviderID: "c" + strconv.Itoa(int(n+1)), Tool: "set"}
		an.parts = append(an.parts, dialect.AnswerPart{Kind: dialect.AnswerToolCall, CallID: c.ProviderID, Tool: "set", Arguments: []byte("{}")})
		planned = append(planned, toolcall.Planned{Call: c, Plan: port.ToolPlan{
			Tool: "set", Digest: core.Digest{byte(c.Number)}, Effect: core.EffectRepeatableWithKey, Scope: core.ScopeInside,
		}})
		results = append(results, callResult{ToolCall: c, result: *aborted(nil), aborted: c.Number == 1})
	}
	results[1].result.WaitFor = core.OrderID{5}
	bodies := []plainEntry{
		{journal.KindOpen, &journalv1.Open{Start: &journalv1.StartContext{
			OrderMessage: []byte("Do it."), PrivateRead: true, Hosts: []string{"a.example"},
		}}},
		{journal.KindAnswer, answerBody(1, an, core.CallID{9}, port.ConnectionRef{Connection: port.ConnectionID{4}, Model: "small"}, planned, nil)},
		{journal.KindScriptCalls, &journalv1.ScriptCalls{
			Turn: 1, Parent: 2, Hosts: []string{"b.example"},
			Calls:   []*journalv1.ScriptCall{{ExternalId: "s1", Call: &journalv1.ToolCall{Number: 32769, Tool: "look"}}},
			Results: []*journalv1.CallResult{{Number: 32769, Status: uint32(port.ToolOK)}},
		}},
		{journal.KindResults, &journalv1.Results{Turn: 1, Results: []*journalv1.CallResult{resultBody(&results[0]), resultBody(&results[1])}}},
	}
	var entries []journal.Entry
	for i, b := range bodies {
		entries = append(entries, journal.Entry{Pos: journal.Pos{Epoch: 1, Number: core.Number(i + 1)}, Kind: b.kind, Body: must(journal.EncodeBody(b.kind, b.message))})
	}
	p := must(history(entries, nil))
	if !p.private || !slices.Equal(p.hosts, []string{"a.example", "b.example"}) {
		t.Errorf("the run has the flags %t %q", p.private, p.hosts)
	}
	if want := (port.AICredits{Known: true}); p.answer.usage.AICredits != want {
		t.Errorf("the step used the credits %v, want %v", p.answer.usage.AICredits, want)
	}
	if one, two := resultBody(&results[0]), resultBody(&results[1]); !one.GetAborted() || two.GetAborted() {
		t.Errorf("the marks of the two results are %t and %t, want only the first", one.GetAborted(), two.GetAborted())
	}
	if want := map[core.Digest]int{{1}: 1, {2}: 1}; !maps.Equal(p.used, want) {
		t.Errorf("the calls %v have used a yes, want %v", p.used, want)
	}
	if len(p.blocks) != 3 || p.waits() || p.totals.GetToolCalls() != 2 {
		t.Errorf("%d blocks, %d calls, and calls wait: %t; the calls of code belong to no block", len(p.blocks), p.totals.GetToolCalls(), p.waits())
	}
	if got := must(resultOf(resultBody(&results[1]), nil)); got.WaitFor != results[1].result.WaitFor {
		t.Errorf("the result waits for the order %s", got.WaitFor)
	}
}

type plainEntry struct {
	kind    journal.Kind
	message proto.Message
}
