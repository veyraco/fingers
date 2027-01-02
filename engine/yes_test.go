package engine

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine/script"
	"github.com/veyraco/fingers/fake"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/sim/kernel"
)

// The tests of this file are about a yes and the parks behind it: one that no call has used stays good over a park for a
// service that is away, and no yes ever lets two calls pass (GR667).

// A person says yes, and then a service is away. When it is back the call runs once and nobody is asked again. The next
// equal call needs a yes of its own, whatever happened to the copy in between.
func TestAYesOutlivesAServiceThatIsAway(t *testing.T) {
	rights := func(r *rig, away bool) {
		if away {
			r.host.Access.Force(port.RightsNotKnown)
		} else {
			r.host.Access.Unforce()
		}
	}
	definitions := func(r *rig, away bool) { r.host.Definitions.SetAway(away) }
	for name, c := range map[string]struct {
		away func(r *rig, away bool)
		kill string // the point at which the copy dies after the service is back
		late bool   // the service goes away behind the call that used the yes, and not before it
	}{
		"the rights are not known":                        {away: rights},
		"the definitions are away":                        {away: definitions},
		"and the copy dies when it gets the run":          {away: rights, kill: "runstate/BeginRun/answer"},
		"and the copy dies between the use and its entry": {away: rights, kill: "toolcall/start"},
		"the yes is used already":                         {away: rights, late: true},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 3*time.Hour, []fake.Tool{asks(), looks(5 * time.Second)}, func(r *rig) func() {
				said := false
				yes := func(run Run) { // the host gives the yes at every resume, used or not
					if said {
						run.Approve(digest("setprice", "a"))
					}
				}
				one, two := &proving{r: r, resumed: yes}, &proving{r: r, resumed: yes}
				one.m = r.add("a", 1, Hooks{Lifecycle: one})
				j := r.place(nil)
				check(r.script.Add(r.says("setprice>a", "look>b", "setprice>a"), r.says(allDone)))
				if c.late {
					r.when("call look", time.Second, func() { c.away(r, true) })
				}
				went := false
				rt := r.w.Runtime("test")
				rt.Go("platform", func() {
					j.untilParked(rt, 1)
					j.parked(core.ParkApproval)
					said = true
					r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: digest("setprice", "a")})
					if !c.late {
						c.away(r, true)
					}
					j.resume()
					j.untilParked(rt, 2)
					j.parked(core.ParkServiceDown)
					c.away(r, false)
					if c.kill != "" {
						r.w.OnPoint("a", c.kill, kernel.KillHere())
					}
					j.placeWhenDue(rt)
					if c.kill != "" {
						for !r.w.Killed("a") {
							rt.Sleep(time.Second)
						}
						two.m = r.add("b", 2, Hooks{Lifecycle: two})
					}
					j.untilParked(rt, 3)
					went = true
				})
				return func() {
					var why []core.ParkReason
					for _, p := range r.parks {
						why = append(why, p.Reason)
					}
					want := []core.ParkReason{core.ParkApproval, core.ParkServiceDown, core.ParkApproval}
					if !went || !slices.Equal(why, want) || !maps.Equal(r.changes(), once([]string{"a"})) {
						t.Errorf("went %t: the run parked for %v, and the changes are %v", went, why, r.changes())
					}
				}
			})
		})
	}
}

