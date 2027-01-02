package sandbox

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/engine/internal/halting"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/toolcall"
)

// box is the sandbox of one run, under one epoch: open, not open yet, or given back for a while.
//
// Commands run beside each other. Everything else - opening, giving the flags, saving, giving back - happens alone: whoever
// does it has the turn, and no command starts in the meantime. The broker is never called with the lock held.
type box struct {
	s      *Sessions
	at     place
	fence  core.Fence
	ctx    context.Context         // ends when the box is dropped
	cancel context.CancelCauseFunc // port.ErrLost when another copy, or a newer epoch, has the run

	mu    sync.Mutex      // guards what follows
	work  context.Context // of what is done for the box and not for one call; it ends when the run stops working here, see cut
	stop  context.CancelFunc
	rc    port.RunContext
	left  func() time.Duration
	taken bool         // somebody has the turn
	waits []core.Queue // of those who wait for it

	asked  bool   // the broker was asked what it holds for the run, see find
	before string // the sandbox that the broker named then, empty when the run never had one
	parked bool   // the run was parked before this box: what is noted of an older sandbox is not known

	may    bool // the run says that the broker may use a machine that the host may take back
	older  bool // an older holder of the run may have left a sandbox
	steady bool // the run has left such a machine, or has to, and never goes back

	ref    port.SandboxRef // the sandbox the run has, or had last
	bound  bool            // ref is open, as far as this copy knows
	maybe  bool            // the broker was asked for a sandbox and gave no answer
	doubt  bool            // the broker failed since ref was confirmed, so it may be gone
	opened uint64          // counts the sandboxes of the box
	news   bool            // the model has to be told that the sandbox is another one
	meter  meter           // the time of ref

	private bool
	hosts   []string
	owed    bool // the broker of ref does not have the flags yet

	// What follows serves a sandbox that is about to go (leaving.go).
	leaving uint64 // the sandbox, counted by opened, of which an answer said so; 0 = none did
	due     bool   // a step has ended since, and the sandbox has not been given back

	// The commands that may not run twice and whose results are not in the journal yet, in the order in which they were sent.
	commands  []*command
	inherited bool                        // those of older holders are among them, see inherit
	sent      func(key core.ToolKey) bool // engine.Run.SentBefore

	checkpoint string // the newest saved files

	// What follows serves a repeat (repeat.go). Positions are those of engine.Position.
	runner     engine.LostWork               // the run, when its lost calls can be run again
	stored     uint64                        // up to which call the newest saved files hold what was done
	position   uint64                        // the same for the files of ref
	log        map[uint64]engine.SandboxCall // the changing calls after stored that this box saw end
	lastTurn   core.Turn                     // the newest turn of a call
	lostAt     time.Duration                 // since when time is lost, on the steady clock; 0 = none is
	toRepeat   bool                          // a repeat is owed
	noted      bool                          // the row of the run says so
	repeating  bool                          // an older holder began it
	rerun      bool                          // it ran to its end: a call without a result may be sent once more
	selfGone   bool                          // the engine gave the spare sandbox up itself, so nobody is asked why
	lineOwed   bool                          // the taken machine ran nothing again: said once the run has another sandbox
	lostSteady bool                          // a sandbox that stays was lost, and the next one waits for keepSteady
	// endedBy is the text for the calls of a spare sandbox that was lost and is not made good, empty when there is none;
	// endedIn is that sandbox, counted by opened.
	endedBy string
	endedIn uint64
	// sentRepeat is the sandbox (opened) to which a command was last run again, zero when none was. A repeat that finds
	// another one stops: what ran again there may have acted outside. stoppedRepeat is a repeat that an older holder
	// began in a sandbox that is gone.
	sentRepeat uint64
	// unanswered holds, for each call to a spare sandbox that has no answer yet, when it was first sent. The lost time
	// counts from the earliest one (FG39).
	unanswered map[uint64]time.Duration
	calls      uint64          // counts the keys of unanswered
	trouble    time.Duration   // since when a call waits because of a lost machine; 0 = none does
	troubled   time.Duration   // how long calls waited for that before
	beforeGone bool            // the sandbox named by before stood on a machine that may be taken back
	notes      []dialect.Block // what the model is told at the end of the turn
	dirty      bool            // a command may have changed files since then
	running    int             // the commands that run
	armed      uint64          // counts the timers; only the newest one counts
	disarm     func() bool
	ended      bool // the run stopped working here, and nothing shows yet that it came back; see back

	// What follows serves a wait for room (noroom.go).
	room      engine.SandboxRun // the run, when its clock can leave the wait out
	halts     halting.Run       // the run, when it says at once that it is stopped or lost
	refused   bool              // the broker had no room and has had none since; the steady clock may read 0, so a time cannot say it
	refusedAt time.Duration     // when it first had none, on the steady clock
	waiting   bool              // the box waits for room
	waitFrom  time.Duration     // since when
	waited    time.Duration     // how long it waited before that
	charged   time.Duration     // of the whole: what the run was given
}

