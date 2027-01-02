package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/anthropic"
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

const shards = 4

// rig is one engine copy with a Control in the simulator, and one run.
type rig struct {
	t      *testing.T
	w      *kernel.World
	db     *statemem.Database
	kept   *journalmem.Store
	host   *fake.Host
	model  *model
	e      *engine.Engine
	c      *Control
	rt     core.Runtime
	rc     port.RunContext
	ref    journal.Ref
	ended  time.Duration
	why    string // why the attempt failed
	finish func(engine.Run)
	// missing is what the first check of the result finds, empty when it finds nothing.
	missing []string

	reports []Report
}

// setup is what a test wants to be different.
type setup struct {
	deps   func(*Deps)
	record func(*port.ModelRecord)
	models []port.ConnectionRef
	finish func(engine.Run) // called when the model says that it is done
	body   int              // the bytes of a result of "look"
	extra  []fake.Tool      // further tools

	missing  []string // what the first check of the result finds
	pictures int      // the bytes of the picture that "shot" returns; 0: there is no such tool, and the order has none

	settings *port.RunSettings                                 // the run settings of the manifest
	hook     func(engine.ContextControl) engine.ContextControl // stands between the engine and the compaction
}

func must[T any](v T, err error) T {
	check(err)
	return v
}

func check(err error) {
	if err != nil {
		panic(err)
	}
}

// play runs one job with several seeds. script gives the answers, and after looks at the result.
func play(t *testing.T, until time.Duration, in setup, script func(r *rig), after func(r *rig)) {
	t.Helper()
	for seed := range uint64(3) {
		w := kernel.New(seed + 1)
		r := newRig(t, w, in)
		script(r)
		if err := w.Run(until); err != nil {
			t.Fatal(err)
		}
		if s := r.e.Stats(); s.Panics > 0 {
			t.Fatal(s.LastPanic)
		}
		after(r)
		if t.Failed() {
			t.Fatalf("this was seed %d; the attempt failed with %q; reports %+v", seed+1, r.why, r.reports)
		}
	}
}

func newRig(t *testing.T, w *kernel.World, in setup) *rig {
	clock := w.Runtime("host")
	r := &rig{t: t, w: w, rt: w.Runtime("a"), finish: in.finish, missing: in.missing}
	r.db, r.kept = statemem.New(w.Runtime("store"), shards), journalmem.New(w.Runtime("store"))
	limits := fake.NewLimits()
	r.model = &model{main: must(fake.NewScripted(limits)), summary: must(fake.NewScripted(limits)), perToken: 4}
	r.host = must(fake.NewHost(clock, r.model, append(tools(max(in.body, 100), in.pictures), in.extra...)...))

	ports := r.host.Connect(r.rt)
	defs := records{ports.Definitions, in.record}
	families := map[string]dialect.Family{dialect.OpenAIChat: openaichat.Family{}, dialect.AnthropicMessages: anthropic.Family{}}
	d := Deps{RT: r.rt, Model: ports.Model, Defs: defs, Families: families, Observe: func(p Report) { r.reports = append(r.reports, p) }}
	if in.deps != nil {
		in.deps(&d)
	}
	r.c = New(d)
	var hook engine.ContextControl = r.c
	if in.hook != nil {
		hook = in.hook(hook)
	}
	state, held := r.db.Connect(r.rt), &lease{}
	r.e = engine.New(engine.Deps{
		RT: r.rt, Copy: core.CopyID{1}, Config: engine.Config{}, Lease: held, Journal: r.kept, Signals: r.kept,
		Sealer: journal.NewSealer(r.rt, ports.KeyRing), State: state, Prompt: prompt.New(defs, ports.Tools, families, 1<<20),
		Families: families, Model: ports.Model, Tools: ports.Tools, Defs: defs, Memory: ports.Memory, Objects: ports.Objects,
		Tokens: ports.Tokens, Access: ports.Access, Live: ports.Live, Steps: ports.Records, Updates: ports.Updates,
		Hooks: engine.Hooks{Context: hook, Lifecycle: closing{r, state}}, Orders: orders{in.pictures},
	})
	held.Keeper = shard.New(r.rt, r.db.Connect(r.rt), core.CopyID{1}, shard.Config{Address: "a", Zone: "zone-1"}, r.e)
	held.Keeper.Start()
	r.rt.Go("sweep", func() {
		for {
			r.rt.Sleep(time.Second)
			_ = r.e.Sweep(context.Background()) // the next one does what this one could not
		}
	})

	models := in.models
	if len(models) == 0 {
		models = []port.ConnectionRef{fake.ModelOpenAI()}
	}
	org := core.OrgID{1}
	m := must(r.host.Definitions.Manifest(org, fake.AgentGardener, fake.JobTidy, models...))
	if in.settings != nil {
		doc := *m.Doc
		doc.Settings = in.settings
		m = must(fake.Seal(org, &doc))
	}
	r.rc = must(r.host.Run(core.NewIDs(clock), org, m))
	r.ref = journal.Ref{Org: org, Run: r.rc.Run}
	check(r.db.AddOrder(runstate.OrderRow{
		Org: org, ID: r.rc.Order, Kind: r.rc.OrderKind, RunKind: r.rc.Kind, Priority: r.rc.Priority,
		AgentInstallation: r.rc.Installation, TaskID: r.rc.Task, StartedBy: r.rc.StartedBy, PrincipalRef: r.rc.Principal,
		ProofKind: core.ProofOutsideEvent, CapActiveSeconds: 7200, LongestRunSeconds: 7200, AttemptsAllowed: 1, State: core.OrderQueued,
	}))
	check(r.db.PlaceRun(runstate.RunRow{
		Org: org, ID: r.rc.Run, Order: r.rc.Order, Loop: r.rc.Loop, Manifest: must(json.Marshal(m.Doc)), ManifestHash: m.Hash,
		JobHandle: r.rc.Handle,
	}))
	return r
}

