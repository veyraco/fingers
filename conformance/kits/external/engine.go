package external

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/veyraco/fingers/core"
	enginev1 "github.com/veyraco/fingers/gen/veyra/fingers/engine/v1"
	"github.com/veyraco/fingers/port"
)

const (
	look   = 100 * time.Millisecond // how often the kit looks whether something has happened
	grace  = time.Second            // for so long a request may be under way that was sent before the loop knew better
	thinks = 200 * time.Millisecond // how long the model takes for a turn

	longest = 60 // no script of the kit has so many turns
)

var (
	errNoAnswer = errors.New("external: the kit gives no answer")
	errRequest  = errors.New("external: the request cannot be used")
	errNoModel  = errors.New("external: the model does not answer this loop")
)

// The words by which the kit finds again what it said. No word is a part of another one.
const systemWord = "kit-system-end"

func promptWord(n int) string    { return fmt.Sprintf("kit-prompt-%03d-end", n) }
func saidWord(step int) string   { return fmt.Sprintf("kit-said-%03d-end", step) }
func resultWord(n int) string    { return fmt.Sprintf("kit-result-%03d-end", n) }
func askWord(step, n int) string { return fmt.Sprintf("kit-ask-%03d-%d-end", step, n) }

// ref names a run.
type ref struct {
	org core.OrgID
	run core.RunID
}

// desk is the engine and the model that the kit plays towards the worker. Any number of tasks may call it. The lock guards
// everything below it, the runs and what is in them too; nobody waits while holding it.
type desk struct {
	rt core.Runtime

	mu     sync.Mutex
	runs   map[ref]*run
	strays []string // what came for a run that the kit never made
}

var (
	_ Engine = (*desk)(nil)
	_ Model  = (*desk)(nil)
)

// run is one run as the engine knows it: its journal, in short. Like the engine it serves only the last start.
type run struct {
	d     *desk
	rc    port.RunContext
	tools []port.ToolDef
	// script has the number of calls in each turn of the model. A turn with none is the last one of a loop, and every turn
	// behind the script has none.
	script []int
	turns  uint32 // what a start gives the loop as MaxTurns

	policy  func(*request) deed // what the case does with a request; nil answers each one well
	mayLose bool                // the worker was made to lose a batch
	closed  bool                // the case is over

	last    string // the last start
	loops   map[string]*seen
	calls   map[string]*call // by external_call_id
	order   []*call          // the same, as they came
	stored  uint64           // the last batch
	entries [][]byte
	n       int // counts what happens, so that two things have an order when the clock shows none
	wrongs  []string
}

// seen is what the kit saw of one loop.
type seen struct {
	in     port.ExternalStart
	holds  []*call     // the calls whose results the session had when the loop started, as the batches say
	first  int         // the turn that the model was asked for first
	step   int         // and the one it was asked for last
	asked  map[int]int // how often it was asked for each
	got    int         // when the loop got something last: a turn or a result
	gotAt  time.Duration
	came   int  // requests and questions
	stop   bool // an answer said stop
	halts  bool // Stop was called
	halted bool // and has returned
	halt   time.Duration

	batches  int                 // how many came
	busy     []uint64            // the numbers of those that have no answer
	sent     map[uint64][][]byte // the entries of each, the first time
	had      map[uint64][]*call  // the calls of the loop that had their result by then
	nth      map[uint64]int
	mirrored int    // when the last batch came that counts
	refused  uint64 // the batch that the kit did not store, or the one that it misses in front of a gap
	lost     bool   // a batch was lost, and none was stored since
	saidLost bool

	end   *enginev1.EndExternalLoopRequest // the first report
	endAt time.Duration
	ends  int
	ended bool // the worker got the answer

	// gone says why nothing may come from the loop any more, and rule which rule says so.
	gone   string
	rule   int
	goneAt time.Duration
}

// call is one tool call of a run.
type call struct {
	id, start string
	step, n   int // its place in the script; zero when the model never asked for it
	tool      string
	arguments []byte
	word      string // stands in its result
	came      int
	waits     int // requests without an answer
	stop      bool
	given     bool // the worker got the result
	gave      time.Duration
	covered   bool   // the stored batches say that the session holds the result
	by        uint64 // the first one that says so
}

