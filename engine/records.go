package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/toolcall"
)

const (
	// updateFor is the longest a run waits for an entry in the Updates of its task. A lost one is counted, not repeated.
	updateFor = time.Second
	// updateText is the longest line of such an entry, in characters.
	updateText = 200
)

// update writes an entry for the people who read the task: one per change and phase, for calls that change something named
// (S-047, RC87). A run that is no real work writes none. did is the first word of its line; whoever shows the entry can
// make a better one, in the language of the reader, from the other fields. Whom the run waits for is
// written past the cap too.
func (a *actor) update(p toolcall.Planned, phase port.UpdatePhase, did string) {
	if !a.rc.WritesForReal() || a.rc.Task == ([16]byte{}) || !p.Plan.Effect.Changes() || p.Plan.Target == "" {
		return
	}
	e := port.UpdateEntry{
		Task: a.rc.Task, Step: a.loop.turn, Number: p.Call.Number, Item: p.Plan.Target, Phase: phase, Tool: p.Plan.Tool,
		Text: oneLine(did + ": " + p.Plan.Tool + " " + p.Plan.Target), At: a.e.d.RT.Now(),
	}
	if phase == port.UpdateStart {
		a.changes++
	}
	if phase == port.UpdateRequest || phase == port.UpdateHostHolds || a.changes <= a.e.c.UpdateEntries {
		a.tell(e)
	}
}

// oneLine makes a line of text from words that a model may have written: no line breaks, and not longer than updateText.
func oneLine(text string) string {
	runes := []rune(strings.Join(strings.Fields(text), " "))
	if len(runes) > updateText {
		runes = append(runes[:updateText-3:updateText-3], '.', '.', '.')
	}
	return string(runes)
}

// foldUpdates writes one entry for the changes past the cap, when the run stops working here.
func (a *actor) foldUpdates() {
	if n := a.changes - max(a.changed, a.e.c.UpdateEntries); n > 0 {
		a.tell(port.UpdateEntry{
			Task: a.rc.Task, Step: a.loop.turn, Phase: port.UpdateSummary, Text: "More changes: " + strconv.Itoa(n), At: a.e.d.RT.Now(),
		})
	}
	a.changed = a.changes
}

func (a *actor) tell(e port.UpdateEntry) {
	err := bounded(a.e.d.RT, a.halt.write, updateFor, func(ctx context.Context) error {
		return a.e.d.Updates.Write(ctx, a.rc, e)
	})
	if err != nil {
		a.e.count(func(s *Stats) { s.Dropped++ })
	}
}

func (a *actor) stepRecord(typ port.StepType) port.StepRecord {
	return port.StepRecord{
		Org: a.rc.Org, Order: a.rc.Order, RootOrder: a.rc.RootOrder, Run: a.rc.Run, Attempt: a.rc.Attempt, Kind: a.rc.Kind,
		Task: a.rc.Task, Type: typ, Turn: a.loop.turn, At: a.e.d.RT.Now(),
	}
}

func (a *actor) turnRecord(an *answer) {
	r := a.stepRecord(port.StepTurn)
	r.Call, r.Conn, r.Stop, r.ToolCalls = a.call, a.conn, uint8(an.stop), uint16(len(an.callIDs()))
	r.Input, r.CachedInput, r.CacheWrite, r.Output = an.usage.Input, an.usage.CachedInput, an.usage.CacheWrite, an.usage.Output
	r.Estimated = an.usage.Estimated
	a.e.d.Steps.Step(r)
}

// withdrawn implements host. The entry comes before the totals and the record: a copy that takes the run over reads it
// there, so the answer is counted once. It is no progress of the run.
func (a *actor) withdrawn(an *answer) error {
	entry := &journalv1.Withdrawn{Turn: uint32(a.loop.turn), Call: &journalv1.ModelCall{
		CallId: a.call[:], ConnectionId: an.sent.conn.Connection[:], Model: an.sent.model, Usage: usageBody(an),
	}, Silent: errors.Is(an.fault, errSilent)}
	if _, err := a.append(journal.KindWithdrawn, entry); err != nil {
		return err
	}
	spent(a.totals, []*journalv1.ModelCall{entry.Call})
	if !an.begun { // a silent step that never came to an answer has nothing to record
		return nil
	}
	r := a.stepRecord(port.StepTurn)
	r.Call, r.Conn, r.Stop, r.Repeated = a.call, an.sent.conn, uint8(dialect.StopWindow), true
	r.Input, r.CachedInput, r.CacheWrite, r.Output = an.usage.Input, an.usage.CachedInput, an.usage.CacheWrite, an.usage.Output
	r.Estimated = an.usage.Estimated
	a.e.d.Steps.Step(r)
	return nil
}

func (a *actor) callRecord(c *callResult) {
	r := a.stepRecord(port.StepToolCall)
	r.Number, r.Tool, r.Effect, r.Scope = c.Number, c.Tool, c.plan.Plan.Effect, c.plan.Plan.Scope
	r.Status, r.Label, r.Truncated, r.Reused = c.result.Status, c.result.Label, c.result.Truncated, c.reused
	size := len(c.result.Body)
	for _, p := range c.result.Content {
		size += len(p.Text) + int(p.Image.Size)
	}
	r.ResultBytes = uint32(size)
	a.e.d.Steps.Step(r)
}

