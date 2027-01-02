package engine

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/engine/compact/facts"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/prompt"
	"github.com/veyraco/fingers/toolcall"
)

// partsObject ends the key of an object that holds text and images (journalv1.ContentParts). The object of any other
// result is its body, byte for byte.
const partsObject = ".parts"

// answerBody is journal write 1: the answer, what the plan says about its calls, and what stood in front of it.
func answerBody(turn core.Turn, a *answer, call core.CallID, c port.ConnectionRef, planned []toolcall.Planned, notices []*journalv1.Notice) *journalv1.Answer {
	out := &journalv1.Answer{
		Turn: uint32(turn), CallId: call[:], ConnectionId: c.Connection[:], Model: a.author.Model, Family: a.author.Family,
		ThinkingLevel: a.author.Reasoning, StopReason: uint32(a.stop), Notices: notices,
		Usage: usageBody(a),
	}
	number := uint32(0)
	for _, p := range a.parts {
		part := &journalv1.AnswerPart{}
		switch p.Kind {
		case dialect.AnswerText:
			part.Part, part.Signature = &journalv1.AnswerPart_Text{Text: p.Text}, p.Opaque
		case dialect.AnswerReasoning:
			part.Part = &journalv1.AnswerPart_Reasoning{Reasoning: &journalv1.Reasoning{Text: p.Text, Opaque: p.Opaque, Redacted: p.Redacted}}
		case dialect.AnswerToolCall:
			number++
			call := &journalv1.ToolCall{
				Number: number, ProviderId: p.CallID, Tool: p.Tool, Arguments: p.Arguments, ArgumentsError: p.ArgumentsError,
				Namespace: p.Namespace,
			}
			for i := range planned {
				if k := &planned[i]; uint32(k.Call.Number) == number {
					call.Key, call.Digest = k.Key.String(), k.Plan.Digest[:]
					call.Effect, call.Scope, call.Target = uint32(k.Plan.Effect), uint32(k.Plan.Scope), k.Plan.Target
					call.Counted = uint32(k.Plan.Counted)
					if k.Plan.Tool != call.Tool {
						call.PlannedTool = k.Plan.Tool
					}
				}
			}
			part.Part, part.Signature = &journalv1.AnswerPart_ToolCall{ToolCall: call}, p.Opaque
		}
		out.Parts = append(out.Parts, part)
	}
	return out
}

// usageBody is what an answer used, as the journal holds it.
func usageBody(a *answer) *journalv1.Usage {
	u := &journalv1.Usage{
		Input: a.usage.Input, CachedInput: a.usage.CachedInput, CacheWrite: a.usage.CacheWrite, Output: a.usage.Output,
		Estimated: a.usage.Estimated, CacheWriteLong: a.counted.CacheWriteLong, Reasoning: a.counted.Reasoning,
	}
	if credits := a.usage.AICredits; credits.Known {
		u.AiCreditsMilli = &credits.Milli
	}
	return u
}

// answerOf reads an answer back.
func answerOf(m *journalv1.Answer) (a *answer, calls map[uint16]*journalv1.ToolCall) {
	a = &answer{
		author: dialect.Author{Family: m.GetFamily(), Model: m.GetModel(), Reasoning: m.GetThinkingLevel()},
		stop:   dialect.StopReason(m.GetStopReason()), recorded: true, begun: true, have: map[uint16]bool{}, host: m.GetHostMove(),
		usage: port.Usage{
			Input: m.GetUsage().GetInput(), CachedInput: m.GetUsage().GetCachedInput(), CacheWrite: m.GetUsage().GetCacheWrite(),
			Output: m.GetUsage().GetOutput(), Estimated: m.GetUsage().GetEstimated(),
		},
	}
	if usage := m.GetUsage(); usage != nil && usage.AiCreditsMilli != nil {
		a.usage.AICredits = port.AICredits{Known: true, Milli: usage.GetAiCreditsMilli()}
	}
	if len(m.GetCallId()) == len(core.CallID{}) {
		a.id = core.CallID(m.GetCallId()).String()
	}
	if a.host != 0 {
		a.id = fmt.Sprintf("host-%d", a.host)
	}
	calls = map[uint16]*journalv1.ToolCall{}
	for _, p := range m.GetParts() {
		switch part := p.GetPart().(type) {
		case *journalv1.AnswerPart_Text:
			a.parts = append(a.parts, dialect.AnswerPart{Kind: dialect.AnswerText, Text: part.Text, Opaque: p.GetSignature()})
		case *journalv1.AnswerPart_Reasoning:
			r := part.Reasoning
			a.parts = append(a.parts, dialect.AnswerPart{
				Kind: dialect.AnswerReasoning, Text: r.GetText(), Opaque: r.GetOpaque(), Redacted: r.GetRedacted(),
			})
		case *journalv1.AnswerPart_ToolCall:
			c := part.ToolCall
			a.parts = append(a.parts, dialect.AnswerPart{
				Kind: dialect.AnswerToolCall, CallID: c.GetProviderId(), Tool: c.GetTool(), Arguments: c.GetArguments(),
				ArgumentsError: c.GetArgumentsError(), Namespace: c.GetNamespace(), Opaque: p.GetSignature(),
			})
			calls[uint16(c.GetNumber())] = c
		}
	}
	return a, calls
}

