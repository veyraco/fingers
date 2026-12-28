package lifecycle

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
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

	relistPage = 100         // marked rows that are read at once
	relistFor  = time.Minute // after this long a pass begins with no further one
)

// Stats is what a life cycle reports about packing (FG34, FG53). Whoever ends the process waits until Packing is zero;
// a run that was not packed keeps its journal, and Pack does it later.
type Stats struct {
	Packing   int    // closed runs whose record is not written yet
	Packed    uint64 // records that were written
	NotPacked uint64 // runs that were given up; their journals stay
	LastError string // why the last of them was given up

	// Unreadable counts the runs whose journal is not whole: it could not be read whole, or a restart noted in it that a part
	// was lost, or that nobody can rule it out. Each one is an alarm: confirmed entries were lost or changed in the store, or
	// may have been. What was left is among the objects of the organization (RecordKey, UnreadableKey).
	Unreadable     uint64
	LastUnreadable string // the last of these runs, and what was wrong with its journal

	// NotRead counts the ended runs whose journal is not read any more, because its readings did not survive often enough
	// (runstate.MaxTries). Each one is an alarm, once per copy: the fault is in Veyra. The journal stays until the history
	// days of the organization are over, and is then dropped without having been read.
	NotRead     uint64
	LastNotRead string // the last of these runs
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

// UnreadableKey is the key beside the record under which the entries are stored that could not be read (journal.Salvage). Only
// a run whose journal was broken has such an object.
func UnreadableKey(ref journal.Ref) string {
	return fmt.Sprintf("org/%s/runs/%s/unreadable.jsonl", ref.Org, ref.Run)
}

// Pack writes the record of a closed run, compressed, and then notes for the sweeper that the journal may go (FG34, RC85).
// The order matters: the sweeper drops the journal some time later, and from then on the record is the only copy. Pack
// changes nothing when it is done again, also after the journal is gone.
//
// A journal that is broken goes too, because no rule on deletion would ever reach entries that stay behind for good: see salvage.
// One that lost only its last entries has no gap; the row of the run tells that they are missing. While the row cannot be read
// nothing is stored.
//
// A restart that found entries missing, or could not rule it out, writes a mark into its open entry and moves the row on. The
// journal then packs like a whole one and the row tells of no loss, so Pack reads the mark too and counts the run
// (Stats.Unreadable). Its record is the normal one.
func (l *Lifecycle) Pack(ctx context.Context, ref journal.Ref) error {
	var record bytes.Buffer
	out := journal.NewRecordWriter(&record)
	seen := &lastSeen{Store: l.d.Journal}
	var lost bool // only the mark of a restart says that entries are lost
	err := journal.Pack(ctx, seen, l.d.Sealer, ref, out)
	if errors.Is(err, journal.ErrEmpty) { // the sweeper dropped it, so its record is stored
		return nil
	}
	if err == nil {
		row, unknown := l.d.State.Run(ctx, ref.Org, ref.Run)
		if unknown != nil {
			return unknown
		}
		if noted := (journal.Pos{Epoch: row.LastEpoch, Number: row.LastNumber}); seen.last.Before(noted) {
			err = fmt.Errorf("%w: it ends at %s, and the row of the run names %s", journal.ErrChain, seen.last, noted)
		} else {
			lost, err = marked(l.d.Sealer, ref, seen.read)
		}
	}
	if broken(err) {
		err = l.salvage(ctx, ref, err)
	} else if err == nil {
		if err = out.Close(); err == nil {
			err = l.store(ctx, ref, &record, lost)
		}
	}
	if err != nil {
		return err
	}
	return l.d.Journal.Close(ctx, ref, l.d.RT.Now())
}

// store writes the record of a journal that packed whole. A run whose journal carries the mark of a loss is counted once: a
// record that is there already was counted when it was written, by this or by salvage.
func (l *Lifecycle) store(ctx context.Context, ref journal.Ref, record io.Reader, lost bool) error {
	counted := !lost
	if lost {
		var err error
		if counted, err = l.packed(ctx, ref); err != nil {
			return err
		}
	}
	if err := l.d.Objects.Put(ctx, ref.Org, RecordKey(ref), record); err != nil {
		return err
	}
	if !counted {
		l.alarm(ref, errNotedLoss)
	}
	return nil
}

var errNotedLoss = errors.New("lifecycle: a restart noted that entries of the journal were lost, or that nobody can rule it out")

// lastSeen is a journal store that notes what it yielded: the position of the last entry, and of every entry what journal.Fold
// needs, which is its position, its kind and the sealed body of an open entry. When journal.Pack accepts a journal, the last
// position is that of its last accepted entry, because Fold begins there.
type lastSeen struct {
	journal.Store
	last journal.Pos
	read []journal.Entry
}

func (s *lastSeen) Read(ctx context.Context, ref journal.Ref, from journal.Pos, yield func(journal.Entry) error) error {
	return s.Store.Read(ctx, ref, from, func(e journal.Entry) error {
		s.last = e.Pos
		noted := e
		if noted.Kind != journal.KindOpen {
			noted.Body = nil
		}
		s.read = append(s.read, noted)
		return yield(e)
	})
}

// marked reports whether an accepted open entry carries the mark of a restart, which says that confirmed entries were lost, or
// that nobody can rule it out. read are the entries of a lastSeen. The close entry of the restart does not take the mark back
// here, so journal.LostPart is asked without it: that entry ends what recovery has to do, and not the loss.
func marked(s journal.Sealer, ref journal.Ref, read []journal.Entry) (bool, error) {
	accepted, _, err := journal.Fold(func(yield func(journal.Entry) error) error {
		for _, e := range read {
			if e.Kind == journal.KindOpen {
				var err error
				if e.Body, err = s.Open(ref.Org, ref, e.Pos, e.Kind, e.Body); err != nil {
					return err
				}
			}
			if err := yield(e); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return journal.LostPart(slices.DeleteFunc(accepted, func(e journal.Entry) bool { return e.Kind == journal.KindClose }))
}

// broken reports whether an error of the packing lies in the entries themselves, so that no later try can succeed. An error
// of the key ring is none of these, because the key may be there the next time, unless it says that the version does not exist
// (port.ErrNoKeyVersion). Then the entry counts as unreadable (journal.ErrSealed).
func broken(err error) bool {
	return errors.Is(err, journal.ErrChain) || errors.Is(err, journal.ErrBody) || errors.Is(err, journal.ErrSealed)
}

// salvage stores what is left of a journal that cannot be packed: the entries that can be read as the record of the run, the
// others byte for byte in a second object beside it. The second object is written first. So where there is a record, all of the
// journal is stored, and whoever asks for the record alone (Ready) knows enough.
//
// A record that is there already stays as it is. The journal was whole when it was packed, and it is broken now because
// another copy is just dropping it, or because it was damaged later.
func (l *Lifecycle) salvage(ctx context.Context, ref journal.Ref, cause error) error {
	if packed, err := l.packed(ctx, ref); err != nil || packed {
		return err
	}
	var record, unread bytes.Buffer
	out := journal.NewRecordWriter(&record)
	if err := journal.Salvage(ctx, l.d.Journal, l.d.Sealer, ref, cause, out, &unread); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := l.d.Objects.Put(ctx, ref.Org, UnreadableKey(ref), &unread); err != nil {
		return err
	}
	if err := l.d.Objects.Put(ctx, ref.Org, RecordKey(ref), &record); err != nil {
		return err
	}
	l.alarm(ref, cause)
	return nil
}

// alarm counts a run whose journal is not whole.
func (l *Lifecycle) alarm(ref journal.Ref, cause error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stats.Unreadable++
	l.stats.LastUnreadable = fmt.Sprintf("run %s: %v", ref.Run, cause)
}

// packed reports whether the record of a run is stored.
func (l *Lifecycle) packed(ctx context.Context, ref journal.Ref) (bool, error) {
	record, err := l.d.Objects.Get(ctx, ref.Org, RecordKey(ref))
	if errors.Is(err, port.ErrNoObject) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, record.Close()
}

// empty reports whether the journal of a run has no entry at all.
func (l *Lifecycle) empty(ctx context.Context, ref journal.Ref) (bool, error) {
	err := l.d.Journal.Read(ctx, ref, journal.Pos{}, func(journal.Entry) error { return errEntry })
	if errors.Is(err, errEntry) {
		return false, nil
	}
	return err == nil, err
}

var errEntry = errors.New("lifecycle: the journal has an entry")

// Ready is the Ready of the journal.Sweeper of this copy: a listed journal may go when the row of its run says that it ended
// and its record is there (FG34). A record that is missing is packed now, and the journal goes at a later pass: so a journal
// whose packing was lost with its copy is packed by the sweep of another one. A run that did not end keeps its journal, and
// so does one whose record cannot be looked for or written in packCall: a call that hangs must not stop the sweep. A copy
// acts only on the journals of the run shards that it holds. It learns the shard from the run's row, never from the run id,
// so every copy reads the row of every listed journal.
//
// The exception: the journal of a run that stands at runstate.MaxTries is not read, so without a record it is neither
// packed nor salvaged. It may go, unread, when the history days of its organization are over, and Stats.NotRead counts it.
//
// A journal without any entry goes as well: there is nothing to pack, and the messages that people sent to the run go with it.
// When the row names an entry, all of them were lost, which is an alarm like any other loss.
func (l *Lifecycle) Ready(ctx context.Context, ref journal.Ref) (bool, error) {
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
	var packed, empty bool
	if err := l.once(ctx, packCall, func(ctx context.Context) (err error) {
		packed, err = l.packed(ctx, ref)
		return err
	}); err != nil {
		return false, err
	}
	if packed {
		return true, nil
	}
	// What follows reads the journal, and reading it may kill the copy. So the reading is counted before it is made, and
	// the count is taken back once it is over and the copy lives (FG30). A run that stands at runstate.MaxTries is never
	// read again, whatever epoch counted it.
	if row.Tries >= runstate.MaxTries {
		return l.drop(ctx, ref, row)
	}
	f, ok := l.d.Lease.Fence(row.RunShard)
	if !ok {
		return false, nil
	}
	var spent bool
	if err := l.write(ctx, f, func(ctx context.Context) (err error) {
		_, spent, err = l.d.State.CountTry(ctx, f, ref.Org, ref.Run)
		return err
	}); err != nil {
		return false, err
	}
	if spent {
		return l.drop(ctx, ref, row)
	}
	defer func() { // it fails only with the shard
		_ = l.write(ctx, f, func(ctx context.Context) error { return l.d.State.ReturnTry(ctx, f, ref.Org, ref.Run) })
	}()
	if err := l.once(ctx, packCall, func(ctx context.Context) (err error) {
		empty, err = l.empty(ctx, ref)
		return err
	}); err != nil {
		return false, err
	}
	if !empty {
		return false, l.once(ctx, packCall, func(ctx context.Context) error { return l.Pack(ctx, ref) })
	}
	if row.LastNumber > 0 {
		l.alarm(ref, journal.ErrEmpty)
	}
	return true, nil
}

// drop says whether a journal that is not read any more may go: when the history days of its organization are over since
// the run ended, as its packed record would go then. It reads nothing. Without a host that gives the days nothing is
// dropped.
func (l *Lifecycle) drop(ctx context.Context, ref journal.Ref, row runstate.RunRow) (bool, error) {
	l.mu.Lock()
	if !l.notRead[ref] {
		if l.notRead == nil {
			l.notRead = map[journal.Ref]bool{}
		}
		l.notRead[ref] = true
		l.stats.NotRead++
		l.stats.LastNotRead = ref.Org.String() + "/" + ref.Run.String()
	}
	l.mu.Unlock()
	if l.d.HistoryDays == nil {
		return false, nil
	}
	var days int
	if err := l.once(ctx, callFor, func(ctx context.Context) (err error) {
		days, err = l.d.HistoryDays(ctx, ref.Org)
		return err
	}); err != nil {
		return false, err
	}
	if days <= 0 || l.d.RT.Now().Before(row.EndedAt.Add(time.Duration(days)*24*time.Hour)) {
		return false, nil
	}
	l.mu.Lock()
	delete(l.notRead, ref)
	l.mu.Unlock()
	return true, nil
}

// Relist is the Relist of the journal.Sweeper of this copy. The journal of a run has to be on the list from the end of the run
// on, or no rule on deletion ever reaches it. When the journal store refused that, the row of the run has a mark
// (runstate.RunRow.JournalNotListed). Relist lists these journals now and then takes the mark away, in this order: a copy that
// dies in between leaves the mark, and the next pass does both again, which changes nothing.
//
// Only the copy that holds the shard of a run does it. A journal that is refused again keeps its mark and does not hold up the
// others; the error counts them and wraps the first cause. A pass that has gone on for relistFor begins with no further journal.
// Whatever breaks a pass off, the next one goes on behind the last run that it came to, and comes to the runs before that one
// at its end. So journals whose listing hangs until its time is over do not keep the others from their turn.
func (l *Lifecycle) Relist(ctx context.Context) error {
	l.mu.Lock()
	from := l.relisted
	l.mu.Unlock()
	after, around := from, false // around: the pass came to the end of the list and began at its front
	defer func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.relisted = after
	}()

	until := l.d.RT.Steady() + relistFor
	var failed int
	var cause error
	for {
		var page []runstate.NotListed
		if err := l.once(ctx, callFor, func(ctx context.Context) (err error) {
			page, err = l.d.State.JournalsNotListed(ctx, after, relistPage)
			return err
		}); err != nil {
			return err
		}
		over := len(page) < relistPage
		for _, run := range page {
			at := runstate.RunCursor{Org: run.Org, Run: run.Run}
			if around && behind(at, from) {
				over = true
				break
			}
			f, ok := l.d.Lease.Fence(run.RunShard)
			if !ok {
				after = at
				continue
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if l.d.RT.Steady() >= until {
				return errors.Join(errRelist, cause)
			}
			err := l.relist(ctx, f, run)
			if err != nil && !errors.Is(err, runstate.ErrFenced) { // a shard that was just lost is the next holder's
				if failed++; cause == nil {
					cause = err
				}
			}
			after = at
		}
		if !over {
			continue
		}
		after = runstate.RunCursor{}
		if around || from == after {
			break
		}
		around = true
	}
	if failed > 0 {
		return fmt.Errorf("lifecycle: %d journals were not listed: %w", failed, cause)
	}
	return nil
}

// behind reports whether a marked run comes after a cursor in the order of JournalsNotListed.
func behind(run, cursor runstate.RunCursor) bool {
	return cmp.Or(bytes.Compare(run.Org[:], cursor.Org[:]), bytes.Compare(run.Run[:], cursor.Run[:])) > 0
}

var errRelist = errors.New("lifecycle: the pass was too long, more journals wait to be listed")

// relist lists one journal and then takes the mark of its run away.
func (l *Lifecycle) relist(ctx context.Context, f core.Fence, run runstate.NotListed) error {
	if err := l.once(ctx, callFor, func(ctx context.Context) error {
		return l.d.Journal.Close(ctx, journal.Ref{Org: run.Org, Run: run.Run}, l.d.RT.Now())
	}); err != nil {
		return err
	}
	return l.once(ctx, callFor, func(ctx context.Context) error { return l.d.State.NoteListed(ctx, f, run.Org, run.Run) })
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
		if err == nil || l.d.RT.Steady() >= until {
			return err
		}
		l.d.RT.Sleep(pause)
	}
}
