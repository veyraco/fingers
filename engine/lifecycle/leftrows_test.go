package lifecycle

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
)

// A park entry shows that a planned row of its epoch was never sent only when the journal shows every park of the run in that
// epoch. A run that goes on without a park entry in front parked by its row alone, and then the entry proves nothing.
func TestParkedEpoch(t *testing.T) {
	entry := func(epoch core.Epoch, kind journal.Kind, body []byte) journal.Entry {
		return journal.Entry{Pos: journal.Pos{Epoch: epoch}, Kind: kind, Body: body}
	}
	open := func(epoch core.Epoch, reason journalv1.OpenReason) journal.Entry {
		return entry(epoch, journal.KindOpen, must(journal.EncodeBody(journal.KindOpen, &journalv1.Open{Reason: reason})))
	}
	start := open(1, journalv1.OpenReason_OPEN_REASON_START)
	resume := open(1, journalv1.OpenReason_OPEN_REASON_RESUME)
	answer, park := entry(1, journal.KindAnswer, nil), entry(1, journal.KindPark, nil)
	steer := entry(1, journal.KindSteer, nil)
	for name, c := range map[string]struct {
		entries []journal.Entry
		want    core.Epoch
	}{
		"parked once":                          {[]journal.Entry{start, answer, park}, 1},
		"parked twice":                         {[]journal.Entry{start, answer, park, steer, resume, park}, 1},
		"parked by the row alone, then":        {[]journal.Entry{start, answer, resume, park}, 0},
		"and two parks later":                  {[]journal.Entry{start, answer, resume, park, resume, park}, 0},
		"by the row alone in an earlier epoch": {[]journal.Entry{start, answer, open(2, journalv1.OpenReason_OPEN_REASON_RESUME), entry(2, journal.KindPark, nil)}, 2},
		"by the row alone after a takeover": {[]journal.Entry{
			start, answer, open(2, journalv1.OpenReason_OPEN_REASON_TAKEOVER), open(2, journalv1.OpenReason_OPEN_REASON_RESUME),
			entry(2, journal.KindPark, nil),
		}, 0},
		"by the row alone behind a park entry and a takeover": {[]journal.Entry{
			start, answer, park, open(2, journalv1.OpenReason_OPEN_REASON_TAKEOVER), open(2, journalv1.OpenReason_OPEN_REASON_RESUME),
			entry(2, journal.KindPark, nil),
		}, 0},
		"parked, then taken over":               {[]journal.Entry{start, answer, park, open(2, journalv1.OpenReason_OPEN_REASON_TAKEOVER), entry(2, journal.KindClose, nil)}, 1},
		"a takeover in front of the park entry": {[]journal.Entry{start, answer, open(2, journalv1.OpenReason_OPEN_REASON_TAKEOVER), entry(2, journal.KindPark, nil)}, 2},
		"the last park was by the row alone":    {[]journal.Entry{start, park, resume, answer}, 0},
	} {
		got, err := parkedEpoch(c.entries)
		if err != nil || got != c.want {
			t.Errorf("%s: epoch %d, %v; want %d", name, got, err, c.want)
		}
	}
}

// noParks is a journal that takes no park entry while down.
type noParks struct {
	journal.Store
	down *bool
}

func (s noParks) Append(ctx context.Context, ref journal.Ref, e journal.Entry) error {
	if *s.down && e.Kind == journal.KindPark {
		return errors.New("the journal is down")
	}
	return s.Store.Append(ctx, ref, e)
}

// The stop of a run that once parked by its row alone does not take the park entry that came later for a proof that the call
// was never sent: the outcome is unknown (FG33).
func TestStopAfterAParkByTheRowAlone(t *testing.T) {
	play(t, 3, 2*time.Hour, []fake.Tool{asks()}, func(r *rig) func() {
		down := true
		r.written = noParks{r.kept, &down} // the park entry is written by the engine
		r.add("a", 1)
		j := r.place(core.LoopEngine, nil)
		check(r.script.Add(r.says("setprice>a")))
		r.when(j.is(core.RunParked), time.Minute, func() {
			down = false
			j.resume()
			r.when(func() bool { return j.row().State == core.RunParked && j.row().ParkReason == core.ParkApproval }, time.Minute,
				func() { j.send(journal.SignalStop, 1, "") })
		})
		return func() {
			if j.row().State != core.RunEnded || r.parks[0].Reason != core.ParkJournalUnavailable {
				t.Errorf("the run is %v after the parks %+v", j.row().State, r.parks)
			}
			if rows := j.changes(); !slices.Equal(rows, []core.ChangeState{core.ChangeUnknown}) || len(r.host.Owner.Changes()) != 0 {
				t.Errorf("the change rows are %v, want one that is unknown", rows)
			}
		}
	})
}

// The stop of a parked run refuses the question of a script that was never sent.
func TestStopOfRunParkedInAScript(t *testing.T) {
	script := fake.Tool{
		Def:    port.ToolDef{Name: fake.ScriptTool, Description: "Runs a script", Schema: []byte(`{"type":"object"}`)},
		Effect: core.EffectReads, Scope: core.ScopeInside, Core: true,
	}
	play(t, 3, 20*time.Minute, []fake.Tool{script, asks()}, func(r *rig) func() {
		r.scripts = fake.NewScripts(map[string]fake.ScriptCode{
			"try": func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
				ask(port.ScriptQuestion{Tool: "setprice", Arguments: []byte(arguments("a"))})
				return "done", ""
			},
		})
		r.add("a", 1)
		j := r.place(core.LoopEngine, nil)
		answer := r.says()
		answer.Parts = []fake.Part{fake.Call("call_script", fake.ScriptTool, `{"code":"try","tools":["setprice"]}`)}
		check(r.script.Add(answer))
		r.when(j.is(core.RunParked), time.Minute, func() { j.send(journal.SignalStop, 1, "") })
		return func() {
			if j.row().State != core.RunEnded {
				t.Errorf("the run is %v, want ended", j.row().State)
			}
			if rows := j.changes(); !slices.Equal(rows, []core.ChangeState{core.ChangeRefused}) || len(r.host.Owner.Changes()) != 0 {
				t.Errorf("the change rows are %v, want one that is refused", rows)
			}
		}
	})
}
