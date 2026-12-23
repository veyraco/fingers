package owner

import (
	"context"
	"fmt"
	"time"

	"github.com/veyraco/fingers/conformance/kits"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
)

// cases returns the cases of the kit for one subject, in the order of the rules.
func cases(ctx context.Context, s Subject) []kits.Case {
	ids := core.NewIDs(s.Runtime)
	list := []struct {
		rule int
		name string
		play func(*probe)
		skip string
	}{
		{1, "every part of the key counts", everyPart, ""},
		{1, "another organization", otherOrg, noOther(s)},
		{2, "many callers at once", manyCallers, ""},
		{2, "a caller that gives up", givesUp, ""},
		{3, "the same call again", sameCall, ""},
		{3, "a call that failed", failedCall, noFailing(s)},
		{4, "another call under the key", otherCall, ""},
		{5, "closing a key that is done", closeDone, ""},
		{5, "closing a key that was never seen", closeUnseen, ""},
		{5, "closing while the change is made", closeDuring, ""},
		{5, "closing a key older than the window", closeOld, noWindow(s)},
		{6, "a key inside the window", insideWindow, noWindow(s)},
		{6, "a key older than the window", outsideWindow, noWindow(s)},
		{7, "an outside system that answers", outsideAnswers, noOutside(s)},
		{7, "an outside system that does not answer", outsideSilent, noOutside(s)},
	}
	out := make([]kits.Case, len(list))
	for i, c := range list {
		out[i] = kits.Case{Rule: c.rule, Name: c.name, Skip: c.skip, Play: func(n *kits.Notes) {
			run, err := ids.New()
			if err != nil {
				n.Wrong("the runtime gives no random bytes: %v", err)
				return
			}
			c.play(&probe{Subject: s, Notes: n, ctx: ctx, ids: ids, run: run})
		}}
	}
	return out
}

// The functions below say why a case does not apply to the subject, or nothing.

func noOther(s Subject) string {
	if s.Other.IsZero() {
		return "the owner serves only one organization"
	}
	return ""
}

func noFailing(s Subject) string {
	if s.Failing == nil {
		return "no call fails at the owner"
	}
	return ""
}

func noWindow(s Subject) string {
	if s.Window == Forever {
		return "the owner never forgets a key"
	}
	return ""
}

func noOutside(s Subject) string {
	if s.Outside == nil {
		return "the owner calls no outside system"
	}
	return ""
}

// probe plays one case. Each case has a run of its own, so no case meets the keys of another.
type probe struct {
	Subject
	*kits.Notes
	ctx context.Context
	ids *core.IDSource
	run core.RunID
}

// key returns the key of a call of the probe's run.
func (p *probe) key(call uint16) core.ToolKey {
	return core.ToolKey{Org: p.Org, Run: p.run, Epoch: 3, Turn: 2, Call: call}
}

// target returns the n-th target of the probe. The bytes of the run are 32 characters; its text would be 72.
func (p *probe) target(n int) string { return fmt.Sprintf("kit-%x-%d", p.run[:], n) }

// answer is the answer to one call.
type answer struct {
	result port.ToolResult
	err    error
}

// send makes one call and gives up after limit.
func (p *probe) send(t Tool, target string, key core.ToolKey, limit time.Duration) answer {
	arguments, err := core.CanonicalJSON(t.Arguments(target))
	if err != nil {
		return answer{err: err}
	}
	c := Call{Key: key.Bytes(), Digest: core.DigestOf(t.Name, arguments), Epoch: key.Epoch, Tool: t.Name, Arguments: arguments}
	result, err := kits.Within(p.ctx, p.Runtime, limit, func(ctx context.Context) (port.ToolResult, error) {
		return p.Client.Execute(ctx, c)
	})
	return answer{result, err}
}

// calls makes one call and checks its status and how often the target was changed so far. It reports whether the
// answer is one to go on with.
func (p *probe) calls(what string, t Tool, target string, key core.ToolKey, status port.ToolStatus, changes int) (port.ToolResult, bool) {
	a := p.send(t, target, key, kits.Patience)
	ok := p.status(what, a, status)
	return a.result, p.changed(what, t, target, changes) && ok
}

