package sandbox

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

// box is the sandbox of one run, under one epoch: open, not open yet, or given back for a while.
//
// Commands run beside each other. Everything else - opening, giving the flags, saving, giving back - happens alone: whoever
// does it has the turn, and no command starts in the meantime. The broker is never called with the lock held.
type box struct {
	s      *Sessions
	at     place
	fence  core.Fence
	ctx    context.Context // of what is done for the box and not for one call; it ends when the box is dropped
	cancel context.CancelFunc

	mu    sync.Mutex // guards what follows
	rc    port.RunContext
	left  func() time.Duration
	taken bool         // somebody has the turn
	waits []core.Queue // of those who wait for it

	ref    port.SandboxRef // the sandbox the run has, or had last
	bound  bool            // ref is open, as far as this copy knows
	maybe  bool            // the broker was asked for a sandbox and gave no answer
	doubt  bool            // the broker failed since ref was confirmed, so it may be gone
	opened uint64          // counts the sandboxes of the box
	news   bool            // the model has to be told that the sandbox is another one

	private bool
	hosts   []string
	owed    bool // the broker of ref does not have the flags yet

	checkpoint string // the newest saved files
	dirty      bool   // a command may have changed files since then
	running    int    // the commands that run
	armed      uint64 // counts the timers; only the newest one counts
	disarm     func() bool
	ended      bool // the run stopped working here, and did not come back

	first map[callAt]core.ToolKey // the first key of a call that an older epoch planned; nil until it was read
}

// callAt names a call of the run, whoever plans it.
type callAt struct {
	turn   core.Turn
	call   uint16
	digest core.Digest
}

// use is the right to run one command in a sandbox.
type use struct {
	ref    port.SandboxRef
	opened uint64
}

// turn waits until nobody else opens, saves or gives back. It fails only when ctx has ended. pass gives the turn on.
func (b *box) turn(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if b.tryTurn() {
			return nil
		}
		q := b.s.d.RT.NewQueue(1)
		b.mu.Lock()
		if !b.taken { // it was passed on just now
			b.mu.Unlock()
			continue
		}
		b.waits = append(b.waits, q)
		b.mu.Unlock()
		q.Take(look)
	}
}

func (b *box) tryTurn() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.taken {
		return false
	}
	b.taken = true
	return true
}

func (b *box) pass() {
	b.mu.Lock()
	waits := b.waits
	b.taken, b.waits = false, nil
	b.mu.Unlock()
	for _, q := range waits {
		q.Put(nil)
	}
}

