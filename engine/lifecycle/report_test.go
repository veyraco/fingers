package lifecycle

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/engine"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

func reportOf(t *testing.T, bodies ...proto.Message) *journalv1.RunReport {
	t.Helper()
	var entries []journal.Entry
	for _, m := range bodies {
		kind := journal.KindAnswer
		switch m.(type) {
		case *journalv1.Compacted:
			kind = journal.KindCompacted
		case *journalv1.ScriptCalls:
			kind = journal.KindScriptCalls
		}
		entries = append(entries, journal.Entry{Kind: kind, Body: must(journal.EncodeBody(kind, m))})
	}
	return report(entries)
}

func called(number uint32, name string) *journalv1.ToolCall {
	return &journalv1.ToolCall{Number: number, Tool: name, Digest: make([]byte, 32)}
}

func answered(connection byte, model string, usage *journalv1.Usage, calls ...*journalv1.ToolCall) *journalv1.Answer {
	a := &journalv1.Answer{ConnectionId: []byte{15: connection}, Model: model, Usage: usage}
	for _, c := range calls {
		a.Parts = append(a.Parts, &journalv1.AnswerPart{Part: &journalv1.AnswerPart_ToolCall{ToolCall: c}})
	}
	return a
}

func handed(e ending) (in runstate.EndInput) {
	e.numbers(&in)
	return in
}

func encoded(v any) string { return string(must(json.Marshal(v))) }

// Every connection and model has a line of its own, and the calls for summaries count in them without being turns. A count
// that the journal does not hold is marked, and never read as a 0.
func TestReportOfModels(t *testing.T) {
	credits := uint64(5)
	full := &journalv1.Usage{Input: 100, CachedInput: 40, CacheWrite: 8, CacheWriteLong: 3, Output: 10, Reasoning: 4}
	got := handed(ending{report: reportOf(t,
		answered(2, "large", full),
		answered(1, "small", &journalv1.Usage{Input: 7, Output: 1, AiCreditsMilli: &credits}),
		answered(2, "large", &journalv1.Usage{Input: 1, Output: 1}),
		&journalv1.Compacted{Calls: []*journalv1.ModelCall{
			{ConnectionId: []byte{15: 1}, Model: "small", Usage: &journalv1.Usage{Input: 3, Output: 2}},
		}},
		answered(3, "silent", nil),
	)})
	if got.Totals == nil || *got.Totals != (runstate.RunTotals{Turns: 4}) {
		t.Fatalf("the totals are %+v", got.Totals)
	}
	reasoning := uint64(4)
	want := []runstate.ModelLine{
		// The credits are known for one of the two calls only.
		{Connection: [16]byte{15: 1}, Model: "small", Calls: 2, Input: 10, Output: 3, Estimated: true},
		{Connection: [16]byte{15: 2}, Model: "large", Calls: 2, Input: 101, CachedInput: 40, CacheWrite: 8, CacheWriteLong: 3,
			Output: 11, Reasoning: &reasoning},
		{Connection: [16]byte{15: 3}, Model: "silent", Calls: 1, Estimated: true},
	}
	if encoded(got.ModelUse) != encoded(want) {
		t.Errorf("the use of models is\n%s\nwant\n%s", encoded(got.ModelUse), encoded(want))
	}
	one := handed(ending{report: reportOf(t, answered(1, "small", &journalv1.Usage{Input: 7, AiCreditsMilli: &credits}))})
	if c := one.ModelUse[0].AICreditsMilli; c == nil || *c != 5 || one.ModelUse[0].Estimated {
		t.Errorf("credits of every call: %+v", one.ModelUse[0])
	}
}

// At most 64 tools are named, those with the most calls; the others, and the names that are no tool, are one line.
func TestReportOfTools(t *testing.T) {
	var calls []*journalv1.ToolCall
	for i := range runstate.MaxToolLines + 3 {
		calls = append(calls, called(uint32(i+1), fmt.Sprintf("tool%02d", i)))
	}
	calls = append(calls, called(90, "tool66"), &journalv1.ToolCall{Number: 91, Tool: "a text of the model"})
	script := &journalv1.ScriptCalls{Turn: 1, Parent: 1, Calls: []*journalv1.ScriptCall{{Call: called(32769, "tool00")}}}
	got := handed(ending{report: reportOf(t, answered(1, "small", &journalv1.Usage{Input: 1}, calls...), script, script)})

	if got.Totals == nil || got.Totals.ToolCalls != uint32(len(calls)) {
		t.Fatalf("the totals are %+v", got.Totals)
	}
	lines := got.ToolUse
	if len(lines) != runstate.MaxToolLines+1 {
		t.Fatalf("%d lines", len(lines))
	}
	named := lines[:runstate.MaxToolLines]
	if !slices.IsSortedFunc(named, func(a, b runstate.ToolLine) int { return cmp.Compare(a.Name, b.Name) }) {
		t.Errorf("the lines are not sorted: %+v", named)
	}
	if named[0] != (runstate.ToolLine{Name: "tool00", Calls: 2}) || named[len(named)-1] != (runstate.ToolLine{Name: "tool66", Calls: 2}) {
		t.Errorf("the first and the last line are %+v and %+v", named[0], named[len(named)-1])
	}
	// tool63, tool64, tool65 and the text of the model.
	if rest := lines[runstate.MaxToolLines]; rest != (runstate.ToolLine{Calls: 4}) {
		t.Errorf("the rest is %+v", rest)
	}
}

