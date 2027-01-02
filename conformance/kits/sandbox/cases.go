package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/veyraco/fingers/conformance/kits"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
)

// The slow command of the kit. It writes a line when it begins and one when it ends, so the file says how often it was
// started and how often it came to its end.
const (
	logFile = "kit-log.txt"
	begun   = "kit-begun"
	ended   = "kit-ended"
	slow    = "echo " + begun + " >> " + logFile + "; sleep 2; echo " + ended + " >> " + logFile

	slowTakes = 2 * time.Second
)

// The file by which the kit recognises a sandbox, and its content.
const (
	markFile = "kit-mark.txt"
	mark     = "kit-mark-of-the-first-run"
)

// maxBytes is the result limit of the kit's calls, and cutAt that of the one whose output is longer.
const (
	maxBytes = 16 << 10
	cutAt    = 1 << 10
)

func cases(ctx context.Context, s Subject) []kits.Case {
	list := []struct {
		rule int
		name string
		play func(*probe)
	}{
		{1, "two runs", twoRuns},
		{1, "a sandbox that was given back", givenBack},
		{1, "two requests at once", twoRequests},
		{3, "the copy goes away during a command", copyGoesAway},
		{3, "two copies ask for one command", twoCopies},
		{3, "another command under the key", otherCommand},
		{3, "another longest time for one command", otherTime},
		{5, "the seconds of a sandbox", seconds},
		{6, "the next copy asks for the sandbox", nextCopy},
		{8, "what the broker holds", whatItHolds},
		{9, "the whole output", wholeOutput},
		{13, noRoomCase, noRoom},
	}
	out := make([]kits.Case, len(list))
	for i, c := range list {
		out[i] = kits.Case{Rule: c.rule, Name: c.name, Play: func(n *kits.Notes) {
			p := &probe{Subject: s, Notes: n, ctx: ctx}
			defer p.leave()
			c.play(p)
		}}
		if c.name == noRoomCase && s.Full == nil {
			out[i].Skip = "the subject cannot make the broker have no room"
		}
	}
	return out
}

const noRoomCase = "no room for a sandbox"

// probe plays one case. Each case has runs of its own.
type probe struct {
	Subject
	*kits.Notes
	ctx  context.Context
	open []*box
}

// box is a sandbox as one engine copy knows it.
type box struct {
	p      *probe
	broker port.SandboxBroker
	ref    port.SandboxRef
	// longest is port.ToolPlan.MaxTime of the commands that are sent.
	longest time.Duration
}

// leave gives back the sandboxes that a case left open, also when the context of the kit has ended.
func (p *probe) leave() {
	p.ctx = context.WithoutCancel(p.ctx)
	for _, b := range p.open {
		_, _ = b.release()
	}
}

// run returns the context of a new run.
func (p *probe) run() (port.RunContext, bool) {
	rc, err := p.Run()
	if err == nil && !rc.Org.IsZero() && !rc.Run.IsZero() {
		return rc, true
	}
	p.Wrong("the subject gives no run: %v", err)
	return rc, false
}

// bind asks for the sandbox of a run, as an engine copy that has none.
func (p *probe) bind(what string, broker port.SandboxBroker, rc port.RunContext) (*box, bool) {
	ref, err := p.ask(broker, rc, "")
	return p.bound(what, broker, rc, ref, err)
}

// ask asks for a sandbox, which starts from saved files when from names some.
func (p *probe) ask(broker port.SandboxBroker, rc port.RunContext, from string) (port.SandboxRef, error) {
	return kits.Within(p.ctx, p.Runtime, kits.Patience, func(ctx context.Context) (port.SandboxRef, error) {
		return broker.Bind(ctx, rc, from, false)
	})
}

// bound checks the answer to a Bind.
func (p *probe) bound(what string, broker port.SandboxBroker, rc port.RunContext, ref port.SandboxRef, err error) (*box, bool) {
	if err != nil {
		p.Wrong("%s: no sandbox: %v", what, err)
		return nil, false
	}
	b := &box{p: p, broker: broker, ref: ref}
	p.open = append(p.open, b)
	if ref.ID == "" || ref.Org != rc.Org || ref.Run != rc.Run {
		p.Wrong("%s: the sandbox %q does not name its run", what, ref.ID)
		return nil, false
	}
	if ref.Spare { // the kit binds every sandbox for a run that may not start again
		p.Wrong("%s: the sandbox %q of a run that may not start again stands on a machine that may be taken back", what, ref.ID)
	}
	return b, true
}

