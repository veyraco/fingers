package toolcall

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/toolcall/schema"
)

// plan plans every call of the answer, in call order (GR615). A call that fails gets its result here and never starts.
func (b *batch) plan(ctx context.Context, turn core.Turn, calls []port.ToolCall, rows []runstate.ChangeRow) error {
	if len(calls) == 0 {
		return nil
	}
	catalogue, err := b.d.Tools.Catalogue(ctx, b.rc.Manifest)
	if err != nil {
		return fmt.Errorf("toolcall: the catalogue of the run: %w", err)
	}
	for i, call := range calls {
		it := &item{Planned: Planned{Call: call}, at: i}
		b.items = append(b.items, it)
		plan, failed := PlanCall(ctx, b.d.Tools, b.rc, b.limits, &catalogue, call)
		if failed != nil {
			if err := ctx.Err(); err != nil {
				return err
			}
			it.result = failed
			continue
		}
		it.ok, it.Plan = true, plan
		it.Key = core.ToolKey{Org: b.rc.Org, Run: b.rc.Run, Epoch: b.fence.Epoch, Turn: turn, Call: call.Number}
		if plan.Sandbox && plan.Effect.Changes() {
			it.Key.Epoch = firstEpoch(rows, it.Key, plan.Digest)
		}
	}
	return nil
}

// firstEpoch returns the epoch under which a command of the sandbox was planned first: that of the key, or an older one after
// a takeover. The command may still run in the sandbox under its first key, and under that key its result is found and
// nothing runs twice (FG59). No owner has closed the key, because none knows it. So one command has one row, whoever sends
// it.
func firstEpoch(rows []runstate.ChangeRow, key core.ToolKey, digest core.Digest) core.Epoch {
	first := key.Epoch
	for i := range rows {
		k := rows[i].Key
		if rows[i].Sandbox && rows[i].Digest == digest && k.Run == key.Run && k.Turn == key.Turn && k.Call == key.Call {
			first = min(first, k.Epoch)
		}
	}
	return first
}

// PlanCall brings one call to its canonical form and asks the owner of the tool for the plan: repair, coercion, schema, size.
// A call that fails has a result and no plan. Run does this for every call of an answer. A program that lets a person change
// a call does it once more for the changed one, so that both keep the same rules.
func PlanCall(
	ctx context.Context, tools port.ToolGateway, rc port.RunContext, limits Limits, catalogue *port.ToolCatalogue, call port.ToolCall,
) (port.ToolPlan, *port.ToolResult) {
	tool := call.Tool
	args, err := schema.ParseArguments(call.Arguments)
	if err != nil {
		return port.ToolPlan{}, badArguments(tool, err)
	}
	if tool == catalogue.Run.Name && tool != "" {
		var failed *port.ToolResult
		if tool, args, failed = unwrap(catalogue, args); failed != nil {
			return port.ToolPlan{}, failed
		}
	}
	limit, granted := catalogue.Limits[tool]
	definition := definitionOf(catalogue, tool)
	if tool == "" || definition == nil && !granted {
		return port.ToolPlan{}, notFound(catalogue, tool)
	}
	args = repair(tool, args)
	if definition != nil && len(definition.Schema) > 0 {
		var failed *port.ToolResult
		if args, failed = validate(definition, args, limit.MaxResultBytes); failed != nil {
			return port.ToolPlan{}, failed
		}
	}
	canonical, failed := limits.withDefaults().canonical(tool, args)
	if failed != nil {
		return port.ToolPlan{}, failed
	}
	call.Tool, call.Arguments = tool, canonical
	plan, err := tools.Plan(ctx, rc, call)
	if err != nil {
		return port.ToolPlan{}, serviceFailed(tool, err)
	}
	if err := checkPlan(tool, plan); err != nil {
		return port.ToolPlan{}, internalError(tool, err)
	}
	if plan.Sandbox && bytes.Contains(plan.Canonical, []byte(rawValueMember)) {
		return port.ToolPlan{}, badArguments(tool, errors.New("a member has a reserved name"))
	}
	plan.Origin = call.Origin // the engine's word, not the gateway's (port.ToolPlan)
	return plan, nil
}

// rawValueMember is a member name that the JSON reader of the tool host takes for a sign of its own (docs/built/FX-38.md).
const rawValueMember = `"$serde_json::private::RawValue":`

// unwrap takes the real call out of a call of the general tool, which has no key of its own (RC91). The arguments may
// also come as a text that holds the object.
func unwrap(catalogue *port.ToolCatalogue, args *schema.Object) (string, *schema.Object, *port.ToolResult) {
	general := &catalogue.Run
	if v, _ := args.Get("arguments"); v != nil {
		if src, ok := v.(string); ok {
			if inner, err := schema.ParseArguments([]byte(src)); err == nil {
				args = args.With("arguments", inner)
			}
		}
	}
	if len(general.Schema) > 0 {
		var failed *port.ToolResult
		if args, failed = validate(general, args, 0); failed != nil {
			return "", nil, failed
		}
	}
	v, _ := args.Get("name")
	tool, _ := v.(string)
	if tool == general.Name {
		return "", nil, notFound(catalogue, tool)
	}
	inner := schema.NewObject(nil, nil)
	if v, ok := args.Get("arguments"); ok && v != nil {
		if inner, ok = v.(*schema.Object); !ok {
			return "", nil, badArguments(tool, schema.ErrNotObject)
		}
	}
	return tool, inner, nil
}

