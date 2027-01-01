package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/engine/compact/facts"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/local/mcp"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/prompt"
	"github.com/veyraco/fingers/rpc"
	"github.com/veyraco/fingers/session"
	"github.com/veyraco/fingers/toolcall"
)

// door is what a session tells its caller through, and asks. *rpc.Link is one, and the terminal is the other.
type door interface {
	memoryLink
	Emit(e rpc.Event)
	Notice(level, code, text string)
	Check(ctx context.Context, call rpc.ToolCall) rpc.Decision
	// Stopped reports that a limit was reached: no more model calls.
	Stopped() bool
	RequestHeaders() map[string]string
	// Used hears what a model call for a summary used, once for each.
	Used(u rpc.ModelUse)
	Log(level, msg string, more map[string]any)
}

// talk is one conversation and the agent that carries it on: the rpc.Session of this program, also behind run and chat.
//
// Every prompt is one job of the engine (job.go). What the job does comes as events of the engine, and from them talk makes
// the entries of the session and the events of the protocol.
//
// The rules:
//
//   - An entry is in the conversation before anybody hears of it, so whoever hears of a message finds it in Messages.
//   - No event is sent and nobody is asked while mu is held: the caller can ask for the state in the middle of it.
//   - The events of one session come one after the other (order), also when several calls run at once.
//   - A message that was taken is answered: it goes into the active run, or it starts the next one before the run settles.
type talk struct {
	link    door
	conf    rpc.Configure
	set     *config
	texts   []string // of the system text, before the memory and the text of the caller
	machine *machine
	path    *modelPath
	save    func(session.Entry) error // nil: no session file; called with mu held, so the lines have the order of the entries
	file    string
	hide    func([]byte) []byte // takes the keys of this program out of a tool result; nil: the caller holds them, not we
	release func() error        // ends the tool host, after the last run; nil: there is none
	servers *mcp.Servers        // the tool servers of run and chat; nil: none
	life    context.Context
	ended   context.CancelFunc

	order sync.Mutex // held while an event of the engine is told; before mu

	mu     sync.Mutex
	conv   *conversation
	model  model
	level  string
	queue  rpc.Queue
	run    *activeRun // nil: no run
	system string
	uses   []use       // the calls for summaries that no entry has yet
	memory *rpc.Memory // what the caller accepted for the last message, and the only memory that a model call gets
	// toldEffort says that the managed mode told the caller that the level of effort was left out.
	toldEffort bool
}

// activeRun is what is known of a run: from the message that starts it until it settles. order guards what the events of the
// engine change, talk.mu the rest.
type activeRun struct {
	ctx     context.Context // its end stops the run
	stop    context.CancelFunc
	settled chan struct{}

	model model  // of the job. The one of the talk can be another by now: SetModel counts for the next job
	first *model // of talk.mu: the model that Send chose for the first job, which is the one it spoke of; nil after that job began
	level string // of the job, as model

	job     *job // of talk.mu
	aborted bool // of talk.mu
	steered int  // of talk.mu: the steering messages at the front of the queue that the job has

	turnOpen bool   // turn_start was sent
	limited  bool   // a limit was reached and its turn is over: what the engine still says while it stops is no turn
	halted   bool   // a summary reached a limit: nothing comes up any more but the end of an answer that is open
	open     bool   // message_start of an answer was sent and its message_end was not
	retries  int    // the tries of the model call that failed
	retryErr string // why the last one did
	failed   bool   // an answer told the failure of the run
	// withdrawn: the last answer that came up broke and was taken back. No answer has followed it yet.
	withdrawn bool
	answer    object // the last answer of the turn
	results   []object
	made      []object // the messages of the run
	calls     sync.Map // provider's id of a call -> port.ToolResult, from the hook to the event
	pending   map[string]engine.Event
	placed    []placedEntry // the messages of the job
	pictures  sync.Map      // hash -> the bytes of a picture that came up in the run: a block of the engine names it only
}

type placedEntry struct {
	turn core.Turn
	id   string
}

func (r *activeRun) keepPictures(content []dialect.ContentPart) {
	for _, part := range content {
		if part.Kind == dialect.ContentImage && len(part.Image.Data) > 0 {
			r.pictures.Store(part.Image.Hash, part.Image.Data)
		}
	}
}

// picture returns the bytes of a picture of the run.
func (r *activeRun) picture(ref dialect.ImageRef) ([]byte, error) {
	if len(ref.Data) > 0 {
		return ref.Data, nil
	}
	if data, ok := r.pictures.Load(ref.Hash); ok {
		return data.([]byte), nil
	}
	return nil, errors.New("a picture whose bytes are not here")
}

func newTalk(link door, conf rpc.Configure, set *config, m model, path *modelPath) *talk {
	t := &talk{link: link, conf: conf, set: set, model: m, level: conf.ThinkingLevel, path: path}
	t.life, t.ended = context.WithCancel(context.Background())
	path.door, path.summed, path.tried = link, t.summed, t.tried
	return t
}

