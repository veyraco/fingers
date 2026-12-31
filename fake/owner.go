package fake

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
)

// OwnerWindow is how long an Owner remembers a key unless it is told otherwise (RC26).
const OwnerWindow = 10 * time.Minute

// Owner is the owner of changing tools: the program that makes the change (FG32, FG33, FG59, RC26). It keeps the
// seven rules of docs/architecture/tools-and-changes.md to the letter and counts every real change, so it is the
// reference against which other owners are tested (FP3).
//
// It knows a key in one of four states. Nothing leaves "done" and "closed":
//
//	(unknown) -> taken -> done           a change of the owner itself; the change and "done" are one step
//	(unknown) -> sent  -> done           a call to an outside system that answered
//	(unknown), taken   -> closed         CloseKey came first; the change is never made
//
// One Owner serves any number of engine copies. A call that takes time runs on the owner's side and goes on when
// the copy that made it is gone.
type Owner struct {
	rt     core.Runtime
	window time.Duration

	mu      sync.Mutex
	keys    map[core.ToolKey]*keyRow
	changes []Change
	silent  map[string]Silence
}

// Change is one real change an Owner made (FG32).
type Change struct {
	Key    core.ToolKey
	Tool   string
	Target string
	Digest core.Digest
	At     time.Duration // the owner's steady clock
}

// Silence says how an outside system fails to answer (FG33).
type Silence uint8

// The silences of an outside system.
const (
	// SilentUnchanged means the call was lost on its way: nothing was changed.
	SilentUnchanged Silence = 1
	// SilentChanged means the change was made and the answer was lost.
	SilentChanged Silence = 2
)

type keyState uint8

const (
	keyTaken  keyState = 1 // the owner works on the change and has not made it
	keySent   keyState = 2 // an outside system has the call and gave no answer
	keyDone   keyState = 3
	keyClosed keyState = 4
)

type keyRow struct {
	forgotten bool // Forget took its outcome away
	state     keyState
	digest    core.Digest
	result    port.ToolResult // the first result; set when the state is keyDone
	at        time.Duration   // when the key was seen first
	waiting   []core.Queue    // callers that wait for the first result
}

// ownerCall is a changing call as it arrives at its owner.
type ownerCall struct {
	key    core.ToolKey
	digest core.Digest
	tool   *Tool
	target string
	args   []byte
	// standIn marks a call of a run that never writes for real (RC73): its key is kept like any other, the tool does
	// not run and nothing changes.
	standIn bool
}

// NewOwner returns an owner that runs on rt, the runtime of its own machine. A window of zero is OwnerWindow.
func NewOwner(rt core.Runtime, window time.Duration) *Owner {
	if window <= 0 {
		window = OwnerWindow
	}
	return &Owner{rt: rt, window: window, keys: map[core.ToolKey]*keyRow{}, silent: map[string]Silence{}}
}

// Changes returns every real change in order.
func (o *Owner) Changes() []Change {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.changes)
}

// ChangesOf counts the real changes under one key. More than one is a broken promise.
func (o *Owner) ChangesOf(key core.ToolKey) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	n := 0
	for _, c := range o.changes {
		if c.Key == key {
			n++
		}
	}
	return n
}

// Silence makes the outside system behind a tool give no answer from now on; zero lets it answer again. It has no
// effect on a tool whose changes are made inside: there "unknown" is not allowed (FG33).
func (o *Owner) Silence(tool string, how Silence) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.silent[tool] = how
}

// Forget makes the owner lose what came of every key that is done, the activity log of the gateway with it: CloseKey
// answers unknown for such a key from now on.
func (o *Owner) Forget() {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, row := range o.keys {
		if row.state == keyDone {
			row.state, row.forgotten = keySent, true
		}
	}
}