// A close entry that was written before the numbers were kept says that they are not known.
func TestReportOfAnOldEntry(t *testing.T) {
	old := &journalv1.Close{Outcome: uint32(core.OutcomeLimit), OrderState: uint32(core.OrderNotFinished),
		Totals: &journalv1.Totals{Turns: 3, Input: 100}}
	got := handed(endingOf(old, core.ProofOutsideEvent))
	if got.Totals != nil || got.ModelUse != nil || got.ToolUse != nil || got.Limit != 0 || got.Failure != nil {
		t.Errorf("an old entry hands over %+v", got)
	}
}

// Every repeat of an end hands over the same bytes, although it reads them from the close entry and not from the run.
func TestRepeatedEndHandsOverTheSame(t *testing.T) {
	play(t, 3, time.Minute, nil, func(r *rig) func() {
		r.sdk = func(l *Lifecycle, run engine.Run) (engine.Verdict, error) {
			ctx := context.Background()
			usage := &journalv1.Usage{Input: 100, Output: 10, Reasoning: 2}
			must(appendEntry(run, journal.KindAnswer, answered(1, "small", usage, called(1, "set"), called(2, "look"))))
			for range 2 {
				if v, err := l.Finish(ctx, run); v != engine.Ended || err != nil {
					t.Errorf("the run ended with %d and %v", v, err)
				}
			}
			return engine.Ended, nil
		}
		r.add("a", 1)
		check(r.host.Proofs.Set("done", proved(core.ProofOutsideEvent, "the reply")))
		r.place(core.LoopSDK, nil)
		return func() {
			if len(r.ends) != 2 {
				t.Fatalf("%d ends", len(r.ends))
			}
			first, second := r.ends[0], r.ends[1]
			if first.Totals == nil || first.Totals.ToolCalls != 2 || len(first.ModelUse) != 1 || len(first.ToolUse) != 2 {
				t.Errorf("the first end hands over %s", encoded(first))
			}
			if encoded(first) != encoded(second) {
				t.Errorf("the first end handed over\n%s\nand the second\n%s", encoded(first), encoded(second))
			}
		}
	})
}

// The failure of an end is named from closed lists; the numbers of the limits are those of the engine.
func TestFailureAndLimitNames(t *testing.T) {
	for _, c := range []struct {
		err   error
		class runstate.FailureClass
		code  runstate.FailureCode
	}{
		{port.ErrBusy{}, runstate.FailureProvider, runstate.FailureBusy},
		{fmt.Errorf("step: %w", port.ErrProviderDown{}), runstate.FailureProvider, runstate.FailureProviderDown},
		{&dialect.StreamError{}, runstate.FailureProvider, runstate.FailureStream},
		{port.ErrAuthFailed{}, runstate.FailureConnection, runstate.FailureAuthFailed},
		{port.ErrTooLong{}, runstate.FailureRequest, runstate.FailureTooLong},
		{fmt.Errorf("%w: %w", errSilentCheck, port.ErrBusy{}), runstate.FailureProof, runstate.FailureCheckSilent},
		{errFaultyCheck, runstate.FailureProof, runstate.FailureCheckFaulty},
		{port.ErrSandboxGone, runstate.FailurePlatform, runstate.FailureSandboxGone},
		{errors.New("a text that must not be handed on"), runstate.FailurePlatform, runstate.FailureOther},
	} {
		got := handed(ending{what: failureOf(c.err)}).Failure
		if got == nil || *got != (runstate.Failure{Class: c.class, Code: c.code}) {
			t.Errorf("%v: %+v, want the class %d and the code %d", c.err, got, c.class, c.code)
		}
	}
	for limit, kind := range map[engine.Limit]runstate.LimitKind{
		engine.LimitTurns: runstate.LimitKindTurns, engine.LimitTime: runstate.LimitKindTime,
		engine.LimitTokens: runstate.LimitKindTokens, engine.LimitMoney: runstate.LimitKindMoney,
		engine.LimitCredits: runstate.LimitKindCredits, engine.LimitRepeat: runstate.LimitKindRepeat,
	} {
		if uint8(limit) != uint8(kind) {
			t.Errorf("the limit %d is kept as %d", limit, kind)
		}
	}
}
