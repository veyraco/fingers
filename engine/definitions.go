package engine

import (
	"context"
	"errors"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
)

// This file is what the engine does when the definitions of a run cannot be had (port.ErrAway, port.ErrUnreadable). Such
// a run parks; it never fails for it, never takes a newer text and never moves to another pair of its manifest.

// NoteDefinitionsAway is the note of the park entry of a run whose definitions did not answer. The park has the reason
// core.ParkServiceDown, which a life cycle uses for other services too: the note tells its parks from theirs.
const NoteDefinitionsAway = "the definitions of the run do not answer"

const noteUnreadable = "a definition of the run cannot be read"

// The pause before a run that parked for definitions, room or rights that could not be had gets a place again. It doubles with each park in a row. Both
// are guesses.
const (
	awayPauseFrom = time.Minute
	awayPauseTo   = time.Hour
)

// undefined reports whether the error says that definitions cannot be had.
func undefined(err error) bool { return isA[port.ErrAway](err) || isA[port.ErrUnreadable](err) }

// recordOf asks for the catalogue record of a pair. A source that is away is asked again as long as a journal entry is
// tried; whatever else it says is returned at once.
func (a *actor) recordOf(ctx context.Context, c port.ConnectionRef) (dialect.ModelRecord, error) {
	model, err := a.e.d.Defs.Model(ctx, a.rc.Manifest, c)
	if isA[port.ErrAway](err) {
		err = a.patiently("engine/prefix", func(ctx context.Context) (err error) {
			model, err = a.e.d.Defs.Model(ctx, a.rc.Manifest, c)
			return err
		})
	}
	return model, err
}

// parkUndefined turns an error about definitions into the park that it means, and returns every other reason to end a run
// as it is. A journal that takes no entry comes first.
func (a *actor) parkUndefined(why error) error {
	switch {
	case errors.Is(why, errJournal):
		return why
	case isA[port.ErrUnreadable](why):
		return parks(core.ParkDefinitionUnreadable, noteUnreadable)
	case isA[port.ErrAway](why):
		return &ending{park: core.ParkServiceDown, note: NoteDefinitionsAway, due: a.awayDue()}
	}
	return why
}

// awayDue returns when a run whose definitions did not answer is tried again: later with each park in a row for it. When
// the journal cannot be read, it is the first pause.
func (a *actor) awayDue() time.Time { return a.dueAfter(NoteDefinitionsAway) }

// dueAfter is awayDue for the parks with the given note.
func (a *actor) dueAfter(note string) time.Time {
	n := 0
	if entries, _, err := a.read(); err == nil {
		n = awayParks(entries, note)
	}
	return a.e.d.RT.Now().Add(min(awayPauseFrom<<min(n, 10), awayPauseTo))
}

// awayParks counts the park entries with the note at the end of the journal, with nothing but open entries between them.
func awayParks(entries []journal.Entry, note string) (n int) {
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Kind == journal.KindOpen {
			continue
		}
		if entries[i].Kind != journal.KindPark {
			break
		}
		body, err := journal.DecodeBody(entries[i].Kind, entries[i].Body)
		if park, ok := body.(*journalv1.Park); err != nil || !ok || park.GetNote() != note {
			break
		}
		n++
	}
	return n
}