// status checks how a call ended.
func (p *probe) status(what string, a answer, allowed ...port.ToolStatus) bool {
	if a.err != nil {
		p.Wrong("%s: no answer: %v", what, a.err)
		return false
	}
	for _, s := range allowed {
		if a.result.Status == s {
			return true
		}
	}
	p.Wrong("%s: the status is %s, want %s", what, word(a.result.Status), words(allowed))
	return false
}

// changed checks how often a target was really changed.
func (p *probe) changed(what string, t Tool, target string, want int) bool {
	n, ok := p.count(what, t, target)
	if ok && n != want {
		p.Wrong("%s: the target was changed %d times, want %d", what, n, want)
		return false
	}
	return ok
}

func (p *probe) count(what string, t Tool, target string) (int, bool) {
	n, err := p.Changes(t.Name, target)
	if err != nil {
		p.Wrong("%s: the changes cannot be counted: %v", what, err)
	}
	return n, err == nil
}

// first checks that a result is the first one again.
func (p *probe) first(what string, got, first port.ToolResult) {
	if !kits.SameResult(got, first) {
		p.Wrong("%s: the result is not the first one: %q, want %q", what, got.Body, first.Body)
	}
}

// closes closes a key and checks the state. With CloseDone the outcome must carry the first result.
func (p *probe) closes(what string, t Tool, key core.ToolKey, state port.CloseState, first port.ToolResult) bool {
	out, err := p.close(t, key)
	switch {
	case err != nil:
		p.Wrong("%s: no answer: %v", what, err)
	case out.State != state:
		p.Wrong("%s: the owner says %s, want %s", what, stateWord(out.State), stateWord(state))
	default:
		if state == port.CloseDone {
			p.done(what, out, first)
		}
		return true
	}
	return false
}

func (p *probe) close(t Tool, key core.ToolKey) (port.CloseOutcome, error) {
	return kits.Within(p.ctx, p.Runtime, kits.Patience, func(ctx context.Context) (port.CloseOutcome, error) {
		return p.Client.CloseKey(ctx, t.Name, key.Bytes())
	})
}

// done checks the outcome of a call that was done.
func (p *probe) done(what string, out port.CloseOutcome, first port.ToolResult) {
	p.saysDone(what, out)
	p.first(what, out.Result, first)
}

// saysDone checks the status in the outcome of a call that was done. The engine reads "done" from an outcome only when
// the status of its result says so too.
func (p *probe) saysDone(what string, out port.CloseOutcome) {
	if s := out.Result.Status; s != port.ToolOK && s != port.ToolReplayed {
		p.Wrong("%s: the result of a done call has the status %s", what, word(s))
	}
}

// Rule 1: the key comes whole. An owner that keeps a shorter id must derive it from every byte of the key: two calls
// that differ in one part are two changes. The organization has a case of its own.
func everyPart(p *probe) {
	other, err := p.ids.New()
	if err != nil {
		p.Wrong("the runtime gives no random bytes: %v", err)
		return
	}
	base := p.key(1)
	parts := []struct {
		what   string
		change func(*core.ToolKey)
	}{
		{"the first key", func(*core.ToolKey) {}},
		{"another call", func(k *core.ToolKey) { k.Call++ }},
		{"another call, high byte", func(k *core.ToolKey) { k.Call += 1 << 8 }},
		{"another turn", func(k *core.ToolKey) { k.Turn++ }},
		{"another turn, high bytes", func(k *core.ToolKey) { k.Turn += 1 << 16 }},
		{"another epoch", func(k *core.ToolKey) { k.Epoch++ }},
		{"another epoch, high bytes", func(k *core.ToolKey) { k.Epoch += 1 << 16 }},
		{"another run", func(k *core.ToolKey) { k.Run = other }},
	}
	for i, part := range parts {
		key := base
		part.change(&key)
		p.calls(part.what, p.Inside, p.target(i), key, port.ToolOK, 1)
	}
}

// Rule 1 for the organization, the part of the key that keeps the changes of two organizations apart.
func otherOrg(p *probe) {
	key := p.key(1)
	if _, ok := p.calls("the call of the first organization", p.Inside, p.target(1), key, port.ToolOK, 1); !ok {
		return
	}
	key.Org = p.Other
	p.calls("the same run, epoch, turn and call of another organization", p.Inside, p.target(2), key, port.ToolOK, 1)
}

