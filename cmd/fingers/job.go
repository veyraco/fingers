package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/anthropic"
	"github.com/veyraco/fingers/dialect/openaichat"
	"github.com/veyraco/fingers/dialect/openairesponses"
	"github.com/veyraco/fingers/ee/saving"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/engine/compact"
	"github.com/veyraco/fingers/engine/compact/control"
	"github.com/veyraco/fingers/engine/lifecycle"
	"github.com/veyraco/fingers/engine/recovery"
	"github.com/veyraco/fingers/engine/sandbox"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/journal"
	journalmem "github.com/veyraco/fingers/journal/mem"
	"github.com/veyraco/fingers/local"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/prompt"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/server"
	"github.com/veyraco/fingers/shard"
)

// historyDays is how long the history of a job of this program stays. A platform takes the number of its plan.
const historyDays = 30

const (
	promptMemory  = 16 << 20 // bytes of prompt parts that a job keeps
	activeSeconds = 24 * 3600
	doneCheck     = "done" // the check of every job; its answer is always yes, because the person who reads the answer decides
	jobLook       = 5 * time.Millisecond
	drainFor      = shard.HandOverLimit + 15*time.Second
)

// machine is what all jobs of one session share: the stand-ins for the parts of a platform (keys, proofs, objects), one
// organization that exists only here, and what really acts, the model and the tools.
//
// Nothing of it is written to a disk. The organization is new for every session, so two sessions of one process never see an
// object of each other.
type machine struct {
	rt    core.Runtime
	ids   *core.IDSource
	host  *fake.Host
	org   core.OrgID
	model port.ModelStepper
	// tools makes the owner of the tools and the sandbox of one job. Tests put their own here, so that they need no tool host.
	tools func() (port.ToolGateway, port.SandboxBroker)
	log   func(what string, err error) // names a thing, and never a text of the conversation; it must not wait
}

// direct puts a model path in the place of a fake model.
type direct struct{ port.ModelStepper }

// Connect implements fake.Model.
func (d direct) Connect(core.Runtime) port.ModelStepper { return d.ModelStepper }

func newMachine(
	rt core.Runtime, model port.ModelStepper, tools func() (port.ToolGateway, port.SandboxBroker), log func(string, error),
) (*machine, error) {
	m := &machine{rt: rt, ids: core.NewIDs(rt), model: model, tools: tools, log: log}
	var err error
	if m.host, err = fake.NewHost(rt, direct{model}); err != nil {
		return nil, err
	}
	err = m.host.Proofs.Set(doneCheck, port.ProofResult{
		State: port.ProofProved, Evidence: port.Evidence{Kind: core.ProofOutsideEvent, ID: "fingers"},
	})
	if err != nil {
		return nil, err
	}
	m.org, err = m.ids.New()
	return m, err
}

// jobSpec is what one job does. Everything in it stays as it is until the job has ended.
type jobSpec struct {
	defs    port.Definitions
	doc     *port.Manifest
	order   []dialect.ContentPart
	workDir string
	saver   bool
	// idle is how long a model may say nothing, in a step and in a call for a summary; zero: 120 s.
	idle  time.Duration
	watch func(engine.Event)
	calls engine.CallHook
	// check, when it is set, sends the model back once before the end (selfChecker). It says whether a limit is reached.
	check func() (stopped bool)
	tools port.ToolGateway
	boxes port.SandboxBroker
	// model stands around the model path: that of the answers, and that of the calls that write a summary.
	model func(next port.ModelStepper, summary bool) port.ModelStepper
	// context stands around the control that keeps the conversation short enough.
	context func(engine.ContextControl) engine.ContextControl
}

// job is one engine copy with one run: the answer to one prompt. A run of the engine has one order, so the next prompt is a
// new job, which gets the conversation before it from the session. That is also why a changed prompt or changed tools need
// nothing more: every job builds its own prefix (GR650, GR674).
type job struct {
	m       *machine
	ref     journal.Ref
	engine  *engine.Engine
	server  *server.Server
	journal interface {
		journal.SweptStore
		journal.Signals
	}
	sealer journal.Sealer
	state  *local.State
	life   *lifecycle.Lifecycle
}

