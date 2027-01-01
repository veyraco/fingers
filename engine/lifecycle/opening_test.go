package lifecycle

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/sim/kernel"
)

// history is a host's opening. It says another thing at every later question.
type history struct {
	parts []port.OpeningPart
	asked int
}

func (h *history) Open(context.Context, port.RunContext) ([]port.OpeningPart, error) {
	h.asked++
	if h.asked > 1 {
		return []port.OpeningPart{{Kind: port.OpeningMessage, Role: port.RolePerson, Text: []byte("SECONDTELLING")}}, nil
	}
	return h.parts, nil
}

// aCard is the history of a conversation in which an answer showed a card, many times over.
func aCard() *history {
	h := &history{}
	for range 30 {
		h.parts = append(h.parts,
			port.OpeningPart{Kind: port.OpeningMessage, Role: port.RolePerson, Label: port.LabelInside, Text: []byte("set the price")},
			port.OpeningPart{Kind: port.OpeningMessage, Role: port.RoleAgent, Label: port.LabelInside,
				Text: []byte(`{"card":"set","arguments":{"id":"9"},"digest":"00"} FIRSTTELLING`)})
	}
	return h
}

var opened = regexp.MustCompile(`what follows, up to.*?End of what stood before this run\.`)

// openingOf returns the opening as a request says it.
func openingOf(t *testing.T, req port.StepRequest) string {
	t.Helper()
	var all strings.Builder
	for _, s := range req.Content.Sections {
		for _, b := range s.Data {
			all.Write(b)
		}
	}
	found := opened.FindAllString(all.String(), -1)
	if len(found) != 1 {
		t.Errorf("a request has %d openings", len(found))
		return ""
	}
	return found[0]
}

// A card of the history ends nothing, and the history is no step and no call of the run: the
// run has all its steps, of which only the last is without tools.
func TestTheHistoryOfARunIsNoPartOfTheRun(t *testing.T) {
	play(t, 1, 5*time.Minute, []fake.Tool{looks(), sets()}, func(r *rig) func() {
		h := aCard()
		r.opening, r.turns = h, 3
		r.add("a", 1)
		j := answering(r)
		check(r.script.Add(r.says("look>a"), r.says("look>b"), r.says(allDone)))
		return func() {
			j.answered()
			requests := r.script.Requests()
			if len(requests) != 3 || h.asked != 1 {
				t.Fatalf("%d steps and %d questions", len(requests), h.asked)
			}
			for i, req := range requests {
				if !strings.Contains(openingOf(t, req), "FIRSTTELLING") {
					t.Errorf("step %d does not have the history", i+1)
				}
				if req.Options.NoTools != (i == 2) {
					t.Errorf("step %d: no tools is %v", i+1, req.Options.NoTools)
				}
			}
			start := startOf(j)
			if len(start.GetOpening()) != 60 || start.GetOpeningCut() || !start.GetPrivateRead() {
				t.Errorf("the start entry has %d parts, cut %v, private %v",
					len(start.GetOpening()), start.GetOpeningCut(), start.GetPrivateRead())
			}
		}
	})
}

// After a takeover the same bytes stand at the start, and the host is not asked again.
func TestAHistoryIsReadFromTheJournalAfterATakeover(t *testing.T) {
	play(t, 2, 10*time.Minute, []fake.Tool{looks()}, func(r *rig) func() {
		h := aCard()
		r.opening = h
		r.add("a", 1)
		r.w.OnPoint("a", "engine/journaled", kernel.KillHere().OnlyNth(3)) // behind the results of the first turn
		r.addAfterDeath("b", 2)
		j := answering(r)
		check(r.script.Add(r.says("look>a"), r.says(allDone)))
		return func() {
			if !r.w.Killed("a") {
				t.Fatal("the first copy lives")
			}
			j.answered()
			requests := r.script.Requests()
			if len(requests) != 2 || h.asked != 1 {
				t.Fatalf("%d steps and %d questions", len(requests), h.asked)
			}
			if a, b := openingOf(t, requests[0]), openingOf(t, requests[1]); a != b || !strings.Contains(b, "FIRSTTELLING") {
				t.Errorf("the history after the takeover is %q", b)
			}
		}
	})
}

// A host with nothing to say changes nothing.
func TestARunWithoutHistoryOpensWithItsOrder(t *testing.T) {
	play(t, 1, 5*time.Minute, []fake.Tool{looks()}, func(r *rig) func() {
		h := &history{}
		r.opening = h
		r.add("a", 1)
		j := answering(r)
		check(r.script.Add(r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished, core.OrderDone, "")
			if s := startOf(j); h.asked != 1 || len(s.GetOpening()) != 0 || s.GetPrivateRead() {
				t.Errorf("%d questions, %d parts, private %v", h.asked, len(s.GetOpening()), s.GetPrivateRead())
			}
		}
	})
}

func startOf(j *job) *journalv1.StartContext {
	body := must(journal.DecodeBody(journal.KindOpen, j.entries()[0].Body)).(*journalv1.Open)
	return body.GetStart()
}
