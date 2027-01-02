package sandbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/openaichat"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/engine/lifecycle"
	"github.com/veyraco/fingers/fake"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	journalmem "github.com/veyraco/fingers/journal/mem"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/prompt"
	"github.com/veyraco/fingers/runstate"
	statemem "github.com/veyraco/fingers/runstate/mem"
	"github.com/veyraco/fingers/shard"
	"github.com/veyraco/fingers/sim/kernel"
)

// office is one installation in the simulator with whole engines and their life cycles: the sessions are what is tested, and
// how the life cycle uses them.
type office struct {
	gone string // a tool that cannot be planned any more

	t      *testing.T
	w      *kernel.World
	db     *statemem.Database
	kept   *journalmem.Store
	host   *fake.Host
	script *fake.Scripted
	ids    *core.IDSource
	copies []*engineCopy
	begun  map[string]int // how often each command of the shell began in a sandbox
	ended  map[string]int // and how often it came to its end
}

type engineCopy struct {
	o      *office
	name   string
	id     core.CopyID
	rt     core.Runtime
	e      *engine.Engine
	k      *shard.Keeper
	s      *Sessions
	life   *lifecycle.Lifecycle
	broker *watched
	ports  fake.Ports
	state  runstate.Store
}

// inOffice plays one scenario with several seeds, for ten minutes. build returns what is looked at when the time is over.
func inOffice(t *testing.T, seeds int, build func(o *office) (after func())) {
	t.Helper()
	inOfficeUntil(t, seeds, 10*time.Minute, build)
}

func inOfficeUntil(t *testing.T, seeds int, until time.Duration, build func(o *office) (after func())) {
	t.Helper()
	for seed := 1; seed <= seeds; seed++ {
		w := kernel.New(uint64(seed))
		store := w.Runtime("store")
		o := &office{t: t, w: w, db: statemem.New(store, 4), kept: journalmem.New(store), begun: map[string]int{}, ended: map[string]int{}}
		o.ids = core.NewIDs(w.Runtime("ids"))
		o.script = must(fake.NewScripted(nil))
		tools := slices.DeleteFunc(fake.SampleTools(), func(t fake.Tool) bool {
			return !t.Core && t.Def.Name != "records__delete" && t.Def.Name != "mcp__post__send"
		})
		for i := range tools {
			tools[i].Core = true
		}
		o.host = must(fake.NewHost(w.Runtime("host"), o.script, tools...))
		check(o.host.Proofs.Set("done", agrees))
		// A command says what it did. "secret" reads private data, "slow" in its text makes it take a while.
		o.host.Sandboxes.Use(func(files map[string][]byte, p port.ToolPlan) port.ToolResult {
			r := fake.RunCommand(files, p)
			if p.Tool == "bash" {
				command := string(r.Body)
				o.ended[command]++
				r.Body = []byte("did " + command)
				if command == "secret" {
					r.Private, r.Hosts = true, []string{"example.com"}
				}
			}
			return r
		}, func(p port.ToolPlan) time.Duration {
			if p.Tool != "bash" {
				return 0
			}
			command := words(p.Canonical)[0]
			o.begun[command]++
			if strings.Contains(command, "slow") {
				return 15 * time.Second
			}
			return 0
		})
		after := build(o)
		w.Check("nothing panics", func() error {
			for _, c := range o.copies {
				if c.s.stats.Panics > 0 {
					return errors.New(c.s.stats.LastPanic)
				}
				if s := c.e.Stats(); s.Panics > 0 {
					return errors.New(s.LastPanic)
				}
			}
			return nil
		})
		if err := w.Run(until); err != nil {
			t.Fatal(err)
		}
		after()
		if t.Failed() {
			t.Fatalf("this was seed %d", seed)
		}
	}
}

