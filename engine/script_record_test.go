package engine

import (
	"slices"
	"testing"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
)

// A journal that holds calls of the code of a command reads the same for every later engine (TL18). The bytes are written
// here by hand, field by field of ScriptCalls, and are not made by the code that reads them: a number that changes its
// meaning shows up here.
func TestStoredScriptCallsReadTheSame(t *testing.T) {
	body := []byte{
		0x08, 2, // turn 2
		0x10, 1, // of the call 1 of the model
		0x1a, 15, // a call:
		0x0a, 1, 'a', // the id that the code gave
		0x12, 10, 0x08, 100, 0x1a, 4, 'l', 'o', 'o', 'k', 0x38, 1, // number 100, its tool, it reads
		0x1a, 14, // a call:
		0x0a, 1, 'b',
		0x12, 9, 0x08, 101, 0x1a, 3, 's', 'e', 't', 0x38, 3, // number 101, a change with a key
		0x22, 8, 0x08, 100, 0x10, 1, 0x1a, 2, 'o', 'k', // the result of number 100
	}
	if journal.KindScriptCalls != 11 {
		t.Fatalf("the entry of the calls of a script has the kind %d", journal.KindScriptCalls)
	}
	got, err := journal.ScriptCallsOf([]journal.Entry{{Kind: journal.KindScriptCalls, Body: body}}, 2, 1)
	if err != nil {
		t.Fatal(err)
	}
	want := []journal.ScriptCall{
		{Number: 100, ExternalID: "a", Tool: "look", Effect: core.EffectReads, Answered: true},
		{Number: 101, ExternalID: "b", Tool: "set", Effect: core.EffectRepeatableWithKey},
	}
	if !slices.Equal(got, want) {
		t.Errorf("the calls read as %+v", got)
	}
}

// The number of the origin in a stored question, written by hand as above. The same entry without it, as every earlier
// engine wrote it, reads as "not known" and never as a call of the model.
func TestStoredOriginOfAQuestion(t *testing.T) {
	old := []byte{
		0x08, 2, 0x10, 1,
		0x1a, 14, // a call:
		0x0a, 1, 'b',
		0x12, 9, 0x08, 101, 0x1a, 3, 's', 'e', 't', 0x38, 3,
	}
	marked := []byte{
		0x08, 2, 0x10, 1,
		0x1a, 16,
		0x0a, 1, 'b',
		0x12, 9, 0x08, 101, 0x1a, 3, 's', 'e', 't', 0x38, 3,
		0x18, 4, // its origin: a script
	}
	for want, body := range map[port.CallOrigin][]byte{port.OriginNotKnown: old, port.OriginScript: marked} {
		got, err := journal.ScriptCallsOf([]journal.Entry{{Kind: journal.KindScriptCalls, Body: body}}, 2, 1)
		if err != nil || len(got) != 1 || got[0].Origin != want || got[0].Origin == port.OriginEngineLoop {
			t.Errorf("want the origin %d, the calls read as %+v, %v", want, got, err)
		}
	}
}
