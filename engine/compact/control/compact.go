package control

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/engine/compact"
	"github.com/veyraco/fingers/engine/compact/facts"
	"github.com/veyraco/fingers/engine/compact/policy"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

const (
	readBuffer = 32 << 10
	// maxSummary is the longest answer to a summary call, in bytes. A longer one is no summary.
	maxSummary = 256 << 10
)

var (
	errBroken = errors.New("control: the stream of the summary broke")
	errLong   = errors.New("control: the summary is too long")
	// errOver marks an error of the journal: the engine parks or ends the run when the hook returns.
	errOver = errors.New("control: the run cannot go on here")
)

// look reads the conversation, because it may have become too large: old results become notes, and when that is not enough
// the older turns become a summary. A compaction that fails is no failure of the run: the request still fits the window,
// and the next try comes when the context has grown. Only an error of the run's own model that a person has to put right comes
// back from here: the next step would meet it too, and the engine parks the run for it (WD44). moved says that the run has just
// left another model.
func (c *Control) look(ctx context.Context, r engine.ContextRun, s *state, moved bool) error {
	s.calls = nil // those of a compaction that failed before are not of the one that may be made now
	h, err := r.History()
	if err != nil {
		return err
	}
	asked := s.atMost(r) // before the notes: the size of the request as the provider has it in its cache
	noted, _ := s.apply(h)
	rebuild := noted && !s.has(r)
	infos := s.infos(h)
	used := s.size(r, h, infos)
	if freed := s.prune(h, infos, used); freed > 0 {
		s.apply(h)
		c.observe(r, Report{Action: Pruned, Before: used, After: used - freed, Conn: s.conn})
		rebuild, used = true, used-freed
	}
	s.next = max(min(used+s.threshold/lookAgain, s.threshold), s.from)
	if used > s.threshold {
		s.next = used + s.threshold/lookAgain
		if !h.Fresh {
			touched, err := c.compact(ctx, r, s, h, infos, sizes{asked: asked, used: used, moved: moved})
			if err == nil || halted(err) || errors.Is(err, errOver) || forAPerson(err) {
				return err
			}
			rebuild = rebuild || touched
		}
	}
	if rebuild {
		return r.Rebuild(h.Blocks)
	}
	return nil
}

// force makes a compaction that the run cannot go on without. moved says that the run has just left another model for it.
func (c *Control) force(ctx context.Context, r engine.ContextRun, moved bool) error {
	s := c.state(r)
	h, err := r.History()
	if err != nil {
		return fmt.Errorf("%w: %w", errOver, err)
	}
	if h.Fresh {
		return errFresh
	}
	s.apply(h)
	infos := s.infos(h)
	used := s.tokens(h.Fixed) + policy.ContextTokens(infos, nil)
	_, err = c.compact(ctx, r, s, h, infos, sizes{used: used, forced: true, moved: moved})
	return err
}

// sizes says why a compaction is made: how large the request is that the provider has seen, how large the context is, and
// whether it was too long. moved says that the model before this one did not answer.
type sizes struct {
	asked, used int
	forced      bool
	moved       bool
}

// compact makes one compaction. touched says that the pieces of the run hold the question for the summary, so they have to be
// made anew also after an error.
func (c *Control) compact(
	ctx context.Context, r engine.ContextRun, s *state, h engine.History, infos []compact.PieceInfo, size sizes,
) (touched bool, err error) {
	report := Report{Action: Compacted, Forced: size.forced, Before: size.used, Conn: s.conn}
	began := c.d.RT.Steady()
	touched, err = c.replace(ctx, r, s, h, infos, size, &report)
	if err != nil {
		report.Action, report.Err, report.After = Failed, err, size.used
	}
	report.Took = c.d.RT.Steady() - began
	c.observe(r, report)
	return touched, err
}