// Rule 2: key, digest and change are one step. Callers that come at the same moment, such as an old holder of the run
// and the next one, find one change between them. An owner with a race may be lucky once, so there are several rounds.
func manyCallers(p *probe) {
	const rounds = 8
	for i := range rounds {
		p.together(p.key(uint16(1+i)), p.target(1+i))
	}
}

// together makes one call from several callers at the same moment.
func (p *probe) together(key core.ToolKey, target string) {
	const callers = 4
	answers := p.Runtime.NewQueue(callers)
	for range callers {
		p.Runtime.Go("kit/caller", func() { answers.Put(p.send(p.Inside, target, key, kits.Patience)) })
	}
	var first *port.ToolResult
	firsts := 0
	for range callers {
		v, _ := answers.Take(-1)
		a := v.(answer)
		if !p.status("one of the callers", a, port.ToolOK, port.ToolReplayed) {
			continue
		}
		if a.result.Status == port.ToolOK {
			firsts++
		}
		if first == nil {
			first = &a.result
		}
		p.first("one of the callers", a.result, *first)
	}
	if firsts > 1 {
		p.Wrong("%d callers were told that their call was the first", firsts)
	}
	p.changed("after all callers", p.Inside, target, 1)
}

// Rules 2 and 3: a caller that gives up, or dies, leaves either no change or a whole one with its key.
func givesUp(p *probe) {
	began := p.Runtime.Steady()
	if _, ok := p.calls("a call to measure the time", p.Inside, p.target(0), p.key(1), port.ToolOK, 1); !ok {
		return
	}
	took := p.Runtime.Steady() - began
	for i := range 4 {
		key, target := p.key(uint16(2+i)), p.target(1+i)
		p.send(p.Inside, target, key, took*time.Duration(i)/4) // nobody reads this answer
		a := p.send(p.Inside, target, key, kits.Patience)
		if p.status("the call after it", a, port.ToolOK, port.ToolReplayed) && p.changed("the call after it", p.Inside, target, 1) {
			if again, ok := p.calls("once more", p.Inside, target, key, port.ToolReplayed, 1); ok {
				p.first("once more", again, a.result)
			}
		}
	}
}

// Rule 3.
func sameCall(p *probe) {
	key, target := p.key(1), p.target(1)
	first, ok := p.calls("the first call", p.Inside, target, key, port.ToolOK, 1)
	if !ok {
		return
	}
	for range 3 {
		if again, ok := p.calls("the same call again", p.Inside, target, key, port.ToolReplayed, 1); ok {
			p.first("the same call again", again, first)
		}
	}
}

// Rule 3 for a call that failed: a repeat gets the failure again, as a failure. "Replayed" would read as a success.
func failedCall(p *probe) {
	key, target := p.key(1), p.target(1)
	first, ok := p.calls("the call that fails", *p.Failing, target, key, port.ToolError, 0)
	if !ok {
		return
	}
	for range 2 {
		if again, ok := p.calls("the same call again", *p.Failing, target, key, port.ToolError, 0); ok {
			p.first("the same call again", again, first)
		}
	}
}

// Rule 4.
func otherCall(p *probe) {
	key, target, other := p.key(1), p.target(1), p.target(2)
	first, ok := p.calls("the first call", p.Inside, target, key, port.ToolOK, 1)
	if !ok {
		return
	}
	p.calls("another call under the key", p.Inside, other, key, port.ToolDigestMismatch, 0)
	if again, ok := p.calls("the first call after it", p.Inside, target, key, port.ToolReplayed, 1); ok {
		p.first("the first call after it", again, first)
	}
}

// Rule 5, first half: the key of a done call gives the result and stays as it was.
func closeDone(p *probe) {
	key, target := p.key(1), p.target(1)
	first, ok := p.calls("the first call", p.Inside, target, key, port.ToolOK, 1)
	if !ok {
		return
	}
	for range 2 {
		p.closes("closing the key", p.Inside, key, port.CloseDone, first)
	}
	if again, ok := p.calls("the call after the close", p.Inside, target, key, port.ToolReplayed, 1); ok {
		p.first("the call after the close", again, first)
	}
}