// meter is the time for which the run pays a sandbox (MT4). A sandbox that stays with the broker when its run parks or ends is
// noted up to the last call, because nobody can note anything later; the broker's own waiting time is never paid.
type meter struct {
	since time.Duration // when this copy got the sandbox, or came back to it
	last  time.Duration // when the broker answered the last call for it
	kept  bool          // it stayed with the broker, and is noted up to last
	parts bool          // the run came back to a sandbox that had stayed
}

// seconds returns what is to be noted for a sandbox of which the broker says how long it was open. The broker knows best: another
// copy may have had the sandbox before. But its number holds all the time, also what is noted already and what nobody pays.
func (m meter) seconds(broker int32) int32 {
	if m.kept || m.parts {
		return m.own()
	}
	return broker
}

// own returns what this copy knows by itself, in whole seconds.
func (m meter) own() int32 {
	if m.kept {
		return 0
	}
	return int32((m.last - m.since) / time.Second)
}

// command is a command that may not run twice and that was sent to a sandbox. While its result is not in the journal, the run
// store has to say what became of it before the run gets another sandbox: the next holder of the run asks the broker, and the
// broker only knows the newest sandbox (keepResults). The lock of the box guards what follows tool.
type command struct {
	key     core.ToolKey
	tool    string
	result  string // the short form of its result, once it has one
	over    bool   // it was given up without a result
	dropped bool   // its row says, or is about to say, that it did not run again; nothing else may be said of it then
	kept    bool   // its row says what became of it
	again   bool   // it was sent a second time after its spare sandbox was lost; never a third time
	plan    port.ToolPlan
}

// use is the right to run one command in a sandbox.
type use struct {
	ref    port.SandboxRef
	opened uint64
	moved  bool // it is not the sandbox that an older holder of the run had
	// movedSpare says that the one of the older holder stood on a machine that may be taken back.
	movedSpare bool
}

