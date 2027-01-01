package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/veyraco/fingers/core"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/toolcall"
	"github.com/veyraco/fingers/toolcall/schema"
)

// This file is what a run tells and notes when a sandbox on a machine that the host may take back is lost and the sandbox
// session runs its commands again (engine/sandbox/repeat.go). Invariants:
//
//   - a call is named for a repeat only when the records say that it ran in a sandbox and changes something: a call that was
//     refused, dropped or never sent is not named;
//   - a call that cannot be planned again is named by the tool that it asked for, also when it went through the general
//     tool;
//   - a repeated call has the key and the arguments of the first time, and no model is asked for it;
//   - time that was lost is noted once, as a total that only grows, and is taken out of the limits of the run from then on.

// SandboxCall is a call that changed something in a sandbox of the run and whose result is in the records.
type SandboxCall struct {
	Key  core.ToolKey
	Plan port.ToolPlan
	// Exit is how it ended (Outcome).
	Exit Outcome
	// Body is the result as the model got it, nil when the records do not have it at hand.
	Body []byte
	// Took is the recorded time of the call, an estimate where only the times of the entries are known.
	Took time.Duration
	// Unplanned says that the call cannot be planned a second time (a right was taken away, the tool left the catalogue):
	// Plan holds its name only, and it is not run again.
	Unplanned bool
}

// Outcome is how a command ended: its exit code where the tool host gave one, and whether the result was an error. The zero
// value says that neither is known.
type Outcome struct {
	Known  bool
	Failed bool
	Code   *int
}

// OutcomeOf reads the outcome of a result (tools/PROTOCOL.md: details.exitCode).
func OutcomeOf(r port.ToolResult) Outcome {
	out := Outcome{Known: true, Failed: r.Status == port.ToolError}
	var details struct {
		ExitCode *int `json:"exitCode"`
	}
	if len(r.Details) > 0 && json.Unmarshal(r.Details, &details) == nil {
		out.Code = details.ExitCode
	}
	return out
}

// Differs reports whether two outcomes are known to differ: by the exit code where both have one, else by failure.
func (o Outcome) Differs(other Outcome) bool {
	switch {
	case !o.Known || !other.Known:
		return false
	case o.Code != nil && other.Code != nil:
		return *o.Code != *other.Code
	}
	return o.Failed != other.Failed
}

// Position is the place of a call among the sandbox calls of a run, as port.SandboxBroker.Save is given it.
func Position(key core.ToolKey) uint64 { return uint64(key.Turn)<<16 | uint64(key.Call) }

// LostWork is a Run whose sandbox calls can be run again. The engine's runs are.
type LostWork interface {
	Run
	ScriptRecords
	// SandboxCalls returns the calls of the run with a result that are after the position, in their order.
	SandboxCalls(ctx context.Context, after uint64) ([]SandboxCall, error)
	// NoteRepeat notes, before another sandbox is opened, that the run lost one and runs commands again: a later holder
	// goes on with it, and no sandbox of the run stands on a machine that may be taken back again. lost is the time that
	// was lost until now.
	NoteRepeat(ctx context.Context, lost time.Duration) error
	// NoteStays notes that no sandbox of the run stands on a machine that may be taken back any more.
	NoteStays(ctx context.Context) error
	// NoteReplaced notes that the machine of the sandbox was taken away and that the run goes on with another, although
	// nothing has to run again. The journal gets its line in front of the next entry. NoteRepeated does this itself.
	NoteReplaced()
	// CutScript is called for a command whose sandbox is lost: the calls of its code that wait are not served, no new one
	// is taken, and it returns when the call that is served has ended, its entry in the journal. resume takes calls again,
	// for the command that is sent once more.
	CutScript(ctx context.Context, command core.ToolKey) (resume func(), err error)
	// ReplayScript is called before a command that has ended is run again: until end is called, its code gets the results
	// that the record has for its calls, and no call is made. missed says that the code asked for something else.
	ReplayScript(command core.ToolKey) (end func() (missed bool), err error)
	// NoteRepeated notes the end of it: the time that was lost, and the last turn whose model step makes good what was
	// lost (zero: none).
	NoteRepeated(ctx context.Context, lost time.Duration, redoThrough core.Turn) error
}

