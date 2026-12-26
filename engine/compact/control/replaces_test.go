package control

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/engine/compact"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/port"
)

const replacedNote = "[replaced view]"

// latest is a compact.Saver that replaces exactly the results that are marked as superseded.
type latest struct{ compact.SaveNothing }

func (latest) PlanPrune(pieces []compact.PieceInfo, _, _ int) (out []compact.PruneEdit) {
	for i, p := range pieces {
		edit, found := compact.PruneEdit{Index: i, References: make([]string, len(p.Results))}, false
		for j, r := range p.Results {
			if r.Superseded && !r.Keep {
				edit.References[j], found = replacedNote, true
			}
		}
		if found {
			out = append(out, edit)
		}
	}
	return out
}

// view returns a tool whose results name the first letter of their argument: results of one letter replace each other. An
// argument with "fail" in it gives a failed result.
func view(size int) fake.Tool {
	return fake.Tool{
		Def: port.ToolDef{
			Name: "view", Description: "The tool view",
			Schema: []byte(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`),
		},
		Effect: core.EffectReads, Scope: core.ScopeInside, Core: true, Target: "id",
		Limit: port.ToolLimit{MaxResultBytes: 256 << 10, Timeout: 30 * time.Second},
		Do: func(raw []byte) port.ToolResult {
			var a map[string]string
			check(json.Unmarshal(raw, &a))
			r := port.ToolResult{Body: []byte(a["id"] + strings.Repeat(" word", size/5)), Replaces: "page:" + a["id"][:1]}
			if strings.Contains(a["id"], "fail") {
				r.Status = port.ToolError
			}
			return r
		},
	}
}

// Of the results of a run that name one key, the newest successful one stays whole and each older one becomes a note at
// the next pruning, never before (FG26). The keys are read from the journal, so a copy that takes the run over has them,
// and a request that is tried again has the same history.
func TestReplacedResults(t *testing.T) {
	in := setup{extra: []fake.Tool{view(12_000)}, deps: func(d *Deps) {
		d.Saver = func(Setup) compact.Saver { return latest{} }
	}}
	var ids []string
	play(t, 5*time.Minute, in, func(r *rig) {
		ids = []string{"b00", "bfail"}
		for i := range 20 {
			ids = append(ids, fmt.Sprintf("a%02d", i))
		}
		for _, id := range ids {
			r.says("view>" + id)
		}
		check(r.model.main.Add(fake.Answer{Refuse: port.ErrBusy{RetryAfter: 20 * time.Second}}))
		r.says("All is tidy.")
	}, func(r *rig) {
		r.hasEnded(core.OutcomeFinished)
		turns := r.turns()
		pruned := 0 // the first request that does not go on from the one before
		for i := 1; i < len(turns) && pruned == 0; i++ {
			if !turns[i].follows(turns[i-1]) {
				pruned = i
			}
		}
		if pruned == 0 || len(r.did(Pruned)) == 0 || len(r.did(Compacted)) != 0 {
			t.Fatalf("nothing was pruned: %+v", r.reports)
		}
		for i := range pruned {
			if strings.Contains(turns[i].sections[dialect.SectionMessages], replacedNote) {
				t.Errorf("request %d has a note before the first pruning", i)
			}
		}

		sent := turns[pruned].sections[dialect.SectionMessages]
		var shown []string // the views of the key "a" that the request holds
		for _, id := range ids[2:] {
			if strings.Contains(sent, "call-view-"+id) {
				shown = append(shown, id)
			}
		}
		if len(shown) < 3 {
			t.Fatalf("only %d views at the first pruning", len(shown))
		}
		for i, id := range shown {
			if whole, want := strings.Contains(sent, id+" word word"), i == len(shown)-1; whole != want {
				t.Errorf("view %s is whole: %t, want %t", id, whole, want)
			}
		}
		if !strings.Contains(sent, "b00 word word") {
			t.Error("the newest successful result of a key was replaced, by a failed one or by another key")
		}

		n := len(turns)
		before, again := turns[n-2].sections[dialect.SectionMessages], turns[n-1].sections[dialect.SectionMessages]
		if before != again || !strings.Contains(again, replacedNote) {
			t.Error("the request that was tried again does not have the same history")
		}
	})
}

// What the saver is told about results that name a key: every older one is superseded, also one of a call that changed
// something, and the newest one is kept.
func TestReplacedResultsAreMarked(t *testing.T) {
	call := func(turn core.Turn, id string) engine.CallName { return engine.CallName{Turn: turn, ID: id} }
	answer := func(ids ...string) dialect.Block {
		b := dialect.Block{Kind: dialect.BlockAnswer}
		for _, id := range ids {
			b.Parts = append(b.Parts, dialect.AnswerPart{Kind: dialect.AnswerToolCall, CallID: id, Arguments: []byte(`{}`)})
		}
		return b
	}
	results := func(ids ...string) dialect.Block {
		b := dialect.Block{Kind: dialect.BlockResults}
		for _, id := range ids {
			b.Results = append(b.Results, dialect.CallResult{CallID: id, Tool: "view", Body: []byte("text")})
		}
		return b
	}
	h := engine.History{
		Blocks: []dialect.Block{
			answer("1", "2", "3"), results("1", "2", "3"),
			answer("4", "5"), results("4", "5"),
		},
		Turns:    []core.Turn{1, 1, 2, 2},
		Changing: map[engine.CallName]bool{call(1, "1"): true, call(1, "3"): true, call(2, "5"): true},
		Replaces: map[engine.CallName]string{call(1, "1"): "a", call(1, "2"): "b", call(2, "4"): "b", call(2, "5"): "a"},
	}
	s := &state{counter: new(core.LearnedCounter), notes: map[engine.CallName]string{}}
	infos := s.infos(h)
	got := map[string]string{}
	for i, p := range infos {
		for j, r := range p.Results {
			got[h.Blocks[i].Results[j].CallID] = fmt.Sprintf("superseded %t, kept %t", r.Superseded, r.Keep)
		}
	}
	for id, want := range map[string]string{
		"1": "superseded true, kept false", // older, although its call changed something
		"2": "superseded true, kept false", // older
		"3": "superseded false, kept true", // no key: a change is never replaced
		"4": "superseded false, kept true", // the newest of "b"
		"5": "superseded false, kept true", // the newest of "a"
	} {
		if got[id] != want {
			t.Errorf("result %s: %s, want %s", id, got[id], want)
		}
	}
}
