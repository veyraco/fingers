package fake

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
)

// ErrNoCheckpoint means there are no saved files of that name for the organization.
var ErrNoCheckpoint = errors.New("fake: there is no such checkpoint")

// Sandboxes is the sandbox broker with its sandboxes (FG2, FG38 to FG40, S-071, FG51). A sandbox here is a set of
// files and the commands that ran on them. Commands run on the broker's side: one that is running when its engine
// copy dies goes on, and Exec with the same key gets its result. An output above the limit of its call stays as a file of the
// sandbox, and the details of the result name it.
type Sandboxes struct {
	rt core.Runtime

	mu     sync.Mutex
	boxes  []*sandbox
	saves  []checkpoint
	run    SandboxCommand
	takes  func(p port.ToolPlan) time.Duration
	nextID int
	spare  bool // a run that may start again gets a sandbox on a machine that the host may take back

	full    *port.ErrNoCapacity // not nil: no sandbox is opened
	refused int                 // how often none was opened for that
}

// Full makes the broker have no room from here on: Bind opens no sandbox and returns port.ErrNoCapacity with retryAfter
// (FG38). A run that has an open sandbox keeps it. Room takes it back.
func (b *Sandboxes) Full(retryAfter time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.full = &port.ErrNoCapacity{RetryAfter: retryAfter}
}

// Room gives the broker room again.
func (b *Sandboxes) Room() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.full = nil
}

// Refused returns how often Bind has had no room.
func (b *Sandboxes) Refused() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.refused
}

// Spare makes the broker put the sandbox of a run that may start again on a machine that the host may take back. A new
// broker never does.
func (b *Sandboxes) Spare() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.spare = true
}

// SandboxCommand runs one command on the files of a sandbox and may change them (FG38). It is a plain function: it
// runs when the command's time is over, in one step, and must not wait or call a fake.
type SandboxCommand func(files map[string][]byte, p port.ToolPlan) port.ToolResult

// SandboxState is what a test can see of one sandbox (FG39, FG51, MT4).
type SandboxState struct {
	Ref      port.SandboxRef
	Files    map[string][]byte
	Private  bool     // the copy of the run's flag "private data was read"
	Hosts    []string // the copy of the run's host list
	Ran      []core.ToolKey
	Open     bool
	Released bool // false for a sandbox that was lost
}

type sandbox struct {
	ref      port.SandboxRef
	opened   time.Duration
	seconds  int32 // set when it was given back
	open     bool
	released bool
	cause    port.SandboxCause // why it does not run any more
	leaving  bool              // it is about to go, see MarkLeaving
	files    map[string][]byte
	saved    map[string][]byte // the files as the last Save left them, and what it took over from the one before
	private  bool
	hosts    []string
	commands map[core.ToolKey]*command
	ran      []core.ToolKey
}

type command struct {
	digest  core.Digest
	done    bool
	result  port.ToolResult
	waiting []core.Queue
}

type checkpoint struct {
	org   core.OrgID
	run   core.RunID
	name  string
	files map[string][]byte
	// position is what Save was given (port.SandboxBroker.Save).
	position uint64
}

// NewSandboxes returns a broker that runs on rt, the runtime of its own machine. It knows the tools "write", "read"
// and "bash"; see RunCommand.
func NewSandboxes(rt core.Runtime) *Sandboxes {
	return &Sandboxes{rt: rt, run: RunCommand}
}

// Use replaces what commands do and how long each takes. A nil value leaves that part as it is.
func (b *Sandboxes) Use(run SandboxCommand, takes func(p port.ToolPlan) time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if run != nil {
		b.run = run
	}
	if takes != nil {
		b.takes = takes
	}
}

