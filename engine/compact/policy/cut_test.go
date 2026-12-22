package policy

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/engine/compact"
)

// cutVector is a vector of cut-points.json.
type cutVector struct {
	ID       string
	Entries  []corpusEntry
	Settings struct{ KeepRecentTokens *int }
	Range    []int
	Expect   struct {
		Cut struct {
			FirstKeptEntryIndex, TurnStartIndex int
			IsSplitTurn                         bool
		}
		Preparation *struct {
			FirstKeptEntryID string     `json:"first_kept_entry_id"`
			IsSplitTurn      bool       `json:"is_split_turn"`
			TokensBefore     int        `json:"tokens_before"`
			PreviousSummary  string     `json:"previous_summary"`
			Summarized       corpusText `json:"summarized"`
			TurnPrefix       corpusText `json:"turn_prefix"`
			Files            struct{ ReadFiles, ModifiedFiles []string }
		}
	}
}

func (v *cutVector) keep() int {
	if v.Settings.KeepRecentTokens != nil {
		return *v.Settings.KeepRecentTokens
	}
	return KeepRecentTokens
}

// hiddenBeforeCut reports whether a vector has an entry that the model does not see right in front
// of the question it cuts at. The old code took that entry for the cut and so split the turn before
// it. A run has no such pieces: the cut falls between the two turns (DV-52).
func hiddenBeforeCut(id string) bool { return id == "metadata-before-the-cut" || id == "custom-entry" }

// The cut in a plain list of entries, before edits and compactions are applied.
func TestCutPointsOfTheCorpus(t *testing.T) {
	for _, v := range loadVectors[cutVector](t, "cut-points.json") {
		t.Run(v.ID, func(t *testing.T) {
			from, to := 0, len(v.Entries)
			if v.Range != nil {
				from, to = v.Range[0], v.Range[1]
			}
			var pieces []compact.PieceInfo
			var index []int // the entry of each piece
			for i := from; i < to; i++ {
				m, ok := v.Entries[i].message()
				if !ok {
					continue
				}
				p := m.piece(t).info
				if p.Kind == dialect.BlockSummary {
					// This list does not stop at a compaction: it only counts.
					p.Kind = dialect.BlockSystem
				}
				pieces, index = append(pieces, p), append(index, i)
			}
			cut := PlanCut(pieces, v.keep())
			if got := CutPoint(pieces, v.keep()); got != cut.Kept {
				t.Errorf("CutPoint gives %d, PlanCut keeps from %d", got, cut.Kept)
			}

			want := v.Expect.Cut
			want.IsSplitTurn = want.IsSplitTurn && !hiddenBeforeCut(v.ID)
			// Entries the model does not see are no pieces: the old index may stand at one.
			kept := slices.IndexFunc(index, func(i int) bool { return i >= want.FirstKeptEntryIndex })
			if kept < 0 {
				kept = len(pieces)
			}
			if cut.Kept != kept {
				t.Errorf("kept from piece %d, want %d", cut.Kept, kept)
			}
			if cut.SplitsTurn() != want.IsSplitTurn {
				t.Errorf("splits a turn: %v, want %v", cut.SplitsTurn(), want.IsSplitTurn)
			}
			if want.IsSplitTurn && index[cut.Turn] != want.TurnStartIndex {
				t.Errorf("the turn starts at entry %d, want %d", index[cut.Turn], want.TurnStartIndex)
			}
		})
	}
}

// What a whole compaction summarizes, after edits and an earlier compaction.
func TestPreparedCompactionsOfTheCorpus(t *testing.T) {
	for _, v := range loadVectors[cutVector](t, "cut-points.json") {
		t.Run(v.ID, func(t *testing.T) {
			tr := projected(t, v.Entries)
			cut := PlanCut(tr.pieces, v.keep())
			want := v.Expect.Preparation
			if want == nil {
				if !cut.Empty() && v.Entries[len(v.Entries)-1].Type != "compaction" {
					t.Fatalf("cut %+v, want nothing to summarize", cut)
				}
				return
			}
			if cut.Empty() {
				t.Fatal("nothing to summarize")
			}

			keptID, split := want.FirstKeptEntryID, want.IsSplitTurn
			summarized, prefix := string(want.Summarized), string(want.TurnPrefix)
			switch {
			case v.ID == "omitted-attempt":
				// DV-52: the last question stays word for word.
				keptID, split, prefix = "e3", false, ""
			case hiddenBeforeCut(v.ID):
				// The same turns are summarized, all of them as history.
				summarized = strings.TrimPrefix(summarized+"\n\n"+prefix, "\n\n")
				split, prefix = false, ""
			}
			// The old id may be that of an entry the model does not see, in front of the kept one.
			for i, e := range v.Entries {
				if e.ID == keptID && !slices.Contains(tr.ids, keptID) {
					keptID = v.Entries[i+1].ID
				}
			}
			if tr.ids[cut.Kept] != keptID {
				t.Errorf("kept from %s, want %s", tr.ids[cut.Kept], keptID)
			}
			if cut.SplitsTurn() != split {
				t.Errorf("splits a turn: %v, want %v", cut.SplitsTurn(), split)
			}
			if got := ContextTokens(tr.pieces, nil); got != want.TokensBefore {
				t.Errorf("%d tokens before, want %d", got, want.TokensBefore)
			}
			if tr.previous != want.PreviousSummary {
				t.Errorf("previous summary %q, want %q", tr.previous, want.PreviousSummary)
			}
			history, turn := tr.blocks[cut.Start:cut.Turn], tr.blocks[cut.Turn:cut.Kept]
			if got := conversationText(history); got != summarized {
				t.Errorf("summarized\n%.300q\nwant\n%.300q", got, summarized)
			}
			if got := conversationText(turn); got != prefix {
				t.Errorf("start of the turn\n%.300q\nwant\n%.300q", got, prefix)
			}
			files := TouchedFiles(tr.files, history, turn)
			if !slices.Equal(files.Read, want.Files.ReadFiles) || !slices.Equal(files.Modified, want.Files.ModifiedFiles) {
				t.Errorf("files %+v, want %+v", files, want.Files)
			}
		})
	}
}

