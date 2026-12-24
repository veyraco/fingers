package lifecycle

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

const (
	packAtOnce    = 8                // runs that are packed side by side
	packCall      = time.Minute      // the longest one try may take
	packFor       = 10 * time.Minute // how long the record of a run is tried again
	packPauseFrom = time.Second      // the first wait between two tries; each next one is twice as long
	packPauseTo   = 30 * time.Second
)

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

// RecordKey is the key under which the record of a run is stored among the objects of its organization (FG34). A run is one
// attempt, so it has one record.
func RecordKey(ref journal.Ref) string {
	return fmt.Sprintf("org/%s/runs/%s/record.jsonl.zst", ref.Org, ref.Run)
}

// Pack writes the record of a closed run, compressed, and then notes for the sweeper that the journal may go (FG34, RC85).
// The order matters: the sweeper drops the journal some time later, and from then on the record is the only copy. Pack
// changes nothing when it is done again, also after the journal is gone.
func (l *Lifecycle) Pack(ctx context.Context, ref journal.Ref) error {
	var record bytes.Buffer
	out := journal.NewRecordWriter(&record)
	err := journal.Pack(ctx, l.d.Journal, l.d.Sealer, ref, out)
	if errors.Is(err, journal.ErrEmpty) { // the sweeper dropped it, so its record is stored
		return nil
	}
	if err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := l.d.Objects.Put(ctx, ref.Org, RecordKey(ref), &record); err != nil {
		return err
	}
	return l.d.Journal.Close(ctx, ref, l.d.RT.Now())
}

// Ready is the Ready of the journal.Sweeper of this copy: a listed journal may go when the row of its run says that it ended
// and its record is there (FG34). A record that is missing is packed now, and the journal goes at a later pass: so a journal
// whose packing was lost with its copy is packed by the sweep of another one. A run that did not end keeps its journal, and
// so does one whose record cannot be looked for or written in packCall: a call that hangs must not stop the sweep. A copy looks only at the journals of the run shards that it holds.
func (l *Lifecycle) Ready(ctx context.Context, ref journal.Ref) (bool, error) {
	if l.d.Shards > 0 && !l.holdsShard(core.ShardOf(ref.Run, l.d.Shards)) {
		return false, nil
	}
	var row runstate.RunRow
	if err := l.once(ctx, callFor, func(ctx context.Context) (err error) {
		row, err = l.d.State.Run(ctx, ref.Org, ref.Run)
		return err
	}); err != nil {
		return false, err
	}
	if row.State != core.RunEnded || !l.holdsShard(row.RunShard) {
		return false, nil
	}
	err := l.once(ctx, packCall, func(ctx context.Context) error {
		record, err := l.d.Objects.Get(ctx, ref.Org, RecordKey(ref))
		if err != nil {
			return err
		}
		return record.Close()
	})
	if errors.Is(err, port.ErrNoObject) {
		return false, l.once(ctx, packCall, func(ctx context.Context) error { return l.Pack(ctx, ref) })
	}
	return err == nil, err
}

// holdsShard reports whether this copy holds a run shard.
func (l *Lifecycle) holdsShard(shard core.RunShard) bool {
	_, ok := l.d.Lease.Fence(shard)
	return ok
}

// packLater packs a run in a task of its own. The run has ended: it holds no place, and its own context is over. The task
// needs no lease either, because every copy would write the same bytes.
func (l *Lifecycle) packLater(ref journal.Ref) {
	l.mu.Lock()
	l.waiting = append(l.waiting, ref)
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
		ref := l.waiting[0]
		l.waiting = l.waiting[1:]
		l.mu.Unlock()

		err := l.packPatiently(ref)

		l.mu.Lock()
		l.stats.Packing--
		if err == nil {
			l.stats.Packed++
		} else {
			l.stats.NotPacked, l.stats.LastError = l.stats.NotPacked+1, err.Error()
		}
		l.mu.Unlock()
	}
}

func (l *Lifecycle) packPatiently(ref journal.Ref) error {
	until := l.d.RT.Steady() + packFor
	for pause := packPauseFrom; ; pause = min(2*pause, packPauseTo) {
		err := l.once(context.Background(), packCall, func(ctx context.Context) (err error) {
			defer func() { // a panic of a port must not end the process (DV-10)
				if value := recover(); value != nil {
					err = fmt.Errorf("lifecycle: panic: %v", value)
				}
			}()
			return l.Pack(ctx, ref)
		})
		if err == nil || errors.Is(err, journal.ErrChain) || errors.Is(err, journal.ErrBody) || l.d.RT.Steady() >= until {
			return err
		}
		l.d.RT.Sleep(pause)
	}
}
