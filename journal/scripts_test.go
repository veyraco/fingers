package journal_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/veyraco/fingers/core"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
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

// A question whose plan said later that it changes something, or that it is counted, has a second entry under its number.
// It is one call of the list, as the second entry has it, and the mark is read from the journal.
func TestASecondEntryOfAQuestion(t *testing.T) {
	second := asked(100, "a", "look", core.EffectReads)
	second.Call.Counted = uint32(core.MoneyYes)
	first := asked(100, "a", "look", core.EffectReads)
	first.Call.Counted = uint32(core.MoneyNo)
	calls, err := journal.ScriptCallsOf([]journal.Entry{
		scriptEntry(t, &journalv1.ScriptCalls{Turn: 1, Parent: 1, Calls: []*journalv1.ScriptCall{first}}),
		scriptEntry(t, &journalv1.ScriptCalls{Turn: 1, Parent: 1, Calls: []*journalv1.ScriptCall{second}}),
	}, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	want := []journal.ScriptCall{
		{Number: 100, ExternalID: "a", Tool: "look", Effect: core.EffectReads, Counted: core.MoneyYes},
	}
	if !slices.Equal(calls, want) || journal.MayRepeat(calls) {
		t.Errorf("the calls are %v, want %v", calls, want)
	}
}

// What a later plan of a question has to say for a second entry to be written.
func TestOutgrown(t *testing.T) {
	plan := func(effect core.EffectKind, counted core.Money) journal.ScriptCall {
		return journal.ScriptCall{Effect: effect, Counted: counted}
	}
	failed := journal.ScriptCall{}
	read, counted := plan(core.EffectReads, core.MoneyNo), plan(core.EffectReads, core.MoneyYes)
	change := plan(core.EffectRepeatable, core.MoneyNo)
	for name, c := range map[string]struct {
		was, next journal.ScriptCall
		want      bool
	}{
		"a read, then a change":            {read, change, true},
		"no plan, then a change":           {failed, change, true},
		"a read, then counted":             {read, counted, true},
		"no plan, then counted":            {failed, counted, true},
		"no plan, then an uncounted read":  {failed, read, false},
		"a counted read, then a change":    {counted, change, true},
		"a counted read, then the same":    {counted, counted, false},
		"a read without the mark, counted": {plan(core.EffectReads, 0), counted, false},
		"a change, then counted":           {change, counted, false},
		"a change, then a read":            {change, read, false},
		"a read, then no plan":             {read, failed, false},
	} {
		if got := c.was.Outgrown(c.next); got != c.want {
			t.Errorf("%s: outgrown is %v, want %v", name, got, c.want)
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

// The origin of a question is read from its entry. An entry without the field says "not known", which is not the loop of
// the engine, and a number that no question can have is refused and read as nothing.
func TestTheOriginOfAQuestion(t *testing.T) {
	read := func(origin uint32) ([]journal.ScriptCall, error) {
		one := asked(100, "a", "look", core.EffectReads)
		one.Origin = origin
		return journal.ScriptCallsOf([]journal.Entry{
			scriptEntry(t, &journalv1.ScriptCalls{Turn: 1, Parent: 1, Calls: []*journalv1.ScriptCall{one}}),
		}, 1, 1)
	}
	for _, want := range []port.CallOrigin{port.OriginNotKnown, port.OriginSandboxScript, port.OriginScript} {
		got, err := read(uint32(want))
		if err != nil || len(got) != 1 || got[0].Origin != want {
			t.Errorf("the origin %d reads as %+v, %v", want, got, err)
		}
	}
	unknown := []uint32{
		uint32(port.OriginEngineLoop), uint32(port.OriginSDKLoop), uint32(port.OriginHost), 6,
		256 + uint32(port.OriginScript), // not cut down to one byte
	}
	for _, v := range unknown {
		if got, err := read(v); !errors.Is(err, journal.ErrBody) || len(got) != 0 {
			t.Errorf("the origin %d was not refused: %+v, %v", v, got, err)
		}
	}
}