// The rules PlanCut promises, on random transcripts.
func TestCutKeepsItsRules(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 20))
	kinds := []dialect.BlockKind{
		dialect.BlockOrder, dialect.BlockAnswer, dialect.BlockAnswer, dialect.BlockResults, dialect.BlockSteer,
		dialect.BlockNotice, dialect.BlockSystem, dialect.BlockSummary, dialect.BlockUser,
	}
	for range 5000 {
		pieces := []compact.PieceInfo{{Kind: dialect.BlockMemory, Tokens: 50}}
		summary := -1
		for range rng.IntN(20) {
			kind := kinds[rng.IntN(len(kinds))]
			if last := pieces[len(pieces)-1].Kind; kind == dialect.BlockResults && last != dialect.BlockAnswer {
				continue // results follow their answer
			}
			if kind == dialect.BlockSummary {
				summary = len(pieces)
			}
			pieces = append(pieces, compact.PieceInfo{Index: len(pieces), Kind: kind, Tokens: rng.IntN(300)})
		}
		keep := rng.IntN(1500)
		c := PlanCut(pieces, keep)
		if c.Start <= summary || c.Start > c.Turn || c.Turn > c.Kept || c.Kept > len(pieces) || c.Start == 0 {
			t.Fatalf("cut %+v after the summary at %d in %+v", c, summary, pieces)
		}
		if c.Empty() {
			continue
		}
		if k := pieces[c.Kept].Kind; !mayStart(k) {
			t.Fatalf("cut %+v keeps from a piece of kind %d in %+v", c, k, pieces)
		}
		if c.SplitsTurn() && (!startsTurn(pieces[c.Turn].Kind) || startsTurn(pieces[c.Kept].Kind)) {
			t.Fatalf("cut %+v splits no turn in %+v", c, pieces)
		}
		// Less than asked for stays only where the piece before the cut may not stand at the start.
		after := 0
		for _, p := range pieces[c.Kept:] {
			after += p.Tokens
		}
		if after < keep && mayStart(pieces[c.Kept-1].Kind) {
			t.Fatalf("cut %+v keeps %d tokens of %d asked for in %+v", c, after, keep, pieces)
		}
	}
}

func TestCutPointOfNothing(t *testing.T) {
	if c := PlanCut(nil, 100); c != (Cut{}) || !c.Empty() {
		t.Errorf("no pieces: %+v", c)
	}
	only := []compact.PieceInfo{{Kind: dialect.BlockSummary, Tokens: 9}, {Kind: dialect.BlockSystem, Tokens: 9}}
	if c := PlanCut(only, 1); !c.Empty() || c.Kept != 2 {
		t.Errorf("only fixed pieces: %+v", c)
	}
}

// KeepTokens is 40% of the threshold below 50,000 tokens, and 20,000 from there on (DV-08).
func TestKeepTokens(t *testing.T) {
	for threshold, want := range map[int]int{
		0: 0, 24_576: 9_830, 49_152: 19_660, 49_999: 19_999, 50_000: KeepRecentTokens, 150_000: KeepRecentTokens,
	} {
		if got := KeepTokens(threshold); got != want {
			t.Errorf("KeepTokens(%d) = %d, want %d", threshold, got, want)
		}
	}
	// A context above the threshold of a small window is cut: with 20,000 tokens kept nothing would be.
	pieces := []compact.PieceInfo{{Kind: dialect.BlockOrder, Tokens: 9_000}, {Kind: dialect.BlockAnswer, Tokens: 9_900}}
	if keep := KeepTokens(Threshold(32_768, 0)); PlanCut(pieces, keep).Empty() || !PlanCut(pieces, KeepRecentTokens).Empty() {
		t.Errorf("with %d tokens kept the cut is %+v", keep, PlanCut(pieces, keep))
	}
}

// Threshold follows GR617.
func TestThreshold(t *testing.T) {
	for _, c := range []struct{ window, compactAt, want int }{
		{200_000, 0, 150_000},
		{200_000, 160_000, 160_000},
		{200_000, 199_000, 200_000 - ReserveTokens}, // never above the window less the reserve
		{131_072, 112_000, 112_000},
		{65_536, 0, 49_152},
		{32_768, 0, 24_576},
		{32_768, 32_000, 24_576}, // a small window reserves a quarter of itself
		{0, 50_000, 50_000},
		{0, 0, 0},
	} {
		if got := Threshold(c.window, c.compactAt); got != c.want {
			t.Errorf("Threshold(%d, %d) = %d, want %d", c.window, c.compactAt, got, c.want)
		}
	}
	for window := range 100_000 {
		if got := Threshold(window, 0); window > 0 && (got < 0 || got > window-window/4 && window < 4*ReserveTokens) {
			t.Fatalf("Threshold(%d, 0) = %d", window, got)
		}
	}
}