func (o *office) add(name string, id byte) *engineCopy {
	rt := o.w.Runtime(name)
	c := &engineCopy{o: o, name: name, id: core.CopyID{id}, rt: rt, ports: o.host.Connect(rt), state: o.db.Connect(rt)}
	held := &struct{ *shard.Keeper }{}
	c.broker = &watched{SandboxBroker: c.ports.Sandbox, rt: rt, fails: map[string]int{}, takes: map[string]time.Duration{}, before: o.flagsStay}
	c.s = New(Deps{RT: rt, Broker: c.broker, State: c.state, Lease: held})
	o.w.Check("the sandboxes of "+name, func() error { return c.broker.broken })
	sealer := journal.NewSealer(rt, c.ports.KeyRing)
	c.life = lifecycle.New(lifecycle.Deps{
		RT: rt, Lease: held, State: c.state, Journal: o.kept, Sealer: sealer, Objects: c.ports.Objects, Proof: c.ports.Proof,
		Sandbox: c.s, Approvals: person{},
	})
	families := map[string]dialect.Family{dialect.OpenAIChat: openaichat.Family{}}
	c.e = engine.New(engine.Deps{
		RT: rt, Copy: c.id, Config: engine.Config{}, Lease: held, Journal: o.kept, Signals: o.kept,
		Sealer: sealer, State: rowsNoted{c.state, c.broker},
		Prompt: prompt.New(c.ports.Definitions, c.ports.Tools, families, 1<<20), Families: families,
		Model: c.ports.Model, Tools: refusing{actsNoted{c.ports.Tools, c.broker}, o}, Defs: c.ports.Definitions, Memory: c.ports.Memory, Objects: c.ports.Objects,
		Tokens: c.ports.Tokens, Access: c.ports.Access, Live: c.ports.Live, Steps: c.ports.Records, Updates: c.ports.Updates,
		Hooks: engine.Hooks{Sandbox: c.s, Lifecycle: c.life, Recovery: taking{c}}, Orders: message{},
	})
	c.k = shard.New(rt, c.state, c.id, shard.Config{Address: name, Zone: "zone-1"}, c.e)
	held.Keeper = c.k
	c.k.Start()
	rt.Go("sweep", func() {
		for {
			rt.Sleep(time.Second)
			_ = c.e.Sweep(context.Background()) // the next one does what this one could not
		}
	})
	o.copies = append(o.copies, c)
	return c
}

// flagsStay breaks the rule that a run that has read private data does not lose the flag with its sandbox or its copy (FG51).
func (o *office) flagsStay(sb port.SandboxRef) error {
	private := false
	for _, box := range o.host.Sandboxes.Of(sb.Run) {
		if box.Ref == sb && box.Open && private && (!box.Private || len(box.Hosts) == 0) {
			return fmt.Errorf("a command starts in %s, whose broker does not know what the run has read", sb.ID)
		}
		private = private || box.Private
	}
	return nil
}

type message struct{}

func (message) Message(context.Context, port.RunContext) ([]dialect.ContentPart, error) {
	return []dialect.ContentPart{{Kind: dialect.ContentText, Text: []byte("Tidy the records of the spring season.")}}, nil
}

// agrees is the proof that a job is done.
var agrees = port.ProofResult{State: port.ProofProved, Evidence: port.Evidence{Kind: core.ProofOutsideEvent, ID: "the records agree"}}

// person says yes to each call that asks, once for a run.
type person struct{}

func (person) Approved(context.Context, port.RunContext) ([]port.Yes, error) {
	return []port.Yes{
		{Digest: core.DigestOf("records__delete", []byte(oldRecord))}, {Digest: core.DigestOf("bash", []byte(asked))},
	}, nil
}

// taking takes the runs of another copy over in the simplest way that is right.
type taking struct{ c *engineCopy }

func (t taking) Adopt(ctx context.Context, e *engine.Engine, g runstate.ShardGrant, previous *runstate.Lease) error {
	rows, err := e.LeftOver(ctx, g.Shard)
	if err != nil {
		return err
	}
	fence, _ := t.c.k.Fence(g.Shard)
	for _, row := range rows {
		ref := journal.Ref{Org: row.Org, Run: row.ID}
		entries, last, err := journal.Load(ctx, t.c.o.kept, journal.NewSealer(t.c.rt, t.c.ports.KeyRing), ref)
		if err != nil {
			return err
		}
		if previous != nil && previous.Copy != t.c.id {
			ended := previous.RenewedAt
			if n := len(entries); n > 0 && entries[n-1].At.After(ended) {
				ended = entries[n-1].At
			}
			if err := t.c.state.CrashInterval(ctx, fence, runstate.CrashInput{
				Org: row.Org, Run: row.ID, DeadCopy: previous.Copy, EndedAt: ended,
			}); err != nil {
				return err
			}
		}
		if settled, err := t.c.life.Settle(ctx, fence, row, entries); err != nil {
			return err
		} else if settled {
			continue
		}
		if len(entries) > 0 && last.Epoch != fence.Epoch {
			if entries, last, err = t.open(ctx, fence, row, entries, last); err != nil {
				return err
			}
		}
		if err := e.TakeOver(engine.Taken{Row: row, Entries: entries, Last: last}); err != nil {
			return err
		}
	}
	return nil
}