// replace asks for the summary, writes the entry with the facts, and builds the request from the journal again.
func (c *Control) replace(
	ctx context.Context, r engine.ContextRun, s *state, h engine.History, infos []compact.PieceInfo, size sizes, report *Report,
) (touched bool, err error) {
	start, turn, kept, err := cutOf(infos, h.Turns, policy.KeepTokens(s.threshold))
	if err != nil {
		return false, err
	}
	m := &journalv1.Compacted{ThroughTurn: uint32(h.Turns[kept-1]), OpenPoints: openPoints(h)}
	if m.Plan, report.PlanErr = c.plan(ctx, r); report.PlanErr != nil {
		m.Plan = nil
	}
	if err := c.changes(r, m); err != nil {
		return false, err
	}
	m.Files = facts.JoinFiles(policy.TouchedFiles(facts.SplitFiles(h.Compacted.GetFiles()), h.Blocks[start:kept]))

	in := policy.SummaryInput{History: h.Blocks[start:turn], Turn: h.Blocks[turn:kept], Previous: string(h.Compacted.GetSummary())}
	summary, touched, err := c.summarize(ctx, r, s, in, size, report)
	if err != nil {
		return touched, err
	}
	m.Summary = []byte(summary)
	if err := r.Ready(0); err != nil {
		return touched, err
	}
	m.Calls = c.state(r).calls
	switch err := r.Compacted(m); {
	case errors.Is(err, journal.ErrTooLarge):
		return touched, err
	case err != nil:
		return touched, fmt.Errorf("%w: %w", errOver, err)
	}
	c.state(r).calls = nil

	report.After = s.tokens(h.Fixed) + policy.ContextTokens(infos[kept:], nil) + s.counter.Count(s.name, facts.Block(m))
	for _, info := range infos[:kept] {
		if info.Kind == dialect.BlockOrder { // it stays in front of the summary
			report.After += info.Tokens
		}
	}
	if !size.moved { // else the run would go back to a provider that is away
		c.home(ctx, r, report.After)
	}
	if h, err = r.History(); err != nil {
		return touched, fmt.Errorf("%w: %w", errOver, err)
	}
	s = c.state(r)
	_, omitted := s.apply(h)
	if err := r.Rebuild(h.Blocks); err != nil {
		return touched, fmt.Errorf("%w: %w", errOver, err)
	}
	c.leftOut(r, s, omitted)
	s.saver.ContextRebuilt()
	s.sent(r)
	s.next = s.from
	if report.After > s.threshold {
		s.next = report.After + s.threshold/lookAgain
	}
	return touched, nil
}

// cutOf says what a summary stands for: the pieces from start to kept. Those from turn on are the beginning of a turn whose end
// stays. turns has the turn of each piece.
//
// Turn 0 is what was said before the job. A cut inside of it takes all of it, or a conversation of many short messages could
// never be made shorter. What the job itself said stays, and without a word of the job there is no cut.
func cutOf(infos []compact.PieceInfo, turns []core.Turn, keep int) (start, turn, kept int, err error) {
	cut := policy.PlanCut(infos, keep)
	kept = cut.Kept
	for kept > 0 && kept < len(turns) && turns[kept-1] == turns[kept] {
		kept-- // the journal can only name a whole turn
	}
	turn = min(cut.Turn, kept)
	if kept <= cut.Start && cut.Kept < len(turns) && turns[cut.Kept] == 0 {
		for kept = cut.Kept; kept < len(turns) && turns[kept] == 0; {
			kept++
		}
		turn = kept
	}
	if kept <= cut.Start || kept == len(turns) && turns[kept-1] == 0 {
		return 0, 0, 0, errCut
	}
	return cut.Start, turn, kept, nil
}

// openPoints returns what the last check of the result found missing, as the run was told it (engine/proof_missing.txt). The
// newest such notice counts. When a compaction has taken it into its summary, the entry of that one has the points. Before the
// first check there are none.
func openPoints(h engine.History) []string {
	prefix := texts.Get("engine/proof_missing.txt") + "\n- "
	for i := len(h.Blocks) - 1; i >= 0; i-- {
		if b := &h.Blocks[i]; b.Kind == dialect.BlockNotice {
			if rest, ok := strings.CutPrefix(string(b.Text), prefix); ok {
				return strings.Split(rest, "\n- ")
			}
		}
	}
	return h.Compacted.GetOpenPoints()
}

// errPlanLate means that Deps.Plan gave no answer in planWait.
var errPlanLate = errors.New("control: the plan of the job came too late")

// plan returns the plan of the job, nil without Deps.Plan.
func (c *Control) plan(ctx context.Context, r engine.ContextRun) ([]byte, error) {
	if c.d.Plan == nil {
		return nil, nil
	}
	asking, cancel := context.WithCancel(ctx)
	defer cancel()
	defer c.d.RT.After(planWait, cancel)()
	plan, err := c.d.Plan(asking, r.Context())
	if asking.Err() != nil && ctx.Err() == nil {
		return nil, errPlanLate
	}
	return plan, err
}

