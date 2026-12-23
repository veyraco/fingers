// Package unanswered holds one rule in one place: what a run may do when it comes back and has a change row whose answer is
// not in its journal (FG33, FG58, FG59). The engine asks it for every run that it takes up, also one that was parked
// (engine/actor.go, begin), and recovery for every run that it takes over (engine/recovery/run.go, lost).
//
// The answer of the model is confirmed in the journal before the first of its calls starts, and the change rows are written
// at the same moment as the answer. So such a row has one of two reasons: the answer never came in, and no call of it ever
// started; or it was confirmed and the journal has lost it, and then the change may have been made. The run cannot tell them
// apart. Therefore:
//
//   - A row that says done or unknown: a call started, so an entry is lost. The run does not go on under its own id, because
//     its new calls would not be compared with its own changes.
//   - A row that is planned: the owner of the tool is asked first, and closes the key. The run goes on when the owner refuses
//     the key, when making the change again does no harm and the owner says nothing, and for a call that is known to work in
//     the sandbox, whose key nobody can be asked about.
//   - Nothing but the word of the owner makes a row done or refused. Without it nobody knows.
package unanswered

import (
	"context"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

// Owners asks the owners of the tools about the calls of one run.
type Owners struct {
	Tools port.ToolGateway
	Run   port.RunContext
	// Try calls fn a few times until it succeeds, and reports whether it did. what names the question: "plan" or
	// "close-key". The error is that of a lost shard.
	Try func(what string, fn func(ctx context.Context) error) (bool, error)
}

// Fate is what is known about a call whose answer is not in the journal.
type Fate struct {
	State  core.ChangeState // what the row may say
	Said   bool             // the owner was asked and said so, and the row has to be written
	GoesOn bool             // the run may go on under its own id
}

// Fate applies the rule to a row. The caller has seen that the answer of the row is not in the journal.
func (o Owners) Fate(c *runstate.ChangeRow) (Fate, error) {
	if c.State != core.ChangePlanned {
		return Fate{State: c.State, GoesOn: c.State == core.ChangeRefused}, nil
	}
	at, err := o.where(c)
	if err != nil {
		return Fate{State: core.ChangeUnknown}, err
	}
	state, said, err := o.ask(c, at)
	return Fate{
		State: state, Said: said,
		GoesOn: err == nil && (state == core.ChangeRefused || !said && (at == inSandbox || c.Effect == core.EffectRepeatable)),
	}, err
}

// Close asks the owner of a tool what became of a call and closes its key for ever (FG59, RC26). said is false when nobody
// said anything; the state is unknown then. The error is that of a lost shard.
func (o Owners) Close(c *runstate.ChangeRow) (state core.ChangeState, said bool, err error) {
	at, err := o.where(c)
	if err != nil {
		return core.ChangeUnknown, false, err
	}
	return o.ask(c, at)
}

func (o Owners) ask(c *runstate.ChangeRow, at place) (state core.ChangeState, said bool, err error) {
	if at != atGateway {
		return core.ChangeUnknown, false, nil
	}
	var out port.CloseOutcome
	said, err = o.Try("close-key", func(ctx context.Context) (err error) {
		out, err = o.Tools.CloseKey(ctx, o.Run, c.Tool, c.Key)
		return err
	})
	switch {
	case err != nil || !said:
		return core.ChangeUnknown, false, err
	case out.State == port.CloseRefused:
		return core.ChangeRefused, true, nil
	case out.State == port.CloseDone:
		switch out.Result.Status {
		case port.ToolOK, port.ToolReplayed, port.ToolError:
			return core.ChangeDone, true, nil
		} // any other status is no answer of the tool, so it does not say that the change was made
	}
	return core.ChangeUnknown, true, nil
}

// place says who knows the key of a call.
type place uint8

const (
	notKnown  place = iota // the gateway gave no plan, so nobody can be asked
	inSandbox              // the call works in the sandbox; the gateway does not know its key
	atGateway              // the owner behind the tool gateway
)

// where finds out who knows the key of a call. The tool gateway is never asked to close the key of a call in the sandbox: it
// does not know it, and would say of a command that may have run that it did not. The row does not tell, so a call of the
// same tool is planned once more. Its arguments may be lost, and planning runs nothing, so it has none. When that gives no
// plan, only a change in an outside system is taken for one that the gateway knows. Not known is not "in the sandbox".
func (o Owners) where(c *runstate.ChangeRow) (place, error) {
	call := port.ToolCall{
		Number: c.Key.Call, ProviderID: "recovery", Tool: c.Tool, Arguments: []byte("{}"), Origin: port.OriginEngineLoop,
	}
	if o.Run.Loop == core.LoopSDK { // the gateway may refuse a call that names the wrong loop
		call.Origin, call.ExternalID = port.OriginSDKLoop, call.ProviderID
	}
	var plan port.ToolPlan
	planned, err := o.Try("plan", func(ctx context.Context) (err error) {
		plan, err = o.Tools.Plan(ctx, o.Run, call)
		return err
	})
	switch {
	case err != nil:
		return notKnown, err
	case planned && plan.Sandbox:
		return inSandbox, nil
	case planned || c.Scope == core.ScopeOutside:
		return atGateway, nil
	}
	return notKnown, nil
}