// open writes the open entry of the new epoch, as engine/recovery does. Without it the life cycle finds a gap at the end.
func (t taking) open(ctx context.Context, f core.Fence, row runstate.RunRow, entries []journal.Entry, last journal.Pos) ([]journal.Entry, journal.Pos, error) {
	ref := journal.Ref{Org: row.Org, Run: row.ID}
	plain := must(journal.EncodeBody(journal.KindOpen, &journalv1.Open{
		CopyId: t.c.id[:], Reason: journalv1.OpenReason_OPEN_REASON_TAKEOVER, Attempt: uint32(row.Attempt), ManifestHash: row.ManifestHash[:],
		LastAccepted: &journalv1.Position{Epoch: uint32(last.Epoch), Number: uint32(last.Number)},
	}))
	e := journal.Entry{Pos: journal.Pos{Epoch: f.Epoch, Number: last.Number + 1}, Kind: journal.KindOpen, At: t.c.rt.Now()}
	e.Body = must(journal.NewSealer(t.c.rt, t.c.ports.KeyRing).Seal(row.Org, ref, e.Pos, e.Kind, plain))
	if err := t.c.o.kept.Append(ctx, ref, e); err != nil {
		return nil, journal.Pos{}, err
	}
	e.Body = plain
	return append(entries, e), e.Pos, nil
}

// job is one order with its run.
type job struct {
	o     *office
	rc    port.RunContext
	calls int
}

func (o *office) place(longest int32) *job {
	return &job{o: o, rc: placed(o.host, o.ids, o.db, longest)}
}

// says adds an answer to the script of the job. Each call is a tool and its arguments; none is the end of the job.
func (j *job) says(wait time.Duration, calls ...[2]string) {
	a := fake.Answer{Usage: port.Usage{Input: 100, Output: 10}, Wait: wait}
	for _, c := range calls {
		j.calls++
		a.Parts = append(a.Parts, fake.Call(fmt.Sprintf("call_%d", j.calls), c[0], c[1]))
	}
	if len(calls) == 0 {
		a.Parts = append(a.Parts, fake.Text("Everything agrees now."))
	}
	check(j.o.script.AddFor(j.rc.Run, a))
}

func writes(path, content string) [2]string {
	return [2]string{"write", fmt.Sprintf(`{"path":%q,"content":%q}`, path, content)}
}
func reads(path string) [2]string { return [2]string{"read", fmt.Sprintf(`{"path":%q}`, path)} }
func runs(command string) [2]string {
	return [2]string{"bash", fmt.Sprintf(`{"command":%q}`, command)}
}

func (j *job) row() runstate.RunRow {
	row, ok := j.o.db.Run(j.rc.Org, j.rc.Run)
	if !ok {
		panic("the run is gone")
	}
	return row
}

func (j *job) boxes() []fake.SandboxState { return j.o.host.Sandboxes.Of(j.rc.Run) }

// is reports whether the run has come to a state.
func (j *job) is(s core.RunState) func() bool { return func() bool { return j.row().State == s } }

// goOn gives the parked run a place again, with the yes of the person that it waited for.
func (j *job) goOn() {
	j.o.host.Tools.Approve(j.rc, port.ToolPlan{Digest: core.DigestOf("records__delete", []byte(oldRecord))})
	check(j.o.db.ResumeRun(j.rc.Org, j.rc.Run, j.rc.Handle))
	for _, c := range j.o.copies {
		if !j.o.w.Killed(c.name) {
			c.e.Wake(j.rc.Org, j.rc.Run, core.ShardOf(j.rc.Run, 4), engine.WakeResume)
		}
	}
}

// stops tells the run to stop, as the platform does. A sweep finds it.
func (j *job) stops() {
	check(j.o.kept.Put(context.Background(), journal.Ref{Org: j.rc.Org, Run: j.rc.Run}, journal.Signal{ID: [16]byte{1}, Kind: journal.SignalStop}))
	must(j.o.db.NoteSignal(j.rc.Org, j.rc.Run))
}

// file returns what a file holds in a sandbox that starts from the files that the row names: nothing without a name.
func (j *job) file(path string) string {
	other := port.RunContext{Org: j.rc.Org, Run: j.rc.Run}
	other.Run[0] ^= 0xff
	must(j.o.host.Sandboxes.Connect(core.NewRuntime()).Bind(context.Background(), other, j.row().CheckpointRef, false))
	return string(j.o.host.Sandboxes.Of(other.Run)[0].Files[path])
}