var _ LostWork = (*actor)(nil)

// NoteRepeat implements LostWork.
func (a *actor) NoteRepeat(ctx context.Context, lost time.Duration) error {
	lost = max(lost, 0)
	defer a.takeNoting()()
	note := runstate.SpareRecord{
		Repeating: true, FaultSeconds: int64((time.Duration(a.ranLost.Load()) + lost) / time.Second),
	}
	if err := a.noteSpare(ctx, note); err != nil {
		return err
	}
	a.ranLost.Add(int64(lost))
	a.lost.Add(int64(lost))
	return nil
}

// NoteStays implements LostWork.
func (a *actor) NoteStays(ctx context.Context) error { return a.noteUsed(ctx) }

// NoteReplaced implements LostWork. It only counts: a call of a tool runs beside the task of the run, and that task
// alone writes the journal (writeReplaced).
func (a *actor) NoteReplaced() { a.replaced.Add(1) }

// noteUsed notes that the run stays off machines that may be taken back. When that is noted already nothing is written: a
// note says whether a repeat is owed, and this one would say that none is.
func (a *actor) noteUsed(ctx context.Context) error {
	if a.spareUsed.Load() {
		return nil
	}
	defer a.takeNoting()()
	if a.spareUsed.Load() { // another note was written while this one waited
		return nil
	}
	return a.noteSpare(ctx, runstate.SpareRecord{})
}

// takeNoting waits for the token of the notes about spare machines and returns what gives it back.
func (a *actor) takeNoting() (give func()) {
	a.noting.Take(-1)
	return func() { a.noting.Put(struct{}{}) }
}

// NoteRepeated implements LostWork.
func (a *actor) NoteRepeated(ctx context.Context, lost time.Duration, redoThrough core.Turn) error {
	lost = max(lost, 0)
	defer a.takeNoting()()
	note := runstate.SpareRecord{
		FaultSeconds: int64((time.Duration(a.ranLost.Load()) + lost) / time.Second), RedoThrough: redoThrough,
	}
	if err := a.noteSpare(ctx, note); err != nil {
		return err
	}
	a.ranLost.Add(int64(lost))
	a.lost.Add(int64(lost))
	a.NoteReplaced()
	if uint32(redoThrough) > a.redo.Load() {
		a.redo.Store(uint32(redoThrough))
	}
	return nil
}

func (a *actor) noteSpare(_ context.Context, note runstate.SpareRecord) error {
	note.SpareUsed = true
	err := a.patiently("engine/spare-note", func(ctx context.Context) error {
		return a.e.d.State.NoteSpare(ctx, a.fence, a.ref.Org, a.ref.Run, note)
	})
	if err == nil {
		a.spareUsed.Store(true)
	}
	return unavailable(err)
}