func definitionOf(catalogue *port.ToolCatalogue, tool string) *port.ToolDef {
	for _, list := range [...][]port.ToolDef{catalogue.Core, catalogue.Deferred} {
		for i := range list {
			if list[i].Name == tool {
				return &list[i]
			}
		}
	}
	if catalogue.Search.Name == tool {
		return &catalogue.Search
	}
	return nil
}

// validate coerces the arguments and checks them against the schema of the tool. The text of the errors is cut to
// limit, because a list of thousands of values can fail thousands of times.
func validate(definition *port.ToolDef, args *schema.Object, limit int) (*schema.Object, *port.ToolResult) {
	s, err := schema.Compile(definition.Schema)
	if err != nil {
		return nil, internalError(definition.Name, err)
	}
	v, errs, err := s.Check(args)
	if err != nil {
		return nil, internalError(definition.Name, err)
	}
	if len(errs) > 0 {
		r := failure(schema.Message(definition.Name, errs), nil)
		cut(r, limit)
		return nil, r
	}
	coerced, ok := v.(*schema.Object)
	if !ok {
		return nil, badArguments(definition.Name, schema.ErrNotObject)
	}
	return coerced, nil
}

// canonical returns the one form of the arguments that is digested, journaled and sent, unless they are above a cap
// (DV-21) or have no such form.
func (l Limits) canonical(tool string, args *schema.Object) ([]byte, *port.ToolResult) {
	limit := l.ArgumentBytes
	encoded, values, err := schema.Append(nil, args, limit)
	switch {
	case errors.Is(err, schema.ErrTooLong): // nobody knows how long, because the text was not written to its end
		return nil, tooLarge(tool, "more than "+strconv.Itoa(limit), limit)
	case err != nil:
		return nil, badArguments(tool, err)
	case values > l.ArgumentValues:
		return nil, tooLarge(tool, strconv.Itoa(len(encoded)), limit)
	}
	canonical, err := core.CanonicalJSON(encoded)
	if err != nil {
		return nil, badArguments(tool, err)
	}
	return canonical, nil
}

// checkPlan refuses a plan that breaks the contract of port.ToolPlan. A wrong digest would let a second attempt repeat
// a change, and a wrong effect would run a change beside other calls.
func checkPlan(tool string, p port.ToolPlan) error {
	switch {
	case p.Tool != tool:
		return fmt.Errorf("toolcall: the plan of %q names %q", tool, p.Tool)
	case !p.Effect.Valid():
		return errors.New("toolcall: the plan has no effect")
	case p.Effect.Changes() && p.Scope != core.ScopeInside && p.Scope != core.ScopeOutside:
		return errors.New("toolcall: the plan of a change has no scope")
	case !p.Approval.Valid():
		return errors.New("toolcall: the plan does not say what the call waits for")
	case p.Script && (p.Sandbox || p.Effect != core.EffectReads):
		return errors.New("toolcall: a script changes nothing itself and runs in no sandbox")
	case p.Digest != core.DigestOf(p.Tool, p.Canonical):
		return errors.New("toolcall: the digest of the plan is not that of its arguments")
	}
	return nil
}

// write writes the answer and the change rows at the same moment and waits for both (FG33).
func (b *batch) write(ctx context.Context) error {
	keyed := make([]Planned, 0, len(b.items))
	var changing []*item
	for _, it := range b.items {
		if !it.ok {
			continue
		}
		keyed = append(keyed, it.Planned)
		if it.changes() && it.earlier == nil {
			changing = append(changing, it)
		}
	}
	b.d.RT.Point("toolcall/planned")
	if len(changing) == 0 {
		return b.d.WriteAnswer(ctx, keyed)
	}
	if need := b.outside(changing); need != nil {
		return b.writeAfter(ctx, keyed, changing, need)
	}
	written := b.d.RT.NewQueue(1)
	b.d.RT.Go("toolcall/rows", func() { written.Put(b.writeRows(ctx, changing)) })
	answerErr := b.d.WriteAnswer(ctx, keyed)
	rows, _ := written.Take(-1)
	rowsErr, _ := rows.(error)
	b.d.RT.Point("toolcall/written")
	if answerErr != nil {
		return answerErr
	}
	return b.fenced(rowsErr, changing[0].at)
}

