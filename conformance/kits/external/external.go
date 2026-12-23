// Package external is the conformance kit for a worker of the external loop: the program outside the engine that runs the
// loop of a vendor's SDK for it (FG8, RC82, FP3). The rules are in docs/architecture/external-loop.md, "What the worker has
// to keep"; the number of a finding is the number of the rule.
//
// The kit plays both sides of the worker: the engine that starts its loops and answers their requests, and the model that
// the SDK asks. So it says what a loop does, and it sees what a session holds when the next loop goes on from it. The
// entries of a session are never read.
//
// The kit cannot see whether a worker really lost a batch that it calls lost, nor what its SDK does without the engine and
// the model.
package external

import (
	"context"
	"errors"
	"time"

	"github.com/veyraco/fingers/conformance/kits"
	"github.com/veyraco/fingers/core"
	enginev1 "github.com/veyraco/fingers/gen/veyra/fingers/engine/v1"
	"github.com/veyraco/fingers/port"
)

// GiveUpAfter is the time without an answer after which a worker ends a loop by itself (rule 2).
const GiveUpAfter = 15 * time.Minute

// LeastGiveUp is the shortest time that Subject.GiveUp can have. The kit holds an answer back for up to 20 seconds, and a
// worker that counts this time as silence must not end its loop meanwhile.
const LeastGiveUp = 30 * time.Second

// What Engine answers instead of a result, besides port.ErrOldStart. Neither is an answer: the worker sends the request
// again. Any other error means that no answer came, and is treated the same.
var (
	// ErrNoLoop means that nobody takes requests of the run at this moment.
	ErrNoLoop = errors.New("external: no external loop of this run is served here")
	// ErrLost means that the copy that was asked does not hold the run, or may not hold it any more.
	ErrLost = errors.New("external: the run is held by another copy")
)

// Engine is what the worker sends its three requests to: the external operations of the engine service (FG8, RC82). The kit
// implements it. The error port.ErrOldStart says that the start of the loop is over.
//
// The requests have to come in the order in which the worker sent them, and a context that ends has to reach the kit.
type Engine interface {
	ExternalToolCall(ctx context.Context, in *enginev1.ExternalToolCallRequest) (*enginev1.ExternalToolCallResponse, error)
	MirrorSession(ctx context.Context, in *enginev1.MirrorSessionRequest) (*enginev1.MirrorSessionResponse, error)
	EndExternalLoop(ctx context.Context, in *enginev1.EndExternalLoopRequest) (*enginev1.EndExternalLoopResponse, error)
}

// Model is the model that the loops of the worker ask (FG8). The kit implements it. The subject asks it once for each turn of
// a loop, and answers by itself what its SDK asks a model beside the loop.
type Model interface {
	Answer(ctx context.Context, in Ask) (Turn, error)
}

// Ask is one question of a loop to its model (FG8).
type Ask struct {
	Org   core.OrgID
	Run   core.RunID
	Start string // the id of the start of the loop that asks
	Model string // the model that is asked, as port.ConnectionRef names it
	// Tools has every tool that the model is offered, also one that the engine never named. A tool of the engine has the
	// name that it has in port.ExternalStart.
	Tools []string
	// Shown is what the model is shown: system prompt, messages, results. The body of the SDK's request will do. The kit
	// looks for words in it that hold only lower-case letters, digits and hyphens.
	Shown []byte
}

// Turn is the model's answer (FG8). The loop is finished after a turn without calls.
type Turn struct {
	Text  string
	Calls []ModelCall
}

// ModelCall is one tool call of a Turn (FG8). An ID is unique within a session. A later loop of the same run may see it once
// more, when it goes on from a session that does not hold the turn.
type ModelCall struct {
	ID        string
	Tool      string
	Arguments []byte // a JSON object
}

// Subject is the worker under test and what the kit needs to know about it (FP3).
type Subject struct {
	// Runtime gives the kit its time. The worker must measure its time on the same clock.
	Runtime core.Runtime
	// Connect returns the worker as an engine copy sees it. Its loops send their requests to e and ask m. It is called once.
	Connect func(e Engine, m Model) (port.ExternalLoop, error)
	// Run returns the context of a new run, as the engine would hand it to the worker.
	Run func() (port.RunContext, error)
	// Conn is the connection and the model that the loops are started with.
	Conn port.ConnectionRef
	// GiveUp is how long a loop goes on without an answer. Zero means GiveUpAfter, as the rule says. A worker that is tested
	// on a real clock may be built with less; the report then says that the 15 minutes were not looked at. It is never less
	// than LeastGiveUp, and the worker sends a request without an answer again after a quarter of it at the latest.
	GiveUp time.Duration
	// LoseBatch makes the worker lose the next batch of a run, as it would when its SDK or its own memory fails. It is nil
	// for a worker that cannot do so on purpose.
	LoseBatch func(org core.OrgID, run core.RunID) error
	// Restart takes the memory of the worker away, as a crash of its process does. The worker serves on afterwards. It is nil
	// for a worker that cannot do so on purpose.
	Restart func() error
}

// Run plays every case against the subject. On a real clock it takes about three minutes and six times GiveUp. It
// stops every loop that it started.
func Run(ctx context.Context, s Subject) kits.Report {
	switch {
	case s.Runtime == nil || s.Connect == nil || s.Run == nil:
		return kits.Unusable("it needs a runtime, a way to connect and a way to make a run")
	case s.Conn.Model == "":
		return kits.Unusable("it needs the connection and the model of its loops")
	case s.GiveUp != 0 && (s.GiveUp < LeastGiveUp || s.GiveUp > GiveUpAfter):
		return kits.Unusable("a loop without an answer is given up after %s, or sooner in a test, but not before %s",
			GiveUpAfter, LeastGiveUp)
	}
	if s.GiveUp == 0 {
		s.GiveUp = GiveUpAfter
	}
	d := &desk{rt: s.Runtime, runs: map[ref]*run{}}
	worker, err := s.Connect(d, d)
	if err != nil || worker == nil {
		return kits.Unusable("there is no worker: %v", err)
	}
	report := kits.Play(cases(ctx, s, d, worker))
	if s.GiveUp != GiveUpAfter {
		report.Skipped = append(report.Skipped, kits.Skipped{
			Case: "the 15 minutes of rule 2", Why: "the worker was built to give up after " + s.GiveUp.String(),
		})
	}
	return report
}