type kind uint8

const (
	aCall kind = iota + 1
	aBatch
	anEnd
)

// request is what a case decides about.
type request struct {
	kind  kind
	loop  *seen
	call  *call                          // of a call
	batch *enginev1.MirrorSessionRequest // of a batch
	nth   int                            // how often the same request came, from 1
}

// deed is what the engine of the kit does with a request. The zero value answers it at once and well.
type deed struct {
	hold  time.Duration // the answer comes after so long
	until func() bool   // and not before this, which is asked under the lock
	err   error         // comes in the place of the answer
	kept  bool          // with err: the request was carried out, and only its answer got lost
	stop  bool          // the call does not run, and its answer says stop
	lose  bool          // the batch is not stored, and the answer says so
	gap   bool          // the batch before this one is gone, so this one comes behind a gap
}

// wrong notes a broken rule. The same text is noted once.
func (r *run) wrong(rule int, format string, args ...any) {
	text := fmt.Sprintf("(rule %d) ", rule) + fmt.Sprintf(format, args...)
	if !slices.Contains(r.wrongs, text) {
		r.wrongs = append(r.wrongs, text)
	}
}

// over notes that nothing may come from a loop any more. The first reason counts.
func (r *run) over(s *seen, rule int, why string) {
	if s.gone == "" {
		s.gone, s.rule, s.goneAt = why, rule, r.d.rt.Steady()
	}
}

// find returns the run of a request.
func (d *desk) find(what string, org, id []byte) *run {
	var at ref
	if copy(at.org[:], org) == len(at.org) && copy(at.run[:], id) == len(at.run) && len(org) == len(at.org) && len(id) == len(at.run) {
		if r := d.runs[at]; r != nil {
			return r
		}
	}
	if text := fmt.Sprintf("(rule 1) %s names the run %x of %x, which does not exist", what, id, org); !slices.Contains(d.strays, text) {
		d.strays = append(d.strays, text)
	}
	return nil
}

// comes checks what holds for everything that comes from a loop. It returns nil when the kit never sent the start.
func (r *run) comes(what, start string) *seen {
	s := r.loops[start]
	if s == nil {
		r.wrong(1, "%s names the start %q, and the run has no such start", what, start)
		return nil
	}
	s.came++
	if s.gone != "" && r.d.rt.Steady()-s.goneAt > grace {
		r.wrong(s.rule, "%s comes from the loop %s %s", what, start, s.gone)
	}
	return s
}

// afterStop notes what a loop does although Stop has ended it. Its last batch and its report may still come.
func (r *run) afterStop(s *seen, rule int, what string) {
	if s.halted && r.d.rt.Steady()-s.halt > grace {
		r.wrong(rule, "%s comes from the loop %s after Stop has ended it", what, s.in.ID)
	}
}

func (r *run) decide(q *request) deed {
	if r.policy == nil {
		return deed{}
	}
	return r.policy(q)
}

// wait holds a request back as a deed says. It gives the lock away meanwhile. An error says that the caller has given up.
func (r *run) wait(ctx context.Context, o deed) error {
	from := r.d.rt.Steady()
	for !r.closed {
		if err := ctx.Err(); err != nil {
			return err
		}
		if r.d.rt.Steady()-from >= o.hold && (o.until == nil || o.until()) {
			return nil
		}
		r.d.pause()
	}
	return nil
}

// pause waits a moment without the lock. It takes it again also when the simulator ends the task.
func (d *desk) pause() {
	d.mu.Unlock()
	defer d.mu.Lock()
	d.rt.Sleep(look)
}

// served reports whether requests of the loop are answered: those of the last start, until the case is over.
func (r *run) served(s *seen) bool { return !r.closed && s.in.ID == r.last }

// refuse returns the error that a deed gives instead of an answer.
func (r *run) refuse(s *seen, err error) error {
	if errors.Is(err, port.ErrOldStart) {
		r.over(s, 3, "after it was told that its start is over")
	}
	return err
}