func partsBody(parts []dialect.ContentPart) []*journalv1.ContentPart {
	var out []*journalv1.ContentPart
	for _, p := range parts {
		if p.Kind == dialect.ContentImage {
			i := p.Image
			out = append(out, &journalv1.ContentPart{Part: &journalv1.ContentPart_Image{
				Image: &journalv1.ImageRef{MediaType: i.MediaType, Size: i.Size, Hash: i.Hash[:], Locator: i.Locator},
			}})
			continue
		}
		out = append(out, &journalv1.ContentPart{Part: &journalv1.ContentPart_Text{Text: p.Text}})
	}
	return out
}

func partsOf(parts []*journalv1.ContentPart) []dialect.ContentPart {
	var out []dialect.ContentPart
	for _, p := range parts {
		if i := p.GetImage(); i != nil {
			image := dialect.ImageRef{MediaType: i.GetMediaType(), Size: i.GetSize(), Locator: i.GetLocator()}
			copy(image.Hash[:], i.GetHash())
			out = append(out, dialect.ContentPart{Kind: dialect.ContentImage, Image: image})
			continue
		}
		out = append(out, dialect.ContentPart{Kind: dialect.ContentText, Text: p.GetText()})
	}
	return out
}

// messageBlock returns a block that says text and parts: one text alone as text, anything else as parts.
func messageBlock(kind dialect.BlockKind, text []byte, parts []dialect.ContentPart) dialect.Block {
	if len(parts) == 1 && parts[0].Kind == dialect.ContentText {
		text, parts = parts[0].Text, nil
	}
	if len(parts) > 0 {
		return dialect.Block{Kind: kind, Content: parts}
	}
	return dialect.Block{Kind: kind, Text: text}
}

// openingBody is the parts of an opening as the start entry keeps them.
func openingBody(parts []port.OpeningPart) []*journalv1.OpeningPart {
	var out []*journalv1.OpeningPart
	for _, p := range parts {
		out = append(out, &journalv1.OpeningPart{Kind: uint32(p.Kind), Role: uint32(p.Role), Label: uint32(p.Label), Text: p.Text})
	}
	return out
}

// openingBlock returns the block of what stood before the run, from its start entry. Only
// this block comes of it: no card, no yes, no turn and no count is read from these parts.
func openingBlock(start *journalv1.StartContext) (dialect.Block, bool) {
	var parts []port.OpeningPart
	for _, p := range start.GetOpening() {
		parts = append(parts, port.OpeningPart{
			Kind: port.OpeningKind(p.GetKind()), Role: port.OpeningRole(p.GetRole()), Label: port.TrustLabel(p.GetLabel()), Text: p.GetText(),
		})
	}
	if len(parts) == 0 && !start.GetOpeningCut() {
		return dialect.Block{}, false
	}
	return prompt.Opening(parts, start.GetOpeningCut()), true
}

// resultBody is one result in journal write 2.
func resultBody(r *callResult) *journalv1.CallResult {
	out := &journalv1.CallResult{
		Number: uint32(r.Number), Status: uint32(r.result.Status), Label: uint32(r.result.Label), Truncated: r.result.Truncated,
		Reused: r.reused, Details: r.result.Details, Aborted: r.aborted, Replaces: r.result.Replaces,
	}
	if order := r.result.WaitFor; !order.IsZero() {
		out.WaitFor = order[:]
	}
	if len(r.result.Content) > 0 {
		out.Content = &journalv1.CallResult_Parts{Parts: &journalv1.ContentParts{Parts: partsBody(r.result.Content)}}
	} else {
		out.Content = &journalv1.CallResult_Body{Body: r.result.Body}
	}
	return out
}