// enter gives a command its sandbox: it opens one when the run has none, finds out whether a doubtful one is still there, and
// makes sure that the broker has the flags of the run (FG51). leave has to follow.
func (b *box) enter(ctx context.Context, changes bool) (use, error) {
	if err := b.turn(ctx); err != nil {
		return use{}, err
	}
	defer b.pass()
	b.mu.Lock()
	b.stopTimer()
	b.mu.Unlock()
	if err := b.ready(ctx); err != nil {
		b.mu.Lock()
		b.startTimer()
		b.mu.Unlock()
		return use{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.running++
	b.dirty = b.dirty || changes
	return use{b.ref, b.opened}, nil
}

// leave ends the use of a sandbox. failed says that the broker gave no answer.
func (b *box) leave(u use, failed bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.running--
	if failed && u.opened == b.opened {
		b.doubt = true
	}
	b.startTimer()
}

// run runs one command. A command is running for as long as its caller waits for it.
func (b *box) run(ctx context.Context, u use, key core.ToolKey, p port.ToolPlan) (result port.ToolResult, err error) {
	failed := true // also after a panic of the broker
	defer func() { b.leave(u, failed) }()
	result, err = b.s.d.Broker.Exec(ctx, u.ref, key, p)
	failed = err != nil && ctx.Err() == nil
	return result, err
}

// ready opens or confirms the sandbox and gives its broker the flags. The caller has the turn. What it asks the broker for
// is not cut off by the end of a call: a sandbox that was opened and that nobody knows would never be given back.
func (b *box) ready(ctx context.Context) error {
	rt := b.s.d.RT
	until := rt.Steady() + tryFor
	for try := 0; ; try++ {
		err := b.open()
		if err == nil {
			err = b.tell()
		}
		if ended := ctx.Err(); ended != nil {
			return ended
		}
		if err == nil || rt.Steady() >= until {
			return err
		}
		rt.Sleep(pause(try))
		if err := ctx.Err(); err != nil {
			return err
		}
	}
}

// open binds the run when it has no sandbox, or when nobody knows whether it still has one: the broker gives a run whose
// sandbox is open the same one again. A new one starts from the newest saved files.
func (b *box) open() error {
	b.mu.Lock()
	if b.bound && !b.doubt {
		b.mu.Unlock()
		return nil
	}
	rc, from := b.rc, b.checkpoint
	b.maybe = true
	b.mu.Unlock()
	var ref port.SandboxRef
	if err := bounded(b.s.d.RT, b.ctx, moveFor, func(ctx context.Context) (err error) {
		ref, err = b.s.d.Broker.Bind(ctx, rc, from)
		return err
	}); err != nil {
		return err
	}
	b.mu.Lock()
	old, had, was := b.ref, b.ref.ID != "", b.bound
	b.ref, b.bound, b.maybe, b.doubt = ref, true, false, false
	if was && old.ID == ref.ID {
		b.mu.Unlock()
		return nil
	}
	b.opened++
	b.owed = b.private || len(b.hosts) > 0
	// What was not saved is lost with a sandbox, and a new one has nothing to save. Only the first one that this copy gets may
	// have files that another copy did not save.
	b.dirty = !had
	b.news = b.news || had && old.ID != ref.ID || !had && ref.Restored
	b.mu.Unlock()
	b.s.count(func(c *Stats) {
		c.Opened++
		if was {
			c.Replaced++
		}
	})
	if was { // most likely it is gone, but nobody else would give it back
		_ = b.release(old, 1)
	}
	return nil
}

// tell gives the broker the flags of the run when it does not have them.
func (b *box) tell() error {
	b.mu.Lock()
	ref, private, hosts, owed := b.ref, b.private, slices.Clone(b.hosts), b.owed && b.bound
	b.mu.Unlock()
	if !owed {
		return nil
	}
	err := bounded(b.s.d.RT, b.ctx, askFor, func(ctx context.Context) error {
		return b.s.d.Broker.SetFlags(ctx, ref, private, hosts)
	})
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case err != nil:
		b.doubt = true
	case private == b.private && len(hosts) == len(b.hosts): // both only grow
		b.owed = false
	}
	return err
}

// flag notes what the run has read and reached (W10). An open sandbox hears of it now, or, when somebody has the turn,
// before its next command.
func (b *box) flag(private bool, hosts []string) {
	b.mu.Lock()
	if private && !b.private {
		b.private, b.owed = true, true
	}
	for _, host := range hosts {
		if !slices.Contains(b.hosts, host) {
			b.hosts, b.owed = append(b.hosts, host), true
		}
	}
	send := b.owed && b.bound
	b.mu.Unlock()
	if !send {
		return
	}
	if b.tryTurn() {
		defer b.pass()
		_ = b.tell() // it stays owed, and the next command tries again
		return
	}
	b.s.spawn("sandbox/flags", func() {
		if b.turn(b.ctx) == nil {
			defer b.pass()
			_ = b.tell()
		}
	})
}

// takeNews reports once that the run got another sandbox than it had.
func (b *box) takeNews() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	news := b.news
	b.news = false
	return news
}

// saveLater saves the changed files in a task of its own (FG39). When nobody has the turn it is taken here, so that no
// command can start before the files of this turn are saved.
func (b *box) saveLater() {
	b.mu.Lock()
	needed := b.bound && b.dirty
	b.mu.Unlock()
	if !needed {
		return
	}
	first := b.tryTurn()
	b.s.spawn("sandbox/save", func() {
		if !first && b.turn(b.ctx) != nil {
			return
		}
		defer b.pass()
		b.save(false, true)
	})
}

