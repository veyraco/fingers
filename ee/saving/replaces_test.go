// Copyright (c) 2026 Veyra. Licensed under the Veyra Fingers Enterprise License (ee/LICENSE); not MIT.

package saving

import (
	"testing"

	"github.com/veyraco/fingers/engine/compact"
)

// Of 20 views the newest stays whole and the older ones become one line at the next pruning, however recent or small
// they are, and never before a pruning (FG26).
func TestPlanReplacesSupersededResults(t *testing.T) {
	var pieces []compact.PieceInfo
	for i := range 20 {
		view := compact.ResultInfo{Tool: "view", Tokens: 4_000, Superseded: i < 19, Keep: i == 19}
		if i == 18 {
			view.Tokens = 150 // under the smallest result that is pruned for its age
		}
		pieces = append(pieces, compact.PieceInfo{Index: i, Tokens: view.Tokens, Results: []compact.ResultInfo{view}})
	}
	s := newSaver(Config{})
	if got := s.PlanPrune(pieces, 49_000, 133_334); got != nil { // the threshold is 100,000
		t.Fatalf("pruned below the first stage: %+v", got)
	}
	// Both stages: the recent part holds several views, and the last two results are views.
	for _, used := range []int{60_000, 80_000} {
		edits := newSaver(Config{}).PlanPrune(pieces, used, 133_334)
		if len(edits) != 19 {
			t.Fatalf("at %d tokens %d views are replaced, want 19", used, len(edits))
		}
		const note = "[pruned by token saving] This earlier view result (about 4000 tokens) was taken out of the context " +
			"to save tokens, because a newer result replaces it."
		for i, e := range edits {
			want := note
			if i == 18 {
				if len(e.References) != 1 || e.References[0] == "" {
					t.Errorf("the small view is kept: %+v", e)
				}
				continue
			}
			if !isEdit(e, i, want) {
				t.Errorf("edit %d is %+v", i, e)
			}
		}
	}
}

// A kept result is never replaced, superseded or not, and the note of a failed one says so.
func TestPlanKeepsWhatMustStay(t *testing.T) {
	pieces := []compact.PieceInfo{
		{Tokens: 4_000, Results: []compact.ResultInfo{{Tool: "view", Tokens: 4_000, Superseded: true, Keep: true}}},
		{Index: 1, Tokens: 4_000, Results: []compact.ResultInfo{{Tool: "view", Tokens: 4_000, Superseded: true, Failed: true}}},
	}
	edits := newSaver(Config{}).PlanPrune(pieces, 80_000, 133_334)
	const note = "[pruned by token saving] This earlier view error (about 4000 tokens) was taken out of the context " +
		"to save tokens, because a newer result replaces it."
	if len(edits) != 1 || !isEdit(edits[0], 1, note) {
		t.Errorf("edits %+v", edits)
	}
}