type lease struct{ *shard.Keeper }

type orders struct{ picture int }

func (o orders) Message(context.Context, port.RunContext) ([]dialect.ContentPart, error) {
	parts := []dialect.ContentPart{{Kind: dialect.ContentText, Text: []byte(ordered)}}
	if o.picture > 0 {
		parts = append(parts, picture("order", o.picture))
	}
	return parts, nil
}

// ordered is what the run is asked to do.
const ordered = "Tidy the records of the spring season."

// picture is an image of so many bytes, another one for each name.
func picture(name string, size int) dialect.ContentPart {
	data := []byte(name + strings.Repeat(".", max(size-len(name), 0)))
	return dialect.ContentPart{Kind: dialect.ContentImage, Image: dialect.ImageRef{
		MediaType: "image/png", Size: uint64(len(data)), Hash: sha256.Sum256(data), Data: data,
	}}
}

// records lets a test change the record of a model.
type records struct {
	port.Definitions
	change func(*port.ModelRecord)
}

func (d records) Model(ctx context.Context, ref port.ManifestRef, c port.ConnectionRef) (port.ModelRecord, error) {
	m, err := d.Definitions.Model(ctx, ref, c)
	if d.change != nil {
		d.change(&m)
	}
	return m, err
}

// closing is a life cycle that believes the model when it says that it is done.
type closing struct {
	r     *rig
	state runstate.Store
}

func (l closing) Park(ctx context.Context, r engine.Run, why core.ParkReason, due time.Time, note string) error {
	l.r.why = "parked: " + note
	rc := r.Context()
	at, err := l.write(r, journal.KindPark, &journalv1.Park{Reason: uint32(why), Note: note})
	if err != nil {
		return err
	}
	return l.state.Park(ctx, r.Fence(), runstate.ParkInput{
		Org: rc.Org, Run: rc.Run, Order: rc.Order, Reason: why, OrderState: core.OrderParked, DueAt: due, LastEpoch: at.Epoch, LastNumber: at.Number,
	})
}

func (closing) Settle(context.Context, core.Fence, runstate.RunRow, []journal.Entry) (bool, error) {
	return false, nil
}

func (closing) Resume(context.Context, engine.Run) error { return nil }

func (l closing) Finish(ctx context.Context, r engine.Run) (engine.Verdict, error) {
	if points := l.r.missing; len(points) > 0 {
		l.r.missing = nil
		text := texts.Get("engine/proof_missing.txt") + "\n- " + strings.Join(points, "\n- ")
		return engine.Continue, r.Inject(dialect.Block{Kind: dialect.BlockNotice, Text: []byte(text)})
	}
	if l.r.finish != nil {
		l.r.finish(r)
	}
	return engine.Ended, l.end(ctx, r, core.OutcomeFinished, core.OrderDone)
}

