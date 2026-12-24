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
//     the key, and when making the change again does no harm and the owner says nothing.
//   - A row that is planned for a call in the sandbox (runstate.ChangeRow.Sandbox): nobody is asked, because no owner knows the
//     key, and one that is asked would say of a command that may have run that it did not. The run goes on.
//   - Nothing but the word of the owner makes a row done or refused. Without it nobody knows.
package unanswered

import (
	"context"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/toolcall"
)

// Owners asks the owners of the tools about the calls of one run.
type Owners struct {
	Tools port.ToolGateway
	Run   port.RunContext
	// Try calls fn a few times until it succeeds, and reports whether it did. what names the question, for a point of the
	// simulator. The error is that of a lost shard.
	Try func(what string, fn func(ctx context.Context) error) (bool, error)
}

// Fate is what is known about a call whose answer is not in the journal.
type Fate struct {
	State  core.ChangeState // what the row may say
	Result string           // what the row keeps of the change (toolcall.StoredResult); only of an outside one that was made
	Said   bool             // the owner was asked and said so, and the row has to be written
	GoesOn bool             // the run may go on under its own id
}

// Fate applies the rule to a row. The caller has seen that the answer of the row is not in the journal.
func (o Owners) Fate(c *runstate.ChangeRow) (Fate, error) {
	if c.State != core.ChangePlanned {
		return Fate{State: c.State, GoesOn: c.State == core.ChangeRefused}, nil
	}
	f, err := o.Close(c)
	if err != nil {
		return f, err
	}
	f.GoesOn = f.State == core.ChangeRefused || !f.Said && (c.Sandbox || c.Effect == core.EffectRepeatable)
	return f, nil
}

// Close asks the owner of a tool what became of a call and closes its key for ever (FG59, RC26). Said is false when nobody
// said anything; the state is unknown then. GoesOn is not set. The error is that of a lost shard.
func (o Owners) Close(c *runstate.ChangeRow) (Fate, error) {
	f := Fate{State: core.ChangeUnknown}
	if c.Sandbox {
		return f, nil
	}
	var out port.CloseOutcome
	said, err := o.Try("close-key", func(ctx context.Context) (err error) {
		out, err = o.Tools.CloseKey(ctx, o.Run, c.Tool, c.Key)
		return err
	})
	if err != nil || !said {
		return f, err
	}
	f.Said = true
	switch {
	case out.State == port.CloseRefused:
		f.State = core.ChangeRefused
	case out.Done(): // a result of any other status is no answer of the tool, so it does not say that the change was made
		f.State = core.ChangeDone
		if runstate.KeepsResult(c.Scope, c.Sandbox, f.State) {
			f.Result = toolcall.StoredResult(out.Result)
		}
	}
	return f, nil
}