// A script asks the same thing twice, a person says yes once, and the first question gets its result from the next holder and
// not from its call: because the copy died around the change, or because a person says that it was not made. The question has
// used the yes, so the second one asks again.
func TestAYesLetsOneQuestionOfAScriptPass(t *testing.T) {
	pay := tool("pay", core.EffectNotRepeatable, 0)
	pay.Scope, pay.AskPerson = core.ScopeOutside, true
	for name, c := range map[string]struct {
		tool fake.Tool
		kill string // the point at which the copy dies after the service is back; without one a person says: not made
		made []string
	}{
		"the copy dies before the change":    {tool: asks(), kill: "toolcall/start", made: []string{"a"}},
		"the copy dies behind the change":    {tool: asks(), kill: "tools/Execute/answer", made: []string{"a"}},
		"the copy dies before the result":    {tool: asks(), kill: "toolcall/ended", made: []string{"a"}},
		"a person says that it was not made": {tool: pay},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 3*time.Hour, []fake.Tool{scripted(), c.tool}, func(r *rig) func() {
				name := c.tool.Def.Name
				j, yes := r.saysYes(digest(name, "a"))
				r.code["try"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
					one := printed(ask(question(name, "a")))
					return one + printed(ask(question(name, "a"))), ""
				}
				check(r.script.Add(r.runs([]string{name}, "try"), r.says(allDone)))
				want := []core.ParkReason{core.ParkApproval, core.ParkServiceDown, core.ParkApproval}
				if c.kill == "" {
					r.host.Owner.Silence(name, fake.SilentUnchanged)
					want = slices.Insert(want, 2, core.ParkChangeUnknown)
				}
				rt := r.w.Runtime("test")
				rt.Go("platform", func() {
					yes(rt)
					if c.kill != "" {
						r.w.OnPoint("a", c.kill, kernel.KillHere())
					}
					j.placeWhenDue(rt)
					if c.kill != "" {
						r.takenOver(rt, digest(name, "a"))
						return
					}
					j.untilParked(rt, 3)
					j.parked(core.ParkChangeUnknown)
					r.host.Owner.Silence(name, 0)
					row := must(r.db.Connect(core.NewRuntime()).ChangesOfOrder(context.Background(), j.rc.Org, j.rc.Order))[0]
					check(r.db.DecideChange(j.rc.Org, row.Key, false, ""))
					j.resume()
				})
				return func() {
					j.parked(core.ParkApproval)
					if why := r.parkedFor(); !slices.Equal(why, want) || !maps.Equal(r.changes(), once(c.made)) {
						t.Errorf("the run parked for %v, and the changes are %v", why, r.changes())
					}
				}
			})
		})
	}
}

// A question that reads was begun with a yes when the copy died, and the script of the next holder does not ask it again. It
// has used the yes: the equal call that the model makes then needs one of its own.
func TestAQuestionThatIsNotAskedAgainUsesItsYes(t *testing.T) {
	peek := tool("peek", core.EffectReads, 5*time.Second)
	peek.AskPerson = true
	play(t, 3, 3*time.Hour, []fake.Tool{scripted(), peek}, func(r *rig) func() {
		j, yes := r.saysYes(digest("peek", "a"))
		r.code["try"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			if r.w.Killed("a") {
				return "early", ""
			}
			return printed(ask(question("peek", "a"))), ""
		}
		check(r.script.Add(r.runs([]string{"peek"}, "try"), r.says("peek>a"), r.says(allDone)))
		r.when("call peek", time.Second, func() { r.w.Kill("a") })
		rt := r.w.Runtime("test")
		rt.Go("platform", func() {
			yes(rt)
			j.placeWhenDue(rt)
			r.takenOver(rt, digest("peek", "a"))
		})
		return func() {
			j.parked(core.ParkApproval)
			want := []core.ParkReason{core.ParkApproval, core.ParkServiceDown, core.ParkApproval}
			if why, n := r.parkedFor(), r.count("call peek"); !slices.Equal(why, want) || n != 1 {
				t.Errorf("the run parked for %v, and %d calls were made, want 1", why, n)
			}
		}
	})
}

// saysYes places a run on the copy "a". The function it returns waits until the run asks a person, says yes to the call with this
// digest, and comes back when the run is parked for a service that was away and is back. From then on the host gives the yes
// at every resume, used or not.
func (r *rig) saysYes(d core.Digest) (j *job, yes func(rt core.Runtime)) {
	said := false
	one := &proving{r: r, resumed: func(run Run) {
		if said {
			run.Approve(d)
		}
	}}
	one.m = r.add("a", 1, Hooks{Lifecycle: one})
	j = r.place(nil)
	return j, func(rt core.Runtime) {
		j.untilParked(rt, 1)
		j.parked(core.ParkApproval)
		said = true
		r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: d})
		r.host.Access.Force(port.RightsNotKnown)
		j.resume()
		j.untilParked(rt, 2)
		j.parked(core.ParkServiceDown)
		r.host.Access.Unforce()
	}
}

// takenOver waits until the copy "a" is dead and starts the copy "b", to which the host gives the same yes.
func (r *rig) takenOver(rt core.Runtime, d core.Digest) {
	for !r.w.Killed("a") {
		rt.Sleep(time.Second)
	}
	two := &proving{r: r, resumed: func(run Run) { run.Approve(d) }}
	two.m = r.add("b", 2, Hooks{Lifecycle: two})
}

// parkedFor returns why the runs of the rig parked, in order.
func (r *rig) parkedFor() (why []core.ParkReason) {
	for _, p := range r.parks {
		why = append(why, p.Reason)
	}
	return why
}