// Rule 5, second half: a key that is not done is refused from then on, whatever call comes with it.
func closeUnseen(p *probe) {
	key := p.key(1)
	for range 2 {
		p.closes("closing the key", p.Inside, key, port.CloseRefused, port.ToolResult{})
	}
	p.calls("a call that comes late", p.Inside, p.target(1), key, port.ToolKeyClosed, 0)
	p.calls("the same call once more", p.Inside, p.target(1), key, port.ToolKeyClosed, 0)
	p.calls("another call that comes late", p.Inside, p.target(2), key, port.ToolKeyClosed, 0)
}

// Rule 5 against rule 2: the close and the change race. Whoever wins, both answers and what was changed must agree. The
// closes are spread over the time that a change takes.
func closeDuring(p *probe) {
	began := p.Runtime.Steady()
	if _, ok := p.calls("a call to measure the time", p.Inside, p.target(0), p.key(1), port.ToolOK, 1); !ok {
		return
	}
	took := p.Runtime.Steady() - began
	const rounds = 8
	for i := range rounds {
		key, target := p.key(uint16(2+i)), p.target(1+i)
		reply := p.Runtime.NewQueue(1)
		p.Runtime.Go("kit/change", func() { reply.Put(p.send(p.Inside, target, key, kits.Patience)) })
		p.Runtime.Sleep(took * time.Duration(i) / (rounds - 1))
		out, err := p.close(p.Inside, key)
		v, _ := reply.Take(-1)
		a := v.(answer)
		switch {
		case err != nil:
			p.Wrong("closing the key: no answer: %v", err)
		case out.State == port.CloseRefused:
			p.status("the call whose key was refused", a, port.ToolKeyClosed)
			p.calls("the call after the refusal", p.Inside, target, key, port.ToolKeyClosed, 0)
		case out.State == port.CloseDone:
			if p.status("the call that was done", a, port.ToolOK) {
				p.done("closing the key", out, a.result)
			}
			p.calls("the call after the close", p.Inside, target, key, port.ToolReplayed, 1)
		default:
			p.Wrong("closing the key: the owner says %s about a change inside", stateWord(out.State))
		}
	}
}

// Rule 5 for a key older than the window: "refused" would say that the call never ran, and the engine could make the
// change a second time. The owner says "unknown", or "done" with the first result when it still has it.
func closeOld(p *probe) {
	key := p.key(1)
	first, ok := p.calls("the first call", p.Inside, p.target(1), key, port.ToolOK, 1)
	if !ok {
		return
	}
	p.pastWindow()
	out, err := p.close(p.Inside, key)
	switch {
	case err != nil:
		p.Wrong("closing the key: no answer: %v", err)
	case out.State == port.CloseDone:
		p.done("closing the key", out, first)
	case out.State != port.CloseUnknown:
		p.Wrong("closing the key: the owner says %s about a call that was done, want %s", stateWord(out.State), stateWord(port.CloseUnknown))
	}
}

// pastWindow waits until every key of the probe is older than the window. An owner may clean up late.
func (p *probe) pastWindow() { p.Runtime.Sleep(p.Window + p.Window/10 + time.Second) }

// Rule 6: the owner remembers a key for its whole window.
func insideWindow(p *probe) {
	key, target := p.key(1), p.target(1)
	first, ok := p.calls("the first call", p.Inside, target, key, port.ToolOK, 1)
	if !ok {
		return
	}
	p.Runtime.Sleep(p.Window / 10 * 9)
	if again, ok := p.calls("the same call shortly before the end", p.Inside, target, key, port.ToolReplayed, 1); ok {
		p.first("the same call shortly before the end", again, first)
	}
}