// save saves the changed files, or all of them, and reports whether the newest state of the files is safe. The caller has
// the turn. Without a change since the last save one try is enough: nothing is lost when it fails. yields says that a save that
// failed makes way for whoever waits for the turn: a later one saves the same files.
func (b *box) save(all, yields bool) bool {
	rt := b.s.d.RT
	b.mu.Lock()
	if !b.bound || !all && !b.dirty {
		b.mu.Unlock()
		return true
	}
	ref, dirty := b.ref, b.dirty
	b.dirty = b.running > 0 // a command that still runs can change files after they were read
	b.mu.Unlock()
	until := rt.Steady() + tryFor
	for try := 0; ; try++ {
		var name string
		err := bounded(rt, b.ctx, moveFor, func(ctx context.Context) (err error) {
			name, err = b.s.d.Broker.Save(ctx, ref, all)
			return err
		})
		if err == nil {
			b.mu.Lock()
			if name != "" { // a broker on a person's machine keeps the files where they are
				b.checkpoint = name
			}
			b.mu.Unlock()
			b.s.count(func(c *Stats) { c.Saves++ })
			return true
		}
		b.mu.Lock()
		makesWay := yields && len(b.waits) > 0
		b.mu.Unlock()
		if !dirty || makesWay || b.ctx.Err() != nil || rt.Steady() >= until {
			b.mu.Lock()
			b.dirty, b.doubt = b.dirty || dirty, true
			b.mu.Unlock()
			b.s.count(func(c *Stats) { c.FailedSaves++ })
			return !dirty
		}
		rt.Sleep(pause(try))
	}
}

// giveBack gives the sandbox back. The caller has the turn, has saved the files and has proved the lease.
func (b *box) giveBack(tries int) error {
	b.mu.Lock()
	ref := b.ref
	b.mu.Unlock()
	err := b.release(ref, tries)
	b.mu.Lock()
	defer b.mu.Unlock()
	if err != nil {
		b.doubt = true
		return err
	}
	b.bound, b.dirty = false, false
	return nil
}

// release gives one sandbox back and notes how long it was open (MT4). The broker takes a repeat for the same release. The
// run store adds what it is told, so it is told once: a missing note is better than one that counts twice.
//
// The tries can take longer than a lease lasts, so there is no further one when the copy lost the run, which gives errNotOurs,
// or cannot prove its lease: the next holder may work in the sandbox. A call that is on its way by then cannot be taken back.
func (b *box) release(ref port.SandboxRef, tries int) error {
	rt := b.s.d.RT
	var seconds int32
	for try := 0; ; try++ {
		err := bounded(rt, b.ctx, askFor, func(ctx context.Context) (err error) {
			seconds, err = b.s.d.Broker.Release(ctx, ref)
			return err
		})
		if err == nil {
			break
		}
		if try+1 >= tries || b.ctx.Err() != nil {
			return err
		}
		rt.Sleep(pause(try))
		if err := b.ours(); err != nil {
			return err
		}
	}
	b.s.count(func(c *Stats) { c.GivenBack++ })
	if seconds <= 0 {
		return nil
	}
	if err := bounded(rt, b.ctx, askFor, func(ctx context.Context) error {
		return b.s.d.State.NoteSandboxSeconds(ctx, b.fence, b.at.org, b.at.run, seconds)
	}); err != nil {
		b.s.count(func(c *Stats) { c.Unnoted++ })
	}
	return nil
}

