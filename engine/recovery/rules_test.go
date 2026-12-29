package recovery

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/runstate"
)

// began is the wall time at which every World begins.
var began = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// sound checks what must hold after every schedule: the four invariants of docs/architecture/failure-model.md, and that a
// copy changes nothing once another one goes on with its run.
func (r *rig) sound() error {
	for _, m := range r.copies {
		if s := m.rec.Stats(); s.Panics > 0 {
			return errors.New(s.LastPanic)
		}
	}
	for target, n := range r.made() {
		if n > 1 {
			return fmt.Errorf("%s was changed %d times", target, n)
		}
	}
	if r.wrong {
		return errors.New("the tool gateway was asked about the key of a sandbox call")
	}
	for i, j := range r.jobs {
		finished := 0
		for _, id := range j.runs {
			row := j.rowOf(id)
			entries, err := j.entries(id)
			if err == nil {
				err = j.chain(row, entries)
			}
			if err == nil {
				err = j.owned(row, entries)
			}
			if err == nil {
				err = j.intervals(row, entries)
			}
			if err != nil {
				return fmt.Errorf("job %d, attempt %d: %w", i+1, row.Attempt, err)
			}
			if row.Outcome == core.OutcomeFinished {
				finished++
			}
		}
		if order := j.order(); finished > 1 || (finished == 1) != (order.State == core.OrderDone) {
			return fmt.Errorf("job %d: %d attempts finished, and the order is %s", i+1, finished, order.State)
		}
	}
	return nil
}

// chain checks the accepted entries of an attempt: there is one end at most, it is the last entry, and the row of the run
// names it. The longest request had all answers of the entries but the last one, so nothing else had a part in the run.
func (j *job) chain(row runstate.RunRow, entries []journal.Entry) error {
	answers := 0
	for i, e := range entries {
		if e.Kind == journal.KindClose && i < len(entries)-1 {
			return fmt.Errorf("there is an entry behind the end: %s", j.kinds(row.ID))
		}
		if e.Kind == journal.KindAnswer {
			answers++
		}
	}
	if row.State != core.RunEnded {
		return nil
	}
	last := entries[len(entries)-1]
	// The row never names an earlier entry than before, so it can be ahead of a journal that lost entries.
	if last.Kind != journal.KindClose || noted(&row).Before(last.Pos) || row.Outcome == core.OutcomeFinished && last.Pos != noted(&row) {
		return fmt.Errorf("the run ended at %s, and its journal at %s with %s", noted(&row), last.Pos, last.Kind)
	}
	if row.Outcome != core.OutcomeFinished {
		return nil
	}
	most := 0
	for _, q := range j.r.asked {
		if q.run == row.ID {
			most = max(most, q.turn)
		}
	}
	if most != answers-1 {
		return fmt.Errorf("the longest request had %d answers, and the journal has %d", most, answers)
	}
	return nil
}

// owned compares the change rows of an attempt with what the owners of the tools did.
func (j *job) owned(row runstate.RunRow, entries []journal.Entry) error {
	states := map[core.ToolKey]core.ChangeState{}
	for _, c := range j.changes() {
		if c.Key.Run != row.ID {
			continue
		}
		states[c.Key] = c.State
		if c.State == core.ChangePlanned && row.State == core.RunEnded {
			return fmt.Errorf("the run has ended, and nobody asked what became of %s", c.Key)
		}
		if c.Tool == inSandbox { // it has no owner that a test could ask
			continue
		}
		switch made := j.r.host.Owner.ChangesOf(c.Key); {
		case c.State == core.ChangeDone && made != 1, c.State == core.ChangeRefused && made != 0:
			return fmt.Errorf("the row of %s says %s, and its change was made %d times", c.Key, c.State, made)
		case c.State == core.ChangeRefused && !j.r.closed[c.Key]:
			return fmt.Errorf("the row of %s says %s, and nobody closed the key at its owner", c.Key, c.State)
		}
	}
	for _, c := range j.r.host.Owner.Changes() {
		if c.Key.Run != row.ID || states[c.Key] == core.ChangeUnknown {
			continue
		}
		for _, e := range entries {
			if e.Pos.Epoch > c.Key.Epoch && e.Kind != journal.KindOpen && c.At > e.At.Sub(began) {
				return fmt.Errorf("%s was changed at %v under %s, after entry %s of the next holder", c.Target, c.At, c.Key, e.Pos)
			}
		}
	}
	return nil
}