// Remember undoes Forget: the owner knows again what came of the keys that it had lost, as an owner does whose late answer
// comes after all (FG33, FG59).
func (o *Owner) Remember() {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, row := range o.keys {
		if row.forgotten && row.state == keySent {
			row.state, row.forgotten = keyDone, false
		}
	}
}

// arrive is the first step of a changing call. It gives the answer at once, or a queue on which the first result
// will come.
func (o *Owner) arrive(c ownerCall) (port.ToolResult, core.Queue) {
	o.mu.Lock()
	defer o.mu.Unlock()
	row, known := o.keys[c.key]
	if known {
		switch {
		case row.state == keyClosed:
			return refusal(port.ToolKeyClosed, "the key of this call was closed before the call arrived"), nil
		case o.rt.Steady()-row.at > o.window:
			return refusal(port.ToolKeyExpired, "the key of this call is older than what the owner remembers"), nil
		case row.digest != c.digest:
			return refusal(port.ToolDigestMismatch, "the key of this call was used for another call"), nil
		case row.state == keyDone:
			return again(row.result), nil
		case row.state == keySent:
			return unanswered(), nil
		}
		return port.ToolResult{}, o.join(row)
	}

	row = &keyRow{state: keyTaken, digest: c.digest, at: o.rt.Steady()}
	o.keys[c.key] = row
	if c.standIn {
		return o.finish(c, row), nil // nothing goes outside and nothing takes time
	}
	outside := c.tool.Scope == core.ScopeOutside
	if outside {
		row.state = keySent
	}
	if outside && o.silent[c.tool.Def.Name] != 0 {
		if o.silent[c.tool.Def.Name] == SilentChanged {
			o.change(c)
		}
		return unanswered(), nil
	}
	if c.tool.Takes <= 0 {
		return o.finish(c, row), nil
	}
	reply := o.join(row)
	o.rt.Go("owner/"+c.tool.Def.Name, func() {
		o.rt.Sleep(c.tool.Takes)
		o.mu.Lock()
		defer o.mu.Unlock()
		o.finish(c, row)
	})
	return port.ToolResult{}, reply
}

// join lets a caller wait for the first result of a key.
func (o *Owner) join(row *keyRow) core.Queue {
	q := o.rt.NewQueue(1)
	row.waiting = append(row.waiting, q)
	return q
}

// finish makes the change, unless the key was closed in the meantime, and tells everyone who waits.
func (o *Owner) finish(c ownerCall, row *keyRow) port.ToolResult {
	var first port.ToolResult
	switch {
	case row.state == keyClosed:
		first = refusal(port.ToolKeyClosed, "the key of this call was closed before the change was made")
	case c.standIn:
		first = port.ToolResult{Status: port.ToolOK, Label: port.LabelInside, Body: []byte("ok")}
		row.state, row.result = keyDone, first
	default:
		first = c.tool.answer(c.args)
		if first.Status == port.ToolOK {
			o.change(c)
		}
		row.state, row.result = keyDone, first
	}
	for i, q := range row.waiting {
		if i > 0 && row.state == keyDone {
			q.Put(again(first))
		} else {
			q.Put(first)
		}
	}
	row.waiting = nil
	return first
}

func (o *Owner) change(c ownerCall) {
	o.changes = append(o.changes, Change{Key: c.key, Tool: c.tool.Def.Name, Target: c.target, Digest: c.digest, At: o.rt.Steady()})
}

// close answers CloseKey. A key that is not done is refused for ever from then on, also one never seen; a call that
// is on its way outside stays unknown until its answer comes. A done key that is older than the window is unknown too: the
// owner answers as if it had forgotten it.
func (o *Owner) close(key core.ToolKey) port.CloseOutcome {
	o.mu.Lock()
	defer o.mu.Unlock()
	row, known := o.keys[key]
	switch {
	case !known:
		o.keys[key] = &keyRow{state: keyClosed, at: o.rt.Steady()}
	case row.state == keyDone && o.rt.Steady()-row.at <= o.window:
		return port.CloseOutcome{State: port.CloseDone, Result: row.result}
	case row.state == keyDone, row.state == keySent:
		return port.CloseOutcome{State: port.CloseUnknown}
	default:
		row.state = keyClosed
	}
	return port.CloseOutcome{State: port.CloseRefused}
}