func noticesBody(messages []message) []*journalv1.Notice {
	var out []*journalv1.Notice
	for _, m := range messages {
		out = append(out, &journalv1.Notice{Kind: m.notice, Text: m.block.Text})
	}
	return out
}

func noticesOf(ns []*journalv1.Notice) []dialect.Block {
	var out []dialect.Block
	for _, n := range ns {
		out = append(out, dialect.Block{Kind: dialect.BlockNotice, Text: n.GetText()})
	}
	return out
}

func systemOf(c *journalv1.SystemChange) dialect.Block {
	b := dialect.Block{Kind: dialect.BlockSystem, Text: c.GetText()}
	for _, s := range c.GetSections() {
		b.System.Sections = append(b.System.Sections, dialect.PromptSection{Name: s.GetName(), Text: s.GetText(), Removed: s.GetRemoved()})
	}
	for _, t := range c.GetToolsAdded() {
		b.System.ToolsAdded = append(b.System.ToolsAdded, dialect.ToolDef{
			Name: t.GetName(), Description: t.GetDescription(), Schema: t.GetSchema(), Strict: t.GetStrict(),
		})
	}
	b.System.ToolsRemoved = c.GetToolsRemoved()
	return b
}

// past is what the journal says about a run.
type past struct {
	begun   bool   // the order was written
	core    []byte // the memory core
	blocks  []dialect.Block
	turns   []core.Turn                    // the turn each block belongs to
	turn    core.Turn                      // the last turn with an answer
	answer  *answer                        // the last answer
	calls   map[uint16]*journalv1.ToolCall // its calls by number
	call    core.CallID                    // the model call that gave the last answer
	model   port.ConnectionRef             // the pair that gave it; the model name is the provider's
	pool    string                         // the pool its request was built for, empty when none was known
	ended   journal.Kind                   // the kind of the last entry
	endedIn core.Epoch                     // its epoch
	// The epochs in which the run parked by its row alone, without a park entry (see parkShows).
	alone    map[core.Epoch]bool
	notices  []string // every text that code added
	totals   *journalv1.Totals
	private  bool
	hosts    []string
	stopped  bool                // a stop was applied, and the attempt was not closed after it
	applied  map[[16]byte]bool   // the signals that steer entries name
	quote    quote               // how far the question about the size of the run came (RC80)
	quoteAt  journal.Pos         // of the park entry for the quote
	silent   bool                // the conversation ends with an answer that asks for nothing
	repeated []core.Digest       // the calls that got the result of a change of an earlier attempt
	used     map[core.Digest]int // the calls that got their result since the last park that begins the count of yeses anew (beginsAnew), or since the run began, by digest

	compacted *journalv1.Compacted          // the last compaction
	fresh     bool                          // no answer came after it
	changing  map[CallName]bool             // the calls that change something
	replaces  map[CallName]string           // the key of each successful result that names one
	asked     map[[2]uint32]*scriptQuestion // the questions of scripts, by turn and number

	host        moving             // where the procedure of the host stands
	handedAt    journal.Pos        // of the park entry behind a hand over that is pending
	moveResults []port.MoveResult  // of the calls of the last move
	moveNumbers []uint32           // the numbers of those calls, in the same order
	usage       port.Usage         // of the last answer of the model
	stop        dialect.StopReason // of the same
}

// quote is how far the question about the size of a run came. It is raised once in the life of a run (RC80).
type quote uint8

const (
	quoteNone     quote = iota // the run never heard that it grew
	quoteAsked                 // it heard it, and has not parked for it
	quoteWaits                 // it parked for it
	quoteAnswered              // the journal goes on behind that park; only the row says whether it was answered
)

// saysSomething reports whether a steer entry holds something for the model, or a stop. One that only says that the run
// grew holds neither.
func saysSomething(m *journalv1.Steer) bool {
	for _, s := range m.GetSignals() {
		switch uint8(s.GetKind()) {
		case journal.SignalSizeGrew:
		case journal.SignalFinishSmaller:
			if len(s.GetText()) > 0 {
				return true
			}
		default:
			return true
		}
	}
	return false
}