func (l closing) Fail(ctx context.Context, r engine.Run, cause engine.Cause) (engine.Verdict, error) {
	l.r.why = fmt.Sprint(cause.Err)
	outcome := core.OutcomeFailed
	if cause.Kind == engine.CauseStop {
		outcome = core.OutcomeStopped
	}
	return engine.Ended, l.end(ctx, r, outcome, core.OrderNotFinished)
}

func (l closing) end(ctx context.Context, r engine.Run, o core.Outcome, order core.OrderState) error {
	rc := r.Context()
	at, err := l.write(r, journal.KindClose, &journalv1.Close{Outcome: uint32(o), Totals: r.Totals()})
	if err != nil {
		return err
	}
	in := runstate.EndInput{Org: rc.Org, Run: rc.Run, Order: rc.Order, Outcome: o, OrderState: order, LastEpoch: at.Epoch, LastNumber: at.Number}
	if order == core.OrderDone {
		in.Evidence = []byte(`{"kind":1,"id":"the records agree"}`)
	}
	_, err = l.state.EndRun(ctx, r.Fence(), in)
	l.r.ended = l.r.w.Now()
	return err
}

func (closing) write(r engine.Run, kind journal.Kind, m proto.Message) (journal.Pos, error) {
	plain, err := journal.EncodeBody(kind, m)
	if err != nil {
		return journal.Pos{}, err
	}
	return r.Append(kind, plain)
}

// tools returns the tools of a test. "look" has long results; "set" and "edit" change something; "shot" returns a picture.
func tools(body, pictures int) []fake.Tool {
	one := func(name, argument string, effect core.EffectKind, do func(string) string) fake.Tool {
		return fake.Tool{
			Def: port.ToolDef{
				Name: name, Description: "The tool " + name,
				Schema: fmt.Appendf(nil, `{"type":"object","properties":{%[1]q:{"type":"string"}},"required":[%[1]q]}`, argument),
			},
			Effect: effect, Scope: core.ScopeInside, Core: true, Target: argument,
			Limit: port.ToolLimit{MaxResultBytes: 256 << 10, Timeout: 30 * time.Second},
			Do: func(raw []byte) port.ToolResult {
				var a map[string]string
				check(json.Unmarshal(raw, &a))
				return port.ToolResult{Body: []byte(do(a[argument]))}
			},
		}
	}
	short := func(what string) string { return "result of " + what }
	out := []fake.Tool{
		one("look", "id", core.EffectReads, func(id string) string { return id + strings.Repeat(" word", body/5) }),
		one("set", "id", core.EffectRepeatableWithKey, short),
		one("read", "path", core.EffectReads, short),
		one("edit", "path", core.EffectRepeatableWithKey, short),
	}
	if pictures > 0 {
		shot := one("shot", "id", core.EffectReads, short)
		shot.Do = func(raw []byte) port.ToolResult {
			var a map[string]string
			check(json.Unmarshal(raw, &a))
			return port.ToolResult{Content: []dialect.ContentPart{picture(a["id"], pictures)}}
		}
		out = append(out, shot)
	}
	return out
}

// request is one model step as it was sent.
type request struct {
	port.StepRequest
	sections map[string]string
	summary  bool
	at       time.Duration
}

func (q request) all() string {
	return q.sections[dialect.SectionTools] + q.sections[dialect.SectionSystem] + q.sections[dialect.SectionMessages]
}

// follows reports whether the request is an earlier one with more messages at its end.
func (q request) follows(earlier request) bool {
	return strings.HasPrefix(q.sections[dialect.SectionMessages], strings.TrimSuffix(earlier.sections[dialect.SectionMessages], "]"))
}

// messages returns the messages of the request, each as the bytes that were sent.
func (q request) messages() []string {
	var raw []json.RawMessage
	check(json.Unmarshal([]byte(q.sections[dialect.SectionMessages]), &raw))
	out := make([]string, len(raw))
	for i := range raw {
		out[i] = string(raw[i])
	}
	return out
}