// stretch returns the only time in which the run had its place.
func (j *job) stretch() runstate.IntervalRow {
	j.o.t.Helper()
	all := j.o.db.Intervals(j.rc.Org, j.rc.Run)
	if len(all) != 1 || all[0].Open() {
		j.o.t.Fatalf("the run was held in %+v", all)
	}
	return all[0]
}

// holder returns the copy that has the run.
func (j *job) holder() *engineCopy {
	for _, c := range j.o.copies {
		if _, ok := c.k.Fence(j.row().RunShard); ok && !j.o.w.Killed(c.name) {
			return c
		}
	}
	return nil
}

// finished fails the test when the job did not end well. It returns the messages of the last request.
func (j *job) finished() string {
	j.o.t.Helper()
	if row := j.row(); row.State != core.RunEnded || row.Outcome != core.OutcomeFinished {
		j.o.t.Errorf("the run is %s with the outcome %s", row.State, row.Outcome)
	}
	last := ""
	for _, req := range j.o.script.Requests() {
		for _, s := range req.Content.Sections {
			if req.Run == j.rc.Run && s.Name == dialect.SectionMessages {
				last = ""
				for _, data := range s.Data {
					last += string(data)
				}
			}
		}
	}
	return last
}

// told fails the test when the last request does not hold a text this many times.
func (j *job) told(messages, text string, times int) {
	j.o.t.Helper()
	if n := strings.Count(messages, text); n != times {
		j.o.t.Errorf("the model was told %q %d times, want %d:\n%s", text, n, times, messages)
	}
}

// after runs fn a while after something is true for the first time.
func (o *office) after(what func() bool, later time.Duration, fn func()) {
	rt := o.w.Runtime("test")
	rt.Go("after", func() {
		for !what() {
			rt.Sleep(20 * time.Millisecond)
		}
		rt.Sleep(later)
		fn()
	})
}

const (
	replaced  = "the sandbox was replaced"
	oldRecord = `{"id":"9"}`
	asked     = `{"command":"asked"}` // of the command that a person has to approve
)

// waits is a call that a person has to approve. The run keeps its place for a while, and then it parks.
func waits() [2]string { return [2]string{"records__delete", oldRecord} }

// A job without sandbox tools has no sandbox. One with them has one, which is given back with
// its files before the run ends (FG2, FG38).
func TestJobs(t *testing.T) {
	inOffice(t, 5, func(o *office) func() {
		c := o.add("a", 1)
		plain, working := o.place(7200), o.place(7200)
		plain.says(0, [2]string{"records__get", `{"id":"7"}`})
		plain.says(0)
		working.says(0, reads("notes"), reads("notes"), writes("notes", "closes at six"), runs("slow tidy"))
		working.says(0, reads("notes"), [2]string{"records__get", `{"id":"7"}`})
		working.says(0)
		return func() {
			plain.finished()
			messages := working.finished()
			if n := len(plain.boxes()); n != 0 {
				t.Errorf("a job without sandbox tools had %d sandboxes", n)
			}
			boxes := working.boxes()
			if len(boxes) != 1 || !boxes[0].Released {
				t.Fatalf("the sandboxes of the job are %+v", boxes)
			}
			working.told(messages, "did slow tidy", 1)
			working.told(messages, replaced, 0)
			if working.row().CheckpointRef == "" {
				t.Error("nobody knows the files of the run")
			}
			if held := o.db.Intervals(working.rc.Org, working.rc.Run); len(held) != 1 || held[0].SandboxSeconds < 15 || held[0].SandboxSeconds > 17 {
				t.Errorf("the run was held in %+v", held)
			}
			if s := c.s.Stats(); s.Opened != 1 || s.GivenBack != 1 || s.Kept != 0 || s.Unnoted != 0 {
				t.Errorf("the sessions counted %+v", s)
			}
		}
	})
}

// A job goes on when its sandbox dies in the middle of a command, and the model is told in words (FG39).
func TestSandboxDiesInJob(t *testing.T) {
	inOffice(t, 5, func(o *office) func() {
		o.add("a", 1)
		j := o.place(7200)
		j.says(0, writes("notes", "closes at six"))
		j.says(0, runs("slow"))
		j.says(0, reads("notes"))
		j.says(0)
		o.after(func() bool { return o.begun["slow"] > 0 }, 5*time.Second, func() { o.host.Sandboxes.Lose(j.rc.Run) })
		return func() {
			messages := j.finished()
			j.told(messages, texts.Get("engine/tool_result_dropped.txt"), 1)
			j.told(messages, replaced, 1)
			j.told(messages, "closes at six", 2) // the call that wrote it, and what was read
			if o.begun["slow"] != 1 || len(j.boxes()) != 2 {
				t.Errorf("the command began %d times in %d sandboxes", o.begun["slow"], len(j.boxes()))
			}
		}
	})
}