// stops reports whether a steer entry holds a stop.
func stops(m *journalv1.Steer) bool {
	return slices.ContainsFunc(m.GetSignals(), func(s *journalv1.AppliedSignal) bool { return uint8(s.GetKind()) == journal.SignalStop })
}

// open returns the answer that the run was in the middle of: calls of it have no result, or nobody has looked yet whether
// the job is done. Without one the next turn begins.
func (p *past) open() *answer {
	if p.waits() || p.silent {
		return p.answer
	}
	return nil
}

// parkShows reports whether the journal ends with a park entry that shows that a call which is only planned in the epoch was
// never sent: a run parks between two calls. When the run parked by its row alone before in that epoch, a change may have
// been sent in front of that park and its row left planned, so no later park entry of the epoch shows anything (FG33).
func (p *past) parkShows(epoch core.Epoch) bool {
	return p.ended == journal.KindPark && p.endedIn == epoch && !p.alone[epoch]
}

// waits reports whether calls of the last answer have no result.
func (p *past) waits() bool { return p.answer != nil && len(p.answer.have) < len(p.answer.callIDs()) }

// answered notes that a call of the last answer has its result.
func (p *past) answered(number uint16, c *journalv1.ToolCall) {
	p.answer.have[number] = true
	p.use(c.GetDigest())
	p.scriptOver(number)
}

// use counts the yes for a digest as used. A call without a plan has none.
func (p *past) use(digest []byte) {
	if len(digest) == len(core.Digest{}) {
		p.used[core.Digest(digest)]++
	}
}

// scriptOver is for a call that has its result: nobody runs its script again. The journal does not say whether a question of
// it without a result had begun, so the yes for that question counts as used (GR667).
func (p *past) scriptOver(number uint16) {
	for at, q := range p.asked {
		if at[0] == uint32(p.turn) && q.parent == number {
			p.useOf(q)
		}
	}
}

// useOf counts the yes for a question of a script as used, once.
func (p *past) useOf(q *scriptQuestion) {
	if !q.used {
		q.used = true
		p.use(q.digest)
	}
}

// entered returns the digests under which the journal holds the calls of the last turn and the questions of its scripts
// (toolcall.Deps.Entered).
func (p *past) entered() map[uint16]core.Digest {
	out := map[uint16]core.Digest{}
	for number, c := range p.calls {
		out[number] = digestOf(c)
	}
	for at, q := range p.asked {
		if at[0] == uint32(p.turn) && len(q.digest) == len(core.Digest{}) {
			out[uint16(at[1])] = core.Digest(q.digest)
		}
	}
	return out
}

// digestOf returns the digest that an entry has of a call, zero when it was not planned.
func digestOf(c *journalv1.ToolCall) (digest core.Digest) {
	if len(c.GetDigest()) == len(digest) {
		digest = core.Digest(c.GetDigest())
	}
	return digest
}

// unanswered returns the questions of the scripts of the last turn whose yes may have been used and that have no result,
// by the call of script__run and their number.
func (p *past) unanswered() map[uint16]map[uint16]core.Digest {
	out := map[uint16]map[uint16]core.Digest{}
	for at, q := range p.asked {
		if at[0] != uint32(p.turn) || q.used || len(q.digest) != len(core.Digest{}) {
			continue
		}
		if out[q.parent] == nil {
			out[q.parent] = map[uint16]core.Digest{}
		}
		out[q.parent][uint16(at[1])] = core.Digest(q.digest)
	}
	return out
}

// beginsAnew reports whether a park begins the count of used yeses anew (GR667). A park for a service that is away does not:
// the run waited for nobody, so a yes that no call has used stays good over it, and one that was used stays used. It
// goes by the reason and never by the note, so it holds for every service.
func beginsAnew(why core.ParkReason) bool { return why != core.ParkServiceDown }

// unused returns those of the yeses that a run may still use (GR667). A yes lets one call pass, and what was done with it
// stands only in the journal: so a yes counts only as often as its digest is not that of a call that got its result since
// the last park that begins the count anew. The host gives the yeses since the same park or a later one, never older ones
// (lifecycle.Approvals).
//
// A call that was begun and has no result took no yes from another: it is the first that runs again, and the yes is its own.
// Nobody knows which of several equal yeses was used, so those that end last count as used.
func (p *past) unused(yes []port.Yes) []port.Yes {
	yes = slices.Clone(yes)
	slices.SortStableFunc(yes, func(a, b port.Yes) int { return toolcall.EndsFirst(b.Until, a.Until) })
	return slices.DeleteFunc(yes, func(y port.Yes) bool {
		if p.used[y.Digest] == 0 {
			return false
		}
		p.used[y.Digest]--
		return true
	})
}