func (b *box) release() (int32, error) {
	return kits.Within(b.p.ctx, b.p.Runtime, kits.Patience, func(ctx context.Context) (int32, error) {
		return b.broker.Release(ctx, b.ref)
	})
}

// savedAt is the position that save names; a broker has to give it back with the files (port.SandboxBroker.Save).
const savedAt = 7<<16 | 3

// save stores all files of the sandbox and returns their name.
func (b *box) save() (string, bool) {
	name, err := kits.Within(b.p.ctx, b.p.Runtime, kits.Patience, func(ctx context.Context) (string, error) {
		return b.broker.Save(ctx, b.ref, true, savedAt)
	})
	if err != nil || name == "" {
		b.p.Wrong("saving all files gives the name %q and the error %v", name, err)
		return "", false
	}
	return name, true
}

// answer is the answer to one command.
type answer struct {
	result port.ToolResult
	err    error
}

// ran reports whether a command ended well.
func (a answer) ran() bool {
	return a.err == nil && (a.result.Status == port.ToolOK || a.result.Status == port.ToolReplayed)
}

// send runs one command under the key of the call and gives up after limit.
func (b *box) send(call uint16, tool string, arguments map[string]string, limit time.Duration) answer {
	return b.sendCut(call, tool, arguments, maxBytes, limit)
}

// sendCut is send with another limit for the bytes of the result.
func (b *box) sendCut(call uint16, tool string, arguments map[string]string, most int, limit time.Duration) answer {
	text, err := json.Marshal(arguments)
	if err != nil {
		return answer{err: err}
	}
	canonical, err := core.CanonicalJSON(text)
	if err != nil {
		return answer{err: err}
	}
	plan := port.ToolPlan{
		Tool: tool, Effect: core.EffectRepeatableWithKey, Scope: core.ScopeInside, Target: arguments["path"], Canonical: canonical,
		Digest: core.DigestOf(tool, canonical), Approval: port.ApprovalNone, Sandbox: true, MaxBytes: most,
		MaxTime: b.longest,
	}
	switch tool {
	case "read":
		plan.Effect = core.EffectReads
	case "write":
		plan.Effect = core.EffectRepeatable
	}
	key := core.ToolKey{Org: b.ref.Org, Run: b.ref.Run, Epoch: 1, Turn: 1, Call: call}
	result, err := kits.Within(b.p.ctx, b.p.Runtime, limit, func(ctx context.Context) (port.ToolResult, error) {
		return b.broker.Exec(ctx, b.ref, key, plan)
	})
	return answer{result, err}
}

func (b *box) bash(call uint16, command string, limit time.Duration) answer {
	return b.send(call, "bash", map[string]string{"command": command}, limit)
}

// marks writes the file by which the sandbox is recognised.
func (b *box) marks(call uint16) bool {
	a := b.send(call, "write", map[string]string{"path": markFile, "content": mark}, kits.Patience)
	return b.p.good("writing a file", a) && b.marked("the file just written", call+1, true)
}

// marked checks whether that file is there.
func (b *box) marked(what string, call uint16, want bool) bool {
	a := b.send(call, "read", map[string]string{"path": markFile}, kits.Patience)
	if a.err != nil {
		b.p.Wrong("%s: reading gets no answer: %v", what, a.err)
		return false
	}
	if got := bytes.Contains(a.result.Body, []byte(mark)); got != want {
		b.p.Wrong("%s: the mark of the first sandbox is there: %t, want %t", what, got, want)
		return false
	}
	return true
}

// logged checks how often a word stands in the log of the kit's commands.
func (b *box) logged(what string, call uint16, word string, want int) {
	a := b.send(call, "read", map[string]string{"path": logFile}, kits.Patience)
	if a.err != nil {
		b.p.Wrong("%s: reading the log gets no answer: %v", what, a.err)
		return
	}
	if n := bytes.Count(a.result.Body, []byte(word)); n != want {
		b.p.Wrong("%s: %q stands in the log %d times, want %d", what, word, n, want)
	}
}

// good checks that a command ended well.
func (p *probe) good(what string, a answer) bool {
	switch {
	case a.err != nil:
		p.Wrong("%s: no answer: %v", what, a.err)
	case !a.ran():
		p.Wrong("%s: the status is %d with %q", what, a.result.Status, a.result.Body)
	}
	return a.ran()
}

