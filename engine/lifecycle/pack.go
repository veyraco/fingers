package lifecycle

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/veyraco/fingers/journal"
)

const (
	packAtOnce    = 8                // runs that are packed side by side
	packCall      = time.Minute      // the longest one try may take
	packFor       = 10 * time.Minute // how long the record of a run is tried again
	packPauseFrom = time.Second      // the first wait between two tries; each next one is twice as long
	packPauseTo   = 30 * time.Second
)

// closedRun is a run whose record is still to be written.
type closedRun struct {
	ref     journal.Ref
	attempt int16
}

// Stats is what a life cycle reports about packing (FG34, FG53). Whoever ends the process waits until Packing is zero;
// a run that was not packed keeps its journal, and Pack does it later.
type Stats struct {
	Packing   int    // closed runs whose record is not written yet
	Packed    uint64 // records that were written
	NotPacked uint64 // runs that were given up; their journals stay
	LastError string // why the last of them was given up
}

// Stats returns the counts up to now.
func (l *Lifecycle) Stats() Stats {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.stats
}

// RecordKey is the key under which the record of an attempt is stored among the objects of its organization (FG34).
func RecordKey(ref journal.Ref, attempt int16) string {
	return fmt.Sprintf("org/%s/runs/%s/record-%d.jsonl", ref.Org, ref.Run, attempt)
}

// Pack writes the record of a closed run and then notes for the sweeper that the journal may go (FG34, RC85). The order
// matters: the sweeper drops the journal some time later, and from then on the record is the only copy. Pack changes
// nothing when it is done again, also after the journal is gone.
func (l *Lifecycle) Pack(ctx context.Context, ref journal.Ref, attempt int16) error {
	var record bytes.Buffer
	err := journal.Pack(ctx, l.d.Journal, l.d.Sealer, ref, &record)
	if errors.Is(err, journal.ErrEmpty) { // the sweeper dropped it, so its record is stored
		return nil
	}
	if err != nil {
		return err
	}
	if err := l.d.Objects.Put(ctx, ref.Org, RecordKey(ref, attempt), &record); err != nil {
		return err
	}
	return l.d.Journal.Close(ctx, ref, l.d.RT.Now())
}

// packLater packs a run in a task of its own. The run has ended: it holds no place, and its own context is over. The task
// needs no lease either, because every copy would write the same bytes.
func (l *Lifecycle) packLater(run closedRun) {
	l.mu.Lock()
	l.waiting = append(l.waiting, run)
	l.stats.Packing++
	start := l.stats.Packing <= packAtOnce
	l.mu.Unlock()
	if start {
		l.d.RT.Go("lifecycle/pack", l.packAll)
	}
}

// packAll packs runs until none waits.
func (l *Lifecycle) packAll() {
	for {
		l.mu.Lock()
		if len(l.waiting) == 0 {
			l.mu.Unlock()
			return
		}
		run := l.waiting[0]
		l.waiting = l.waiting[1:]
		l.mu.Unlock()

		err := l.packPatiently(run)

		l.mu.Lock()
		l.stats.Packing--
		if err == nil {
			l.stats.Packed++
		} else {
			l.stats.NotPacked, l.stats.LastError = l.stats.NotPacked+1, err.Error()
		}
		l.mu.Unlock()
		return
	}
}

func (l *Lifecycle) packPatiently(run closedRun) error {
	until := l.d.RT.Steady() + packFor
	for pause := packPauseFrom; ; pause = min(2*pause, packPauseTo) {
		err := l.once(context.Background(), packCall, func(ctx context.Context) (err error) {
			defer func() { // a panic of a port must not end the process (DV-10)
				if value := recover(); value != nil {
					err = fmt.Errorf("lifecycle: panic: %v", value)
				}
			}()
			return l.Pack(ctx, run.ref, run.attempt)
		})
		if err == nil || errors.Is(err, journal.ErrChain) || errors.Is(err, journal.ErrBody) || l.d.RT.Steady() >= until {
			return err
		}
		l.d.RT.Sleep(pause)
	}
}