// load reads the bytes of an object that an entry names.
type load func(key string) ([]byte, error)

// history reads the accepted entries of a run (FG27). The blocks come out in the order in which the run added them, so a
// request built from them has the same bytes as before (FG18): every rule about that order is here and in actor.add.
func history(entries []journal.Entry, get load) (*past, error) {
	p := &past{totals: &journalv1.Totals{}, alone: map[core.Epoch]bool{}, applied: map[[16]byte]bool{}, used: map[core.Digest]int{}, changing: map[CallName]bool{}, replaces: map[CallName]string{}}
	var solid core.Epoch // of the last entry that could follow a call
	parked := false      // no entry that could follow a call is behind the last park entry
	tookOver := false    // an open entry of a takeover is behind it
	next := core.Turn(1) // the turn that a block in front of an answer belongs to
	add := func(turn core.Turn, blocks ...dialect.Block) {
		for _, b := range blocks {
			p.blocks, p.turns = append(p.blocks, b), append(p.turns, turn)
		}
	}
	note := func(turn core.Turn, ns []*journalv1.Notice) {
		add(turn, noticesOf(ns)...)
		for _, n := range ns {
			p.notices = append(p.notices, string(n.GetText()))
		}
	}
	for _, e := range entries {
		body, err := journal.DecodeBody(e.Kind, e.Body)
		if err != nil {
			return nil, fmt.Errorf("engine: entry %s: %w", e.Pos, err)
		}
		if w, ok := body.(*journalv1.Withdrawn); ok { // it counts, and for the rest it is as if it were not there
			spent(p.totals, []*journalv1.ModelCall{w.GetCall()})
			continue
		}
		before := p.endedIn // of the entry before, whatever it is
		p.ended, p.endedIn = e.Kind, e.Pos.Epoch
		open, _ := body.(*journalv1.Open)
		if open.GetReason() == journalv1.OpenReason_OPEN_REASON_RESUME && p.quote == quoteWaits {
			p.quote = quoteAnswered
		}
		switch {
		case e.Kind == journal.KindSteer || e.Kind == journal.KindClose: // none of them sends a call
		case open.GetReason() == journalv1.OpenReason_OPEN_REASON_TAKEOVER: // it sends none, but the run goes on behind it
			tookOver = true
		case open.GetReason() == journalv1.OpenReason_OPEN_REASON_RESUME && (!parked || tookOver):
			// The run parked by its row alone behind the last entry, or a copy that took the run over went on without an entry
			// in front of its calls and did so.
			p.alone[before] = true
			if !parked {
				p.alone[solid] = true
			}
			parked, tookOver, solid = false, false, e.Pos.Epoch
		default:
			parked, tookOver, solid = e.Kind == journal.KindPark, false, e.Pos.Epoch
		}
		if e.Kind == journal.KindResults {
			p.silent = false
		}
		switch m := body.(type) {
		case *journalv1.Open:
			start := m.GetStart()
			if start == nil {
				continue
			}
			p.begun, p.core = true, start.GetMemoryCore()
			p.flag(start.GetPrivateRead(), start.GetHosts())
			if b, ok := openingBlock(start); ok {
				add(0, b) // it was said before the job: a compaction may take it alone
			}
			if start.GetMemoryLate() {
				add(next, prompt.MemoryLate())
			}
			add(next, messageBlock(dialect.BlockOrder, start.GetOrderMessage(), partsOf(start.GetOrderContent())))
		case *journalv1.Answer:
			turn := core.Turn(m.GetTurn())
			for _, c := range m.GetSystemChanges() {
				add(turn, systemOf(c))
			}
			note(turn, m.GetNotices())
			a, calls := answerOf(m)
			if len(a.parts) > 0 {
				add(turn, *a.block())
			}
			p.turn, p.answer, p.calls, next = turn, a, calls, turn+1
			count(p.totals, a)
			p.silent = len(calls) == 0
			p.host.pending, p.host.last, p.host.due = nil, a.host != 0, 0
			if a.host != 0 {
				p.host.turns++
				p.moveResults, p.moveNumbers = nil, nil
				if len(calls) > 0 {
					p.host.due = port.MomentCallsDone
				}
			} else {
				p.call = core.CallID{}
				copy(p.call[:], m.GetCallId())
				copy(p.model.Connection[:], m.GetConnectionId())
				p.model.Model, p.pool, p.fresh = m.GetModel(), m.GetPool(), false
				p.usage, p.stop = a.usage, a.stop
				p.host.ended = len(calls) == 0
				// A message behind the request for the form lifts it, as the run that wrote this did (steer).
				p.host.formed = !p.host.heard && slices.ContainsFunc(m.GetNotices(), func(n *journalv1.Notice) bool {
					return string(n.GetText()) == texts.Get("engine/final_form.txt")
				})
				p.host.heard, p.host.text = false, nil
				if len(calls) == 0 {
					p.host.answered, p.host.text = true, textOf(a)
				}
			}
			for _, c := range calls {
				if core.EffectKind(c.GetEffect()).Changes() {
					p.changing[CallName{turn, c.GetProviderId()}] = true
				}
			}
		case *journalv1.Results:
			turn := core.Turn(m.GetTurn())
			if p.answer == nil || turn != p.turn {
				return nil, fmt.Errorf("engine: entry %s: results of turn %d without its answer", e.Pos, turn)
			}
			if len(m.GetResults()) > 0 {
				b, err := p.results(m, get)
				if err != nil {
					return nil, fmt.Errorf("engine: entry %s: %w", e.Pos, err)
				}
				add(turn, b)
			}
			if p.host.last {
				for _, r := range m.GetResults() {
					out, err := resultOf(r, get)
					if err != nil {
						return nil, fmt.Errorf("engine: entry %s: %w", e.Pos, err)
					}
					body := out.Body
					for _, part := range out.Content {
						body = append(body, part.Text...)
					}
					// In the order of the calls: a copy that took the run over can have written them in another one.
					at, _ := slices.BinarySearch(p.moveNumbers, r.GetNumber())
					p.moveNumbers = slices.Insert(p.moveNumbers, at, r.GetNumber())
					p.moveResults = slices.Insert(p.moveResults, at, port.MoveResult{
						Tool: p.calls[uint16(r.GetNumber())].GetTool(), Status: out.Status, Label: out.Label, Body: body,
					})
				}
			}
			p.flag(m.GetPrivateRead(), m.GetHosts())
			note(turn, m.GetNotices())
		case *journalv1.Steer:
			p.silent = p.silent && !saysSomething(m)
			p.host.heard = p.host.heard || saysSomething(m) && !stops(m)
			for _, s := range m.GetSignals() {
				if id := s.GetSignalId(); len(id) == 16 {
					p.applied[[16]byte(id)] = true
				}
				switch uint8(s.GetKind()) {
				case journal.SignalStop:
					p.stopped = true
				case journal.SignalSizeGrew: // the model is told nothing
					if p.quote == quoteNone {
						p.quote = quoteAsked
					}
				case journal.SignalFinishSmaller:
					if len(s.GetText()) > 0 {
						add(next, prompt.FinishSmaller(string(s.GetText())))
					}
				default:
					add(next, messageBlock(dialect.BlockSteer, s.GetText(), partsOf(s.GetContent())))
				}
			}
		case *journalv1.Move:
			note(next, m.GetNotices())
			p.host.made, p.host.due, p.handedAt, p.silent = int(m.GetNumber()), 0, journal.Pos{}, false
			p.host.pending = nil
			switch port.MoveKind(m.GetKind()) {
			case port.MoveCalls, port.MoveCheck, port.MoveNothingToDo, port.MoveHandOver:
				p.host.pending = m
			case port.MoveLoop:
				p.host.bound = lowered(p.host.bound, next-1-p.host.turns, m.GetStepLimit())
				if len(m.GetOpening()) > 0 {
					p.flag(true, nil)
				}
			}
			if blk, ok := moveBlock(m); ok {
				add(next, blk)
				if port.MoveKind(m.GetKind()) == port.MovePoints {
					p.notices = append(p.notices, string(blk.Text))
				}
			}
		case *journalv1.Park:
			if beginsAnew(core.ParkReason(m.GetReason())) {
				clear(p.used)
			}
			if core.ParkReason(m.GetReason()) == core.ParkAnswer && p.host.pending != nil &&
				port.MoveKind(p.host.pending.GetKind()) == port.MoveHandOver {
				p.handedAt = e.Pos
			}
			if core.ParkReason(m.GetReason()) == core.ParkQuote {
				p.quote, p.quoteAt = quoteWaits, e.Pos
			}
		case *journalv1.Compacted:
			p.compact(m)
		case *journalv1.Flags:
			p.flag(m.GetPrivateRead(), m.GetHosts())
		case *journalv1.ScriptCalls: // the model saw neither the calls nor the results, so they add no block
			p.flag(m.GetPrivateRead(), m.GetHosts())
			p.scriptChanges(m)
		}
	}
	return p, nil
}