// Rule 1: a sandbox belongs to one run.
func twoRuns(p *probe) {
	broker := p.Connect()
	one, ok1 := p.run()
	two, ok2 := p.run()
	if !ok1 || !ok2 {
		return
	}
	first, ok := p.bind("the first run", broker, one)
	if !ok || !first.marks(1) {
		return
	}
	second, ok := p.bind("the second run", broker, two)
	if !ok {
		return
	}
	if second.ref.ID == first.ref.ID {
		p.Wrong("two runs got the sandbox %q", first.ref.ID)
	}
	second.marked("the sandbox of the second run", 1, false)
	first.marked("the sandbox of the first run", 3, true)
}

// Rule 1: a sandbox that was given back is never used again, neither by its run nor by another.
func givenBack(p *probe) {
	broker := p.Connect()
	one, ok1 := p.run()
	two, ok2 := p.run()
	if !ok1 || !ok2 {
		return
	}
	old, ok := p.bind("the run", broker, one)
	if !ok || !old.marks(1) {
		return
	}
	if _, err := old.release(); err != nil {
		p.Wrong("giving the sandbox back: %v", err)
		return
	}
	if a := old.bash(3, "echo late", kits.Patience); a.ran() {
		p.Wrong("a command ran in a sandbox that was given back")
	}
	for i, next := range []struct {
		what string
		rc   port.RunContext
	}{{"the next sandbox of the run", one}, {"the sandbox of another run", two}} {
		b, ok := p.bind(next.what, broker, next.rc)
		if !ok {
			continue
		}
		if b.ref.ID == old.ref.ID {
			p.Wrong("%s is the one that was given back, %q", next.what, old.ref.ID)
		}
		b.marked(next.what, uint16(10+i), false)
	}
}

// Rules 1 and 6: two requests for one run that arrive together get one sandbox, for example when the first answer was
// lost, or when the old holder of the run still asks.
func twoRequests(p *probe) {
	rc, ok := p.run()
	if !ok {
		return
	}
	type bound struct {
		broker port.SandboxBroker
		ref    port.SandboxRef
		err    error
	}
	replies := p.Runtime.NewQueue(2)
	for range 2 {
		broker := p.Connect()
		p.Runtime.Go("kit/bind", func() {
			ref, err := p.ask(broker, rc, "")
			replies.Put(bound{broker, ref, err})
		})
	}
	var boxes []*box
	for range 2 {
		v, _ := replies.Take(-1)
		reply := v.(bound)
		if b, ok := p.bound("one of two requests", reply.broker, rc, reply.ref, reply.err); ok {
			boxes = append(boxes, b)
		}
	}
	if len(boxes) == 2 && boxes[0].ref.ID != boxes[1].ref.ID {
		p.Wrong("one run got the sandboxes %q and %q", boxes[0].ref.ID, boxes[1].ref.ID)
	}
}

// Rule 3: a command goes on when the copy that asked for it is gone. The next one gets its result under the same key.
func copyGoesAway(p *probe) {
	rc, ok := p.run()
	if !ok {
		return
	}
	old, ok := p.bind("the first copy", p.Connect(), rc)
	if !ok {
		return
	}
	old.bash(1, slow, slowTakes/2) // nobody reads this answer
	next, ok := p.bind("the next copy", p.Connect(), rc)
	if !ok {
		return
	}
	first := next.bash(1, slow, kits.Patience)
	if !p.good("the command for the next copy", first) {
		return
	}
	next.once(first)
}

// Rule 3: an old holder that is only late still waits when the next one asks.
func twoCopies(p *probe) {
	rc, ok := p.run()
	if !ok {
		return
	}
	one, ok1 := p.bind("the first copy", p.Connect(), rc)
	two, ok2 := p.bind("the next copy", p.Connect(), rc)
	if !ok1 || !ok2 {
		return
	}
	answers := p.Runtime.NewQueue(2)
	for _, b := range []*box{one, two} {
		p.Runtime.Go("kit/exec", func() { answers.Put(b.bash(1, slow, kits.Patience)) })
	}
	v, _ := answers.Take(-1)
	first := v.(answer)
	v, _ = answers.Take(-1)
	if !p.good("one of two copies", first) || !p.good("the other copy", v.(answer)) {
		return
	}
	p.first("the other copy", v.(answer), first)
	two.once(first)
}

// once checks that the slow command ran once, and that asking again under its key gives its result and runs nothing.
func (b *box) once(first answer) {
	b.logged("after the command", 2, begun, 1)
	b.logged("after the command", 3, ended, 1)
	for range 2 {
		if again := b.bash(1, slow, kits.Patience); b.p.good("asking for the result again", again) {
			b.p.first("asking for the result again", again, first)
		}
	}
	b.logged("after asking again", 4, begun, 1)
}