// When the sandbox is lost together with the copy that ran a command in it, the next copy does not run the command again, and
// the model is told (FG39, FG59). The next copy learns from its own reading of the journal that the command was sent.
func TestNextCopyDoesNotSendTheCommandAgain(t *testing.T) {
	inOffice(t, 5, func(o *office) func() {
		o.add("a", 1)
		o.add("b", 2)
		j := o.place(7200)
		j.says(0, writes("notes", "closes at six"))
		j.says(0, runs("slow"))
		j.says(0, reads("notes"))
		for range 3 { // an answer that was lost with its copy is not given again
			j.says(0)
		}
		o.after(func() bool { return o.begun["slow"] > 0 }, 5*time.Second, func() {
			o.host.Sandboxes.Lose(j.rc.Run)
			if c := j.holder(); c != nil {
				o.w.Kill(c.name)
			}
		})
		return func() {
			messages := j.finished()
			j.told(messages, texts.Get("engine/tool_result_dropped.txt"), 1)
			j.told(messages, replaced, 1)
			if o.begun["slow"] != 1 || len(j.boxes()) != 2 {
				t.Errorf("the command began %d times in %d sandboxes", o.begun["slow"], len(j.boxes()))
			}
		}
	})
}

// A sandbox that nobody uses for a tenth of the time that the run has left is given back, and the next command gets the files
// in another one (FG38).
func TestSandboxOfShortJob(t *testing.T) {
	inOffice(t, 3, func(o *office) func() {
		c := o.add("a", 1)
		j := o.place(200)
		j.says(0, writes("notes", "closes at six"))
		j.says(40*time.Second, reads("notes"))
		j.says(0)
		return func() {
			messages := j.finished()
			j.told(messages, replaced, 1)
			if boxes := j.boxes(); len(boxes) != 2 || !boxes[0].Released || !boxes[1].Released || !boxes[1].Ref.Restored {
				t.Errorf("the sandboxes of the job are %+v", boxes)
			}
			if s := c.s.Stats(); s.Idle != 1 {
				t.Errorf("the sessions counted %+v", s)
			}
			if held := o.db.Intervals(j.rc.Org, j.rc.Run); len(held) != 1 || held[0].SandboxSeconds < 15 || held[0].SandboxSeconds > 25 {
				t.Errorf("the run was held in %+v", held)
			}
		}
	})
}

// When a copy dies at any moment the next one finds the sandbox of the run: a command that still runs gives its result there,
// and none runs twice (FG59).
func TestAnotherCopyFindsTheCommand(t *testing.T) {
	seeds, midway := 40, 0
	if testing.Short() {
		seeds = 10
	}
	inOffice(t, seeds, func(o *office) func() {
		o.add("a", 1)
		o.add("b", 2)
		j := o.place(7200)
		for i := range 5 {
			j.says(0, writes("notes", fmt.Sprint("line ", i)), runs(fmt.Sprint("slow ", i)), reads("notes"))
		}
		for range 3 { // an answer that was lost with its copy is not given again
			j.says(0)
		}
		running := false
		o.after(func() bool { return len(o.begun) > 0 }, time.Duration(o.w.Rand().IntN(40000))*time.Millisecond, func() {
			c := j.holder()
			if c == nil {
				return
			}
			for command, n := range o.begun {
				running = running || n > o.ended[command]
			}
			o.w.Kill(c.name)
		})
		return func() {
			messages := j.finished()
			if running {
				midway++
			}
			for command, n := range o.begun {
				if n != 1 || o.ended[command] != 1 {
					t.Errorf("%q began %d times and ended %d times", command, n, o.ended[command])
				}
				j.told(messages, "did "+command, 1)
			}
			if n := len(j.boxes()); n != 1 {
				t.Errorf("the run had %d sandboxes", n)
			}
			j.told(messages, replaced, 0)
		}
	})
	if midway < seeds/4 {
		t.Errorf("only in %d of %d runs a command was running when its copy died", midway, seeds)
	}
}