// SandboxCalls implements LostWork. The calls and their plans come from the answers of the journal; how they ended from the
// results entries, and for the turn that has none yet from the change rows of the order.
func (a *actor) SandboxCalls(ctx context.Context, after uint64) ([]SandboxCall, error) {
	entries, _, err := a.read()
	if err != nil {
		return nil, err
	}
	type asked struct {
		key   core.ToolKey
		call  *journalv1.ToolCall
		at    time.Time
		share int  // the calls of its answer
		host  bool // it is a call of a move of the host
	}
	calls := map[uint64]asked{}
	found := map[uint64]SandboxCall{}
	ran := func(q asked, result port.ToolResult, known bool, took time.Duration) {
		// A sandbox session marks what a command wrote as outside content; a refusal and the engine's own words are not.
		if known && result.Label != port.LabelOutsideContent {
			return
		}
		c := SandboxCall{Key: q.key, Took: took}
		if known {
			c.Exit, c.Body = OutcomeOf(result), result.Body
		}
		found[Position(q.key)] = c
	}
	for _, e := range entries {
		if e.Kind != journal.KindAnswer && e.Kind != journal.KindResults {
			continue
		}
		body, err := journal.DecodeBody(e.Kind, e.Body)
		if err != nil {
			return nil, err
		}
		switch m := body.(type) {
		case *journalv1.Answer:
			var made []*journalv1.ToolCall
			for _, p := range m.GetParts() {
				if c := p.GetToolCall(); c != nil {
					made = append(made, c)
				}
			}
			for _, c := range made {
				key, err := core.ParseToolKey(c.GetKey())
				// A call through the general tool counts too: a tool of a sandbox outside the core set is reached that way. The
				// plan below finds the tool in the arguments and leaves out what does not run in a sandbox.
				if err != nil || !core.EffectKind(c.GetEffect()).Changes() || Position(key) <= after {
					continue
				}
				calls[Position(key)] = asked{key: key, call: c, at: e.At, share: len(made), host: m.GetHostMove() != 0}
			}
		case *journalv1.Results:
			for _, r := range m.GetResults() {
				at := uint64(m.GetTurn())<<16 | uint64(r.GetNumber())
				c, ok := calls[at]
				if !ok || r.GetAborted() {
					continue
				}
				// A result that moved into an object is not fetched: it only says less about the output.
				result := port.ToolResult{
					Status: port.ToolStatus(r.GetStatus()), Label: port.TrustLabel(r.GetLabel()),
					Body: r.GetBody(), Details: r.GetDetails(),
				}
				ran(c, result, true, max(e.At.Sub(c.at), 0)/time.Duration(c.share))
			}
		}
	}
	rows, err := a.e.d.State.ChangesOfOrder(ctx, a.ref.Org, a.row.Order)
	if err != nil {
		return nil, unavailable(err)
	}
	inside := map[uint64]bool{} // the calls whose rows say that they did not run in a sandbox
	for _, row := range rows {
		at := Position(row.Key)
		if c, ok := calls[at]; ok && c.key == row.Key && !row.Sandbox {
			inside[at] = true
		}
		c, ok := calls[at]
		if _, have := found[at]; have || !ok || c.key != row.Key || !row.Sandbox || row.State != core.ChangeDone {
			continue
		}
		result, readable := toolcall.ReadStoredResult(row.ResultRef)
		if readable && result.Label != port.LabelOutsideContent {
			continue
		}
		found[at] = SandboxCall{Key: c.key}
		if readable {
			// A short form has no exit code, so only failure can be compared.
			found[at] = SandboxCall{Key: c.key, Exit: Outcome{Known: true, Failed: result.Status == port.ToolError}}
		}
	}
	out := make([]SandboxCall, 0, len(found))
	if len(found) == 0 {
		return out, nil
	}
	catalogue, err := a.e.d.Tools.Catalogue(ctx, a.rc.Manifest)
	if err != nil {
		return nil, unavailable(err)
	}
	for at, c := range found {
		call := calls[at].call
		// Planned as the loop planned it: the gateway looks at where a call comes from.
		made := port.ToolCall{
			Number: uint16(call.GetNumber()), ProviderID: call.GetProviderId(), Tool: call.GetTool(),
			Arguments: bytes.Clone(call.GetArguments()), Origin: port.OriginEngineLoop,
		}
		if id := call.GetProviderId(); calls[at].host || len(id) > 5 && id[:5] == "host_" {
			made.Origin = port.OriginHost
		}
		plan, failed := toolcall.PlanCall(ctx, a.e.d.Tools, a.rc, a.loop.tools.Limits, &catalogue, made)
		switch {
		case failed != nil && inside[at]:
			continue // its row says that it did not run in a sandbox
		case failed != nil:
			c.Plan, c.Unplanned = port.ToolPlan{Tool: askedFor(&catalogue, made), Sandbox: true}, true
			out = append(out, c)
			continue
		case !plan.Sandbox:
			continue
		}
		c.Plan = plan
		out = append(out, c)
	}
	slices.SortFunc(out, func(x, y SandboxCall) int { return int(int64(Position(x.Key)) - int64(Position(y.Key))) })
	return out, nil
}

// askedFor is the name of the tool that a call is about: for a call of the general tool the one in its arguments,
// and the name of the call itself where the arguments name none.
func askedFor(catalogue *port.ToolCatalogue, call port.ToolCall) string {
	if call.Tool != catalogue.Run.Name {
		return call.Tool
	}
	args, err := schema.ParseArguments(call.Arguments)
	if err != nil {
		return call.Tool
	}
	v, _ := args.Get("name")
	if name, ok := v.(string); ok && name != "" {
		return name
	}
	return call.Tool
}