// model answers the turns from one script and the questions for a summary from another one. It counts a request by its size.
type model struct {
	main, summary *fake.Scripted
	perToken      int // bytes
	requests      []request
	usage         func(q request, u *port.Usage)
	refuse        func(q request) error // when it is set and returns an error, no script is asked
}

func (m *model) Connect(rt core.Runtime) port.ModelStepper {
	return stepper{m, rt, m.main.Connect(rt), m.summary.Connect(rt)}
}

type stepper struct {
	m             *model
	rt            core.Runtime
	main, summary port.ModelStepper
}

func (s stepper) Step(ctx context.Context, req port.StepRequest) (port.StepStream, error) {
	q := request{StepRequest: req, sections: map[string]string{}, at: s.rt.Steady()}
	for _, section := range req.Content.Sections {
		q.sections[section.Name] = string(bytes.Join(section.Data, nil))
	}
	q.summary = strings.Contains(q.all(), "You are a context summarization assistant.")
	s.m.requests = append(s.m.requests, q)
	if s.m.refuse != nil {
		if err := s.m.refuse(q); err != nil {
			return nil, err
		}
	}
	next := s.main
	if q.summary {
		next = s.summary
	}
	stream, err := next.Step(ctx, req)
	if err != nil {
		return nil, err
	}
	usage := port.Usage{Input: uint64(len(q.all()) / s.m.perToken), Output: 20}
	if s.m.usage != nil {
		s.m.usage(q, &usage)
	}
	return counted{stream, usage}, nil
}

type counted struct {
	port.StepStream
	usage port.Usage
}

func (c counted) Usage() (port.Usage, bool) { return c.usage, true }

// turns returns the requests of the turns, and questions those for a summary.
func (r *rig) turns() []request     { return r.asked(false) }
func (r *rig) questions() []request { return r.asked(true) }

func (r *rig) asked(summary bool) (out []request) {
	for _, q := range r.model.requests {
		if q.summary == summary {
			out = append(out, q)
		}
	}
	return out
}

// says adds an answer for every text. A part "tool>argument" is a call; an answer may hold several, parted by a space.
func (r *rig) says(answers ...string) {
	for _, text := range answers {
		var a fake.Answer
		for _, p := range strings.Split(text, " ") {
			tool, value, call := strings.Cut(p, ">")
			if !call {
				a.Parts = []fake.Part{fake.Text(text)}
				break
			}
			argument := "id"
			if tool == "read" || tool == "edit" {
				argument = "path"
			}
			a.Parts = append(a.Parts, fake.Call(fmt.Sprintf("call-%s-%s", tool, value), tool, fmt.Sprintf(`{%q:%q}`, argument, value)))
		}
		check(r.model.main.Add(a))
	}
}

// looks adds n turns that each read something long.
func (r *rig) looks(n int) {
	for i := range n {
		r.says(fmt.Sprintf("look>item%d", i))
	}
}

func (r *rig) summarizes(texts ...string) {
	for _, text := range texts {
		check(r.model.summary.Add(fake.Answer{Parts: []fake.Part{fake.Text(text)}}))
	}
}

func (r *rig) row() runstate.RunRow {
	row, ok := r.db.Run(r.rc.Org, r.rc.Run)
	if !ok {
		panic("the run is gone")
	}
	return row
}

func (r *rig) hasEnded(o core.Outcome) {
	r.t.Helper()
	if row := r.row(); row.State != core.RunEnded || row.Outcome != o {
		r.t.Errorf("the run is %s with the outcome %s, want %s", row.State, row.Outcome, o)
	}
}

// entries returns the bodies of one kind of the journal.
func entries[T proto.Message](r *rig, kind journal.Kind) (out []T) {
	rt := core.NewRuntime()
	all, _, err := journal.Load(context.Background(), r.kept, journal.NewSealer(rt, r.host.KeyRing.Connect(rt)), r.ref)
	if err != nil {
		r.t.Fatalf("the journal of the run: %v", err)
	}
	for _, e := range all {
		if e.Kind == kind {
			out = append(out, must(journal.DecodeBody(e.Kind, e.Body)).(T))
		}
	}
	return out
}

// did returns the reports of one action.
func (r *rig) did(a Action) (out []Report) {
	for _, p := range r.reports {
		if p.Action == a {
			out = append(out, p)
		}
	}
	return out
}