// intervals checks the held time of an attempt (FG42). No stretch overlaps the next one, and only a run with a place has an
// open one. A stretch that another copy closed ends exactly with the release of the shard or with the last sign of life,
// and nobody works on the run between it and the next one.
func (j *job) intervals(row runstate.RunRow, entries []journal.Entry) error {
	list := j.r.db.Intervals(row.Org, row.ID)
	for i, iv := range list {
		if i > 0 && iv.StartedAt.Before(list[i-1].EndedAt) {
			return fmt.Errorf("stretch %d begins before the one in front of it ends: %+v", i+1, list)
		}
		// A run that waits for its turn among the runs that are taken up alone holds no stretch (PauseInterval).
		holds, last := row.State == core.RunPlaced || row.State == core.RunRunning, i == len(list)-1
		if iv.Open() && !(holds && last) || !iv.Open() && holds && last && row.Tries < runstate.AloneFrom {
			return fmt.Errorf("the run is %s with the stretches %+v", row.State, list)
		}
		if iv.Cause != core.IntervalCrash || last {
			continue
		}
		next := list[i+1]
		var by taken
		for _, g := range j.r.grants[row.RunShard] {
			if !g.TakenAt.After(next.StartedAt) {
				by = g
			}
		}
		want := j.r.sign(by, entries)
		if want.Before(iv.StartedAt) {
			want = iv.StartedAt
		}
		// A run that had not begun has no entry, and its stretch ends where it began.
		begun := slices.ContainsFunc(entries, func(e journal.Entry) bool { return e.At.Before(next.StartedAt) })
		if !begun && iv.EndedAt.Equal(iv.StartedAt) {
			want = iv.StartedAt
		}
		if !iv.EndedAt.Equal(want) && !j.r.paused(row.RunShard, by, iv) {
			return fmt.Errorf("stretch %d ends at %v, want %v", i+1, iv.EndedAt.Sub(began), want.Sub(began))
		}
		for _, e := range entries {
			if e.Pos.Epoch == by.Epoch && e.At.Before(next.StartedAt) {
				return fmt.Errorf("entry %s was written at %v, before stretch %d began at %v", e.Pos, e.At.Sub(began), i+2, next.StartedAt.Sub(began))
			}
		}
	}
	return nil
}

// paused reports whether a stretch ends where the pause of a run that waits for its turn ends it: at the last renewal of
// the holder before, at a takeover no later than by, and after enough takeovers of the shard for the run to be taken up
// alone. The stretch after it begins with the turn, which can be some takeovers later.
func (r *rig) paused(shard core.RunShard, by taken, iv runstate.IntervalRow) bool {
	takeovers := 0
	for _, g := range r.grants[shard] {
		if !g.Takeover() || g.TakenAt.After(by.TakenAt) {
			continue
		}
		if takeovers++; takeovers >= int(runstate.AloneFrom) && g.previous != nil && iv.EndedAt.Equal(g.previous.RenewedAt) {
			return true
		}
	}
	return false
}

// sign is the last sign of life of the copy from which a shard was taken, about one run.
func (r *rig) sign(by taken, entries []journal.Entry) time.Time {
	if !by.Takeover() {
		return by.ReleasedAt
	}
	var at time.Time
	if by.previous != nil {
		at = by.previous.RenewedAt
	}
	for _, e := range entries {
		if e.Pos.Epoch < by.Epoch && e.At.After(at) {
			at = e.At
		}
	}
	return at.Truncate(time.Microsecond)
}

// read returns the last request of a run, in which every result stands that the model read.
func (j *job) read() string {
	for _, q := range slices.Backward(j.r.asked) {
		if q.run == j.run() {
			return q.text
		}
	}
	return ""
}