// first checks that a result is the first one again.
func (p *probe) first(what string, got, first answer) {
	if !kits.SameResult(got.result, first.result) {
		p.Wrong("%s: the result is not the first one: %q, want %q", what, got.result.Body, first.result.Body)
	}
}

// Rule 3: a key names one command for ever. Another command under it does not run, and the answer says that the key was used
// for another one.
func otherCommand(p *probe) {
	rc, ok := p.run()
	if !ok {
		return
	}
	b, ok := p.bind("the run", p.Connect(), rc)
	if !ok {
		return
	}
	const one, two = "kit-one", "kit-two"
	if !p.good("the first command", b.bash(1, "echo "+one+" >> "+logFile, kits.Patience)) {
		return
	}
	if a := b.bash(1, "echo "+two+" >> "+logFile, kits.Patience); a.err != nil || a.result.Status != port.ToolDigestMismatch {
		p.Wrong("another command under the key gets the status %d and the error %v, want the status %d", a.result.Status, a.err, port.ToolDigestMismatch)
	}
	b.logged("the first command", 2, one, 1)
	b.logged("another command under its key", 3, two, 0)
}

// Rule 3: the longest time of a call is no part of the command. The same command under its key with another time is the
// same command: it does not run again, and its result is the first one.
func otherTime(p *probe) {
	rc, ok := p.run()
	if !ok {
		return
	}
	b, ok := p.bind("the run", p.Connect(), rc)
	if !ok {
		return
	}
	const word = "kit-time"
	b.longest = time.Minute
	first := b.bash(1, "echo "+word+" >> "+logFile, kits.Patience)
	if !p.good("the command", first) {
		return
	}
	for _, longest := range []time.Duration{2 * time.Minute, 0} {
		b.longest = longest
		if again := b.bash(1, "echo "+word+" >> "+logFile, kits.Patience); p.good("the command with another longest time", again) {
			p.first("the command with another longest time", again, first)
		}
	}
	b.logged("after the same command with other times", 2, word, 1)
}

// Rule 13: a broker without room says so with port.ErrNoCapacity, by value, and opens nothing.
func noRoom(p *probe) {
	rc, ok := p.run()
	if !ok {
		return
	}
	room := p.Full()
	broker := p.Connect()
	ref, err := p.ask(broker, rc, "")
	if err == nil {
		room()
		p.Wrong("a broker without room gives the sandbox %q", ref.ID)
		p.bound("without room", broker, rc, ref, err)
		return
	}
	if _, full := errors.AsType[port.ErrNoCapacity](err); !full {
		p.Wrong("a broker without room says %v, which is no port.ErrNoCapacity", err)
	}
	p.holds("after a refusal", broker, rc, port.SandboxState{})
	room()
	p.bind("once there is room again", broker, rc)
}

// Rule 5: the seconds are the time the sandbox was open, and asking again gives the same number. Whether a part of a
// second counts is not ruled.
func seconds(p *probe) {
	rc, ok := p.run()
	if !ok {
		return
	}
	before := p.Runtime.Steady()
	b, ok := p.bind("the run", p.Connect(), rc)
	if !ok {
		return
	}
	opened := p.Runtime.Steady()
	p.Runtime.Sleep(3500 * time.Millisecond)
	closing := p.Runtime.Steady()
	first, err := b.release()
	after := p.Runtime.Steady()
	if err != nil {
		p.Wrong("giving the sandbox back: %v", err)
		return
	}
	least, most := int32((closing-opened)/time.Second), int32((after-before+time.Second-1)/time.Second)
	if first < least || first > most {
		p.Wrong("the sandbox was open for %d seconds, want %d to %d", first, least, most)
	}
	p.Runtime.Sleep(2 * time.Second)
	b.broker = p.Connect() // the next copy cannot know whether the first request arrived
	if again, err := b.release(); err != nil || again != first {
		p.Wrong("giving it back again: %d seconds and the error %v, want %d", again, err, first)
	}
}

// Rule 6: as long as the sandbox is open, Bind gives it again, with its files.
func nextCopy(p *probe) {
	rc, ok := p.run()
	if !ok {
		return
	}
	old, ok := p.bind("the first copy", p.Connect(), rc)
	if !ok || !old.marks(1) {
		return
	}
	for i := range 2 {
		next, ok := p.bind("the next copy", p.Connect(), rc)
		if !ok {
			return
		}
		if next.ref.ID != old.ref.ID {
			p.Wrong("the next copy got the sandbox %q, want %q", next.ref.ID, old.ref.ID)
		}
		next.marked("the sandbox of the next copy", uint16(10+i), true)
	}
}