// A yes behind a park for a service helps no other call, counts only until its end, and is the host's to give: without it the
// person is asked again. In each case the run parks for a person once more.
func TestWhatAYesDoesNotCover(t *testing.T) {
	for name, c := range map[string]struct {
		model   []string // what the model calls, an answer each
		lives   time.Duration
		forgets bool // the host gives no yes from before the park for the service
		made    []string
	}{
		"other arguments":           {model: []string{"setprice>a", "setprice>b"}, lives: time.Hour, made: []string{"a"}},
		"its end came":              {model: []string{"setprice>a"}, lives: time.Second},
		"the host gives no old yes": {model: []string{"setprice>a"}, lives: time.Hour, forgets: true},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 3*time.Hour, []fake.Tool{asks()}, func(r *rig) func() {
				var yeses []port.Yes
				one := &proving{r: r, resumed: func(run Run) { run.(YesRun).ApproveUntil(yeses...) }}
				one.m = r.add("a", 1, Hooks{Lifecycle: one})
				j := r.place(nil)
				for _, said := range c.model {
					check(r.script.Add(r.says(said)))
				}
				rt := r.w.Runtime("test")
				rt.Go("platform", func() {
					j.untilParked(rt, 1)
					yeses = []port.Yes{{Digest: digest("setprice", "a"), Until: rt.Now().Add(c.lives)}}
					r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: digest("setprice", "a")})
					r.host.Access.Force(port.RightsNotKnown)
					j.resume()
					j.untilParked(rt, 2)
					r.host.Access.Unforce()
					if c.forgets {
						yeses = nil
					}
					rt.Sleep(time.Second)
					j.placeWhenDue(rt)
					j.untilParked(rt, 3)
				})
				return func() {
					var why []core.ParkReason
					for _, p := range r.parks {
						why = append(why, p.Reason)
					}
					want := []core.ParkReason{core.ParkApproval, core.ParkServiceDown, core.ParkApproval}
					if !slices.Equal(why, want) || !maps.Equal(r.changes(), once(c.made)) {
						t.Errorf("the run parked for %v, and the changes are %v", why, r.changes())
					}
				}
			})
		})
	}
}

// A yes of before the park does not help a run whose rights were refused meanwhile: a person is asked about the rights, and
// the host gives no old yes behind that park.
func TestARefusalEndsTheYes(t *testing.T) {
	play(t, 3, 3*time.Hour, []fake.Tool{asks()}, func(r *rig) func() {
		said := false
		one := &proving{r: r, resumed: func(run Run) {
			if said {
				run.Approve(digest("setprice", "a"))
			}
		}}
		one.m = r.add("a", 1, Hooks{Lifecycle: one})
		j := r.place(nil)
		check(r.script.Add(r.says("setprice>a"), r.says(allDone)))
		rt := r.w.Runtime("test")
		rt.Go("platform", func() {
			j.untilParked(rt, 1)
			said = true
			r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: digest("setprice", "a")})
			r.host.Access.Force(port.RightsNotKnown)
			j.resume()
			j.untilParked(rt, 2)
			j.parked(core.ParkServiceDown)
			r.host.Access.TakeAway(j.rc.Run, "the person left")
			r.host.Access.Unforce()
			j.placeWhenDue(rt)
			j.untilParked(rt, 3)
		})
		return func() {
			j.parked(core.ParkNeedsApprovalAgain)
			if n := len(r.changes()); n != 0 {
				t.Errorf("%d changes were made without the rights", n)
			}
		}
	})
}

// Only a park for a service that is away leaves the count of used yeses as it is.
func TestWhichParkBeginsTheCountAnew(t *testing.T) {
	for why := core.ParkReason(1); why.Valid(); why++ {
		if beginsAnew(why) != (why != core.ParkServiceDown) {
			t.Errorf("%s: %t", why, beginsAnew(why))
		}
	}
}

// journalOf has entries with these bodies, all of one copy.
func journalOf(bodies ...any) (out []journal.Entry) {
	for i, body := range bodies {
		e := journal.Entry{Pos: journal.Pos{Epoch: 1, Number: core.Number(i + 1)}}
		switch m := body.(type) {
		case *journalv1.Answer:
			e.Kind, e.Body = journal.KindAnswer, must(journal.EncodeBody(journal.KindAnswer, m))
		case *journalv1.Results:
			e.Kind, e.Body = journal.KindResults, must(journal.EncodeBody(journal.KindResults, m))
		case *journalv1.ScriptCalls:
			e.Kind, e.Body = journal.KindScriptCalls, must(journal.EncodeBody(journal.KindScriptCalls, m))
		case *journalv1.Park:
			e.Kind, e.Body = journal.KindPark, must(journal.EncodeBody(journal.KindPark, m))
		}
		out = append(out, e)
	}
	return out
}