// ExternalToolCall implements Engine.
func (d *desk) ExternalToolCall(ctx context.Context, in *enginev1.ExternalToolCallRequest) (*enginev1.ExternalToolCallResponse, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	r := d.find("a tool call", in.GetOrganizationId(), in.GetRunId())
	if r == nil {
		return nil, ErrNoLoop
	}
	s := r.comes("a tool call", in.GetStartId())
	if s == nil || !r.served(s) {
		return nil, port.ErrOldStart
	}
	r.afterStop(s, 2, "a tool call")
	c := r.callOf(s, in)
	if c == nil {
		return nil, errRequest
	}
	c.waits++
	o := r.decide(&request{kind: aCall, loop: s, call: c, nth: c.came})
	err := r.wait(ctx, o)
	c.waits--
	switch {
	case err != nil:
		return nil, err
	case !r.served(s):
		return nil, port.ErrOldStart
	case o.err != nil:
		return nil, r.refuse(s, o.err)
	}
	r.n++
	s.got, s.gotAt = r.n, d.rt.Steady()
	s.stop = s.stop || o.stop
	if !c.given {
		c.given, c.stop, c.gave = true, o.stop, s.gotAt
	}
	out := &enginev1.ExternalToolCallResponse{
		Status: enginev1.ToolStatus_TOOL_STATUS_OK, Result: []byte("The result is " + c.word), Label: enginev1.TrustLabel_TRUST_LABEL_INSIDE,
		Stop: o.stop,
	}
	if c.stop {
		out.Status, out.Result = enginev1.ToolStatus_TOOL_STATUS_ERROR, []byte("The call did not run: "+c.word)
	}
	return out, nil
}

// callOf finds the call that a request is about, and checks its id.
func (r *run) callOf(s *seen, in *enginev1.ExternalToolCallRequest) *call {
	id := in.GetExternalCallId()
	if origin := in.GetOrigin(); origin != enginev1.CallOrigin_CALL_ORIGIN_SDK_LOOP {
		r.wrong(1, "the origin of a tool call is %s", origin)
	}
	if id == "" {
		r.wrong(1, "a tool call has no id")
		return nil
	}
	arguments, err := core.CanonicalJSON(in.GetArguments())
	if err != nil {
		r.wrong(1, "the arguments of the call %q are not JSON: %v", id, err)
		return nil
	}
	c := r.calls[id]
	switch {
	case c == nil:
		c = &call{id: id, start: s.in.ID, tool: in.GetTool(), arguments: arguments}
		c.step, c.n = r.place(c)
		r.newCall(s, c)
		r.calls[id], r.order = c, append(r.order, c)
		c.word = resultWord(len(r.order))
	case c.start != s.in.ID:
		r.wrong(1, "the call id %q comes from the loop %s and from the loop %s", id, c.start, s.in.ID)
	case c.tool != in.GetTool() || !bytes.Equal(c.arguments, arguments):
		r.wrong(1, "two calls of the loop %s have the id %q", s.in.ID, id)
	}
	c.came++
	return c
}

// newCall checks a call that comes for the first time.
func (r *run) newCall(s *seen, c *call) {
	if c.step == 0 {
		r.wrong(8, "the loop calls %s with %s, and the model did not ask for that", c.tool, c.arguments)
		return
	}
	if slices.ContainsFunc(r.order, func(o *call) bool { return o.start == c.start && o.step == c.step && o.n == c.n }) {
		r.wrong(2, "call %d of turn %d comes again under another id", c.n, c.step)
	}
	if s.stop {
		r.wrong(6, "a new call comes from the loop %s after an answer said stop", s.in.ID)
	}
	if turn := c.step - s.first + 1; turn > int(s.in.MaxTurns) {
		r.wrong(7, "a call comes from turn %d of a loop that has %d turns", turn, s.in.MaxTurns)
	}
}

// place returns the place of a call in the script, or zeros.
func (r *run) place(c *call) (step, n int) {
	for step := range r.script {
		for i, m := range r.turn(step + 1).Calls {
			if m.Tool == c.tool && bytes.Equal(m.Arguments, c.arguments) {
				return step + 1, i + 1
			}
		}
	}
	return 0, 0
}