// acts reports whether a call changes something outside of the platform.
func acts(it *item) bool {
	return it.changes() && !it.Plan.Sandbox && it.Plan.Scope == core.ScopeOutside
}

// outside returns what has to happen before the rows of calls are written, nil when nothing has to.
func (b *batch) outside(calls []*item) func(context.Context) (string, error) {
	if b.d.Outside == nil || !slices.ContainsFunc(calls, acts) {
		return nil
	}
	return b.d.Outside()
}

// writeAfter is write when something has to happen before an act outside has its row: the answer first, then need, then the
// rows. When need refuses, the calls that act outside get its text and no row.
func (b *batch) writeAfter(
	ctx context.Context, keyed []Planned, changing []*item, need func(context.Context) (string, error),
) error {
	if err := b.d.WriteAnswer(ctx, keyed); err != nil {
		return err
	}
	changing, err := b.first(ctx, changing, need)
	if err != nil || len(changing) == 0 {
		return err
	}
	return b.fenced(b.writeRows(ctx, changing), changing[0].at)
}

// first runs need and returns the calls that may get their rows.
func (b *batch) first(
	ctx context.Context, calls []*item, need func(context.Context) (string, error),
) ([]*item, error) {
	refusal, err := need(ctx)
	if err != nil || refusal == "" {
		return calls, err
	}
	var rest []*item
	for _, it := range calls {
		if acts(it) {
			it.result = failure(strings.ReplaceAll(refusal, "{{name}}", it.Plan.Tool), nil)
			continue
		}
		rest = append(rest, it)
	}
	return rest, nil
}

// fenced turns runstate.ErrFenced into the verdict and returns every other error.
func (b *batch) fenced(err error, at int) error {
	if errors.Is(err, runstate.ErrFenced) {
		b.end(Fenced, at)
		return nil
	}
	return err
}

// writeRows writes the change rows of calls in one step, and with them what the run has read. When a call is run again after
// an approval, or a command of the sandbox after a takeover, its row is there already, and counts when it is the row of the
// same call.
func (b *batch) writeRows(ctx context.Context, calls []*item) error {
	plans := make([]runstate.ChangePlan, len(calls))
	for i, it := range calls {
		plans[i] = runstate.ChangePlan{
			Key: it.Key, Order: b.rc.Order, RootOrder: b.rc.RootOrder, Tool: it.Plan.Tool, Target: it.Plan.Target,
			Digest: it.Plan.Digest, Scope: it.Plan.Scope, Effect: it.Plan.Effect, Sandbox: it.Plan.Sandbox,
			Money: it.Plan.Money,
		}
	}
	var flags runstate.Flags
	if b.d.Flags != nil {
		flags = b.d.Flags()
	}
	outcomes, err := b.d.State.PlanChanges(ctx, b.fence, b.rc.Org, plans, flags)
	if err != nil {
		return err
	}
	if len(outcomes) != len(plans) {
		return errors.New("toolcall: the store did not answer for every change row")
	}
	b.written = b.written.Join(flags)
	for i, it := range calls {
		switch outcome := outcomes[i]; outcome.Result {
		case runstate.PlanWritten:
			it.row = core.ChangePlanned
		case runstate.PlanExists:
			if outcome.Row.Digest != it.Plan.Digest {
				it.result = internalError(it.Plan.Tool, errors.New("toolcall: the key of the call has a row with another digest"))
				continue
			}
			it.row = outcome.Row.State
		default:
			return runstate.ErrFenced
		}
	}
	return nil
}

// seen is what the run has read up to now: what it had when the answer came, and what its calls that have a result brought.
func (b *batch) seen() runstate.Flags {
	var f runstate.Flags
	if b.d.Flags != nil {
		f = b.d.Flags()
	}
	for _, it := range b.items {
		if it.result != nil {
			f = f.Join(runstate.Flags{PrivateRead: it.result.Private, Hosts: it.result.Hosts})
		}
	}
	return f
}

// carry writes what the run has read once more before a call that changes something starts, when it has read more than the
// order was told with the change rows: a sub-job never starts with fewer flags than its order has (FG51). The row of the
// call is there already, so the write changes the flags and nothing else. wrote says that there was a write.
func (b *batch) carry(ctx context.Context, it *item) (wrote bool, err error) {
	now := b.seen()
	if b.written.Holds(now) {
		return false, nil
	}
	plan := runstate.ChangePlan{
		Key: it.Key, Order: b.rc.Order, RootOrder: b.rc.RootOrder, Tool: it.Plan.Tool, Target: it.Plan.Target,
		Digest: it.Plan.Digest, Scope: it.Plan.Scope, Effect: it.Plan.Effect, Sandbox: it.Plan.Sandbox,
		Money: it.Plan.Money,
	}
	if _, err := b.d.State.PlanChanges(ctx, b.fence, b.rc.Org, []runstate.ChangePlan{plan}, now); err != nil {
		return true, err
	}
	b.written = b.written.Join(now)
	return true, nil
}
