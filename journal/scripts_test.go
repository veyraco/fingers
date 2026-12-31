package journal_test

import (
	"slices"
	"testing"

	"github.com/veyraco/fingers/core"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
)

func scriptEntry(t *testing.T, body *journalv1.ScriptCalls) journal.Entry {
	t.Helper()
	return journal.Entry{Kind: journal.KindScriptCalls, Body: encode(t, journal.KindScriptCalls, body)}
}

func asked(number uint32, id, tool string, effect core.EffectKind) *journalv1.ScriptCall {
	return &journalv1.ScriptCall{
		ExternalId: id, Call: &journalv1.ToolCall{Number: number, Tool: tool, Effect: uint32(effect)},
	}
}

// The calls of one command are told apart by its turn and number. A call without a result, and one whose result says that
// it was aborted, is not answered: it may have been made.
func TestScriptCallsOfACommand(t *testing.T) {
	entries := []journal.Entry{
		scriptEntry(t, &journalv1.ScriptCalls{Turn: 2, Parent: 1, Calls: []*journalv1.ScriptCall{
			asked(100, "a", "look", core.EffectReads), asked(101, "b", "set", core.EffectRepeatableWithKey),
		}}),
		scriptEntry(t, &journalv1.ScriptCalls{Turn: 2, Parent: 2, Calls: []*journalv1.ScriptCall{
			asked(102, "c", "set", core.EffectNotRepeatable),
		}}),
		scriptEntry(t, &journalv1.ScriptCalls{Turn: 3, Parent: 1, Calls: []*journalv1.ScriptCall{
			asked(100, "d", "set", core.EffectRepeatable),
		}}),
		scriptEntry(t, &journalv1.ScriptCalls{Turn: 2, Parent: 1, Results: []*journalv1.CallResult{
			{Number: 100}, {Number: 101, Aborted: true},
		}}),
		scriptEntry(t, &journalv1.ScriptCalls{Turn: 2, Parent: 1, Calls: []*journalv1.ScriptCall{
			asked(103, "e", "nosuch", 0),
		}}),
	}
	got, err := journal.ScriptCallsOf(entries, 2, 1)
	if err != nil {
		t.Fatal(err)
	}
	want := []journal.ScriptCall{
		{Number: 100, ExternalID: "a", Tool: "look", Effect: core.EffectReads, Answered: true},
		{Number: 101, ExternalID: "b", Tool: "set", Effect: core.EffectRepeatableWithKey},
		{Number: 103, ExternalID: "e", Tool: "nosuch"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the calls are %+v", got)
	}
	if got[0].Changes() || !got[1].Changes() || got[2].Changes() {
		t.Error("only the set changes something")
	}
}

// A journal that was written before there were calls of scripts is read and holds none.
func TestAnOlderJournalHoldsNoScriptCalls(t *testing.T) {
	_, old, _ := oldJournal(t)
	for turn := range core.Turn(20) {
		for parent := range uint16(10) {
			got, err := journal.ScriptCallsOf(old, turn, parent)
			if err != nil || len(got) != 0 {
				t.Fatalf("turn %d, call %d: %+v, %v", turn, parent, got, err)
			}
		}
	}
}

// A command is run again by the engine only when no call of its code changes something and none is counted. A call that
// nobody marked, as in an older entry, counts.
func TestMayRepeat(t *testing.T) {
	read := func(counted core.Money) journal.ScriptCall {
		return journal.ScriptCall{Tool: "look", Effect: core.EffectReads, Counted: counted}
	}
	free := read(core.MoneyNo)
	for name, c := range map[string]struct {
		calls []journal.ScriptCall
		want  bool
	}{
		"no call":                   {nil, true},
		"an uncounted read":         {[]journal.ScriptCall{free}, true},
		"a counted read":            {[]journal.ScriptCall{read(core.MoneyYes)}, false},
		"a read, not known":         {[]journal.ScriptCall{read(core.MoneyNotKnown)}, false},
		"a read without the mark":   {[]journal.ScriptCall{read(0)}, false},
		"a number that has no name": {[]journal.ScriptCall{read(9)}, false},
		"one counted among others":  {[]journal.ScriptCall{free, read(core.MoneyYes), free}, false},
		"an uncounted change":       {[]journal.ScriptCall{{Effect: core.EffectRepeatable, Counted: core.MoneyNo}}, false},
		"a call that had no plan":   {[]journal.ScriptCall{{Tool: "gone"}, free}, true},
	} {
		if got := journal.MayRepeat(c.calls); got != c.want {
			t.Errorf("%s: may repeat is %v, want %v", name, got, c.want)
		}
	}
}