// MirrorSession implements Engine.
func (d *desk) MirrorSession(ctx context.Context, in *enginev1.MirrorSessionRequest) (*enginev1.MirrorSessionResponse, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	r := d.find("a batch", in.GetOrganizationId(), in.GetRunId())
	if r == nil {
		return nil, ErrNoLoop
	}
	s := r.comes("a batch", in.GetStartId())
	if s == nil || !r.served(s) {
		return nil, port.ErrOldStart
	}
	r.n++
	at, number := r.n, in.GetSequence()
	r.checkBatch(s, in)
	holds, leaves := r.covers(s, in)
	s.batches++
	s.nth[number]++
	s.busy = append(s.busy, number)
	o := r.decide(&request{kind: aBatch, loop: s, batch: in, nth: s.nth[number]})
	err := r.wait(ctx, o)
	s.busy = slices.Delete(s.busy, slices.Index(s.busy, number), slices.Index(s.busy, number)+1)
	switch {
	case err != nil:
		return nil, err
	case !r.served(s):
		return nil, port.ErrOldStart
	case o.err != nil && !o.kept:
		return nil, r.refuse(s, o.err)
	}
	if o.gap && r.stored > 0 && number == r.stored+1 {
		r.forget(s)
	}
	switch gap := number > r.stored+1; {
	case o.lose || in.GetDroppedBefore() || gap: // the answer is lower than the number of the batch, and no error
		s.lost, s.mirrored = true, at
		if o.lose || gap {
			s.refused = r.stored + 1
		}
	case number == r.stored+1:
		r.stored, r.entries = number, append(r.entries, in.GetEntries()...)
		s.lost, s.refused, s.mirrored = false, 0, at
		for _, c := range holds {
			if !c.covered {
				c.covered, c.by = true, number
			}
		}
		for _, c := range leaves {
			c.covered = false
		}
	}
	if o.err != nil {
		return nil, r.refuse(s, o.err)
	}
	return &enginev1.MirrorSessionResponse{AcceptedSequence: r.stored}, nil
}

// forget takes the last stored batch, which the loop s sent, out of the journal again.
func (r *run) forget(s *seen) {
	for _, c := range r.order {
		if c.covered && c.by == r.stored {
			c.covered = false
		}
	}
	r.entries = r.entries[:len(r.entries)-len(s.sent[r.stored])]
	r.stored--
}

// checkBatch checks a batch when it comes.
func (r *run) checkBatch(s *seen, in *enginev1.MirrorSessionRequest) {
	number, entries := in.GetSequence(), in.GetEntries()
	before, again := s.sent[number]
	same := again && slices.EqualFunc(before, entries, bytes.Equal)
	if !again {
		s.sent[number] = entries
		s.had[number] = r.answered(s)
	}
	if slices.ContainsFunc(s.busy, func(other uint64) bool { return other != number || !same }) {
		r.wrong(4, "batch %d comes before the one in front of it has its answer", number)
	}
	dropped := in.GetDroppedBefore()
	switch {
	case number == 0:
		r.wrong(4, "a batch has no number")
	case dropped && !s.lost && !r.mayLose:
		r.wrong(5, "batch %d says that one before it was lost, and none was", number)
	case dropped:
	case s.lost && (number != s.refused || !same):
		r.wrong(5, "batch %d does not say that one before it was lost", number)
	case again && !same:
		r.wrong(2, "batch %d comes again with other entries", number)
	case number <= r.stored && !again:
		r.wrong(4, "batch %d of the loop %s has the number of one that is stored already", number, s.in.ID)
	case number > r.stored+1 && len(s.busy) == 0:
		r.wrong(4, "batch %d comes, and %d is the last one that was stored", number, r.stored)
	}
	s.saidLost = s.saidLost || dropped
	if number <= r.stored {
		return
	}
	for _, c := range r.order {
		if c.start == s.in.ID && !c.given && !slices.Contains(in.GetOpenCallIds(), c.id) {
			r.wrong(4, "a batch comes while the call %q has no result, and does not name it", c.id)
		}
	}
	if !same {
		return
	}
	for _, c := range r.answered(s) {
		if !slices.Contains(s.had[number], c) && !slices.Contains(in.GetOpenCallIds(), c.id) {
			r.wrong(4, "batch %d comes again and does not name the call %q, whose result came after it was sent first", number, c.id)
		}
	}
}