// lease lets the engine ask a keeper that can only be made after it.
type lease struct{ *shard.Keeper }

// orderText is the message of the one order.
type orderText []dialect.ContentPart

// Message implements engine.OrderMessages.
func (o orderText) Message(context.Context, port.RunContext) ([]dialect.ContentPart, error) {
	return o, nil
}

// families are the request families that this program speaks.
var families = map[string]dialect.Family{
	dialect.OpenAIChat: openaichat.Family{}, dialect.AnthropicMessages: anthropic.Family{},
	openairesponses.Name: openairesponses.Family{},
}

// newJob wires the copy of a job. Nothing runs before start.
func (m *machine) newJob(s jobSpec) (*job, error) {
	p := m.host.Connect(m.rt)
	p.Definitions = s.defs
	p.Tools, p.Sandbox = s.tools, s.boxes

	manifest, err := fake.Seal(m.org, s.doc)
	if err != nil {
		return nil, err
	}
	rc, err := m.host.Run(m.ids, m.org, manifest)
	if err != nil {
		return nil, err
	}
	doc, err := json.Marshal(rc.Manifest.Doc)
	if err != nil {
		return nil, err
	}
	state, err := local.NewState(m.rt, runstate.OrderRow{
		Org: rc.Org, ID: rc.Order, Kind: rc.OrderKind, RunKind: rc.Kind, Priority: rc.Priority, AgentInstallation: rc.Installation,
		TaskID: rc.Task, StartedBy: rc.StartedBy, PrincipalRef: rc.Principal, ProofKind: core.ProofOutsideEvent,
		CapActiveSeconds: activeSeconds, LongestRunSeconds: activeSeconds, AttemptsAllowed: 1, DoneCheck: doneCheck,
	}, runstate.RunRow{
		Org: rc.Org, ID: rc.Run, Order: rc.Order, Loop: rc.Loop, Manifest: doc, ManifestHash: rc.Manifest.Hash, JobHandle: rc.Handle,
	})
	if err != nil {
		return nil, err
	}
	id, err := m.ids.New() // the lease of an earlier job is not ours
	if err != nil {
		return nil, err
	}

	store := journalmem.New(m.rt)
	j := &job{
		m: m, ref: journal.Ref{Org: rc.Org, Run: rc.Run}, journal: store, sealer: journal.NewSealer(m.rt, p.KeyRing), state: state,
	}
	held := &lease{}
	boxes := sandbox.New(sandbox.Deps{RT: m.rt, Broker: p.Sandbox, State: state.Store, Lease: held})
	j.life = lifecycle.New(lifecycle.Deps{
		RT: m.rt, Lease: held, State: state.Store, Journal: store, Sealer: j.sealer, Objects: p.Objects, Proof: p.Proof,
		Sandbox:     boxes,
		HistoryDays: func(context.Context, core.OrgID) (int, error) { return historyDays, nil },
	})
	var keep engine.ContextControl = control.New(control.Deps{
		RT: m.rt, Model: s.model(p.Model, true), Defs: p.Definitions, Families: families, Saver: saverOf(s.saver, s.workDir),
		Idle: s.idle,
	})
	if s.context != nil {
		keep = s.context(keep)
	}
	var life engine.Lifecycle = j.life
	if s.check != nil {
		life = &selfChecker{Lifecycle: j.life, stopped: s.check}
	}
	j.engine = engine.New(engine.Deps{
		// Without Memory the engine never gives up the conversation of a run that waits. It would build it anew without the
		// carried blocks (earlier).
		RT: m.rt, Copy: id, Config: engine.Config{ModelIdle: s.idle}, Lease: held,
		Journal: store, Signals: store, Sealer: j.sealer, State: state.Store,
		Prompt: prompt.New(p.Definitions, p.Tools, families, promptMemory), Families: families,
		Model: s.model(p.Model, false), Tools: p.Tools, Defs: p.Definitions, Memory: p.Memory, Objects: p.Objects, Tokens: p.Tokens,
		Access: p.Access, Live: p.Live, Steps: p.Records, Updates: p.Updates, Orders: orderText(s.order),
		Hooks: engine.Hooks{
			Lifecycle: life,
			Recovery: recovery.New(recovery.Deps{
				RT: m.rt, Copy: id, Lease: held, Journal: store, Signals: store, Sealer: j.sealer, State: state.Store,
				Tools: p.Tools, Lifecycle: j.life,
			}),
			Context: keep, Sandbox: boxes, Calls: s.calls,
		},
		Watch: func(_ core.RunID, e engine.Event) {
			if s.watch != nil {
				s.watch(e)
			}
		},
	})
	held.Keeper = shard.New(m.rt, state.Store, id, shard.Config{Zone: "local", Address: "http://127.0.0.1"}, j.engine)
	j.server, err = server.New(server.Deps{
		RT: m.rt, Copy: id, Zone: "local", Version: version, Shards: 1, Engine: j.engine, Keeper: held.Keeper, State: state.Store,
		Contract: func(context.Context) (int, error) { return runstate.ContractVersion, nil }, // the store was made a moment ago
		Journal: func(ctx context.Context) error {
			return store.Closed(ctx, time.Time{}, func(journal.Ref) error { return nil })
		},
		Sweeper: journal.Sweeper{Store: store, Clock: m.rt, Ready: j.life.Ready, Relist: j.life.Relist}, Packing: j.life.Stats,
		Alarm: func(a server.Alarm) { m.log("alarm "+a.Name, nil) },
		Log:   m.log,
	})
	return j, err
}

