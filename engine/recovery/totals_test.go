package recovery

import (
	"testing"

	"github.com/veyraco/fingers/core"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
)

// The totals of a run that recovery ends count the model calls of its compactions, and not as turns (point 17).
func TestTotalsOfAHeldRun(t *testing.T) {
	var entries []journal.Entry
	add := func(kind journal.Kind, body []byte, err error) {
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, journal.Entry{Pos: journal.Pos{Epoch: 1, Number: core.Number(len(entries) + 1)}, Kind: kind, Body: body})
	}
	answer, err := journal.EncodeBody(journal.KindAnswer, &journalv1.Answer{Turn: 1, Usage: &journalv1.Usage{Input: 7, Output: 1}})
	add(journal.KindAnswer, answer, err)
	compacted, err := journal.EncodeBody(journal.KindCompacted, &journalv1.Compacted{ThroughTurn: 1, Calls: []*journalv1.ModelCall{
		{Usage: &journalv1.Usage{Input: 11, CachedInput: 1, CacheWrite: 2, Output: 3}},
		{Usage: &journalv1.Usage{Input: 5}},
	}})
	add(journal.KindCompacted, compacted, err)
	got := (&held{entries: entries}).Totals()
	if got.GetTurns() != 1 || got.GetInput() != 23 || got.GetCachedInput() != 1 || got.GetCacheWrite() != 2 || got.GetOutput() != 4 {
		t.Errorf("the run used %v", got)
	}
}