// turnTimes measures the parts of a turn on the steady clock. Calls that run together count once: what is measured is the
// time from the first start to the last end (FG41).
type turnTimes struct {
	open, worked bool // worked: the turn asked the model or ran a call
	at           time.Time
	begun        time.Duration
	model, tools time.Duration
	first        time.Duration // when the first call started; negative before it
}

func (a *actor) beginTimes() {
	a.spans = turnTimes{open: true, at: a.e.d.RT.Now(), begun: a.e.d.RT.Steady(), first: -1}
}

// endTimes writes the record of the turn, when it ends or when the run leaves in the middle of it; the rest of such a turn
// has a record of its own later. It goes to the people who run the engine; nothing that a customer reads
// says how long something took (BM32).
func (a *actor) endTimes() {
	t := &a.spans
	if !t.open || !t.worked {
		return
	}
	t.open = false
	now := a.e.d.RT.Steady()
	a.e.d.Steps.Timing(port.TimingRecord{
		Org: a.rc.Org, Run: a.rc.Run, Order: a.rc.Order, Turn: a.loop.turn, Call: a.call, StartedAt: t.at,
		ModelMillis: millis(t.model), ToolMillis: millis(t.tools), HeldMillis: millis(now - t.begun),
	})
}

func millis(d time.Duration) uint64 { return uint64(max(d, 0) / time.Millisecond) }

// observe sees every event of the loop. It keeps the times of the turn and feeds the people who watch. Whoever fails to
// listen cannot hurt the run, whose event may come from a task of toolcall (DV-11, DV-13).
func (a *actor) observe(e Event) {
	if e.Kind == EventTurnStart {
		a.beginTimes()
		a.e.count(func(s *Stats) { s.Turns++ })
	}
	a.e.caught(guarded(func() error {
		a.show(e)
		return nil
	}))
	if a.e.d.Watch != nil {
		a.e.caught(guarded(func() error {
			a.e.d.Watch(a.rc.Run, e)
			return nil
		}))
	}
}

// show makes the live frames of an event.
func (a *actor) show(e Event) {
	switch e.Kind {
	case EventTurnStart:
		a.live.begin(a.loop.turn)
	case EventMessageUpdate:
		if e.PartKind == dialect.AnswerText {
			a.live.text(e.Text)
		} else if e.PartKind == dialect.AnswerReasoning {
			a.live.state("thinking", "")
		}
	case EventToolStart:
		a.live.state("tool", e.Tool)
	case EventToolEnd:
		a.live.state("tool_end", e.Tool)
	case EventMessageEnd:
		a.live.flush()
	case EventRunEnd:
		a.live.state("end", "")
	}
}

// frame is one live frame (FG24). docs/architecture/turn.md describes it for whoever shows it.
type frame struct {
	Version int       `json:"v"`
	Turn    core.Turn `json:"turn"`
	Seq     uint64    `json:"seq"`
	State   string    `json:"state,omitempty"`
	Tool    string    `json:"tool,omitempty"`
	Text    string    `json:"text,omitempty"`
}

// live joins the text of an answer into frames of a fixed length, and does nothing while nobody watches. Nothing of it is
// stored. Reasoning is not shown: a watcher learns only that the model thinks.
type live struct {
	rt     core.Runtime
	to     port.LiveFrames
	run    core.RunID
	length time.Duration

	mu    sync.Mutex // never held while a frame is sent
	turn  core.Turn
	buf   []byte
	timer bool
	seq   uint64
	last  string // the last state that was sent
}

func (l *live) begin(turn core.Turn) {
	l.mu.Lock()
	l.turn = turn
	l.mu.Unlock()
	l.state("turn", "")
}

func (l *live) text(b []byte) {
	if !l.to.Watched(l.run) {
		return
	}
	l.mu.Lock()
	l.buf = append(l.buf, b...)
	set := !l.timer
	l.timer = true
	l.mu.Unlock()
	if set {
		l.rt.After(l.length, func() {
			l.mu.Lock()
			l.timer = false
			l.mu.Unlock()
			_ = guarded(func() error { l.flush(); return nil })
		})
	}
}

// flush sends the text that waits. The frames carry a number, because two of them can be sent at the same moment.
func (l *live) flush() {
	l.mu.Lock()
	f := frame{Turn: l.turn, Text: string(l.buf)}
	l.buf = l.buf[:0]
	if f.Text != "" {
		l.last = ""
		l.seq++
		f.Seq = l.seq
	}
	l.mu.Unlock()
	if f.Text != "" {
		l.send(f)
	}
}

func (l *live) state(state, tool string) {
	if !l.to.Watched(l.run) {
		return
	}
	l.flush()
	l.mu.Lock()
	same := l.last == state && tool == "" && state != "turn"
	if !same {
		l.last = state
		l.seq++
	}
	f := frame{Turn: l.turn, Seq: l.seq, State: state, Tool: tool}
	l.mu.Unlock()
	if !same {
		l.send(f)
	}
}

func (l *live) send(f frame) {
	f.Version = 1
	data, err := json.Marshal(f)
	if err == nil {
		l.to.Publish(l.run, data)
	}
}