// changes adds every change of the run with its key (FG26, FG33).
func (c *Control) changes(r engine.ContextRun, m *journalv1.Compacted) error {
	rows, err := r.Changes()
	if err != nil {
		return c.why(r, fmt.Errorf("control: the changes of the run: %w", err))
	}
	rows = slices.DeleteFunc(slices.Clone(rows), func(row runstate.ChangeRow) bool {
		return row.Run != r.Context().Run || row.State != core.ChangeDone && row.State != core.ChangeUnknown
	})
	slices.SortFunc(rows, func(a, b runstate.ChangeRow) int {
		return cmp.Or(cmp.Compare(a.Key.Epoch, b.Key.Epoch), cmp.Compare(a.Key.Turn, b.Key.Turn), cmp.Compare(a.Key.Call, b.Key.Call))
	})
	for _, row := range rows {
		m.Changes = append(m.Changes, &journalv1.MadeChange{
			Key: row.Key.String(), Tool: row.Tool, Target: row.Target, State: uint32(row.State),
		})
	}
	return nil
}

// home takes a run that went on with a backup back to the first model of its manifest: a change of the model lasts until
// a compaction (WI35). Nothing of the cache is lost then. The run stays where it is when the context does not fit there.
func (c *Control) home(ctx context.Context, r engine.ContextRun, size int) {
	first := r.Context().Manifest.Doc.Models[0]
	if first == r.Connection() {
		return
	}
	model, err := r.Route(ctx, first)
	if err != nil {
		return
	}
	if t := policy.Threshold(int(model.Window), int(model.CompactAt)); t > 0 && size > t {
		return
	}
	_ = r.SwitchConnection(first) // when it fails, the caller builds the request for the model that the run then has
}

// summarize returns the summary. The run's own model goes on from the request that the provider has in its cache; another
// model, and any model when the conversation is too long, gets the older turns as a text. When a cheaper model does not write it,
// the run's own model does, on the connection that was chosen for the run: whatever that model answered, the run neither parks
// nor waits for it. After an error that a person has to put right it is not asked again in this run.
func (c *Control) summarize(
	ctx context.Context, r engine.ContextRun, s *state, in policy.SummaryInput, size sizes, report *Report,
) (text string, touched bool, err error) {
	if s.levers.Route && !s.refused {
		conn, ok := s.saver.RouteModel(compact.SubTaskSummary)
		// Only a model that the manifest names: the text of an organization goes to no other connection.
		if ok && conn != s.conn && slices.Contains(r.Context().Manifest.Doc.Models, conn) {
			text, err = c.cheaper(ctx, r, conn, in, report)
			if err == nil || halted(err) {
				return text, false, err
			}
			report.RouteErr, s.refused = err, forAPerson(err)
		}
	}
	own := s.model
	fits := own.Window == 0 || size.asked+int(outputOf(own)) <= int(own.Window)
	if s.levers.Continue && !size.forced && fits && len(r.Pieces().Waiting()) == 0 {
		text, err = c.goOn(ctx, r, s, report)
		if err == nil || halted(err) || passing(err) || ownEnding(err) || forAPerson(err) {
			return text, true, err
		}
		touched = true
	}
	text, err = c.separate(ctx, r, s.conn, own, in, report)
	return text, touched, err
}

// goOn asks for the summary at the end of the run's own request, so that the provider reads all before it from its cache.
// The tools stay as they are, and where the provider caches by marks they are not forbidden either: both would empty the
// cache. An answer with a call is no summary (DV-53).
func (c *Control) goOn(ctx context.Context, r engine.ContextRun, s *state, report *Report) (string, error) {
	task := texts.Get("compaction/system.txt") + "\n\n" + texts.Get("compaction/summarize.txt")
	if err := r.Pieces().Add(dialect.Block{Kind: dialect.BlockUser, Text: []byte(task)}); err != nil {
		return "", err
	}
	a, err := c.ask(ctx, r, question{
		conn: s.conn, model: s.model, content: r.Pieces().Request(0),
		options: dialect.StepOptions{CacheKey: r.Context().Run.String(), NoTools: !s.model.CacheMarks},
	}, report)
	if err != nil {
		return "", err
	}
	text, err := policy.SummaryHistory.Text(a)
	report.Continued = err == nil
	return text, err
}