// scriptQuestion is what the journal holds of one question of a script.
type scriptQuestion struct {
	effect   core.EffectKind
	parent   uint16 // the call of script__run
	digest   []byte // of its plan; a result uses the yes that was given for it
	used     bool   // its yes counts as used (past.useOf)
	answered bool   // it has its result
	lost     bool   // it made a change, and nobody knows what it returned: counted, and still without a result
}

// scriptChanges counts the changes that the questions of scripts made. A call and its result can stand in two entries.
func (p *past) scriptChanges(m *journalv1.ScriptCalls) {
	for _, c := range m.GetCalls() {
		if p.asked == nil {
			p.asked = map[[2]uint32]*scriptQuestion{}
		}
		at := [2]uint32{m.GetTurn(), c.GetCall().GetNumber()}
		if was := p.asked[at]; was != nil && !bytes.Equal(was.digest, c.GetCall().GetDigest()) {
			p.useOf(was) // it is planned anew with another digest, and nobody knows whether it had begun with this one
		}
		p.asked[at] = &scriptQuestion{
			effect: core.EffectKind(c.GetCall().GetEffect()), parent: uint16(m.GetParent()), digest: c.GetCall().GetDigest(),
		}
	}
	for _, r := range m.GetResults() {
		q := p.asked[[2]uint32{m.GetTurn(), r.GetNumber()}]
		if q == nil {
			continue
		}
		status := port.ToolStatus(r.GetStatus())
		// As for a call of the model (past.answered): one yes lets one call pass, also after a takeover.
		if !r.GetAborted() {
			p.useOf(q)
		}
		if !q.lost && questionChanged(q.effect, status, r.GetReused()) {
			p.totals.Changes++
		}
		if status == port.ToolUnknown && q.effect.Changes() {
			q.lost = true
		} else {
			q.answered = true
		}
	}
}