// answered returns the calls of the loop that have their result.
func (r *run) answered(s *seen) []*call {
	var out []*call
	for _, c := range r.order {
		if c.start == s.in.ID && c.given {
			out = append(out, c)
		}
	}
	return out
}

// covers returns the calls of the loop whose results a batch says to hold, and those that it leaves out. What the loop gets
// after the batch was sent is not in it.
func (r *run) covers(s *seen, in *enginev1.MirrorSessionRequest) (holds, leaves []*call) {
	for _, c := range r.order {
		switch {
		case c.start != s.in.ID:
		case c.given && !slices.Contains(in.GetOpenCallIds(), c.id):
			holds = append(holds, c)
		default:
			leaves = append(leaves, c)
		}
	}
	return holds, leaves
}

// EndExternalLoop implements Engine.
func (d *desk) EndExternalLoop(ctx context.Context, in *enginev1.EndExternalLoopRequest) (*enginev1.EndExternalLoopResponse, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	r := d.find("the report of an end", in.GetOrganizationId(), in.GetRunId())
	if r == nil {
		return nil, ErrNoLoop
	}
	s := r.comes("the report of an end", in.GetStartId())
	if s == nil || !r.served(s) {
		return nil, port.ErrOldStart
	}
	s.ends++
	switch {
	case s.end == nil:
		s.end, s.endAt = in, d.rt.Steady()
		r.checkEnd(s, in)
	case s.end.GetOutcome() != in.GetOutcome() || s.end.GetFinalText() != in.GetFinalText():
		r.wrong(2, "the loop %s reports its end again, and says something else", in.GetStartId())
	}
	o := r.decide(&request{kind: anEnd, loop: s, nth: s.ends})
	switch err := r.wait(ctx, o); {
	case err != nil:
		return nil, err
	case !r.served(s):
		return nil, port.ErrOldStart
	case o.err != nil:
		return nil, r.refuse(s, o.err)
	}
	s.ended = true
	r.over(s, 7, "after its end was acknowledged")
	return &enginev1.EndExternalLoopResponse{}, nil
}

// checkEnd checks the first report of an end. A loop that failed, was ended by Stop or lost a batch may have nothing more to
// mirror.
func (r *run) checkEnd(s *seen, in *enginev1.EndExternalLoopRequest) {
	outcome := in.GetOutcome()
	if outcome < enginev1.ExternalOutcome_EXTERNAL_OUTCOME_FINISHED || outcome > enginev1.ExternalOutcome_EXTERNAL_OUTCOME_FAILED {
		r.wrong(6, "the loop %s reports its end with the outcome %d", s.in.ID, outcome)
	}
	if s.halts || outcome == enginev1.ExternalOutcome_EXTERNAL_OUTCOME_FAILED {
		return
	}
	for _, c := range r.order {
		if c.start == s.in.ID && !c.given { // also when the worker gave the request up
			r.wrong(6, "the loop %s reports its end, and its call %q never got its answer", s.in.ID, c.id)
		}
	}
	if len(s.busy) > 0 {
		r.wrong(6, "the loop %s reports its end while a batch waits for the answer", s.in.ID)
	}
	if s.lost || r.mayLose {
		return
	}
	if s.mirrored < s.got {
		r.wrong(6, "the loop %s reports its end, and no batch came after the last thing that it got", s.in.ID)
	}
	for _, c := range r.order {
		if outcome == enginev1.ExternalOutcome_EXTERNAL_OUTCOME_FINISHED && c.start == s.in.ID && c.given && !c.covered {
			r.wrong(6, "the loop %s is finished, and no batch holds the result of its call %q", s.in.ID, c.id)
		}
	}
}