// cheaper asks the cheaper model for the summary. A route of it that moved is followed here, built for the new pool and
// asked at once; the third move is returned like any other refusal of that model.
func (c *Control) cheaper(
	ctx context.Context, r engine.ContextRun, conn port.ConnectionRef, in policy.SummaryInput, report *Report,
) (string, error) {
	for moves := 1; ; moves++ {
		model, err := r.Route(ctx, conn)
		if err != nil {
			return "", err
		}
		text, err := c.separate(ctx, r, conn, model, in, report)
		if !rerouted(err) || moves == movesAsBusy {
			return text, err
		}
	}
}

// separate asks with requests of their own, without tools and without cache marks: nobody asks the same again.
func (c *Control) separate(
	ctx context.Context, r engine.ContextRun, conn port.ConnectionRef, model dialect.ModelRecord, in policy.SummaryInput, report *Report,
) (string, error) {
	family := c.d.Families[model.Family]
	if family == nil {
		return "", fmt.Errorf("control: there is no request family %q", model.Family)
	}
	model.CacheMarks = false
	calls := policy.SummaryRequest(in)
	if len(calls) == 0 {
		return "", errCut
	}
	var history, turn string
	for _, call := range calls {
		part := dialect.StablePart{Kind: dialect.StableRules, Text: []byte(call.System), Hash: sha256.Sum256([]byte(call.System))}
		prefix, err := family.EncodePrefix(dialect.StableParts{Parts: []dialect.StablePart{part}, Hash: sha256.Sum256(part.Hash[:])}, nil, model)
		if err != nil {
			return "", err
		}
		piece, err := family.EncodePiece(dialect.Block{Kind: dialect.BlockUser, Text: []byte(call.Prompt)})
		if err != nil {
			return "", err
		}
		a, err := c.ask(ctx, r, question{conn: conn, model: model, content: family.Assemble(prefix, [][]byte{piece})}, report)
		if err != nil {
			return "", err
		}
		text, err := call.Part.Text(a)
		if err != nil {
			return "", err
		}
		if call.Part == policy.SummaryTurn {
			turn = text
		} else {
			history = text
		}
	}
	report.Conn = conn
	return policy.MergeSummary(in, history, turn, policy.Files{}), nil
}

// question is one model call of a compaction.
type question struct {
	conn    port.ConnectionRef
	model   dialect.ModelRecord
	content dialect.Content
	options dialect.StepOptions
}

// outputOf returns the largest summary that is asked for: what a compaction leaves free in the window.
func outputOf(m dialect.ModelRecord) uint32 {
	most := uint32(policy.ReserveTokens)
	if m.MaxOutput > 0 {
		most = min(most, m.MaxOutput)
	}
	if m.Window >= 4 {
		most = min(most, m.Window/4)
	}
	return most
}

// ask makes one model step and reads its answer. The error is ErrStopped, ErrLost or ErrNotAllowed when the
// run must not go on.
func (c *Control) ask(ctx context.Context, r engine.ContextRun, q question, report *Report) (a policy.SummaryAnswer, err error) {
	family := c.d.Families[q.model.Family]
	if family == nil {
		return a, fmt.Errorf("control: there is no request family %q", q.model.Family)
	}
	if err := r.Ready(0); err != nil {
		return a, err
	}
	id, err := c.ids.New()
	if err != nil {
		return a, err
	}
	rc := r.Context()
	// The request and the reader state one largest output. A reader that has to hold an answer to it by itself
	// (dialect.Switches) then cuts where the request says.
	stated := q.model
	stated.MaxOutput = outputOf(q.model)
	req := port.StepRequest{
		Handle: rc.Handle, Org: rc.Org, Run: rc.Run, RootOrder: rc.RootOrder, Call: id, Conn: q.conn, Family: q.model.Family,
		MaxOutput: stated.MaxOutput, Options: q.options, Content: q.content, Pool: r.Pool(q.conn),
	}
	stream, err := c.d.Model.Step(ctx, req)
	// A renewed credential is repeated once, as for a step of the run itself (RC74). The first try sent nothing that was
	// answered, so it is no call of the compaction and is counted nowhere.
	if renewed, ok := errors.AsType[port.ErrRenewed](err); ok && !renewed.Started {
		if err := r.Ready(0); err != nil {
			return a, err
		}
		c.state(r).calls = append(c.state(r).calls, called(id, q, port.Usage{}, dialect.Usage{}))
		req.Try = 1
		stream, err = c.d.Model.Step(ctx, req)
	}
	if err != nil {
		return a, c.why(r, taken(r, q.conn, refusedAgain(err)))
	}
	defer stream.Close()
	a, usage, counted, err := read(stream, family.NewReader(stated))
	s := c.state(r) // every call that was made is in the entry of the compaction, also one that broke off
	s.calls = append(s.calls, called(id, q, usage, counted))
	if err != nil {
		return a, c.why(r, refusedAgain(err))
	}
	report.count(usage)
	return a, nil
}