// flag adds what an entry says about the run.
func (p *past) flag(private bool, hosts []string) {
	p.private = p.private || private
	for _, host := range hosts {
		if !slices.Contains(p.hosts, host) {
			p.hosts = append(p.hosts, host)
		}
	}
}

// compact replaces the blocks up to a turn by the summary and the facts behind it, in the words that the export of a journal
// has too (facts.Block, GR658). What the system blocks among them say stays, and so does the order, word for word: it is
// never part of a summary.
func (p *past) compact(m *journalv1.Compacted) {
	p.compacted, p.fresh = m, true
	spent(p.totals, m.GetCalls())
	through := core.Turn(m.GetThroughTurn())
	keep := 0
	for keep < len(p.blocks) && p.turns[keep] <= through {
		keep++
	}
	blocks, turns := []dialect.Block{{Kind: dialect.BlockSummary, Text: facts.Block(m)}}, []core.Turn{through}
	var front []dialect.Block
	if s := prompt.Replay(p.blocks[:keep]); len(s.Text)+len(s.System.Sections)+len(s.System.ToolsAdded) > 0 {
		front = append(front, s)
	}
	for _, b := range p.blocks[:keep] {
		if b.Kind == dialect.BlockOrder {
			front = append(front, b)
		}
	}
	for range front {
		turns = append(turns, through)
	}
	blocks = append(front, blocks...)
	p.blocks, p.turns = append(blocks, p.blocks[keep:]...), append(turns, p.turns[keep:]...)
}

// count adds an answer to what the attempt used.
func count(t *journalv1.Totals, a *answer) {
	if a.host == 0 {
		t.Turns++
	}
	t.ToolCalls += uint32(len(a.callIDs()))
	t.Input += a.usage.Input
	t.CachedInput += a.usage.CachedInput
	t.CacheWrite += a.usage.CacheWrite
	t.Output += a.usage.Output
}