// saverOf returns what makes the token saver of a job.
func saverOf(on bool, workDir string) func(control.Setup) compact.Saver {
	if !on {
		return func(control.Setup) compact.Saver { return compact.SaveNothing{} }
	}
	return func(s control.Setup) compact.Saver {
		return saving.New(saving.Config{
			Counter: s.Counter, Model: s.CounterModel, CompactAt: int(s.Model.CompactAt), KeepRecentTokens: s.KeepTokens,
			WorkDir: workDir,
		})
	}
}

// errWaits is the end of a job that waits for something that nobody on this machine gives it.
type errWaits struct{ reason string }

func (e errWaits) Error() string { return "the run waits: " + e.reason }

// parkedFor says in words why a run waits.
func parkedFor(why core.ParkReason) string {
	switch why {
	case core.ParkApproval:
		return "a person has to approve a call"
	case core.ParkAnswer:
		return "a person has to answer a question"
	case core.ParkSubJob:
		return "a sub-job has not ended"
	case core.ParkBudgetLease:
		return "the budget lease could not be renewed"
	case core.ParkConnectionRemoved:
		return "the connection of the model was removed"
	case core.ParkProviderDown:
		return "no model of the run answers"
	case core.ParkUsageQuotaDown:
		return "the limits of the run cannot be asked"
	case core.ParkNeedsApprovalAgain:
		return "a right was taken away, and a person has to approve again"
	case core.ParkChangeUnknown:
		return "nobody knows whether a change was made, and a person has to look"
	case core.ParkIdle:
		return "it gave its place back while it was idle"
	case core.ParkJournalUnavailable:
		return "the journal of the run cannot be written"
	case core.ParkEmergencyStop:
		return "an emergency stop names this run"
	case core.ParkOrganizationMove:
		return "the organization is being moved"
	case core.ParkServiceDown:
		return "a service that the run needs does not answer"
	case core.ParkModelConnection:
		return "the connection of the model needs a person"
	case core.ParkHostHolds:
		return "the host holds a call back"
	case core.ParkEarlierPayment:
		return "a person has to approve a payment that an earlier attempt may have made"
	case core.ParkNoProgress:
		return "it did not get further, and a person has to say whether it goes on"
	case core.ParkQuote:
		return "its new quote has to be approved"
	case core.ParkHandleUnavailable:
		return "the handle of the job cannot be opened"
	case core.ParkDefinitionUnreadable:
		return "a definition of the run cannot be read"
	case core.ParkConversationTooLong:
		return "the conversation is too long, and no model of the run made a summary"
	}
	return "for a reason that this program has no words for"
}