// Rule 6 with rules 4 and 5: past the window the owner guesses nothing, and a closed key stays closed. Another call under
// an old key may be refused for either reason.
func outsideWindow(p *probe) {
	key, closed, target := p.key(1), p.key(2), p.target(1)
	_, ok := p.calls("the first call", p.Inside, target, key, port.ToolOK, 1)
	ok = p.closes("closing another key", p.Inside, closed, port.CloseRefused, port.ToolResult{}) && ok
	if !ok {
		return
	}
	p.pastWindow()

	p.calls("the same call", p.Inside, target, key, port.ToolKeyExpired, 1)
	p.status("another call under the key", p.send(p.Inside, p.target(2), key, kits.Patience), port.ToolKeyExpired, port.ToolDigestMismatch)
	p.changed("another call under the key", p.Inside, p.target(2), 0)
	p.calls("a call under the closed key", p.Inside, p.target(3), closed, port.ToolKeyClosed, 0)
}

// Rules 2 and 3 for a call that goes to an outside system which answers.
func outsideAnswers(p *probe) {
	key, target := p.key(1), p.target(1)
	p.Outside.Silence(false)
	first, ok := p.calls("the first call", p.Outside.Tool, target, key, port.ToolOK, 1)
	if !ok {
		return
	}
	if again, ok := p.calls("the same call again", p.Outside.Tool, target, key, port.ToolReplayed, 1); ok {
		p.first("the same call again", again, first)
	}
	p.closes("closing the key", p.Outside.Tool, key, port.CloseDone, first)
}

// Rule 7: without an answer from outside the owner says "unknown", and never sends the call a second time. For a
// change inside there is no "unknown".
func outsideSilent(p *probe) {
	key, target := p.key(1), p.target(1)
	p.Outside.Silence(true)
	defer p.Outside.Silence(false)
	if !p.status("the call", p.send(p.Outside.Tool, target, key, kits.Patience), port.ToolUnknown) {
		return
	}
	sent, ok := p.count("the call", p.Outside.Tool, target)
	if !ok {
		return
	}
	if sent > 1 {
		p.Wrong("the call: it reached the outside system %d times", sent)
	}
	p.calls("the same call again", p.Outside.Tool, target, key, port.ToolUnknown, sent)
	p.closes("closing the key", p.Outside.Tool, key, port.CloseUnknown, port.ToolResult{})
	p.calls("the call after the close", p.Outside.Tool, target, key, port.ToolUnknown, sent)
	p.calls("a change inside meanwhile", p.Inside, p.target(2), p.key(2), port.ToolOK, 1)

	// The owner may learn the answer later. It may not send the call again, nor say that it never ran, and it may say that
	// it was done only when it arrived.
	p.Outside.Silence(false)
	allowed := []port.ToolStatus{port.ToolUnknown}
	if sent > 0 {
		allowed = append(allowed, port.ToolReplayed)
	}
	p.status("when the outside system answers again", p.send(p.Outside.Tool, target, key, kits.Patience), allowed...)
	p.changed("when the outside system answers again", p.Outside.Tool, target, sent)
	out, err := p.close(p.Outside.Tool, key)
	switch {
	case err != nil: // the rules do not say how soon the owner learns more
	case out.State == port.CloseRefused:
		p.Wrong("closing the key later: the owner says refused about a call that was sent")
	case out.State == port.CloseDone && sent == 0:
		p.Wrong("closing the key later: the owner says done about a call that never arrived")
	case out.State == port.CloseDone:
		p.saysDone("closing the key later", out)
	}
}

// word returns the name of a status.
func word(s port.ToolStatus) string {
	switch s {
	case port.ToolOK:
		return "OK"
	case port.ToolReplayed:
		return "Replayed"
	case port.ToolError:
		return "Error"
	case port.ToolDigestMismatch:
		return "DigestMismatch"
	case port.ToolKeyClosed:
		return "KeyClosed"
	case port.ToolKeyExpired:
		return "KeyExpired"
	case port.ToolUnknown:
		return "Unknown"
	}
	return fmt.Sprintf("%d, which is none", s)
}

func words(list []port.ToolStatus) string {
	text := word(list[0])
	for _, s := range list[1:] {
		text += " or " + word(s)
	}
	return text
}

func stateWord(s port.CloseState) string {
	switch s {
	case port.CloseDone:
		return "done"
	case port.CloseRefused:
		return "refused"
	case port.CloseUnknown:
		return "unknown"
	}
	return fmt.Sprintf("%d, which is no state", s)
}