// emit sends an event. What it holds always has a JSON form.
func (t *talk) emit(kind string, fields object) {
	if fields == nil {
		fields = object{}
	}
	raw, err := encode(fields)
	if err != nil {
		t.link.Log("error", "an event has no JSON form", map[string]any{"event": kind})
		return
	}
	t.link.Emit(rpc.Event{Type: kind, Fields: raw})
}

// add puts an entry into the conversation, and with it into the session file.
func (t *talk) add(kind string, members object) (id string) {
	t.mu.Lock()
	e, err := t.conv.add(kind, time.Now(), members)
	if err == nil && t.save != nil {
		err = t.save(e)
	}
	t.mu.Unlock()
	if err != nil {
		t.link.Log("error", "an entry of the session was not kept", map[string]any{"error": err.Error()})
		return e.ID
	}
	// A message, a compaction and an approval have events of their own.
	if kind != entryMessage && kind != entryCompaction && members["customType"] != rpc.ApprovalEntry {
		t.emit("entry_appended", object{"entry": e.Raw})
	}
	return e.ID
}

// State implements rpc.Session.
func (t *talk) State() rpc.State {
	t.mu.Lock()
	defer t.mu.Unlock()
	return rpc.State{
		Model: t.model.public(), ThinkingLevel: cmp.Or(t.level, "off"), SteeringMode: "all", FollowUpMode: "one-at-a-time",
		SessionFile: t.file, SessionID: t.conv.header.ID, AutoCompaction: true, Messages: len(t.conv.messages()),
		Pending: len(t.queue.Steering) + len(t.queue.FollowUp), SystemPrompt: t.system,
	}
}

func (m model) public() rpc.Model {
	return rpc.Model{ID: m.ID, Name: m.Name, Provider: m.Provider, Cost: m.Cost}
}

// Snapshot implements rpc.Session. Entries are only added behind the ones that it returns.
func (t *talk) Snapshot() (session.Header, []session.Entry) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.conv.header, slices.Clip(t.conv.entries)
}

// Messages implements rpc.Session.
func (t *talk) Messages() []json.RawMessage {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.conv.messages()
}

// Replace implements rpc.Session.
func (t *talk) Replace(_ context.Context, h session.Header, es []session.Entry) error {
	id, err := t.machine.ids.New()
	if err != nil {
		return err
	}
	conv := &conversation{header: h, entries: slices.Clip(es), leaf: session.Leaf(es), prefix: core.FormatID(id)}
	if _, err := conv.carried(); err != nil {
		return err // now, and not at the next message
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.run != nil {
		return errors.New("a run is active")
	}
	t.conv, t.memory = conv, nil
	return nil
}

// Model implements rpc.Session.
func (t *talk) Model(provider, id string) (rpc.Model, bool) {
	m, ok := t.set.find(provider, id)
	return m.public(), ok
}

// SetModel implements rpc.Session. The active run keeps its model.
func (t *talk) SetModel(_ context.Context, provider, id string) error {
	m, ok := t.set.find(provider, id)
	if !ok {
		return fmt.Errorf("the settings have no model %q of %q", id, provider)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.model = m
	return nil
}

// SetThinkingLevel implements rpc.Session.
func (t *talk) SetThinkingLevel(_ context.Context, level string) error {
	t.mu.Lock()
	t.level = level
	t.mu.Unlock()
	t.emit("thinking_level_changed", object{"level": level})
	return nil
}

// UseCredentials implements rpc.Session.
func (t *talk) UseCredentials(_ context.Context, c *rpc.Credentials) error { return t.path.use(c) }

// Send implements rpc.Session.
func (t *talk) Send(_ context.Context, m rpc.Message) error {
	content, err := contentFrom(m)
	if err != nil {
		return err
	}
	t.mu.Lock()
	if t.run != nil {
		if m.Mode == rpc.Prompt {
			t.mu.Unlock()
			return errors.New("a run is active: send the message as steer or follow_up")
		}
		t.mu.Unlock()
		return t.enqueue(m)
	}
	run := &activeRun{settled: make(chan struct{})}
	run.ctx, run.stop = context.WithCancel(t.life)
	t.run = run // from now on Abort finds it
	kept := t.conv.memory()
	t.mu.Unlock()

	memory := m.Accepted(rpc.Started, kept)
	if memory != nil && (kept == nil || *memory != *kept) {
		t.add(entryCustom, object{"customType": rpc.MemoryEntry, "data": memory})
	}
	t.mu.Lock()
	t.memory = memory // nil is none, also when the conversation holds one: that is the memory of another run then
	chosen := t.model
	run.first = &chosen
	t.mu.Unlock()
	t.leftOut(chosen, content)
	go t.carryOn(run, content, memory)
	return nil
}

// leftOut says that a picture among these parts does not reach m, the model that gets them, when it takes none. The request
// holds a sentence in its place, and nothing is refused: a person who watches must not believe that the model saw it.
func (t *talk) leftOut(m model, parts []dialect.ContentPart) {
	if !m.Images && slices.ContainsFunc(parts, func(p dialect.ContentPart) bool { return p.Kind == dialect.ContentImage }) {
		t.link.Notice("warn", "picture_omitted", "The model "+m.alias()+" takes no pictures: it gets a note in place of the picture.")
	}
}

// enqueue takes a message for the active run.
func (t *talk) enqueue(m rpc.Message) error {
	if len(m.Images) > 0 {
		return errors.New("a message for the active run takes no pictures: the engine steers with text")
	}
	m.Accepted(rpc.Queued, nil)
	t.mu.Lock()
	run := t.run
	if m.Mode == rpc.Steer {
		t.queue.Steering = append(slices.Clip(t.queue.Steering), m.Text)
	} else {
		t.queue.FollowUp = append(slices.Clip(t.queue.FollowUp), m.Text)
	}
	t.mu.Unlock()
	t.tellQueue()
	if run == nil { // it settled in between; the message was taken, so it gets a run
		t.startWaiting()
		return nil
	}
	t.handOver(run)
	return nil
}

// startWaiting starts a run with the first message that waits, when none is active.
func (t *talk) startWaiting() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.run != nil || len(t.queue.Steering)+len(t.queue.FollowUp) == 0 {
		return
	}
	run := &activeRun{settled: make(chan struct{})}
	run.ctx, run.stop = context.WithCancel(t.life)
	t.run = run
	go t.carryOn(run, nil, t.memory)
}

// handOver gives the job the steering messages that it does not have yet. Without a job they wait for the next one.
func (t *talk) handOver(run *activeRun) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for run.job != nil && run.steered < len(t.queue.Steering) {
		if err := run.job.steer(t.queue.Steering[run.steered]); err != nil {
			t.link.Log("error", "a message did not reach the run", map[string]any{"error": err.Error()})
			return
		}
		run.steered++
	}
}