// RunCommand is the command set of a new broker: "write" stores "content" under "path", "read" returns a file,
// and "bash" returns its "command" as text, since nothing here runs a shell. The details of a result are those of
// tools/PROTOCOL.md: the hash of a file and the size, or the exit code.
func RunCommand(files map[string][]byte, p port.ToolPlan) port.ToolResult {
	var in struct{ Path, Content, Command string }
	if err := json.Unmarshal(p.Canonical, &in); err != nil {
		return refusal(port.ToolError, err.Error())
	}
	result := port.ToolResult{Status: port.ToolOK, Label: port.LabelInside, Body: []byte("ok")}
	ofFile := func(content []byte) []byte {
		return fmt.Appendf(nil, `{"bytes":%d,"contentHash":"%x"}`, len(content), sha256.Sum256(content))
	}
	switch p.Tool {
	case "write":
		files[in.Path] = []byte(in.Content)
		result.Details = ofFile(files[in.Path])
	case "read":
		content, ok := files[in.Path]
		if !ok {
			return refusal(port.ToolError, "there is no file "+in.Path)
		}
		result.Body, result.Details = slices.Clone(content), ofFile(content)
	case "bash":
		result.Body, result.Details = []byte(in.Command), fmt.Appendf(nil, `{"bytes":%d,"exitCode":0}`, len(in.Command))
	default:
		return refusal(port.ToolError, "the sandbox has no tool "+p.Tool)
	}
	return result
}

// Lose ends the open sandbox of a run as a host does that takes its machine away: its files and its running commands
// are gone (FG39).
func (b *Sandboxes) Lose(run core.RunID) { b.LoseAs(run, port.SandboxCauseMachineTaken) }

// LoseAs is Lose for the given cause.
func (b *Sandboxes) LoseAs(run core.RunID, cause port.SandboxCause) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, box := range b.boxes {
		if box.ref.Run == run && box.open {
			box.cause = cause
			box.shut()
		}
	}
}

// MarkLeaving says that the open sandbox of a run is about to go, as a host does before it removes its machine: the
// sandbox goes on working, and every answer of Exec from it says port.ToolResult.Leaving. A second mark changes nothing.
func (b *Sandboxes) MarkLeaving(run core.RunID) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, box := range b.boxes {
		if box.ref.Run == run && box.open {
			box.leaving = true
		}
	}
}

// Of returns every sandbox a run had, in order.
func (b *Sandboxes) Of(run core.RunID) []SandboxState {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []SandboxState
	for _, box := range b.boxes {
		if box.ref.Run == run {
			out = append(out, SandboxState{
				Ref: box.ref, Files: maps.Clone(box.files), Private: box.private, Hosts: slices.Clone(box.hosts),
				Ran: slices.Clone(box.ran), Open: box.open, Released: box.released,
			})
		}
	}
	return out
}

// Connect returns the broker as one engine copy sees it.
func (b *Sandboxes) Connect(rt core.Runtime) port.SandboxBroker { return sandboxBroker{b, rt} }

type sandboxBroker struct {
	b  *Sandboxes
	rt core.Runtime
}

// MayGiveSpare implements port.SpareSandboxBroker.
func (c sandboxBroker) MayGiveSpare() bool {
	c.b.mu.Lock()
	defer c.b.mu.Unlock()
	return c.b.spare
}

func (c sandboxBroker) Bind(
	ctx context.Context, rc port.RunContext, restoreFrom string, mayStartAgain bool,
) (port.SandboxRef, error) {
	return ask(ctx, c.rt, "sandbox/Bind", func() (port.SandboxRef, error) { return c.b.bind(rc, restoreFrom, mayStartAgain) })
}

func (c sandboxBroker) Find(ctx context.Context, rc port.RunContext) (port.SandboxState, error) {
	return ask(ctx, c.rt, "sandbox/Find", func() (port.SandboxState, error) { return c.b.holds(rc), nil })
}

func (c sandboxBroker) Exec(ctx context.Context, sb port.SandboxRef, key core.ToolKey, p port.ToolPlan) (port.ToolResult, error) {
	return ask(ctx, c.rt, "sandbox/Exec", func() (port.ToolResult, error) {
		result, reply, err := c.b.exec(sb, key, p)
		if err != nil || reply == nil {
			return c.b.marked(sb, result), err
		}
		v, err := await(ctx, reply)
		if err != nil {
			return port.ToolResult{}, err
		}
		done := v.(*command)
		if !done.done {
			return port.ToolResult{}, port.ErrSandboxGone
		}
		return c.b.marked(sb, done.result), nil
	})
}

// marked adds to an answer what is true of its sandbox now.
func (b *Sandboxes) marked(sb port.SandboxRef, result port.ToolResult) port.ToolResult {
	b.mu.Lock()
	defer b.mu.Unlock()
	if box, err := b.find(sb); err == nil {
		result.Leaving = box.leaving
	}
	return result
}

