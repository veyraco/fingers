package lifecycle

import (
	"testing"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
)

// A park because the definitions were away is no try of a silent proof check, and it ends no row of such tries.
func TestParksForDefinitionsAreNoSilentTries(t *testing.T) {
	park := func(note string) journal.Entry {
		body, err := journal.EncodeBody(journal.KindPark, &journalv1.Park{Reason: uint32(core.ParkServiceDown), Note: note})
		if err != nil {
			t.Fatal(err)
		}
		return journal.Entry{Kind: journal.KindPark, Body: body}
	}
	const check = "the proof check does not answer"
	n, err := silentTries([]journal.Entry{
		park(check), park(engine.NoteDefinitionsAway), {Kind: journal.KindOpen}, park(check), park(engine.NoteDefinitionsAway),
	})
	if err != nil || n != 2 {
		t.Errorf("%d silent tries, %v; want 2", n, err)
	}
}

// A park because the rights of the run could not be read is no try of a silent proof check either.
func TestParksForUnknownRightsAreNoSilentTries(t *testing.T) {
	park := func(note string) journal.Entry {
		body, err := journal.EncodeBody(journal.KindPark, &journalv1.Park{Reason: uint32(core.ParkServiceDown), Note: note})
		if err != nil {
			t.Fatal(err)
		}
		return journal.Entry{Kind: journal.KindPark, Body: body}
	}
	const check = "the proof check does not answer"
	n, err := silentTries([]journal.Entry{
		park(check), park(engine.NoteRightsUnknown), {Kind: journal.KindOpen}, park(check), park(engine.NoteRightsUnknown),
	})
	if err != nil || n != 2 {
		t.Errorf("%d silent tries, %v; want 2", n, err)
	}
}

// A park because there was no room for the sandbox of the run is no try of a silent proof check either.
func TestParksForNoRoomAreNoSilentTries(t *testing.T) {
	park := func(note string) journal.Entry {
		body, err := journal.EncodeBody(journal.KindPark, &journalv1.Park{Reason: uint32(core.ParkServiceDown), Note: note})
		if err != nil {
			t.Fatal(err)
		}
		return journal.Entry{Kind: journal.KindPark, Body: body}
	}
	const check = "the proof check does not answer"
	n, err := silentTries([]journal.Entry{
		park(check), park(engine.NoteNoRoomForSandbox), {Kind: journal.KindOpen}, park(check), park(engine.NoteNoRoomForSandbox),
	})
	if err != nil || n != 2 {
		t.Errorf("%d silent tries, %v; want 2", n, err)
	}
}