// play starts the job and returns when it is over, packed and given up by its copy: after play nothing of it runs, no event of
// it comes, and its record was written. The outcome is that of its row. A record that cannot be written is an error, and then the
// tries to write it go on behind play for a while.
//
// The end of ctx stops the job as a person would. A job that parks is over too: errWaits says why.
func (j *job) play(ctx context.Context) (outcome core.Outcome, err error) {
	// The stop is a signal, so the run ends in order. Its last writes need a context that still lives.
	alive := context.WithoutCancel(ctx)
	if err := j.server.Start(alive); err != nil {
		return 0, err
	}
	outcome, err = j.wait(ctx)

	end, cancel := context.WithTimeout(alive, drainFor)
	defer cancel()
	err = errors.Join(err, j.server.Drain(end)) // it also waits until the record is packed
	if s := j.engine.Stats(); s.Panics > 0 {
		err = errors.Join(err, fmt.Errorf("%d faults in the program: %s", s.Panics, firstLine(s.LastPanic)))
	}
	if s := j.life.Stats(); s.NotPacked > 0 {
		err = errors.Join(err, errors.New("the record of the run could not be packed: "+cmp.Or(s.LastError, "no reason")))
	}
	return outcome, err
}

func (j *job) wait(ctx context.Context) (core.Outcome, error) {
	look := time.NewTicker(jobLook)
	defer look.Stop()
	stop := ctx.Done()
	for {
		row, ok := j.state.Platform.Run(j.ref.Org, j.ref.Run)
		switch {
		case !ok:
			return 0, errors.New("the run store does not know the run")
		case row.State == core.RunEnded:
			return row.Outcome, nil
		case row.State == core.RunParked:
			return 0, errWaits{parkedFor(row.ParkReason)}
		}
		select {
		case <-stop:
			stop = nil // once; the run ends within the time that the engine gives a stop
			if err := j.stop(); err != nil {
				return 0, err
			}
		case <-look.C:
		}
	}
}

// stop asks the run to end, as a person does. It can be called from any task and more than once.
func (j *job) stop() error { return j.signal(journal.SignalStop, "") }

// steer gives the run a message before its next model call. A run that has ended does not take it: the caller asks for that
// in the events, where every message that was taken comes up.
func (j *job) steer(text string) error { return j.signal(journal.SignalSteer, text) }

// signal does what a platform does with a message: store it, count it, wake the run.
func (j *job) signal(kind uint8, text string) error {
	ctx := context.Background() // the store is in memory
	id, err := j.m.ids.New()
	if err != nil {
		return err
	}
	s := journal.Signal{ID: id, Kind: kind}
	if kind == journal.SignalSteer {
		if s.Body, err = journal.SealSignal(j.sealer, j.ref, []byte(text)); err != nil {
			return err
		}
	}
	if err := j.journal.Put(ctx, j.ref, s); err != nil {
		return err
	}
	if _, err := j.state.Platform.NoteSignal(j.ref.Org, j.ref.Run); err != nil {
		return err
	}
	row, ok := j.state.Platform.Run(j.ref.Org, j.ref.Run)
	if !ok {
		return errors.New("the run store does not know the run")
	}
	j.engine.Wake(j.ref.Org, j.ref.Run, row.RunShard, engine.WakeSignal)
	return nil
}