func (c sandboxBroker) Save(ctx context.Context, sb port.SandboxRef, all bool, position uint64) (string, error) {
	return ask(ctx, c.rt, "sandbox/Save", func() (string, error) { return c.b.save(sb, all, position) })
}

func (c sandboxBroker) SetFlags(ctx context.Context, sb port.SandboxRef, private bool, hosts []string) error {
	return tell(ctx, c.rt, "sandbox/SetFlags", func() error {
		c.b.mu.Lock()
		defer c.b.mu.Unlock()
		box, err := c.b.box(sb)
		if err != nil {
			return err
		}
		if box.private && !private {
			return errors.New("fake: the flag \"private data was read\" is never taken back")
		}
		box.private, box.hosts = private, slices.Clone(hosts)
		return nil
	})
}

func (c sandboxBroker) Release(ctx context.Context, sb port.SandboxRef) (int32, error) {
	return ask(ctx, c.rt, "sandbox/Release", func() (int32, error) { return c.b.release(sb) })
}

// bind gives a run its sandbox. A run whose sandbox is open gets the same one again: after a takeover the next
// holder finds it, with its files and its running commands. A sandbox that was given back is never used again.
func (b *Sandboxes) bind(rc port.RunContext, restoreFrom string, mayStartAgain bool) (port.SandboxRef, error) {
	if rc.Org.IsZero() || rc.Run.IsZero() {
		return port.SandboxRef{}, errors.New("fake: a sandbox belongs to one run of one organization")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, box := range b.boxes {
		if box.ref.Org == rc.Org && box.ref.Run == rc.Run && box.open {
			return box.ref, nil
		}
	}
	if b.full != nil {
		b.refused++
		return port.SandboxRef{}, *b.full
	}
	files := map[string][]byte{}
	if restoreFrom != "" {
		i := slices.IndexFunc(b.saves, func(c checkpoint) bool { return c.name == restoreFrom && c.org == rc.Org })
		if i < 0 {
			return port.SandboxRef{}, fmt.Errorf("%w: %s", ErrNoCheckpoint, restoreFrom)
		}
		files = maps.Clone(b.saves[i].files)
	}
	b.nextID++
	box := &sandbox{
		ref: port.SandboxRef{
			Org: rc.Org, Run: rc.Run, ID: "sandbox-" + strconv.Itoa(b.nextID), Restored: restoreFrom != "",
			Spare: b.spare && mayStartAgain,
		},
		opened: b.rt.Steady(), open: true, files: files, saved: maps.Clone(files), commands: map[core.ToolKey]*command{},
	}
	b.boxes = append(b.boxes, box)
	return box.ref, nil
}

// holds returns the newest sandbox of a run and its newest saved files.
func (b *Sandboxes) holds(rc port.RunContext) (out port.SandboxState) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, box := range b.boxes {
		if box.ref.Org == rc.Org && box.ref.Run == rc.Run {
			out.Last, out.Open, out.Cause = box.ref, box.open, box.cause
		}
	}
	for _, c := range b.saves {
		if c.org == rc.Org && c.run == rc.Run {
			out.Checkpoint, out.Position = c.name, c.position
		}
	}
	return out
}

// find returns the sandbox a reference names, open or not.
func (b *Sandboxes) find(sb port.SandboxRef) (*sandbox, error) {
	for _, box := range b.boxes {
		if box.ref == sb {
			return box, nil
		}
	}
	return nil, fmt.Errorf("fake: there is no sandbox %q of run %s", sb.ID, sb.Run)
}

// box returns the sandbox a reference names if it is open.
func (b *Sandboxes) box(sb port.SandboxRef) (*sandbox, error) {
	box, err := b.find(sb)
	if err == nil && !box.open {
		return nil, port.ErrSandboxGone
	}
	return box, err
}

