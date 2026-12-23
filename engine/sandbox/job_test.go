package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/openaichat"
	"github.com/veyraco/fingers/engine"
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

// office is one installation in the simulator with whole engines: their sessions are what is tested.
type office struct {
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
	o     *office
	name  string
	id    core.CopyID
	rt    core.Runtime
	e     *engine.Engine
	k     *shard.Keeper
	s     *Sessions
	ports fake.Ports
	state runstate.Store
}

// inOffice plays one scenario with several seeds. build returns what is looked at when the time is over.
func inOffice(t *testing.T, seeds int, build func(o *office) (after func())) {
	t.Helper()
	for seed := 1; seed <= seeds; seed++ {
		w := kernel.New(uint64(seed))
		store := w.Runtime("store")
		o := &office{t: t, w: w, db: statemem.New(store, 4), kept: journalmem.New(store), begun: map[string]int{}, ended: map[string]int{}}
		o.ids = core.NewIDs(w.Runtime("ids"))
		o.script = must(fake.NewScripted(nil))
		tools := slices.DeleteFunc(fake.SampleTools(), func(t fake.Tool) bool { return !t.Core && t.Def.Name != "records__delete" })
		for i := range tools {
			tools[i].Core = true
		}
		o.host = must(fake.NewHost(w.Runtime("host"), o.script, tools...))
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
		if err := w.Run(10 * time.Minute); err != nil {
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
	broker := &watched{SandboxBroker: c.ports.Sandbox, before: o.flagsStay}
	c.s = New(Deps{RT: rt, Broker: broker, State: c.state, Lease: held})
	o.w.Check("the sandboxes of "+name, func() error { return broker.broken })
	families := map[string]dialect.Family{dialect.OpenAIChat: openaichat.Family{}}
	c.e = engine.New(engine.Deps{
		RT: rt, Copy: c.id, Config: engine.Config{Shards: 4}, Lease: held, Journal: o.kept, Signals: o.kept,
		Sealer: journal.NewSealer(rt, c.ports.KeyRing), State: c.state,
		Prompt: prompt.New(c.ports.Definitions, c.ports.Tools, families, 1<<20), Families: families,
		Model: c.ports.Model, Tools: c.ports.Tools, Defs: c.ports.Definitions, Memory: c.ports.Memory, Objects: c.ports.Objects,
		Tokens: c.ports.Tokens, Access: c.ports.Access, Live: c.ports.Live, Steps: c.ports.Records, Updates: c.ports.Updates,
		Hooks: engine.Hooks{Sandbox: c.s, Lifecycle: ending{c}, Recovery: taking{c}}, Orders: message{},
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

// ending is a life cycle that writes the saved files into what it writes.
type ending struct{ c *engineCopy }

func (l ending) entry(r engine.Run, kind journal.Kind, m proto.Message) (journal.Pos, error) {
	plain, err := journal.EncodeBody(kind, m)
	if err != nil {
		return journal.Pos{}, err
	}
	return r.Append(kind, plain)
}

func (l ending) Park(ctx context.Context, r engine.Run, why core.ParkReason, due time.Time, note string) error {
	saved := l.c.s.Checkpoint(r)
	at, err := l.entry(r, journal.KindPark, &journalv1.Park{Reason: uint32(why), CheckpointRef: saved, Note: note})
	if err != nil {
		return err
	}
	return l.c.state.Park(ctx, r.Fence(), runstate.ParkInput{
		Org: r.Context().Org, Run: r.Context().Run, Order: r.Context().Order, Reason: why, OrderState: core.OrderParked, DueAt: due,
		LastEpoch: at.Epoch, LastNumber: at.Number, CheckpointRef: saved,
	})
}

// Resume brings the yes of the person that the run waited for.
func (ending) Resume(_ context.Context, r engine.Run) error {
	r.Approve(core.DigestOf("records__delete", []byte(oldRecord)))
	return nil
}

func (l ending) Finish(ctx context.Context, r engine.Run) (engine.Verdict, error) {
	if err := l.c.s.Release(ctx, r); err != nil { // before the end is written, so that it can name the files
		return engine.Ended, err
	}
	return l.close(ctx, r, core.OutcomeFinished, core.OrderDone)
}

func (l ending) Fail(ctx context.Context, r engine.Run, cause engine.Cause) (engine.Verdict, error) {
	l.c.o.t.Errorf("the run fails: %+v", cause)
	return l.close(ctx, r, core.OutcomeFailed, core.OrderNotFinished)
}

func (l ending) close(ctx context.Context, r engine.Run, outcome core.Outcome, order core.OrderState) (engine.Verdict, error) {
	at, err := l.entry(r, journal.KindClose, &journalv1.Close{Outcome: uint32(outcome), Totals: r.Totals()})
	if err != nil {
		return engine.Ended, err
	}
	in := runstate.EndInput{
		Org: r.Context().Org, Run: r.Context().Run, Order: r.Context().Order, Outcome: outcome, OrderState: order,
		LastEpoch: at.Epoch, LastNumber: at.Number, CheckpointRef: l.c.s.Checkpoint(r),
	}
	if order == core.OrderDone {
		in.Evidence = must(json.Marshal(map[string]any{"kind": core.ProofOutsideEvent, "id": "the records agree"}))
	}
	if _, err := l.c.state.EndRun(ctx, r.Fence(), in); err != nil {
		return engine.Ended, err
	}
	return engine.Ended, l.c.o.kept.Close(ctx, journal.Ref{Org: in.Org, Run: in.Run}, l.c.rt.Now())
}

// taking takes the runs of another copy over in the simplest way that is right.
type taking struct{ c *engineCopy }

func (t taking) Adopt(ctx context.Context, e *engine.Engine, g runstate.ShardGrant, previous *runstate.Lease) error {
	rows, err := e.LeftOver(ctx, g.Shard)
	if err != nil {
		return err
	}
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
			fence, _ := t.c.k.Fence(g.Shard)
			if err := t.c.state.CrashInterval(ctx, fence, runstate.CrashInput{
				Org: row.Org, Run: row.ID, DeadCopy: previous.Copy, EndedAt: ended,
			}); err != nil {
				return err
			}
		}
		if err := e.TakeOver(engine.Taken{Row: row, Entries: entries, Last: last}); err != nil {
			return err
		}
	}
	return nil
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
)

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

// A run that parked goes on with its files on another copy, in a sandbox whose broker knows what the run has read before
// anything starts there (FG39, FG51).
func TestParkedRunComesBack(t *testing.T) {
	inOffice(t, 10, func(o *office) func() {
		o.add("a", 1)
		o.add("b", 2)
		j := o.place(7200)
		j.says(0, writes("notes", "closes at six"), runs("secret"))
		j.says(0, [2]string{"records__delete", oldRecord}) // waits for a person, and parks
		j.says(0, reads("notes"))
		j.says(0)
		o.after(func() bool { return j.row().State == core.RunParked }, time.Second, func() {
			if boxes := j.boxes(); len(boxes) != 1 || !boxes[0].Released {
				t.Errorf("while the run is parked its sandboxes are %+v", boxes)
			}
			o.w.Kill(j.holder().name)
			rt := o.w.Runtime("test")
			rt.Sleep(30 * time.Second)
			o.host.Tools.Approve(j.rc, port.ToolPlan{Digest: core.DigestOf("records__delete", []byte(oldRecord))})
			check(o.db.ResumeRun(j.rc.Org, j.rc.Run, j.rc.Handle))
			for _, c := range o.copies {
				if !o.w.Killed(c.name) {
					c.e.Wake(j.rc.Org, j.rc.Run, engine.WakeResume)
				}
			}
		})
		return func() {
			messages := j.finished()
			j.told(messages, replaced, 1)
			boxes := j.boxes()
			if len(boxes) != 2 || !boxes[1].Ref.Restored || !boxes[1].Private || !slices.Equal(boxes[1].Hosts, []string{"example.com"}) {
				t.Errorf("the sandboxes of the run are %+v", boxes)
			}
			j.told(messages, "closes at six", 2)
		}
	})
}