// refusedAgain turns a renewal that was not repeated, or that came twice, into a refused credential.
func refusedAgain(err error) error {
	if renewed, ok := errors.AsType[port.ErrRenewed](err); ok {
		return port.ErrAuthFailed(renewed)
	}
	return err
}

// taken hands the run the pool record of a route that moved. A record that the run does not take is left out of the
// error, which is then that of a route that moved without one: the next model of the list.
func taken(r engine.ContextRun, conn port.ConnectionRef, err error) error {
	moved, ok := errors.AsType[port.ErrRouteMoved](err)
	if !ok || moved.Pool == nil || r.Moved(conn, *moved.Pool) == nil {
		return err
	}
	return port.ErrRouteMoved{Started: moved.Started}
}

// called is the record of one model call of a compaction.
func called(id core.CallID, q question, usage port.Usage, counted dialect.Usage) *journalv1.ModelCall {
	u := &journalv1.Usage{
		Input: usage.Input, CachedInput: usage.CachedInput, CacheWrite: usage.CacheWrite, Output: usage.Output,
		Estimated: usage.Estimated, CacheWriteLong: counted.CacheWriteLong, Reasoning: counted.Reasoning,
	}
	if usage.AICredits.Known {
		u.AiCreditsMilli = &usage.AICredits.Milli
	}
	return &journalv1.ModelCall{CallId: id[:], ConnectionId: q.conn.Connection[:], Model: q.model.Model, Usage: u}
}

// read reads one answer to its end. Reasoning is not kept. usage is what the call used, also when it broke off: the count of
// record at the end of the answer, else what the provider said inside it, marked as estimated.
func read(
	stream port.StepStream, reader dialect.StreamReader,
) (a policy.SummaryAnswer, usage port.Usage, counted dialect.Usage, err error) {
	var text []byte
	ended := false // the stream came to its end, so its count of record holds
	defer func() {
		if ended {
			if record, ok := stream.Usage(); ok {
				usage = record
				return
			}
		}
		usage = port.Usage{
			Input: counted.Input, CachedInput: counted.CachedInput, CacheWrite: counted.CacheWrite, Output: counted.Output, Estimated: true,
		}
	}()
	take := func(e dialect.Event) {
		switch e.Kind {
		case dialect.EventTextDelta:
			text = append(text, e.Text...)
		case dialect.EventToolCallStart:
			a.Parts = append(a.Parts, dialect.AnswerPart{Kind: dialect.AnswerToolCall, Tool: string(e.Tool)})
		case dialect.EventUsage:
			counted = e.Usage
		case dialect.EventStop:
			a.Stop = e.Stop
		}
	}
	buffer := make([]byte, readBuffer)
	for {
		n, err := stream.Read(buffer)
		if n > 0 {
			if err := reader.Feed(buffer[:n], take); err != nil {
				return a, usage, counted, err
			}
		}
		ended = errors.Is(err, io.EOF) || is[port.ErrCut](err)
		switch {
		case len(text) > maxSummary:
			return a, usage, counted, errLong
		case err == nil:
			continue
		case !errors.Is(err, io.EOF):
			return a, usage, counted, err
		case !reader.Complete():
			return a, usage, counted, errBroken
		}
		if len(text) > 0 {
			a.Parts = append(a.Parts, dialect.AnswerPart{Kind: dialect.AnswerText, Text: text})
		}
		return a, usage, counted, nil
	}
}

// why returns the reason of an error: a stop or a loss of the run ends every wait with an error of another kind. When the run may
// not act any more, that counts more than what a model answered.
func (c *Control) why(r engine.ContextRun, err error) error {
	if halt := r.Ready(0); halt != nil {
		return halt
	}
	return err
}