// exec starts a command, or finds the one the key names.
func (b *Sandboxes) exec(sb port.SandboxRef, key core.ToolKey, p port.ToolPlan) (port.ToolResult, core.Queue, error) {
	none := port.ToolResult{}
	b.mu.Lock()
	defer b.mu.Unlock()
	box, err := b.box(sb)
	switch {
	case err != nil:
		return none, nil, err
	case key.Org != sb.Org || key.Run != sb.Run:
		return none, nil, fmt.Errorf("fake: %s is no key of the sandbox's run", key)
	case !p.Sandbox || p.MaxBytes <= 0:
		return none, nil, fmt.Errorf("%w: %s is no sandbox tool or has no limit", ErrBadPlan, p.Tool)
	case p.Digest != core.DigestOf(p.Tool, p.Canonical):
		return none, nil, fmt.Errorf("%w: the digest of %s", ErrBadPlan, p.Tool)
	}
	if known := box.commands[key]; known != nil {
		switch {
		case known.digest != p.Digest:
			return refusal(port.ToolDigestMismatch, "the key of this command was used for another command"), nil, nil
		case known.done:
			return known.result, nil, nil
		}
		return none, b.join(known), nil
	}
	cmd := &command{digest: p.Digest}
	box.commands[key] = cmd
	finish := func() {
		cmd.result, cmd.done = box.short(b.run(box.files, p), p.MaxBytes), true
		box.ran = append(box.ran, key)
		cmd.tell()
	}
	takes := time.Duration(0)
	if b.takes != nil {
		takes = b.takes(p)
	}
	if takes <= 0 {
		finish()
		return cmd.result, nil, nil
	}
	reply := b.join(cmd)
	b.rt.Go("sandbox/"+p.Tool, func() {
		b.rt.Sleep(takes)
		b.mu.Lock()
		defer b.mu.Unlock()
		if box.open {
			finish()
		}
	})
	return none, reply, nil
}

// short cuts a result to the limit of its call. The whole text stays in the sandbox, as a file that the details name.
func (box *sandbox) short(r port.ToolResult, limit int) port.ToolResult {
	if len(r.Body) <= limit {
		return r
	}
	path := ""
	for n, taken := 1, true; taken; n++ { // saved files may hold the outputs of the sandbox before
		path = fmt.Sprintf("/tool-output/%d.txt", n)
		_, taken = box.files[path]
	}
	box.files[path] = r.Body
	facts := map[string]any{}
	if len(r.Details) > 0 {
		if err := json.Unmarshal(r.Details, &facts); err != nil {
			return refusal(port.ToolError, "the details of the command are no object: "+err.Error())
		}
	}
	facts["full"] = path
	r.Details, _ = json.Marshal(facts) // it is made of what was just read, and a text
	return cut(r, limit)
}

// join lets a caller wait for a running command.
func (b *Sandboxes) join(cmd *command) core.Queue {
	q := b.rt.NewQueue(1)
	cmd.waiting = append(cmd.waiting, q)
	return q
}

// tell wakes everyone who waits for the command.
func (cmd *command) tell() {
	for _, q := range cmd.waiting {
		q.Put(cmd)
	}
	cmd.waiting = nil
}

// save stores the files. A command that still runs has changed nothing yet.
func (b *Sandboxes) save(sb port.SandboxRef, all bool, position uint64) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	box, err := b.box(sb)
	if err != nil {
		return "", err
	}
	if all {
		box.saved = maps.Clone(box.files)
	} else {
		// Only what changed travels; together with what is already stored it is the state of now, apart from
		// files that were deleted: only a save of all files forgets those.
		maps.Copy(box.saved, box.files)
	}
	name := "checkpoint-" + strconv.Itoa(len(b.saves)+1)
	b.saves = append(b.saves, checkpoint{org: box.ref.Org, run: box.ref.Run, name: name, files: maps.Clone(box.saved), position: position})
	return name, nil
}

// release gives the sandbox back. Doing it again returns the same number, so that a lost answer costs nothing.
func (b *Sandboxes) release(sb port.SandboxRef) (int32, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	box, err := b.find(sb)
	if err != nil {
		return 0, err
	}
	if box.released {
		return box.seconds, nil
	}
	if !box.open {
		return 0, port.ErrSandboxGone
	}
	// A second that has begun is a second.
	box.seconds = int32((b.rt.Steady() - box.opened + time.Second - 1) / time.Second)
	box.released = true
	box.cause = port.SandboxCauseClosed
	box.shut()
	return box.seconds, nil
}

// shut closes the sandbox and ends its running commands.
func (box *sandbox) shut() {
	box.open = false
	for _, key := range slices.SortedFunc(maps.Keys(box.commands), compareKeys) {
		if cmd := box.commands[key]; !cmd.done {
			cmd.tell()
		}
	}
}

// compareKeys orders the keys of one run as its calls were made.
func compareKeys(a, b core.ToolKey) int {
	x, y := a.Bytes(), b.Bytes()
	return slices.Compare(x[:], y[:])
}