// spent adds what model calls used that are no turns of the run: those of a compaction, and an answer that was thrown
// away. The numbers are for the record and the
// report of the run: nothing is billed from them.
func spent(t *journalv1.Totals, calls []*journalv1.ModelCall) {
	for _, c := range calls {
		u := c.GetUsage()
		t.Input += u.GetInput()
		t.CachedInput += u.GetCachedInput()
		t.CacheWrite += u.GetCacheWrite()
		t.Output += u.GetOutput()
	}
}

// madeChange reports whether a result says that a call changed something in this attempt.
func madeChange(effect core.EffectKind, status port.ToolStatus, reused bool) bool {
	return effect.Valid() && effect.Changes() && (status == port.ToolOK || status == port.ToolReplayed) && !reused
}

// questionChanged is madeChange for a result that the engine writes, of a call or of a question of a script. A change with
// the status unknown is one whose row says that it was made (actor.settleQuestion, lostResult): toolcall gives no result to
// a change of which nobody knows that. A reused one tells of a change of an earlier attempt, so it counts none.
func questionChanged(effect core.EffectKind, status port.ToolStatus, reused bool) bool {
	return madeChange(effect, status, reused) || status == port.ToolUnknown && !reused && effect.Valid() && effect.Changes()
}

// results reads the results of the last answer.
func (p *past) results(m *journalv1.Results, get load) (dialect.Block, error) {
	b := dialect.Block{Kind: dialect.BlockResults}
	for _, r := range m.GetResults() {
		number := uint16(r.GetNumber())
		call := p.calls[number]
		if call == nil || p.answer.have[number] {
			return b, fmt.Errorf("a result for call %d, which waits for none", number)
		}
		// An aborted call uses its yes as every other one: the engine writes that result for each call that a stop or an error
		// left without one, also when the call was sent (batch.tell), and the journal does not say which of the two it was. A
		// call that a stop met before it began surely never started, but no run goes on after a stop, so there is no exception.
		// Only the mark says that the engine wrote the result, never its text: a tool may answer with the same words.
		if r.GetAborted() {
			p.answer.have[number] = true
			p.scriptOver(number)
		} else {
			p.answered(number, call)
		}
		if digest := call.GetDigest(); r.GetReused() && !r.GetAborted() && len(digest) == len(core.Digest{}) {
			p.repeated = append(p.repeated, core.Digest(digest))
		}
		if questionChanged(core.EffectKind(call.GetEffect()), port.ToolStatus(r.GetStatus()), r.GetReused()) {
			p.totals.Changes++
		}
		// A result that failed is no newer state of anything, so it replaces nothing.
		status := port.ToolStatus(r.GetStatus())
		if key := r.GetReplaces(); key != "" && (status == port.ToolOK || status == port.ToolReplayed) {
			p.replaces[CallName{p.turn, call.GetProviderId()}] = key
		}
		result, err := resultOf(r, get)
		if err != nil {
			return b, fmt.Errorf("the result of call %d: %w", number, err)
		}
		b.Results = append(b.Results, resultBlock(port.ToolCall{ProviderID: call.GetProviderId(), Tool: call.GetTool()}, result))
	}
	return b, nil
}

// resultOf reads one result back, from its object when it was too large for the entry.
func resultOf(r *journalv1.CallResult, get load) (port.ToolResult, error) {
	out := port.ToolResult{
		Status: port.ToolStatus(r.GetStatus()), Body: r.GetBody(), Content: partsOf(r.GetParts().GetParts()),
		Label: port.TrustLabel(r.GetLabel()), Truncated: r.GetTruncated(), Details: r.GetDetails(), Replaces: r.GetReplaces(),
	}
	if order := r.GetWaitFor(); len(order) == len(core.OrderID{}) {
		out.WaitFor = core.OrderID(order)
	}
	key := r.GetObjectKey()
	if key == "" {
		return out, nil
	}
	data, err := get(key)
	if err != nil {
		return out, err
	}
	if !strings.HasSuffix(key, partsObject) {
		out.Body = data
		return out, nil
	}
	out.Content, err = readParts(data)
	return out, err
}

func readParts(data []byte) ([]dialect.ContentPart, error) {
	var m journalv1.ContentParts
	if err := proto.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	return partsOf(m.GetParts()), nil
}

// dueBody is a time that may be missing.
func dueBody(due time.Time) *timestamppb.Timestamp {
	if due.IsZero() {
		return nil
	}
	return timestamppb.New(due)
}
