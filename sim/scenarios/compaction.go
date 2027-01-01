package scenarios

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/engine/compact/control"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/sim/checkers"
	"github.com/veyraco/fingers/sim/kernel"
)

const (
	// window is the context window of the model in the scenario of the compaction, in tokens. It is small, so that a job of
	// twenty turns fills it.
	window = 16_000
	// poor is a summary that says nothing. So every fact that a later request has comes from the code (FG26).
	poor = "Nothing worth a word happened."
	// asksForSummary stands in the system text of a question for a summary, and in no other request.
	asksForSummary = "You are a context summarization assistant."
)

// small gives every model the window of this scenario.
type small struct{ port.Definitions }

func (d small) Model(ctx context.Context, ref port.ManifestRef, c port.ConnectionRef) (port.ModelRecord, error) {
	m, err := d.Definitions.Model(ctx, ref, c)
	m.Window, m.CompactAt, m.MaxOutput = window, 0, 1000
	return m, err
}

// context returns the context control of a copy.
func (in *installation) context(rt core.Runtime, ports fake.Ports, families map[string]dialect.Family) *control.Control {
	return control.New(control.Deps{
		RT: rt, Model: ports.Model, Defs: ports.Definitions, Families: families,
		Plan: func(context.Context, port.RunContext) ([]byte, error) { return []byte(in.plan), nil },
	})
}

var stepName = regexp.MustCompile(`This is step (\d+)\.`)

// numbered returns the number of the next turn from the newest answer in a conversation. A compaction takes the old answers away,
// so counting them would not do.
func numbered(conversation string) int {
	found := stepName.FindAllStringSubmatch(conversation, -1)
	if len(found) == 0 {
		return 0
	}
	return must(strconv.Atoi(found[len(found)-1][1])) + 1
}

// compaction: a long job fills the window of its model, and the summary that the model writes says nothing. The request behind
// it has all twenty facts: the steps of the plan, the open points, the changes and the files (GT14). The copy dies while the
// summary is written, or at any other moment, and the next copy goes on with the same facts.
func compaction(w *kernel.World, s setup, t *tally) {
	const changing, looking = 5, 16
	s.tools, s.compacts = workshop(), true
	for i := range s.tools {
		if s.tools[i].Def.Name == "look" {
			s.tools[i].Do = func([]byte) port.ToolResult { return port.ToolResult{Body: []byte(strings.Repeat("word ", 800))} }
		}
	}
	var facts, points []string
	for i := range changing {
		letter := string(rune('A' + i))
		s.plan += fmt.Sprintf("%d. planned step %s\n", i+1, letter)
		points = append(points, "open point "+letter)
		facts = append(facts, "planned step "+letter, "open point "+letter, fmt.Sprintf("- set shelf%d", i), fmt.Sprintf("file%d.txt", i))
	}
	if s.faults.noPlan {
		s.plan = ""
	}
	in := install(w, s)
	check(in.host.Proofs.Set("list", port.ProofResult{State: port.ProofMissing, Points: points}))

	var answers []fake.Answer
	says := func(parts ...string) {
		answers = append(answers, in.answer(append([]string{fmt.Sprintf("This is step %d.", len(answers))}, parts...)...))
	}
	for i := range changing {
		says(fmt.Sprintf("set>shelf%d", i), fmt.Sprintf("write>file%d.txt:%s", i, notes))
	}
	says() // the check finds the open points, which the compaction takes into its summary later
	for i := range looking {
		says(fmt.Sprintf("look>%d", i))
	}
	in.add("a", 1)
	j := in.order(core.PriorityOrdered, "list", answers...)
	in.when(func() bool { return in.reached(changing + 2) }, 0, func() {
		check(in.host.Proofs.Set("list", port.ProofResult{
			State: port.ProofProved, Evidence: port.Evidence{Kind: core.ProofOutsideEvent, ID: "the list is whole"},
		}))
	})
	around := w.Rand().IntN(2) == 0
	if around {
		in.when(func() bool { return in.summaries > 0 }, between(w, 0, 2*time.Second), func() { w.Kill("a") })
	} else {
		in.at(between(w, 0, 15*time.Second), func() { w.Kill("a") })
	}
	in.when(in.dead("a"), between(w, 0, 3*time.Second), func() { in.add("b", 2) })
	in.ends(100*time.Second, func() error {
		if err := j.ended(core.OutcomeFinished, core.OrderDone); err != nil {
			return err
		}
		if err := checkers.OnceEach(in.host.Owner); err != nil {
			return err
		}
		after := 0
		for _, q := range in.asked {
			if !strings.Contains(q.text, poor) {
				continue
			}
			after++
			for _, fact := range facts {
				if !strings.Contains(q.text, fact) {
					return fmt.Errorf("the request of turn %d stands behind a compaction, and the fact %q is lost", q.turn, fact)
				}
			}
		}
		if after == 0 {
			return fmt.Errorf("no request stands behind a compaction, and there were %d turns", len(in.asked))
		}
		t.note("died around the summary", around)
		t.note("asked for another summary", in.summaries > 1)
		return nil
	})
}

// reached reports whether the model was asked for this turn.
func (in *installation) reached(turn int) bool {
	return len(in.asked) > 0 && in.asked[len(in.asked)-1].turn >= turn
}