// Rule 8: the broker says what it holds for a run, for as long as the run may ask, and opens nothing for the question.
func whatItHolds(p *probe) {
	broker := p.Connect()
	rc, ok1 := p.run()
	other, ok2 := p.run()
	if !ok1 || !ok2 {
		return
	}
	p.holds("before its first sandbox", broker, rc, port.SandboxState{})
	b, ok := p.bind("the run", broker, rc)
	if !ok || !b.marks(1) {
		return
	}
	p.holds("with an open sandbox", broker, rc, port.SandboxState{Last: b.ref, Open: true})
	name, ok := b.save()
	if !ok {
		return
	}
	p.holds("after its files were saved, for the next copy", p.Connect(), rc, port.SandboxState{Last: b.ref, Open: true, Checkpoint: name, Position: savedAt})
	p.holds("that never had a sandbox, beside one that has", broker, other, port.SandboxState{})
	if _, err := b.release(); err != nil {
		p.Wrong("giving the sandbox back: %v", err)
		return
	}
	p.holds("after its sandbox was given back", broker, rc, port.SandboxState{Last: b.ref, Checkpoint: name, Position: savedAt, Cause: port.SandboxCauseClosed})
	if a := b.bash(3, "echo late", kits.Patience); !errors.Is(a.err, port.ErrSandboxGone) {
		p.Wrong("a command in a sandbox that was given back gets the status %d and the error %v, want port.ErrSandboxGone", a.result.Status, a.err)
	}
}

// holds checks what the broker says about a run. Whether the sandbox started from saved files is not a part of the question.
// Nor is a cause while the sandbox is open, or one that the broker cannot tell; one that it names has to be the right one.
func (p *probe) holds(what string, broker port.SandboxBroker, rc port.RunContext, want port.SandboxState) {
	got, err := kits.Within(p.ctx, p.Runtime, kits.Patience, func(ctx context.Context) (port.SandboxState, error) {
		return broker.Find(ctx, rc)
	})
	got.Last.Restored = want.Last.Restored
	if got.Open || got.Cause == port.SandboxCauseUnknown {
		got.Cause = want.Cause
	}
	if err != nil || got != want {
		p.Wrong("a run %s: the broker holds %+v and says the error %v, want %+v", what, got, err, want)
	}
}

// Rule 9: when the model got a part of an output, the details name the file with all of it, in this sandbox and in the next
// one that starts from its files. The details of a whole output name none.
func wholeOutput(p *probe) {
	broker := p.Connect()
	rc, ok := p.run()
	if !ok {
		return
	}
	b, ok := p.bind("the run", broker, rc)
	if !ok {
		return
	}
	text := strings.TrimSpace(strings.Repeat("kit-word ", 4*cutAt/len("kit-word ")))
	long := b.sendCut(1, "bash", map[string]string{"command": "echo " + text}, cutAt, kits.Patience)
	if !p.good("a command with a long output", long) {
		return
	}
	path := fullOf(long)
	if path == "" {
		p.Wrong("the output of %d bytes was cut at %d, and the details name no file with all of it: %q", len(text), cutAt, long.result.Details)
		return
	}
	if short := b.bash(2, "echo kit-short", kits.Patience); fullOf(short) != "" {
		p.Wrong("nothing was cut, and the details name a file with the whole output: %q", short.result.Details)
	}
	b.contains("the sandbox of the command", 3, path, text)
	name, ok := b.save()
	if !ok {
		return
	}
	if _, err := b.release(); err != nil {
		p.Wrong("giving the sandbox back: %v", err)
		return
	}
	ref, err := p.ask(broker, rc, name)
	if next, ok := p.bound("the run with its saved files", broker, rc, ref, err); ok {
		next.contains("the next sandbox", 4, path, text)
	}
}

// fullOf returns the path of the file with the whole output, empty when the details name none.
func fullOf(a answer) string {
	var facts struct {
		Full string `json:"full"`
	}
	if json.Unmarshal(a.result.Details, &facts) != nil {
		return ""
	}
	return facts.Full
}

// contains checks that a file of the sandbox has a text.
func (b *box) contains(what string, call uint16, path, text string) {
	a := b.send(call, "read", map[string]string{"path": path}, kits.Patience)
	if a.err != nil || !bytes.Contains(a.result.Body, []byte(text)) {
		b.p.Wrong("%s: the file %q does not have the whole output: %d bytes, the status %d and the error %v", what, path, len(a.result.Body), a.result.Status, a.err)
	}
}
