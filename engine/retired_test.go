package engine

import (
	"context"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
)

// A run whose journal holds an entry of kind 12, which is reserved, is not run: no model step, no tool call and no entry
// come of it, and it parks because its journal is not read (FG27).
func TestAJournalWithKindTwelveIsNotRun(t *testing.T) {
	play(t, 2, 30*time.Minute, []fake.Tool{asks()}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says("setprice>a"), r.says(allDone)))
		stored := func() (all []journal.Entry) {
			check(r.kept.Read(context.Background(), j.ref, journal.Pos{}, func(e journal.Entry) error {
				all = append(all, e)
				return nil
			}))
			return all
		}
		var before int
		r.when("park approval", 20*time.Minute, func() {
			j.parked(core.ParkApproval)
			all := stored()
			last := all[len(all)-1]
			pos := journal.Pos{Epoch: last.Pos.Epoch, Number: last.Pos.Number + 1}
			body := must(r.sealer().Seal(j.ref.Org, j.ref, pos, journal.Kind(12), nil))
			check(r.kept.Append(context.Background(), j.ref, journal.Entry{Pos: pos, Kind: journal.Kind(12), At: last.At, Body: body}))
			before = len(all) + 1
			r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: digest("setprice", "a")})
			j.resume()
		})
		return func() {
			j.parked(core.ParkJournalUnavailable)
			if got := len(stored()); got != before {
				t.Errorf("the journal has %d entries, and had %d", got, before)
			}
			if got := r.changes(); len(got) != 0 {
				t.Errorf("the run changed %v", got)
			}
			if got := r.count("model "); got != 1 {
				t.Errorf("the model was asked %d times", got)
			}
		}
	})
}

// A run whose order names the loop of a provider's SDK, whose number is reserved, is not run by the engine's own loop: no
// model step and no tool call come of it, and it parks for an answer.
func TestARunOfTheSDKLoopIsNotRun(t *testing.T) {
	play(t, 2, 30*time.Minute, []fake.Tool{asks()}, func(r *rig) func() {
		r.loop = core.LoopSDK
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says("setprice>a"), r.says(allDone)))
		return func() {
			j.parked(core.ParkAnswer)
			if got := r.count("model "); got != 0 {
				t.Errorf("the model was asked %d times", got)
			}
			if got := r.count("call "); got != 0 {
				t.Errorf("%d tool calls were made", got)
			}
			if got := r.changes(); len(got) != 0 {
				t.Errorf("the run changed %v", got)
			}
		}
	})
}