// called is an answer with one call, which has number 1 and the digest d.
func called(d core.Digest) *journalv1.Answer {
	call := &journalv1.ToolCall{Number: 1, ProviderId: "c1", Tool: "setprice", Arguments: []byte(`{}`), Digest: d[:]}
	return &journalv1.Answer{Turn: 1, Parts: []*journalv1.AnswerPart{{Part: &journalv1.AnswerPart_ToolCall{ToolCall: call}}}}
}

// What the next holder reads from the journal about the yeses: behind a service park with any note the used ones stay used,
// and any other park forgets them, because the host gives none from before it.
func TestTheJournalTellsWhichYesIsUsed(t *testing.T) {
	mine, other := core.Digest{1}, core.Digest{2}
	result := &journalv1.Results{Turn: 1, Results: []*journalv1.CallResult{{Number: 1}}}
	aborted := &journalv1.Results{Turn: 1, Results: []*journalv1.CallResult{{Number: 1, Aborted: true}}}
	park := func(why core.ParkReason, note string) *journalv1.Park {
		return &journalv1.Park{Reason: uint32(why), Note: note}
	}
	question := func(d core.Digest) *journalv1.ScriptCalls {
		return &journalv1.ScriptCalls{Turn: 1, Parent: 1, Calls: []*journalv1.ScriptCall{{
			Call: &journalv1.ToolCall{Number: script.FirstNumber, Tool: "setprice", Digest: d[:]},
		}}}
	}
	answer := &journalv1.ScriptCalls{Turn: 1, Parent: 1, Results: []*journalv1.CallResult{{Number: script.FirstNumber}}}
	abortedAnswer := &journalv1.ScriptCalls{Turn: 1, Parent: 1, Results: []*journalv1.CallResult{{
		Number: script.FirstNumber, Aborted: true,
	}}}
	type test struct {
		entries []any
		left    int // of two yeses for mine
	}
	tests := map[string]test{
		"no result":                       {[]any{called(mine)}, 2},
		"a result":                        {[]any{called(mine), result}, 1},
		"an aborted call":                 {[]any{called(mine), aborted}, 1},
		"a result of another call":        {[]any{called(other), result}, 2},
		"another park behind it":          {[]any{called(mine), result, park(core.ParkApproval, "")}, 2},
		"a question":                      {[]any{called(other), question(mine)}, 2},
		"a question with its result":      {[]any{called(other), question(mine), answer, result}, 1},
		"a question that was left behind": {[]any{called(other), question(mine), result}, 1},
		"an aborted question":             {[]any{called(other), question(mine), abortedAnswer}, 1},
		"a question with two plans":       {[]any{called(other), question(mine), question(other)}, 1},
	}
	for _, note := range []string{NoteDefinitionsAway, NoteRightsUnknown, NoteNoRoomForSandbox, "the proof check does not answer", "", "a note of tomorrow"} {
		tests["a service park behind it: "+note] = test{[]any{called(mine), result, park(core.ParkServiceDown, note)}, 1}
	}
	for name, c := range tests {
		p, err := history(journalOf(c.entries...), nil)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if left := p.unused([]port.Yes{{Digest: mine}, {Digest: mine}}); len(left) != c.left {
			t.Errorf("%s: %d yeses are left, want %d", name, len(left), c.left)
		}
	}
}

// Nobody knows which of two equal yeses a call used, so the one that is left is the one that ends first.
func TestTheLongestYesCountsAsUsed(t *testing.T) {
	d, soon, late := core.Digest{1}, time.Unix(100, 0), time.Unix(200, 0)
	p := &past{used: map[core.Digest]int{d: 1}}
	left := p.unused([]port.Yes{{Digest: d, Until: late}, {Digest: d, Until: soon}})
	if len(left) != 1 || !left[0].Until.Equal(soon) {
		t.Errorf("left: %v", left)
	}
	p = &past{used: map[core.Digest]int{d: 1}}
	left = p.unused([]port.Yes{{Digest: d, Until: late}, {Digest: d}})
	if len(left) != 1 || !left[0].Until.Equal(late) {
		t.Errorf("one without an end lives longest, and left is %v", left)
	}
}