// logged returns the first result of a done call, however old it is. It is the activity log of the gateway, in which the
// gateway looks when the owner knows no answer. The rows of the owner serve as the log.
func (o *Owner) logged(key core.ToolKey) (port.ToolResult, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	row, known := o.keys[key]
	if !known || row.state != keyDone {
		return port.ToolResult{}, false
	}
	return row.result, true
}

// again is the first result as a repeated call gets it. A result that says the call failed keeps its status: the
// model must not read it as a success.
func again(first port.ToolResult) port.ToolResult {
	if first.Status == port.ToolOK {
		first.Status = port.ToolReplayed
	}
	return first
}

func refusal(status port.ToolStatus, text string) port.ToolResult {
	return port.ToolResult{Status: status, Body: []byte(text), Label: port.LabelInside}
}

func unanswered() port.ToolResult {
	return refusal(port.ToolUnknown, "the outside system got the call and gave no answer")
}

// Tool is one tool behind the fake gateway (FG20, FG32, RC91, TL4).
type Tool struct {
	Def    port.ToolDef
	Effect core.EffectKind
	Scope  core.Scope
	// Money says whether a call moves money. Zero is not known, as with a gateway that forgot it.
	Money core.Money
	// Counted says whether a call costs credits or is a call of an app. Zero is not known.
	Counted core.Money
	// Core puts the definition into the core set of the prompt (AD25).
	Core bool
	// Sandbox sends the calls to the SandboxBroker.
	Sandbox bool
	// AskPerson makes every call wait for a person (U18). Tools.Approve is the person's yes.
	AskPerson bool
	// Target is the name of the argument that says what a call changes.
	Target string
	// Takes is how long a call runs.
	Takes time.Duration
	// Limit bounds the result. Zero fields get DefaultToolLimit.
	Limit port.ToolLimit
	// Do gives the result of a call from its canonical arguments. Without it the result says "ok". A result
	// without a status is a success; one with port.ToolError has changed nothing. It is a plain function: it runs
	// as a part of the change and must not wait or call a fake.
	Do func(arguments []byte) port.ToolResult
}

// answer runs the tool once.
func (t *Tool) answer(arguments []byte) port.ToolResult {
	result := port.ToolResult{Body: []byte("ok")}
	if t.Do != nil {
		result = t.Do(arguments)
	}
	if result.Status == 0 {
		result.Status = port.ToolOK
	}
	if result.Label == 0 {
		result.Label = port.LabelInside
		if t.Scope == core.ScopeOutside {
			result.Label = port.LabelOutsideContent
		}
	}
	return result
}

// check reports what is wrong with a tool.
func (t *Tool) check() error {
	switch {
	case t.Def.Name == "" || t.Def.Description == "":
		return errors.New("fake: a tool needs a name and a description")
	case !t.Effect.Valid():
		return fmt.Errorf("fake: tool %s has no effect", t.Def.Name)
	case t.Scope != core.ScopeInside && t.Scope != core.ScopeOutside:
		return fmt.Errorf("fake: tool %s has no scope", t.Def.Name)
	}
	if _, err := core.CanonicalJSON(t.Def.Schema); err != nil {
		return fmt.Errorf("fake: the schema of tool %s: %w", t.Def.Name, err)
	}
	return nil
}

// execute carries a changing call to the owner and waits for its result.
func (o *Owner) execute(ctx context.Context, c ownerCall) (port.ToolResult, error) {
	result, reply := o.arrive(c)
	if reply == nil {
		return result, nil
	}
	v, err := await(ctx, reply)
	if err != nil {
		return port.ToolResult{}, err
	}
	return v.(port.ToolResult), nil
}