// Answer implements Model. The turn follows from what the model is shown: it is the one behind the last turn of the session.
func (d *desk) Answer(ctx context.Context, in Ask) (Turn, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	const what = "a question to the model"
	r := d.find(what, in.Org[:], in.Run[:])
	if r == nil {
		return Turn{}, errNoModel
	}
	s := r.comes(what, in.Start)
	if s == nil || !r.served(s) {
		return Turn{}, errNoModel
	}
	r.afterStop(s, 7, what)
	step := longest
	for step > 1 && !in.shows(saidWord(step-1)) {
		step--
	}
	r.checkAsk(s, in, step)
	if s.first == 0 {
		s.first = step
	}
	s.step = step
	s.asked[step]++
	if err := r.wait(ctx, deed{hold: thinks}); err != nil {
		return Turn{}, err
	}
	if !r.served(s) {
		return Turn{}, errNoModel
	}
	r.n++
	if !s.stop { // a loop that was told to stop does nothing with the turn
		s.got, s.gotAt = r.n, d.rt.Steady()
	}
	return r.turn(step), nil
}

func (a Ask) shows(word string) bool { return bytes.Contains(a.Shown, []byte(word)) }

// checkAsk checks what the model is asked for, with what, and what it is shown.
func (r *run) checkAsk(s *seen, in Ask, step int) {
	if want := s.in.Conn.Model; in.Model != want {
		r.wrong(7, "the loop asks the model %q, and was started with %q", in.Model, want)
	}
	have, want := slices.Sorted(slices.Values(in.Tools)), []string(nil)
	for _, t := range s.in.Tools {
		want = append(want, t.Name)
	}
	slices.Sort(want)
	if !slices.Equal(have, want) {
		r.wrong(8, "the model is offered the tools %q, and the loop was started with %q", have, want)
	}
	if !in.shows(systemWord) || !bytes.Contains(in.Shown, s.in.Prompt) {
		r.wrong(7, "the model is not shown the system prompt and the prompt of the start %s", s.in.ID)
	}
	for _, c := range s.holds {
		if !in.shows(c.word) {
			r.wrong(4, "the batches say that the session holds the result of the call %q, and the next loop does not show it to the model", c.id)
		}
	}
	if s.stop {
		return
	}
	results := 0
	for _, c := range r.order {
		if c.start != s.in.ID || !c.given || c.step >= step {
			continue
		}
		if c.step == step-1 {
			results++
		}
		if !in.shows(c.word) {
			r.wrong(2, "the model is not shown the result of the call %q", c.id)
		}
	}
	if calls := len(r.turn(step - 1).Calls); s.asked[step-1] > 0 && results < calls {
		r.wrong(2, "the model is asked for turn %d, and %d of the %d calls before it have a result", step, results, calls)
	}
}

// turn returns a turn of the model; they are counted from 1.
func (r *run) turn(step int) Turn {
	t := Turn{Text: "I go on. " + saidWord(step)}
	if step < 1 || step > len(r.script) {
		return t
	}
	for n := 1; n <= r.script[step-1]; n++ {
		t.Calls = append(t.Calls, ModelCall{
			ID: fmt.Sprintf("call-%03d-%d", step, n), Tool: r.tools[(n-1)%len(r.tools)].Name,
			Arguments: fmt.Appendf(nil, `{"target":%q}`, askWord(step, n)),
		})
	}
	return t
}

// start returns what the engine would start a loop of the run with now.
func (r *run) start(id string, conn port.ConnectionRef) port.ExternalStart {
	return port.ExternalStart{
		ID: id, Conn: conn, System: []byte("You look after the records of a garden. " + systemWord),
		Prompt: []byte(promptWord(len(r.loops) + 1)), Tools: slices.Clone(r.tools), MaxTurns: r.turns,
		Resume: slices.Clone(r.entries), Sequence: r.stored,
	}
}

// expect notes a start before the worker hears of it.
func (r *run) expect(in port.ExternalStart) *seen {
	s := &seen{in: in, asked: map[int]int{}, sent: map[uint64][][]byte{}, had: map[uint64][]*call{}, nth: map[uint64]int{}}
	for _, c := range r.order {
		if c.covered {
			s.holds = append(s.holds, c)
		}
	}
	r.loops[in.ID] = s
	return s
}