func (t *talk) tellQueue() {
	t.mu.Lock()
	steering, followUp := append([]string{}, t.queue.Steering...), append([]string{}, t.queue.FollowUp...)
	t.mu.Unlock()
	t.emit("queue_update", object{"steering": steering, "followUp": followUp})
}

// ClearQueue implements rpc.Session. A steering message that the engine has already cannot be taken back, and stays.
func (t *talk) ClearQueue() rpc.Queue {
	t.mu.Lock()
	had := 0
	if t.run != nil && t.run.job != nil {
		had = t.run.steered
	}
	q := rpc.Queue{Steering: slices.Clone(t.queue.Steering[had:]), FollowUp: t.queue.FollowUp}
	t.queue = rpc.Queue{Steering: slices.Clip(t.queue.Steering[:had])}
	t.mu.Unlock()
	t.tellQueue()
	return q
}

// Abort implements rpc.Session.
func (t *talk) Abort(ctx context.Context) error {
	t.mu.Lock()
	run := t.run
	if run != nil {
		run.aborted = true
	}
	t.mu.Unlock()
	if run == nil {
		return nil
	}
	run.stop()
	select {
	case <-run.settled:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// errCompact says why there is no compaction on request: the control of the engine makes one only inside a run.
var errCompact error = rpc.ErrUnsupported{Reason: "a conversation is made shorter by itself, before it fills the window; it cannot be asked for"}

// Compact implements rpc.Session.
func (t *talk) Compact(context.Context, string) (json.RawMessage, error) { return nil, errCompact }

// Close implements rpc.Session. It returns when nothing of the session runs.
func (t *talk) Close() error {
	err := t.Abort(context.Background())
	t.ended()
	t.path.forget()
	if t.release != nil {
		err = errors.Join(err, t.release())
	}
	return err
}

// settled returns what closes when the active run is over. Without a run it is closed already.
func (t *talk) settled() <-chan struct{} {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.run != nil {
		return t.run.settled
	}
	over := make(chan struct{})
	close(over)
	return over
}

// next takes the first message that waits. A steering message that no job took goes first.
func (t *talk) next() (text string, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case len(t.queue.Steering) > 0:
		text, t.queue.Steering = t.queue.Steering[0], t.queue.Steering[1:]
	case len(t.queue.FollowUp) > 0:
		text, t.queue.FollowUp = t.queue.FollowUp[0], t.queue.FollowUp[1:]
	default:
		return "", false
	}
	return text, true
}

// carryOn is the run: one job for its message, then one for each message that waits. Without content it starts with the first
// of those.
func (t *talk) carryOn(run *activeRun, content []dialect.ContentPart, memory *rpc.Memory) {
	defer run.stop()
	for {
		t.emit("agent_start", nil)
		for {
			if content == nil {
				text, ok := t.next()
				if !ok {
					break
				}
				t.tellQueue()
				content = textContent(text)
			}
			err := t.playJob(run, content, memory)
			content = nil
			t.endJob(run, err)
			if err != nil || run.failed || run.ctx.Err() != nil || t.link.Stopped() {
				break
			}
		}
		t.emit("agent_end", object{"messages": orEmpty(run.made), "willRetry": false})

		t.mu.Lock()
		stopped := run.aborted || run.ctx.Err() != nil
		if len(t.queue.Steering)+len(t.queue.FollowUp) == 0 || stopped || run.failed || t.link.Stopped() {
			t.queue = rpc.Queue{}
			t.run = nil // before the event: from it on the next message starts a new run
			t.mu.Unlock()
			t.emit("agent_settled", object{"aborted": stopped})
			close(run.settled)
			return
		}
		t.mu.Unlock()
	}
}

// memoryLine stands above the memory in the system text. WithoutForeignMemory of rpc knows the section by its form.
var memoryLine = strings.ReplaceAll(texts.Get("tools/memory/section.txt"), "{{name}}", "the memory")

// playJob runs one job of the engine to its end.
func (t *talk) playJob(run *activeRun, content []dialect.ContentPart, memory *rpc.Memory) error {
	if t.link.Stopped() {
		return nil
	}
	t.mu.Lock()
	m, level := t.model, t.level
	if run.first != nil {
		m, run.first = *run.first, nil
	}
	// A level that is not sent is not named: no answer of a model that takes none records it. The command line puts the level
	// that was asked for into the manifest, so that the engine says when a step goes without it. The managed mode says it
	// here, once.
	person, command := t.link.(*terminal)
	asked, tell := level, false
	if m.record().Switches.NoEffort {
		level = ""
		if !command && asked != "" && asked != "off" && !t.toldEffort {
			t.toldEffort, tell = true, true
		}
	}
	run.model, run.level = m, level
	carried, err := t.conv.carried()
	system := slices.Clone(t.texts)
	if memory != nil && memory.Text != "" {
		system = append(system, "<memory>\n"+memoryLine+"\n\n"+memory.Text+"\n</memory>")
	}
	system = append(system, t.conf.SystemPrompt)
	t.system = strings.Join(slices.DeleteFunc(slices.Clone(system), func(s string) bool { return s == "" }), "\n\n")
	t.mu.Unlock()
	if tell {
		t.link.Notice("warn", "effort_left_out", leftOutText(m.alias(), asked))
	}
	if err != nil {
		return err
	}

	run.keepPictures(content)
	defs := newDefinitions(m, system...)
	tools, boxes := t.machine.tools()
	if t.servers != nil {
		tools = t.servers.Gateway(tools)
	}
	front := &gateway{ToolGateway: tools, only: t.conf.Tools}
	if t.conf.MemoryRelay {
		front.memory = t.link
	}
	catalogue, err := front.Catalogue(run.ctx, port.ManifestRef{})
	if err != nil {
		return err
	}
	t.path.setLevel(level)
	run.turnOpen, run.retries, run.withdrawn, run.pending = false, 0, false, map[string]engine.Event{}
	run.placed = nil
	var check func() bool
	if t.set.selfCheck {
		check = t.link.Stopped
	}
	near := func() []prompt.Limit { return nil }
	doc := defs.manifest(catalogue)
	if command {
		near = person.near
		if asked != "" {
			doc.Settings = &port.RunSettings{Effort: asked}
		}
	}
	j, err := t.machine.newJob(jobSpec{
		defs: defs, doc: doc, order: content, workDir: t.conf.Workspace, saver: t.set.Saver, idle: t.set.idle,
		tools: front, boxes: boxes,
		watch: func(e engine.Event) {
			if command && slices.Contains(e.LeftOut, engine.ReasoningEffort) {
				person.effortLeftOut(m.alias(), asked)
			}
			t.watch(run, m, level, e)
		},
		calls: approvals{t, run, front},
		model: t.path.around,
		check: check,
		context: func(c engine.ContextControl) engine.ContextControl {
			return &earlier{
				ContextControl: c, carried: carried, compacted: func(c *journalv1.Compacted) { t.compacted(run, c) }, near: near,
				asked:  func() bool { return t.asked(run) },
				giveUp: func(err error, try int, wait time.Duration) bool { return t.retry(run, err, try, wait) },
			}
		},
	})
	if err != nil {
		return err
	}
	t.mu.Lock()
	run.job, run.steered = j, 0
	t.mu.Unlock()
	t.handOver(run)
	_, err = j.play(run.ctx)
	t.mu.Lock()
	run.job, run.steered = nil, 0
	t.mu.Unlock()
	return err
}

// endJob closes what the job left open, and tells a failure that no answer told.
func (t *talk) endJob(run *activeRun, err error) {
	t.order.Lock()
	defer t.order.Unlock()
	if run.retries > 0 {
		t.endRetry(run, false)
	}
	if err != nil && run.withdrawn { // the tries are over: the answer that broke last has told why
		run.failed = true
	} else if err != nil && !run.failed && !t.stopping(run) {
		t.openTurn(run)
		message := answerMessage(run.model, run.level, &dialect.Block{}, t.path.used(), dialect.StopFailed, err.Error(), time.Now())
		run.withdrawn = false
		t.emit("message_start", object{"message": message})
		t.finishAnswer(run, 0, message, true)
	} else if err != nil {
		t.link.Log("warn", "the run did not end in order", map[string]any{"error": err.Error()})
	}
	if u := t.path.used(); u != (dialect.Usage{}) { // of a call whose answer never came up
		t.addUsage("answer", run.model.Provider, run.model.ID, price(u, run.model.Cost))
		t.tellUse(run.model, u)
	}
	t.closeTurn(run)
}

func (t *talk) stopping(run *activeRun) bool { return run.ctx.Err() != nil || t.link.Stopped() }

func (t *talk) openTurn(run *activeRun) {
	if !run.turnOpen {
		run.turnOpen, run.answer, run.results = true, nil, nil
		t.emit("turn_start", nil)
	}
}

func (t *talk) closeTurn(run *activeRun) {
	if !run.turnOpen {
		return // nothing came up in it: the run was stopped before the turn asked the model
	}
	run.turnOpen = false
	var answer any
	if run.answer != nil {
		answer = run.answer
	}
	t.emit("turn_end", object{"message": answer, "toolResults": orEmpty(run.results)})
	if !t.link.Stopped() {
		return
	}
	run.limited = true
	t.mu.Lock()
	j := run.job
	t.mu.Unlock()
	if j != nil {
		if err := j.stop(); err != nil {
			t.link.Log("error", "the run could not be stopped", map[string]any{"error": err.Error()})
		}
	}
}

// retry hears of a model call that failed, and ends the tries after the third one. For run and chat a try that is made again is
// counted here, because no answer comes up for it.
func (t *talk) retry(run *activeRun, err error, try int, wait time.Duration) (giveUp bool) {
	t.order.Lock()
	defer t.order.Unlock()
	run.retries, run.retryErr = try, err.Error()
	if try == 1 {
		t.openTurn(run)
		t.emit("auto_retry_start", object{
			"attempt": 1, "maxAttempts": maxTries, "delayMs": wait.Milliseconds(), "errorMessage": run.retryErr,
		})
	}
	giveUp = try >= maxTries
	// The managed mode counts answers only. An answer that began and is thrown away has its own end, which counts it.
	if _, person := t.link.(*terminal); person && !giveUp && !run.open {
		u := t.path.used()
		if u != (dialect.Usage{}) {
			t.addUsage("answer", run.model.Provider, run.model.ID, price(u, run.model.Cost))
		}
		t.tellUse(run.model, u)
	}
	return giveUp
}

// compacted writes the entry of a compaction that the engine made. It names the first message that stays; when none does, it
// names itself, as a session file wants it. The conversation before the job has the turn 0 and is always in the summary.
func (t *talk) compacted(run *activeRun, m *journalv1.Compacted) {
	t.order.Lock()
	defer t.order.Unlock()
	t.emit("compaction_start", object{"reason": "threshold"})
	changes := []object{}
	for _, c := range m.GetChanges() {
		changes = append(changes, object{"key": c.GetKey(), "tool": c.GetTool(), "target": c.GetTarget(), "state": c.GetState()})
	}
	t.mu.Lock()
	uses := t.uses
	t.uses = nil
	t.mu.Unlock()
	// What other models used comes first: the id of the compaction is the one that is next after these entries.
	writer, others := byWriter(uses)
	for _, u := range others {
		t.addUsage("compaction", u.model.Provider, u.model.ID, price(u.usage, u.model.Cost))
	}
	t.mu.Lock()
	kept := t.conv.nextID()
	t.mu.Unlock()
	if i := slices.IndexFunc(run.placed, func(p placedEntry) bool { return uint64(p.turn) > uint64(m.GetThroughTurn()) }); i >= 0 {
		kept = run.placed[i].id
	}
	result := object{
		"summary": string(facts.Summary(m)), "firstKeptEntryId": kept, "tokensBefore": 0, // the engine does not say
		"details": object{
			"plan": string(m.GetPlan()), "openPoints": m.GetOpenPoints(), "changes": changes, "files": m.GetFiles(),
		},
	}
	// The entry names the model that wrote the summary, which need not be the one of the answers before it.
	if len(writer) > 0 {
		m := writer[0].model
		result["provider"], result["model"], result["usage"] = m.Provider, m.ID, sumOf(writer)
	}
	t.add(entryCompaction, result)
	t.emit("compaction_end", object{"reason": "threshold", "result": result, "aborted": false, "willRetry": false})
}

// summed counts a call for a summary when it ends: for the caller and his limits now, for the session with the entry of the
// compaction or, when there is none, in asked.
func (t *talk) summed(m model, u dialect.Usage) {
	t.mu.Lock()
	t.uses = append(t.uses, use{m, u})
	t.mu.Unlock()
	t.tellUse(m, u)
}

// tried counts a call for a summary that told no use. Only run and chat count every try as a model call: the managed
// mode counts the answers as turns, and a call without use adds nothing to its cost.
func (t *talk) tried(m model) {
	if _, person := t.link.(*terminal); person {
		t.tellUse(m, dialect.Usage{})
	}
}

// tellUse tells the caller what a call used that brought no answer.
func (t *talk) tellUse(m model, u dialect.Usage) {
	raw, err := encode(price(u, m.Cost))
	if err != nil { // a number always has a JSON form
		t.link.Log("error", "the use of a model call was not counted", map[string]any{"error": err.Error()})
		return
	}
	t.link.Used(rpc.ModelUse{Provider: m.Provider, Model: m.ID, Usage: raw})
}

// asked writes an entry for every call that led to no compaction, and stops the job when a limit is reached.
func (t *talk) asked(run *activeRun) (halt bool) {
	t.order.Lock()
	defer t.order.Unlock()
	t.mu.Lock()
	uses, j := t.uses, run.job
	t.uses = nil
	t.mu.Unlock()
	for _, u := range uses {
		t.addUsage("compaction", u.model.Provider, u.model.ID, price(u.usage, u.model.Cost))
	}
	if !t.link.Stopped() || j == nil {
		return false
	}
	run.halted = true
	if !run.open {
		t.halt(run)
	}
	if err := j.stop(); err != nil {
		t.link.Log("error", "the run could not be stopped", map[string]any{"error": err.Error()})
	}
	return true
}

// halt ends what came up in a run that a summary brought to a limit. The engine still tells an empty answer for its stop, and
// that is no answer of a model.
func (t *talk) halt(run *activeRun) {
	if run.retries > 0 {
		t.endRetry(run, false)
	}
	t.closeTurn(run)
	run.limited = true
}

// addUsage writes down a use that no message and no compaction of the session has. So the entries add up to what the caller
// was told.
func (t *talk) addUsage(kind, provider, model string, usage any) {
	t.add(entryUsage, object{"kind": kind, "provider": provider, "model": model, "usage": usage})
}

// maxTries is how often a model call may fail in a row.
const maxTries = 3

func (t *talk) endRetry(run *activeRun, success bool) {
	end := object{"success": success, "attempt": run.retries}
	if !success {
		end["finalError"] = run.retryErr
	}
	run.retries = 0
	t.emit("auto_retry_end", end)
}

// watch turns an event of the engine into entries and events of the session.
func (t *talk) watch(run *activeRun, m model, level string, e engine.Event) {
	t.order.Lock()
	defer t.order.Unlock()
	if run.limited {
		return
	}
	if run.halted { // the open answer was refused as too long, and its end has its use
		if e.Kind == engine.EventMessageEnd && e.Block != nil && e.Block.Kind == dialect.BlockAnswer {
			t.messageEnd(run, m, level, e)
			t.halt(run)
		}
		return
	}
	switch e.Kind {
	case engine.EventRunStart, engine.EventRunEnd, engine.EventTurnStart: // a turn begins with the first thing that comes up in it
		return
	case engine.EventTurnEnd:
		if run.retries == 0 { // after the last try the failure is still to come, and it belongs to this turn (endJob)
			t.closeTurn(run)
		}
		return
	}
	t.openTurn(run)
	switch e.Kind {
	case engine.EventMessageStart:
		t.messageStart(run, m, level, e)
	case engine.EventMessageUpdate:
		if kind := updateKind(e.PartKind); kind != "" {
			t.emit("message_update", object{
				"assistantMessageEvent": object{"type": kind, "contentIndex": e.Part, "delta": string(e.Text)},
			})
		}
	case engine.EventMessageEnd:
		t.messageEnd(run, m, level, e)
	case engine.EventToolStart:
		t.emit("tool_execution_start", object{"toolCallId": e.Call, "toolName": e.Tool, "args": argumentsOf(e.Arguments)})
	case engine.EventToolUpdate:
		t.emit("tool_execution_update", object{
			"toolCallId": e.Call, "toolName": e.Tool, "args": argumentsOf(e.Arguments),
			"partialResult": object{"content": []any{object{"type": "text", "text": string(e.Text)}}, "details": object{}},
		})
	case engine.EventToolEnd:
		if r, ok := run.calls.LoadAndDelete(e.Call); ok {
			r := r.(port.ToolResult)
			t.toolEnd(run, e, r.Body, r.Content, r.Details)
			return
		}
		run.pending[e.Call] = e // the engine refused it: the text comes with the result
	}
}

func updateKind(k dialect.AnswerKind) string {
	switch k {
	case dialect.AnswerText:
		return "text_delta"
	case dialect.AnswerReasoning:
		return "thinking_delta"
	case dialect.AnswerToolCall:
		return "toolcall_delta"
	}
	return ""
}

func (t *talk) toolEnd(run *activeRun, e engine.Event, body []byte, content []dialect.ContentPart, details []byte) {
	parts, err := contentOf(body, content, run.picture)
	if err != nil {
		parts = []any{object{"type": "text", "text": err.Error()}}
	}
	t.emit("tool_execution_end", object{
		"toolCallId": e.Call, "toolName": e.Tool, "result": object{"content": parts, "details": argumentsOf(details)},
		"isError": e.Failed, "durationMs": e.Took.Milliseconds(),
	})
	t.leftOut(run.model, content) // not t.model: set_model during a run is for the next one
}

func (t *talk) messageStart(run *activeRun, m model, level string, e engine.Event) {
	if e.Block == nil || e.Block.Kind == dialect.BlockAnswer { // an answer arrives piece by piece
		// The tries of a step end with the end of an answer that counts (messageEnd): this one can break too. The empty
		// answer that holds the failure of the run says that they are over.
		if run.retries > 0 && strings.HasPrefix(e.Message, "failed-") {
			t.endRetry(run, false)
		}
		message := answerMessage(m, level, &dialect.Block{}, dialect.Usage{}, dialect.StopEnd, "", time.Now())
		run.open = true
		t.emit("message_start", object{"message": message})
		return
	}
	if e.Block.Kind == dialect.BlockSteer {
		t.takeSteered(run, string(e.Block.Text))
	}
	if e.Block.Kind == dialect.BlockResults { // the end of a call that the engine refused comes before the message with its result
		for _, r := range e.Block.Results {
			if end, ok := run.pending[r.CallID]; ok {
				delete(run.pending, r.CallID)
				t.toolEnd(run, end, r.Body, r.Content, e.Details)
			}
		}
	}
	for _, message := range t.messagesOf(run, e) {
		t.emit("message_start", object{"message": message})
	}
}

// takeSteered takes a steering message that came up in the run out of the queue.
func (t *talk) takeSteered(run *activeRun, text string) {
	t.mu.Lock()
	i := slices.Index(t.queue.Steering[:min(run.steered, len(t.queue.Steering))], text)
	if i >= 0 {
		t.queue.Steering = slices.Delete(slices.Clone(t.queue.Steering), i, i+1)
		run.steered--
	}
	t.mu.Unlock()
	if i >= 0 {
		t.tellQueue()
	}
}

// messagesOf returns the messages of a block that is no answer. A message of code is not one of the session's messages: it
// becomes an entry when it ends.
func (t *talk) messagesOf(run *activeRun, e engine.Event) (out []object) {
	switch e.Block.Kind {
	case dialect.BlockOrder, dialect.BlockSteer: // the prompt of the job, and what came while it ran
		message, err := userMessage(e.Block, run.picture, time.Now())
		if err != nil {
			t.link.Log("error", "a message has no form in the session", map[string]any{"error": err.Error()})
			return nil
		}
		out = append(out, message)
	case dialect.BlockResults:
		for _, r := range e.Block.Results {
			message, err := resultMessage(r, e.Details, run.picture, time.Now())
			if err != nil { // a call always has a result
				r.Content, r.Body, r.Failed = nil, []byte(err.Error()), true
				message, _ = resultMessage(r, e.Details, nil, time.Now())
			}
			out = append(out, message)
		}
	}
	return out
}

func (t *talk) messageEnd(run *activeRun, m model, level string, e engine.Event) {
	if e.Block == nil {
		return
	}
	switch e.Block.Kind {
	case dialect.BlockAnswer:
		message := answerMessage(m, level, e.Block, t.path.used(), stopOf(e), e.Err, time.Now())
		// A stopped answer without a word and one that is asked for anew are not part of the conversation.
		empty := len(message["content"].([]any)) == 0
		keep := e.Stop != dialect.StopWindow && (!empty || e.Err != "")
		run.withdrawn = e.Stop == dialect.StopWindow && e.Err != ""
		if person, ok := t.link.(*terminal); ok && run.withdrawn {
			person.withdraw()
		}
		if run.retries > 0 && !run.withdrawn {
			if e.Err != "" {
				run.retryErr = e.Err
			}
			t.endRetry(run, e.Err == "")
		}
		t.finishAnswer(run, e.Turn, message, keep)
		return
	case dialect.BlockOrder, dialect.BlockSteer, dialect.BlockResults:
	default:
		if text := string(e.Block.Text); text != "" {
			t.add("custom_message", object{"customType": "fingers.notice", "content": text, "display": true})
		}
		return
	}
	for _, message := range t.messagesOf(run, e) {
		run.placed = append(run.placed, placedEntry{e.Turn, t.add(entryMessage, object{"message": message})})
		run.made = append(run.made, message)
		if message["role"] == "toolResult" {
			run.results = append(run.results, message)
		}
		t.emit("message_end", object{"message": message})
	}
}

func stopOf(e engine.Event) dialect.StopReason {
	if e.Err != "" {
		return dialect.StopFailed
	}
	return e.Stop
}

func (t *talk) finishAnswer(run *activeRun, turn core.Turn, message object, keep bool) {
	if keep {
		run.placed = append(run.placed, placedEntry{turn, t.add(entryMessage, object{"message": message})})
		run.made = append(run.made, message)
	} else if u := message["usage"].(object); u["totalTokens"].(uint64) > 0 {
		t.addUsage("answer", message["provider"].(string), message["model"].(string), u)
	}
	run.answer, run.open = message, false
	// A withdrawn answer is no failure of the run: it is asked again. When the run ends behind it, endJob says so.
	run.failed = run.failed || !run.withdrawn && message["stopReason"] == "error"
	t.emit("message_end", object{"message": message})
}

// orEmpty returns a list that is written as [] when it is empty.
func orEmpty(list []object) []object {
	if list == nil {
		return []object{}
	}
	return list
}

func textContent(text string) []dialect.ContentPart {
	return []dialect.ContentPart{{Kind: dialect.ContentText, Text: []byte(text)}}
}

// contentFrom reads a message of the caller.
func contentFrom(m rpc.Message) ([]dialect.ContentPart, error) {
	parts := textContent(m.Text)
	for _, image := range m.Images {
		data, err := base64.StdEncoding.DecodeString(image.Data)
		if err != nil {
			return nil, errors.New("a picture is not base64")
		}
		parts = append(parts, dialect.ContentPart{Kind: dialect.ContentImage, Image: dialect.ImageRef{
			MediaType: image.Type, Size: uint64(len(data)), Hash: sha256.Sum256(data), Data: data,
		}})
	}
	return parts, nil
}

// approvals asks the door before every call. No call of the model, of the engine or of a tool goes round it.
type approvals struct {
	t     *talk
	run   *activeRun
	tools *gateway
}

// Before implements engine.CallHook.
func (a approvals) Before(ctx context.Context, _ engine.Run, p toolcall.Planned) (*engine.Refusal, error) {
	// The question ends with the run too: an abort does not wait for a person.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(a.run.ctx, cancel)()
	call := rpc.ToolCall{ID: p.Call.ProviderID, Name: p.Call.Tool, Args: p.Call.Arguments}
	d := a.t.link.Check(ctx, call)
	if d.Approval != nil {
		a.t.add(entryCustom, object{"customType": rpc.ApprovalEntry, "data": d.Approval})
	}
	if d.Refused != "" {
		a.run.calls.Store(call.ID, port.ToolResult{Status: port.ToolError, Body: []byte(d.Refused)})
		return &engine.Refusal{Text: d.Refused}, nil
	}
	if bytes.Equal(d.Args, call.Args) {
		if d.Approval == nil {
			return nil, nil // nobody read it, so a text that the engine repairs runs too
		}
		// A person said yes to this text. Without a canonical form it may have said something else to them than to the engine,
		// for example when a member is there twice, so the call does not run (DV-70).
		_, err := core.CanonicalJSON(call.Args)
		return nil, err
	}
	// The door may write the same arguments in another order. What the engine made of them is not compared: it repairs and
	// converts, and a call that nobody changed runs with its plan.
	changed, err := core.CanonicalJSON(d.Args)
	if err != nil {
		return nil, err // it becomes the result, and the call does not run
	}
	if given, err := core.CanonicalJSON(call.Args); err != nil || !bytes.Equal(changed, given) {
		a.tools.edit(p.Key, changed)
	}
	return nil, nil
}

// After implements engine.CallHook. It keeps the result for the event that follows. It changes one thing: a key of this program
// that a command found, for example in the environment, goes out of the result here, before the model, an event or the
// session file can have it.
func (a approvals) After(_ context.Context, _ engine.Run, p toolcall.Planned, r port.ToolResult) (port.ToolResult, error) {
	if hide := a.t.hide; hide != nil {
		r.Body, r.Details = hide(r.Body), hide(r.Details)
		r.Content = slices.Clone(r.Content)
		for i := range r.Content {
			r.Content[i].Text = hide(r.Content[i].Text)
		}
	}
	a.run.keepPictures(r.Content)
	a.run.calls.Store(p.Call.ProviderID, r)
	return r, nil
}