// end saves all files and gives the sandbox back because the run stops working here (FG39). It does not wait for a command
// that was given up: that one ends with the sandbox. A copy that lost the run in the meantime leaves the sandbox alone, because
// the next holder may work in it already.
func (b *box) end(ctx context.Context) error {
	if err := b.turn(ctx); err != nil {
		return err
	}
	defer b.pass()
	b.mu.Lock()
	b.stopTimer()
	b.ended = true
	bound, maybe := b.bound, b.maybe
	b.mu.Unlock()
	var err error
	if !bound && maybe { // the broker may have opened one all the same
		if err = b.proved(); err == nil {
			bound = b.open() == nil
		}
	}
	if bound {
		b.save(true, false)
		if err = b.proved(); err == nil {
			err = b.giveBack(releaseTries)
		}
	}
	switch {
	case errors.Is(err, errNotOurs):
		b.s.drop(b, true)
		return nil
	case err != nil:
		b.s.count(func(c *Stats) { c.Kept++ })
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.bound, b.maybe, b.doubt, b.dirty, b.left = false, false, false, false, nil
	b.startTimer()
	return nil
}

// stopTimer and startTimer are called with the lock held. The timer runs while no command does: after the hold time the
// sandbox is given back, and a box without a sandbox is forgotten some time after its run has gone.
func (b *box) stopTimer() {
	b.armed++
	if b.disarm != nil {
		b.disarm()
		b.disarm = nil
	}
}

func (b *box) startTimer() {
	b.stopTimer()
	if b.running > 0 || b.ctx.Err() != nil {
		return
	}
	wait := forgetFor
	if b.bound {
		wait = b.s.d.HoldLongest
		if b.left != nil {
			wait = min(wait, max(b.left(), 0)/time.Duration(b.s.d.HoldPart))
		}
	}
	b.wakeIn(wait)
}

func (b *box) wakeIn(d time.Duration) {
	number := b.armed
	b.disarm = b.s.d.RT.After(d, func() { b.s.guard(func() { b.idle(number) }) })
}

// idle is what happens when no command ran for the hold time (FG38, S-101).
func (b *box) idle(number uint64) {
	if b.turn(b.ctx) != nil {
		return
	}
	defer b.pass()
	b.mu.Lock()
	current, bound, ended := number == b.armed && b.running == 0, b.bound, b.ended
	b.mu.Unlock()
	if !current {
		return
	}
	err := b.ours()
	switch {
	case errors.Is(err, errNotOurs):
		b.s.drop(b, true)
		return
	case err != nil:
		b.again(look)
		return
	case !bound:
		if !ended || !b.s.drop(b, false) {
			b.again(forgetFor)
		}
		return
	}
	// Files that could not be saved keep their sandbox: the run is here, and nothing forces it to lose them.
	if !b.save(true, true) || b.ours() != nil || b.giveBack(releaseTries) != nil {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.startTimer()
		return
	}
	b.s.count(func(c *Stats) { c.Idle++ })
	b.again(forgetFor)
}

func (b *box) again(d time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.stopTimer()
	b.wakeIn(d)
}

// ours says whether this copy still has the run. A copy that slept must not give a sandbox back that another one works in.
func (b *box) ours() error {
	lease := b.s.d.Lease
	if f, ok := lease.Fence(b.fence.Shard); !ok || f != b.fence {
		return errNotOurs
	}
	if !lease.Valid() {
		return errors.New("sandbox: the lease cannot be proved")
	}
	return nil
}

// proved is ours for the end of a run: while the lease cannot be proved it waits, for tryFor and no longer.
func (b *box) proved() error {
	rt := b.s.d.RT
	until := rt.Steady() + tryFor
	for {
		err := b.ours()
		if err == nil || errors.Is(err, errNotOurs) || rt.Steady() >= until {
			return err
		}
		rt.Sleep(look)
	}
}

// firstKey returns the key under which the call was planned first. After a takeover a call has a new key, but its command may
// still run in the sandbox under the old one; under the old key its result is found and nothing runs twice (FG59).
func (b *box) firstKey(ctx context.Context, key core.ToolKey, digest core.Digest) (core.ToolKey, error) {
	b.mu.Lock()
	first, order := b.first, b.rc.Order
	b.mu.Unlock()
	if first == nil {
		var rows []runstate.ChangeRow
		for try := 0; ; try++ {
			err := bounded(b.s.d.RT, ctx, askFor, func(ctx context.Context) (err error) {
				rows, err = b.s.d.State.ChangesOfOrder(ctx, b.at.org, order)
				return err
			})
			if err == nil {
				break
			}
			if ctx.Err() != nil {
				return key, ctx.Err()
			}
			if errors.Is(err, runstate.ErrNotFound) || errors.Is(err, runstate.ErrInput) {
				return key, err
			}
			b.s.d.RT.Sleep(pause(try))
		}
		first = map[callAt]core.ToolKey{}
		for i := range rows {
			k := rows[i].Key
			at := callAt{k.Turn, k.Call, rows[i].Digest}
			if known, ok := first[at]; k.Run == b.at.run && k.Epoch < b.fence.Epoch && (!ok || k.Epoch < known.Epoch) {
				first[at] = k
			}
		}
		b.mu.Lock()
		b.first = first // it does not change: only this copy plans calls of the run now
		b.mu.Unlock()
	}
	if known, ok := first[callAt{key.Turn, key.Call, digest}]; ok {
		return known, nil
	}
	return key, nil
}
