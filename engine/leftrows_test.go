package engine

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/sim/kernel"
)

// A replay that ends early closes the rows that it did not run when its call gets its result, not only when the loop ends: a
// later turn can park, and whoever takes the run up after that looks only at the questions of its own turn (FG33).
func TestScriptRowClosedWhenItsReplayEnds(t *testing.T) {
	play(t, 3, 3*time.Hour, []fake.Tool{scripted(), asks()}, func(r *rig) func() {
		life := &proving{r: r, resumed: func(run Run) { run.Approve(digest("setprice", "a")) }}
		life.m = r.add("a", 1, Hooks{Lifecycle: life})
		j := r.place(nil)
		runs := 0
		r.code["try"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			if runs++; runs > 1 {
				return "early", ""
			}
			return printed(ask(question("setprice", "a"))), ""
		}
		check(r.script.Add(
			r.runs([]string{"setprice"}, "try"),
			fake.Answer{Parts: []fake.Part{fake.Call("call_next", "setprice", arguments("b"))}, Usage: port.Usage{Input: 100, Output: 10}},
			r.says("Done.")))
		r.when("park approval", time.Hour, func() {
			r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: digest("setprice", "a")})
			j.resume()
		})
		r.when("park approval", 2*time.Hour, func() { // the second park, of the call of the next turn
			j.parked(core.ParkApproval)
			want := []core.ChangeState{core.ChangeRefused, core.ChangePlanned}
			if rows := j.rows(); !slices.Equal(rows, want) || len(r.changes()) != 0 {
				t.Errorf("the rows are %v, want %v; the changes are %v", rows, want, r.changes())
			}
		})
		return nil
	})
}

// A run that parked by its row alone is resumed and its script does not ask the question again, which may have been sent. The
// owner is asked when the call of script__run has its result: a change that was made counts, one that was not is refused, and
// when the owner cannot say a person is asked (FG33).
func TestScriptRowAfterAParkByTheRowAlone(t *testing.T) {
	for name, c := range map[string]struct {
		before func(r *rig, j *job) // the resume, behind which the script returns at once
		row    core.ChangeState
		made   int
	}{
		"never made": {func(*rig, *job) {}, core.ChangeRefused, 0},
		"made": {func(r *rig, j *job) {
			gateway := r.host.Tools.Connect(r.clock)
			call := port.ToolCall{
				Number: 1, ExternalID: "made", Tool: "setprice", Arguments: []byte(arguments("a")), Origin: port.OriginScript,
			}
			plan := must(gateway.Plan(context.Background(), j.rc, call))
			r.host.Tools.Approve(j.rc, plan)
			key := must(r.db.Connect(core.NewRuntime()).ChangesOfOrder(context.Background(), j.rc.Org, j.rc.Order))[0].Key
			must(gateway.Execute(context.Background(), j.rc, plan, key))
		}, core.ChangeDone, 1},
		"nobody knows": {func(r *rig, _ *job) {
			r.w.OnPoint("a", "tools/CloseKey", kernel.Fail())
		}, core.ChangeUnknown, 0},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 4*time.Hour, []fake.Tool{scripted(), asks()}, func(r *rig) func() {
				life := &proving{r: r, resumed: func(Run) {}}
				life.m = r.add("a", 1, Hooks{Lifecycle: life})
				j := r.place(nil)
				runs := 0
				r.code["try"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
					if runs++; runs > 2 {
						return "early", ""
					}
					return printed(ask(question("setprice", "a"))), ""
				}
				check(r.script.Add(r.runs([]string{"setprice"}, "try"), r.says("Done.")))
				r.when("row setprice planned", time.Second, func() {
					for n := 1; n <= 23; n++ { // the park entry for the yes is not written: the row alone parks the run
						r.w.OnPoint("a", "engine/journal", kernel.Fail().OnlyNth(n))
					}
				})
				r.when("park journal_unavailable", time.Minute, j.resume)
				r.when("park approval", time.Hour, func() {
					c.before(r, j)
					j.resume()
				})
				return func() {
					if c.row == core.ChangeUnknown {
						j.parked(core.ParkChangeUnknown)
						if got := j.kinds(); !strings.HasSuffix(got, "results park") {
							t.Errorf("the journal is %s, want the result of the script in front of the park", got)
						}
					} else {
						j.ended(core.OutcomeFinished)
						if n := j.changesCounted(); n != uint32(c.made) {
							t.Errorf("%d changes counted, want %d", n, c.made)
						}
					}
					if rows := j.rows(); !slices.Equal(rows, []core.ChangeState{c.row}) || r.changes()["a"] != c.made {
						t.Errorf("the row is %v, want %v; the changes are %v", rows, c.row, r.changes())
					}
				}
			})
		})
	}
}

// limited is a life cycle whose hook for a resume ends the attempt by a limit, in front of the calls that have no result.
type limited struct{ *proving }

func (limited) Resume(context.Context, Run) error { return &ending{limit: LimitRepeat} }

// A changing call of the model that may have been sent is left to run again, and the attempt ends before it does. Its row is
// not refused (FG33).
func TestCallLeftToRunWhenTheAttemptEnds(t *testing.T) {
	play(t, 3, 2*time.Hour, []fake.Tool{asks()}, func(r *rig) func() {
		life := &proving{r: r}
		life.m = r.add("a", 1, Hooks{Lifecycle: limited{life}})
		j := r.place(nil)
		check(r.script.Add(r.says("setprice>a")))
		r.when("row setprice planned", time.Second, func() {
			for n := 1; n <= 23; n++ { // the park entry for the yes is not written: the row alone parks the run
				r.w.OnPoint("a", "engine/journal", kernel.Fail().OnlyNth(n))
			}
		})
		r.when("park journal_unavailable", time.Minute, j.resume)
		return func() {
			j.ended(core.OutcomeLimit)
			if rows := j.rows(); !slices.Equal(rows, []core.ChangeState{core.ChangeUnknown}) || len(r.changes()) != 0 {
				t.Errorf("the row is %v, want unknown; the changes are %v", rows, r.changes())
			}
		}
	})
}

// The journal of the engine shows no park behind which nothing was sent when a copy took the run over, went on and parked by
// its row alone.
func TestParkShowsAfterATakeover(t *testing.T) {
	entry := func(epoch core.Epoch, kind journal.Kind, body proto.Message) journal.Entry {
		return journal.Entry{Pos: journal.Pos{Epoch: epoch}, Kind: kind, Body: must(journal.EncodeBody(kind, body))}
	}
	open := func(epoch core.Epoch, reason journalv1.OpenReason) journal.Entry {
		return entry(epoch, journal.KindOpen, &journalv1.Open{Reason: reason})
	}
	start := open(1, journalv1.OpenReason_OPEN_REASON_START)
	answer := entry(1, journal.KindAnswer, &journalv1.Answer{Turn: 1})
	park := func(epoch core.Epoch) journal.Entry { return entry(epoch, journal.KindPark, &journalv1.Park{}) }
	takeover, resume := open(2, journalv1.OpenReason_OPEN_REASON_TAKEOVER), open(2, journalv1.OpenReason_OPEN_REASON_RESUME)
	for name, c := range map[string]struct {
		entries []journal.Entry
		want    bool
	}{
		"a takeover in front of the park entry": {[]journal.Entry{start, answer, takeover, park(2)}, true},
		"behind a park entry and a takeover":    {[]journal.Entry{start, answer, park(1), takeover, resume, park(2)}, false},
	} {
		p, err := history(c.entries, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := p.parkShows(2); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}