// back notes that the run works here: one that was parked comes back with another handle and another clock, and its next end is
// a new one. A call, the flags and the end of a turn show it. The caller holds the lock of the sessions, so the box is not
// forgotten at the same moment (Sessions.drop).
func (b *box) back(r engine.Run) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rc, b.left, b.sent, b.ended = r.Context(), r.Left, r.SentBefore, false
	b.room, _ = r.(engine.SandboxRun)
	b.halts, _ = r.(halting.Run)
	m, ok := r.(maybeSpare)
	gives := b.s.gives()
	if lost, is := r.(engine.LostWork); is && gives {
		b.runner = lost
	}
	b.may, b.older = gives && ok && m.MayStartAgain(), b.older || gives && ok && m.MayHaveSandbox()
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
// makes sure that the broker has the flags of the run (FG51). leave has to follow. c is nil for a command that may run twice.
func (b *box) enter(ctx context.Context, changes bool, c *command) (use, error) {
	work := b.during()
	if err := b.turn(ctx); err != nil {
		return use{}, err
	}
	defer b.pass()
	b.moveOff(work) // when a command got the turn before the task that the end of the step began
	b.mu.Lock()
	b.stopTimer()
	b.mu.Unlock()
	if err := b.ready(ctx, work); err != nil {
		b.mu.Lock()
		b.startTimer()
		b.mu.Unlock()
		return use{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.running++
	b.dirty = b.dirty || changes
	if c != nil && !slices.Contains(b.commands, c) { // from here on it may be sent
		b.commands = append(b.commands, c)
	}
	return use{b.ref, b.opened, b.moved(), b.beforeGone}, nil
}

// moved reports whether the run no longer has the sandbox that the broker named when this box asked. The caller holds the lock.
func (b *box) moved() bool { return b.before != "" && !(b.bound && b.ref.ID == b.before) }

// gone reports whether the sandbox that an older holder of the run had does not run any more. A command that was sent to it and
// may not run twice is dropped then (FG39, FG59). The broker is asked for tryFor. Nothing is opened.
func (b *box) gone(ctx context.Context) (bool, error) {
	work := b.during()
	if err := b.turn(ctx); err != nil {
		return false, err
	}
	defer b.pass()
	err := b.persist(ctx, work, func() error { return b.find(work) })
	b.mu.Lock()
	defer b.mu.Unlock()
	b.startTimer() // the hold time of a sandbox that find knows of counts from here
	return b.moved(), err
}

// find asks the broker once what it holds for the run, before this box gives the run a sandbox or gives one back (FG39): an
// older holder may have had one. Without an answer nothing is done, so a run never starts from older files because the question
// had none. The caller has the turn.
func (b *box) find(ctx context.Context) error {
	b.mu.Lock()
	rc, asked := b.rc, b.asked
	b.mu.Unlock()
	if asked {
		return nil
	}
	var held port.SandboxState
	if err := bounded(b.s.d.RT, ctx, askFor, func(ctx context.Context) (err error) {
		held, err = b.s.d.Broker.Find(ctx, rc)
		return err
	}); err != nil {
		return err
	}
	b.mu.Lock()
	b.asked, b.before, b.beforeGone = true, held.Last.ID, held.Last.Spare
	b.stored, b.position = held.Position, held.Position
	// The broker knows the newest saved files; the row names those of the last park. An answer with neither is that of a broker
	// that has no record of the run.
	if held.Last.ID != "" || held.Checkpoint != "" {
		b.checkpoint = held.Checkpoint
	}
	open := false
	switch {
	case held.Last.ID == "": // the run never had one
	case held.Open: // it runs on, with its files and its commands, and the next Bind gives it again
		now := b.s.d.RT.Steady()
		b.ref, b.bound, b.doubt, b.dirty = held.Last, true, true, true
		b.opened++
		b.meter = meter{since: now, last: now, parts: b.parked}
		b.owed = b.private || len(b.hosts) > 0
		open = true
	default: // it does not exist any more, and the next one is another: the model is told (FG39)
		b.news = true
		switch {
		case held.Last.Spare:
			b.owe()
		case b.repeating: // the repeat of an older holder ran commands in a sandbox that is gone
			b.sentRepeat = stoppedRepeat
		}
	}
	gone := !open && held.Last.ID != "" && !held.Last.Spare
	behind := open && b.runner != nil && !b.repeating
	b.mu.Unlock()
	if behind { // the files of the open sandbox hold more than the stored ones
		calls, err := b.lostRecords(ctx, held.Position)
		if err != nil {
			b.mu.Lock()
			b.asked = false
			b.mu.Unlock()
			return err
		}
		if len(calls) > 0 {
			b.mu.Lock()
			b.position = max(b.position, engine.Position(calls[len(calls)-1].Key))
			b.mu.Unlock()
		}
	}
	if gone { // a sandbox that stays was lost: what ran there since the last save must never run on a spare one
		if err := b.keepSteady(ctx); err != nil {
			b.mu.Lock()
			b.asked = false
			b.mu.Unlock()
			return err
		}
	}
	if open {
		b.s.count(func(c *Stats) { c.Opened++ })
	}
	return nil
}

// leave ends the use of a sandbox. failed says that the broker gave no answer.
func (b *box) leave(u use, failed bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.running--
	switch {
	case u.opened != b.opened:
	case failed:
		b.doubt = true
	default:
		b.meter.last = b.s.d.RT.Steady()
	}
	b.startTimer()
}

// run runs one command. A command is running for as long as its caller waits for it. c is that of enter.
func (b *box) run(ctx context.Context, u use, key core.ToolKey, p port.ToolPlan, c *command) (result port.ToolResult, err error) {
	failed := true // also after a panic of the broker
	defer func() { b.leave(u, failed) }()
	began := b.s.d.RT.Steady()
	result, err = b.s.d.Broker.Exec(ctx, u.ref, key, b.timed(p))
	failed = err != nil && ctx.Err() == nil
	if err == nil {
		result.Label = port.LabelOutsideContent // whatever the broker says: a job's code wrote it (FG51)
		b.mu.Lock()
		b.heard(&result, u.opened)
		if c != nil {
			c.result = toolcall.StoredResult(result)
		}
		b.troubleOver()
		if p.Effect.Changes() && u.opened == b.opened {
			b.saw(engine.SandboxCall{
				Key: key, Plan: p, Exit: engine.OutcomeOf(result), Body: result.Body, Took: b.s.d.RT.Steady() - began,
			})
		}
		b.mu.Unlock()
	}
	return result, err
}

// timed returns the plan as it is sent now: with the longest time that the command may take (port.ToolPlan.MaxTime).
func (b *box) timed(p port.ToolPlan) port.ToolPlan {
	b.mu.Lock()
	run := b.room
	b.mu.Unlock()
	if run != nil {
		p.MaxTime = run.MaxCallTime()
	}
	return p
}

// keepSteady is called when a sandbox that is not spare is lost. When calls changed files there after the stored ones,
// they may have acted outside, so the run notes that it stays off machines that may be taken back, before the next
// binding. The caller has the turn.
func (b *box) keepSteady(ctx context.Context) error {
	b.mu.Lock()
	needed, stored, work := b.runner != nil && b.may && !b.steady, b.stored, b.runner
	b.mu.Unlock()
	if !needed {
		return nil
	}
	calls, err := b.lostRecords(ctx, stored)
	if err != nil || len(calls) == 0 {
		return err
	}
	if err := work.NoteStays(ctx); err != nil {
		return err
	}
	b.mu.Lock()
	b.steady = true
	b.mu.Unlock()
	return nil
}

// timeLost notes that time is lost from the earliest call without an answer on, or from now. The caller holds the lock.
func (b *box) timeLost() {
	at := b.s.d.RT.Steady()
	for _, since := range b.unanswered {
		at = min(at, since)
	}
	if b.lostAt == 0 || at < b.lostAt {
		b.lostAt = at
	}
}

// troubleSince notes that calls wait because of a lost machine, troubleOver that they do not any more. The caller holds
// the lock of both.
func (b *box) troubleSince(at time.Duration) {
	if b.trouble == 0 {
		b.trouble = at
	}
}

func (b *box) troubleOver() {
	if b.trouble != 0 {
		b.troubled += b.s.d.RT.Steady() - b.trouble
		b.trouble = 0
	}
}

// saw notes a changing call that ended in the sandbox of the run. The caller holds the lock.
func (b *box) saw(c engine.SandboxCall) {
	if b.runner == nil {
		return
	}
	if b.log == nil {
		b.log = map[uint64]engine.SandboxCall{}
	}
	at := engine.Position(c.Key)
	b.log[at], b.position = c, max(b.position, at)
}

// keptUpTo notes that the files are stored as they were at a position. The caller holds the lock.
func (b *box) keptUpTo(at uint64) {
	b.stored = max(b.stored, at)
	maps.DeleteFunc(b.log, func(k uint64, _ engine.SandboxCall) bool { return k <= b.stored })
}

// command returns the command of a key. sent notes it at once: an older holder may have sent it, and the run may get another
// sandbox before the call enters it. Any other one is noted by enter.
func (b *box) command(key core.ToolKey, tool string, sent bool) *command {
	b.mu.Lock()
	defer b.mu.Unlock()
	if at := slices.IndexFunc(b.commands, func(c *command) bool { return c.key == key }); at >= 0 {
		b.commands[at].over = false
		return b.commands[at]
	}
	c := &command{key: key, tool: tool}
	if sent {
		b.commands = append(b.commands, c)
	}
	return c
}

// giveUp notes that nobody waits for the result of a command any more, and reports whether its row says already that it did
// not run again. c is nil for a command that may run twice.
func (b *box) giveUp(c *command) (dropped bool) {
	if c == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	c.over = true
	return c.dropped
}

// forget forgets the commands: their results are in the journal.
func (b *box) forget() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.commands, b.inherited, b.rerun = nil, true, false
}

// inherit notes the commands that an older holder sent and whose results are missing, once and only when the run had a sandbox
// before. The run may get another sandbox before these calls are made again. The caller has the turn.
func (b *box) inherit(ctx context.Context) error {
	b.mu.Lock()
	rc, needed, sent := b.rc, b.before != "" && !b.inherited, b.sent
	b.mu.Unlock()
	if !needed {
		return nil
	}
	var rows []runstate.ChangeRow
	if err := bounded(b.s.d.RT, ctx, askFor, func(ctx context.Context) (err error) {
		rows, err = b.s.d.State.ChangesOfOrder(ctx, rc.Org, rc.Order)
		return err
	}); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.inherited = true
	for i := range rows {
		row := &rows[i]
		// Of an unknown one the next holder says so by itself, and one with a result is not sent again.
		open := row.State == core.ChangePlanned || row.State == core.ChangeDone && row.ResultRef == ""
		if row.Sandbox && open && once(row.Effect) && row.Key.Run == rc.Run && row.Key.Epoch < b.fence.Epoch && sent(row.Key) {
			known := slices.ContainsFunc(b.commands, func(c *command) bool { return c.key == row.Key })
			if !known {
				b.commands = append(b.commands, &command{key: row.Key, tool: row.Tool})
			}
		}
	}
	return nil
}

// alive asks the broker whether the run still has its sandbox. Bind would answer that too, but it opens another one when the
// answer is no, and then it is too late for keepResults. The caller has the turn.
func (b *box) alive(ctx context.Context) (bool, error) {
	b.mu.Lock()
	rc, ref := b.rc, b.ref
	b.mu.Unlock()
	var held port.SandboxState
	if err := bounded(b.s.d.RT, ctx, askFor, func(ctx context.Context) (err error) {
		held, err = b.s.d.Broker.Find(ctx, rc)
		return err
	}); err != nil || !held.Open || held.Last.ID != ref.ID {
		return false, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.confirmed()
	return true, nil
}

// confirmed notes that the sandbox of the run is still there. The caller holds the lock.
func (b *box) confirmed() {
	now := b.s.d.RT.Steady()
	b.bound, b.maybe, b.doubt, b.meter.last = true, false, false, now
	if b.meter.kept {
		b.meter = meter{since: now, last: now, parts: true}
	}
}

// keepResults writes to the rows of the commands that may not run twice what became of them (FG39): the result of one that was
// answered, and of one that lost its sandbox that it did not run again. It comes before the run gets another sandbox. A copy
// that dies after that leaves a run whose newest sandbox never saw these commands, and only the rows keep the next holder from
// sending them there. The caller has the turn, and the run has no sandbox any more.
// With sparing set, a command without a result is left as it is: a repeat decides about it.
func (b *box) keepResults(ctx context.Context, sparing bool) error {
	b.mu.Lock()
	commands := slices.Clone(b.commands)
	b.mu.Unlock()
	for _, c := range commands {
		b.mu.Lock()
		kept, state, result := c.kept, core.ChangeDone, c.result
		switch {
		case kept || result != "":
		case sparing && !c.over:
			b.mu.Unlock()
			continue
		case c.over && !c.dropped: // its call ends with "nobody knows", and so does its row
			state = core.ChangeUnknown
		default:
			c.dropped = true
			result = toolcall.StoredResult(says(b.droppedText(), c.tool))
		}
		b.mu.Unlock()
		if kept {
			continue
		}
		err := bounded(b.s.d.RT, ctx, askFor, func(ctx context.Context) error {
			return b.s.d.State.SettleChange(ctx, b.fence, b.at.org, c.key, state, result)
		})
		if err != nil && !errors.Is(err, runstate.ErrState) && !errors.Is(err, runstate.ErrNotFound) { // these two: nothing is left to say
			return err
		}
		b.mu.Lock()
		c.kept = true
		b.mu.Unlock()
	}
	return nil
}

// droppedText is the text of a call of the present sandbox that does not run again. The caller holds the lock.
func (b *box) droppedText() string {
	if b.endedBy != "" && b.endedIn == b.opened {
		return b.endedBy
	}
	return "engine/tool_result_dropped.txt"
}

// ready opens or confirms the sandbox and gives its broker the flags. The caller has the turn. What it asks the broker for
// is not cut off by the end of a call: a sandbox that was opened and that nobody knows would never be given back.
func (b *box) ready(ctx, work context.Context) error {
	return b.waitForRoom(ctx, work, func() error {
		return b.persist(ctx, work, func() error {
			if err := b.open(work); err != nil {
				return err
			}
			if err := b.tell(work); err != nil {
				return err
			}
			return b.repeat(work, work)
		})
	})
}

// persist calls fn until it succeeds, for tryFor and as long as the box works on the run. It ends at once with the error of
// ctx when the call that waits for it has ended, and with a refusal for lack of room, which waitForRoom paces.
func (b *box) persist(ctx, work context.Context, fn func() error) error {
	rt := b.s.d.RT
	until := rt.Steady() + tryFor
	for try := 0; ; try++ {
		err := fn()
		if ended := ctx.Err(); ended != nil {
			return ended
		}
		if err == nil || noRoom(err) || work.Err() != nil || rt.Steady() >= until {
			return err
		}
		rt.Sleep(pause(try))
		if err := ctx.Err(); err != nil {
			return err
		}
	}
}

// open binds the run when it has no sandbox, or when nobody knows whether it still has one: the broker gives a run whose
// sandbox is open the same one again. A new one starts from the newest saved files. While commands that may not run twice have
// no result in the journal, the broker is asked first whether the sandbox is there, and what became of them is written before
// the run gets another one.
func (b *box) open(ctx context.Context) error {
	if err := b.find(ctx); err != nil {
		return err
	}
	b.mu.Lock()
	bound, sure := b.bound, b.bound && !b.doubt && !b.selfGone
	b.mu.Unlock()
	if sure {
		return nil
	}
	if err := b.inherit(ctx); err != nil {
		return err
	}
	b.mu.Lock()
	doubtful := b.bound && b.ref.Spare && b.runner != nil
	given := b.selfGone
	stays := b.bound && b.doubt && !b.ref.Spare && b.runner != nil && b.may && !b.steady
	b.mu.Unlock()
	if stays {
		if alive, err := b.alive(ctx); alive || err != nil {
			return err
		}
		if err := b.keepSteady(ctx); err != nil {
			return err
		}
		bound = false
	}
	if doubtful {
		if given {
			// The engine gave this sandbox up, so nothing is done in it any more: the run goes on only when the broker has
			// released it or says that it is gone.
			if gone, err := b.abandon(ctx, ctx); !gone {
				return cmp.Or(err, errKept)
			}
		} else if alive, err := b.alive(ctx); alive || err != nil {
			return err
		}
		b.mu.Lock()
		b.owe()
		b.mu.Unlock()
		bound = false
	}
	b.mu.Lock()
	lost := b.lostSteady
	b.mu.Unlock()
	if lost { // the loss was noticed while nothing opened a sandbox, by the hold timer or by the end of the run
		if err := b.keepSteady(ctx); err != nil {
			return err
		}
		b.mu.Lock()
		b.lostSteady = false
		b.mu.Unlock()
	}
	if err := b.beforeAnother(ctx); err != nil {
		return err
	}
	b.mu.Lock()
	sparing := b.toRepeat
	owing := slices.ContainsFunc(b.commands, func(c *command) bool { return !c.kept })
	b.mu.Unlock()
	if owing {
		if bound {
			if alive, err := b.alive(ctx); alive || err != nil {
				return err
			}
		}
		if err := b.keepResults(ctx, sparing); err != nil {
			return err
		}
	}
	b.mu.Lock()
	rc, from, may := b.rc, b.checkpoint, b.may && !b.steady
	asked := b.maybe
	b.maybe = true
	b.mu.Unlock()
	var ref port.SandboxRef
	if err := bounded(b.s.d.RT, ctx, moveFor, func(ctx context.Context) (err error) {
		ref, err = b.s.d.Broker.Bind(ctx, rc, from, may)
		return err
	}); err != nil {
		if noRoom(err) { // nothing was opened
			b.mu.Lock()
			b.maybe = asked
			b.mu.Unlock()
		}
		return err
	}
	b.mu.Lock()
	now := b.s.d.RT.Steady()
	old, had, was, paid := b.ref, b.ref.ID != "", b.bound, b.meter
	b.ref, b.bound, b.maybe, b.doubt = ref, true, false, false
	b.selfGone, b.refused = false, false
	line, work := b.lineOwed && old.ID != ref.ID, b.runner
	b.lineOwed = false
	if was && old.ID == ref.ID {
		b.confirmed()
		b.mu.Unlock()
		return nil
	}
	b.meter = meter{since: now, last: now}
	b.opened++
	b.position = b.stored
	b.owed = b.private || len(b.hosts) > 0
	// What was not saved is lost with a sandbox, and a new one has nothing to save. Only the first one that this copy gets may
	// have files that another copy did not save.
	b.dirty = !had
	b.news = b.news || had && old.ID != ref.ID
	b.mu.Unlock()
	if line {
		work.NoteReplaced()
	}
	b.s.count(func(c *Stats) {
		c.Opened++
		if was {
			c.Replaced++
		}
	})
	if was { // most likely it is gone, but nobody else would give it back
		switch seconds, err := b.release(ctx, old, 1); {
		case err == nil:
			b.note(ctx, paid.seconds(seconds))
		case errors.Is(err, port.ErrSandboxGone):
			b.note(ctx, paid.own()) // the broker cannot say it any more
		}
	}
	return nil
}

// tell gives the broker the flags of the run when it does not have them.
func (b *box) tell(ctx context.Context) error {
	b.mu.Lock()
	ref, private, hosts, owed := b.ref, b.private, slices.Clone(b.hosts), b.owed && b.bound
	b.mu.Unlock()
	if !owed {
		return nil
	}
	err := bounded(b.s.d.RT, ctx, askFor, func(ctx context.Context) error {
		return b.s.d.Broker.SetFlags(ctx, ref, private, hosts)
	})
	b.mu.Lock()
	defer b.mu.Unlock()
	if err != nil {
		b.doubt = true
		return err
	}
	b.meter.last = b.s.d.RT.Steady()
	if private == b.private && len(hosts) == len(b.hosts) { // both only grow
		b.owed = false
	}
	return nil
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
	send, work := b.owed && b.bound, b.work
	b.mu.Unlock()
	if !send {
		return
	}
	if b.tryTurn() {
		defer b.pass()
		_ = b.tell(work) // it stays owed, and the next command tries again
		return
	}
	b.s.spawn("sandbox/flags", func() {
		if b.turn(work) == nil {
			defer b.pass()
			_ = b.tell(work)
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
	needed, work := b.bound && b.dirty, b.work
	b.mu.Unlock()
	if !needed {
		return
	}
	first := b.tryTurn()
	b.s.spawn("sandbox/save", func() {
		if !first && b.turn(work) != nil {
			return
		}
		defer b.pass()
		b.save(work, false, false)
	})
}

// save saves the changed files, or all of them, and reports whether nothing is lost without the sandbox. The caller has the
// turn. last says that the run stops working here. Then only a save that succeeded counts. Before that a later save can do the
// same work, so one that failed makes way for whoever waits for the turn, and without a change since the one before it is not
// tried again. gone says that the broker has no open sandbox of this name any more: then there is nothing to try again. The
// sandbox is still given back, because a release whose answer was lost gets it then.
func (b *box) save(ctx context.Context, all, last bool) (safe, gone bool) {
	rt := b.s.d.RT
	b.mu.Lock()
	// Nothing is stored of half a repeat, which would pass for all, nor of a sandbox that the engine gave up and that still
	// waits for its release: its calls are run again from the files that are stored.
	if !b.bound || b.toRepeat || b.selfGone || !all && !b.dirty {
		b.mu.Unlock()
		return true, false
	}
	ref, dirty, at := b.ref, b.dirty || last, b.position
	b.dirty = b.running > 0 // a command that still runs can change files after they were read
	b.mu.Unlock()
	saved := false
	defer func() { // also after a panic of the broker
		if saved {
			return
		}
		b.mu.Lock()
		b.dirty, b.doubt = b.dirty || dirty, true
		b.mu.Unlock()
		b.s.count(func(c *Stats) { c.FailedSaves++ })
	}()
	until := rt.Steady() + tryFor
	for try := 0; ctx.Err() == nil; try++ {
		var name string
		err := bounded(rt, ctx, moveFor, func(ctx context.Context) (err error) {
			name, err = b.s.d.Broker.Save(ctx, ref, all, at)
			return err
		})
		b.mu.Lock()
		makesWay := !last && len(b.waits) > 0
		if err == nil {
			b.meter.last = rt.Steady()
			b.keptUpTo(at)
			if name != "" { // a broker on a person's machine keeps the files where they are
				b.checkpoint = name
			}
		}
		b.mu.Unlock()
		if err == nil {
			saved = true
			b.s.count(func(c *Stats) { c.Saves++ })
			return true, false
		}
		gone = errors.Is(err, port.ErrSandboxGone)
		if gone || !dirty || makesWay || rt.Steady() >= until {
			break
		}
		rt.Sleep(pause(try))
	}
	return !dirty, gone
}

// giveBack gives the sandbox back and returns the seconds that are to be noted. The caller has the turn, has saved the files
// and has proved the lease.
func (b *box) giveBack(ctx context.Context, tries int) (seconds int32, err error) {
	b.mu.Lock()
	ref := b.ref
	b.mu.Unlock()
	seconds, err = b.release(ctx, ref, tries)
	b.mu.Lock()
	defer b.mu.Unlock()
	if err != nil {
		b.doubt = true
		return 0, err
	}
	b.meter.last = b.s.d.RT.Steady()
	b.bound, b.dirty, b.ref.Spare = false, false, false
	return b.meter.seconds(seconds), nil
}

// release gives one sandbox back and returns how long the broker says that it was open. The broker takes a repeat for the same
// release.
//
// The tries can take longer than a lease lasts, so there is no further one when the copy lost the run, which gives errNotOurs,
// or cannot prove its lease: the next holder may work in the sandbox. A call that is on its way by then cannot be taken back.
func (b *box) release(ctx context.Context, ref port.SandboxRef, tries int) (seconds int32, err error) {
	rt := b.s.d.RT
	for try := 0; ; try++ {
		err := bounded(rt, ctx, askFor, func(ctx context.Context) (err error) {
			seconds, err = b.s.d.Broker.Release(ctx, ref)
			return err
		})
		if err == nil {
			b.s.count(func(c *Stats) { c.GivenBack++ })
			return seconds, nil
		}
		if errors.Is(err, port.ErrSandboxGone) || try+1 >= tries || ctx.Err() != nil {
			return 0, err
		}
		rt.Sleep(pause(try))
		if err := b.ours(); err != nil {
			return 0, err
		}
	}
}

// lose forgets a sandbox that the broker says does not exist (port.ErrSandboxGone): it was closed or lost, and nothing is left
// to save or to give back. It returns the seconds that are still to be noted, what this copy saw of it up to its last call.
func (b *box) lose() (seconds int32) {
	b.mu.Lock()
	if b.ref.Spare {
		b.owe()
	} else {
		b.lostSteady = true
	}
	b.bound, b.dirty, b.doubt = false, false, false
	seconds = b.meter.own()
	b.mu.Unlock()
	b.s.count(func(c *Stats) { c.Replaced++ })
	return seconds
}

// note tells the run store how long a sandbox was open (MT4). The store adds what it is told, so it is told once: a missing note
// is better than one that counts twice.
func (b *box) note(ctx context.Context, seconds int32) {
	if seconds <= 0 {
		return
	}
	if err := bounded(b.s.d.RT, ctx, askFor, func(ctx context.Context) error {
		return b.s.d.State.NoteSandboxSeconds(ctx, b.fence, b.at.org, b.at.run, seconds)
	}); err != nil {
		b.s.count(func(c *Stats) { c.Unnoted++ })
	}
}

// during returns the context of what is done for the box from now on.
func (b *box) during() context.Context {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.work
}

// cut ends what was begun for the box up to now: it runs no longer, and whoever waits for the turn with it gives up.
func (b *box) cut() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.stop()
	b.work, b.stop = context.WithCancel(b.ctx)
}

// end saves all files and gives the sandbox back because the run stops working here (FG39). It does not wait for a command
// that was given up: that one ends with the sandbox. A copy that lost the run in the meantime leaves the sandbox alone, because
// the next holder may work in it already. A second end does nothing, until the run shows that it is back.
//
// All of it takes endFor at most, also when the broker hangs or somebody else has the turn: endRest before that the end gives
// up, and what began before it is cut off. A sandbox that was not given back by then, or whose files could not be saved, stays
// with the broker, which closes it by itself. The box still knows it for a while, in case the run comes back.
func (b *box) end(ctx context.Context) error {
	b.mu.Lock()
	if b.ended {
		b.mu.Unlock()
		return nil
	}
	b.ended, b.refused = true, false // a run that comes back is waited for anew
	b.mu.Unlock()

	rt := b.s.d.RT
	whole, done := lasting(rt, b.ctx, endFor)
	defer done()
	work, stop := lasting(rt, whole, endFor-endRest)
	defer stop()
	wait, giveUp := lasting(rt, ctx, endFor-endRest)
	defer giveUp()

	mine := b.turn(wait) == nil
	if mine {
		defer b.pass()
	}
	defer b.cut() // before the turn is passed on: nothing that began before the end touches the sandbox after it
	if err := ctx.Err(); err != nil {
		return err
	}
	b.mu.Lock()
	b.stopTimer()
	b.mu.Unlock()
	seconds, err := int32(0), errKept // it stays so when somebody else works in the sandbox, and after a panic of the broker
	if mine {
		b.s.guard(func() { seconds, err = b.putAway(work) })
	}
	if err != nil && errors.Is(b.ours(), errNotOurs) {
		b.s.drop(b, true)
		return nil
	}
	b.mu.Lock()
	b.maybe, b.doubt, b.left = b.maybe && err != nil, err != nil, nil
	if err != nil {
		seconds = 0
		if b.bound {
			seconds, b.meter.kept = b.meter.own(), true
		}
	}
	b.startTimer()
	b.mu.Unlock()
	if err != nil {
		b.s.count(func(c *Stats) { c.Kept++ })
	}
	b.note(whole, seconds)
	return nil
}

// putAway saves all files, gives the sandbox back and returns the seconds that are to be noted. After an error the sandbox stays
// with the broker. The caller has the turn.
func (b *box) putAway(ctx context.Context) (seconds int32, err error) {
	// An older holder may have left a sandbox open that this copy never used, and only the broker knows (FG39).
	if err := b.persist(ctx, ctx, func() error { return b.find(ctx) }); err != nil {
		return 0, err
	}
	b.mu.Lock()
	bound, maybe := b.bound, b.maybe
	b.mu.Unlock()
	if !bound {
		if !maybe {
			return 0, nil
		}
		// The broker was asked for a sandbox and may have opened one all the same.
		if err := b.proved(ctx); err != nil {
			return 0, err
		}
		if err := b.open(ctx); err != nil {
			return 0, err
		}
	}
	if safe, gone := b.save(ctx, true, true); !safe && !gone {
		return 0, errKept
	}
	if err := b.proved(ctx); err != nil {
		return 0, err
	}
	seconds, err = b.giveBack(ctx, releaseTries)
	if errors.Is(err, port.ErrSandboxGone) {
		return b.lose(), nil
	}
	return seconds, err
}

// stopTimer and startTimer are called with the lock held. The timer runs while no command does: after the hold time the
// sandbox is given back, and a box whose run has gone is forgotten some time later.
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
	if b.bound && !b.ended {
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
	work := b.during()
	if b.turn(work) != nil {
		return
	}
	defer b.pass()
	b.mu.Lock()
	current, bound, ended, leaving := number == b.armed && b.running == 0, b.bound, b.ended, b.isLeaving()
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
	case ended || !bound:
		if !ended || !b.s.drop(b, false) {
			b.again(forgetFor)
		}
		return
	}
	// Files that could not be saved keep their sandbox: the run is here, and nothing forces it to lose them. A sandbox
	// that is leaving is given back only behind a save that succeeded, also without a change since the last one.
	if safe, gone := b.save(work, true, leaving); (safe || gone) && b.ours() == nil {
		switch seconds, err := b.giveBack(work, releaseTries); {
		case err == nil:
			b.note(work, seconds)
			b.s.count(func(c *Stats) { c.Idle++ })
			b.again(forgetFor)
			return
		case errors.Is(err, port.ErrSandboxGone):
			b.note(work, b.lose())
			b.again(forgetFor)
			return
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.startTimer()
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

// proved is ours for the end of a run: while the lease cannot be proved it waits, for tryFor and no longer than ctx.
func (b *box) proved(ctx context.Context) error {
	rt := b.s.d.RT
	until := rt.Steady() + tryFor
	for {
		err := b.ours()
		if err == nil || errors.Is(err, errNotOurs) || ctx.Err() != nil || rt.Steady() >= until {
			return err
		}
		rt.Sleep(look)
	}
}
