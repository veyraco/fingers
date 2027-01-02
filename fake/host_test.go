package fake

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/port"
)

func TestCatalogueIsTheSmallOneOfTheContract(t *testing.T) {
	b := newBench(t)
	b.play(func() {
		small, err := b.ports.Definitions.Model(t.Context(), b.rc.Manifest, ModelOpenAI())
		if err != nil || small.Family != dialect.OpenAIChat || small.ToolsPerRequest != 12 || small.DeferredTools {
			t.Errorf("the first model is %+v, %v", small, err)
		}
		large, err := b.ports.Definitions.Model(t.Context(), b.rc.Manifest, ModelAnthropic())
		if err != nil || large.Family != dialect.AnthropicMessages || !large.DeferredTools {
			t.Errorf("the second model is %+v, %v", large, err)
		}
		if _, err := b.ports.Definitions.Model(t.Context(), b.rc.Manifest, port.ConnectionRef{Model: "none"}); !errors.Is(err, ErrNotInCatalogue) {
			t.Errorf("a model that does not exist: %v", err)
		}

		shared := map[[32]byte]int{}
		for _, agent := range []string{AgentGardener, AgentLibrarian} {
			for _, job := range []string{JobAnswer, JobReport, JobTidy} {
				m, err := b.host.Definitions.Manifest(b.org, agent, job)
				if err != nil {
					t.Fatal(err)
				}
				var parts port.StableParts
				for range 2 {
					if parts, err = b.ports.Definitions.Parts(t.Context(), m); err != nil {
						t.Fatal(err)
					}
				}
				if parts.Shared != 4 || !slices.IsSortedFunc(parts.Parts, func(x, y dialect.StablePart) int { return int(x.Kind) - int(y.Kind) }) {
					t.Errorf("%s, %s: the parts are not in order: %+v", agent, job, parts)
				}
				var hashes []byte
				for _, part := range parts.Parts {
					if part.Hash != sha256.Sum256(part.Text) {
						t.Errorf("part %d has a wrong hash", part.Kind)
					}
					hashes = append(hashes, part.Hash[:]...)
				}
				if parts.Hash != sha256.Sum256(hashes) {
					t.Error("the hash over the parts is wrong")
				}
				shared[parts.Hash]++
			}
		}
		if len(shared) != 6 || b.host.Definitions.Built() != 6 {
			t.Errorf("%d prefixes, built %d times", len(shared), b.host.Definitions.Built())
		}
	})
	if _, err := b.host.Definitions.Manifest(b.org, "nobody", JobAnswer); !errors.Is(err, ErrNotInCatalogue) {
		t.Errorf("an agent that does not exist: %v", err)
	}
}

func TestEmergencyStopNamesWhatIsStopped(t *testing.T) {
	b := newBench(t)
	b.play(func() {
		for _, name := range []string{AgentGardener, JobAnswer, ModelOpenAI().Connection.String()} {
			b.host.Definitions.Stop(name, "checked by a person")
			if stopped, what := b.ports.Definitions.Stopped(b.rc.Manifest); !stopped || !strings.Contains(what, name) {
				t.Errorf("%s: %t, %q", name, stopped, what)
			}
			b.host.Definitions.Stop(name, "")
		}
		b.host.Definitions.Stop(AgentLibrarian, "checked by a person")
		if stopped, what := b.ports.Definitions.Stopped(b.rc.Manifest); stopped {
			t.Errorf("a stop of another agent stops the run: %q", what)
		}
	})
}

func TestToolCatalogueAndPlan(t *testing.T) {
	b := newBench(t)
	b.rc.Manifest.Doc.Tools = slices.DeleteFunc(b.rc.Manifest.Doc.Tools, func(name string) bool { return name == "mcp__post__send" })
	b.play(func() {
		c, err := b.ports.Tools.Catalogue(t.Context(), b.rc.Manifest)
		if err != nil {
			t.Fatal(err)
		}
		if len(c.Core) != 6 || len(c.Deferred) != 9 || c.Search.Name == "" || c.Run.Name == "" {
			t.Errorf("%d core tools, %d deferred, pair %q and %q", len(c.Core), len(c.Deferred), c.Search.Name, c.Run.Name)
		}
		for _, def := range c.Deferred {
			if !def.Deferred || !bytes.Contains(c.Index, []byte("- "+def.Name+": ")) || c.Limits[def.Name].MaxResultBytes == 0 {
				t.Errorf("%s is not deferred, not in the index or without a limit", def.Name)
			}
		}

		// The general pair leads to the same plan as a direct call, however the arguments are written.
		direct := b.plan("records__update", `{"value":"2","id":"a"}`)
		paired := b.plan(c.Run.Name, `{"name":"records__update","arguments":{ "id" : "a", "value":"2"}}`)
		if direct.Digest != paired.Digest || paired.Tool != "records__update" || paired.Target != "a" {
			t.Errorf("direct %+v, through the pair %+v", direct, paired)
		}
		found := b.execute(b.plan(c.Search.Name, `{"query":"weather"}`), b.key(1, 1))
		if text := string(found.Body); !strings.Contains(text, "mcp__weather__week") || strings.Contains(text, "calendar__free") {
			t.Errorf("the search found %s", text)
		}

		for name, call := range map[string]port.ToolCall{
			"a tool that was not granted": {Number: 1, ProviderID: "c", Tool: "mcp__post__send", Arguments: []byte(`{}`), Origin: port.OriginEngineLoop},
			"arguments that are no JSON":  {Number: 1, ProviderID: "c", Tool: "records__get", Arguments: []byte(`{"id":`), Origin: port.OriginEngineLoop},
			"arguments that are a list":   {Number: 1, ProviderID: "c", Tool: "records__get", Arguments: []byte(`[]`), Origin: port.OriginEngineLoop},
			"no number":                   {ProviderID: "c", Tool: "records__get", Arguments: []byte(`{}`), Origin: port.OriginEngineLoop},
			"no origin":                   {Number: 1, ProviderID: "c", Tool: "records__get", Arguments: []byte(`{}`)},
			"no external id":              {Number: 1, ProviderID: "c", Tool: "records__get", Arguments: []byte(`{}`), Origin: port.OriginSDKLoop},
		} {
			if _, err := b.ports.Tools.Plan(t.Context(), b.rc, call); err == nil {
				t.Errorf("%s got a plan", name)
			}
		}
	})
}

func TestExecuteRefusesWhatPlanDidNotDecide(t *testing.T) {
	b := newBench(t)
	b.play(func() {
		good := b.plan("records__update", `{"id":"a"}`)
		refused := func(what string, p port.ToolPlan, key core.ToolKey, want error) {
			t.Helper()
			if _, err := b.ports.Tools.Execute(t.Context(), b.rc, p, key); err == nil || want != nil && !errors.Is(err, want) {
				t.Errorf("%s: %v", what, err)
			}
		}
		changed := good
		changed.Canonical = []byte(`{"id":"b"}`)
		refused("changed arguments", changed, b.key(1, 1), ErrBadPlan)
		weaker := good
		weaker.Effect = core.EffectReads
		refused("a weaker effect", weaker, b.key(1, 1), ErrBadPlan)
		refused("a sandbox tool", b.plan("bash", `{}`), b.key(1, 1), ErrBadPlan)
		foreign := b.key(1, 1)
		foreign.Run = core.RunID{1}
		refused("the key of another run", good, foreign, nil)

		ask := b.plan("records__delete", `{"id":"a"}`)
		if ask.Approval != port.ApprovalAskPerson {
			t.Errorf("the plan is %+v", ask)
		}
		refused("a call nobody approved", ask, b.key(1, 1), ErrNotApproved)
		b.host.Tools.Approve(b.rc, ask)
		b.want("approved call", b.execute(ask, b.key(1, 1)), port.ToolOK, "ok", b.key(1, 1), 1)
	})
}

// The gateway knows nothing about a call in a sandbox, so it must not say that the call never ran.
func TestCloseKeyRefusesSandboxTools(t *testing.T) {
	b := newBench(t)
	b.play(func() {
		for _, tool := range []string{"bash", "write", "edit"} {
			if out, err := b.ports.Tools.CloseKey(t.Context(), b.rc, tool, b.key(1, 1)); !errors.Is(err, ErrBadPlan) || out.State != 0 {
				t.Errorf("closing a key of %s: %+v, %v", tool, out, err)
			}
		}
	})
}

// Runs that are not for real change nothing and leave nothing on a task (RC73, S-047).
func TestRunsThatNeverWriteForReal(t *testing.T) {
	b := newBench(t)
	b.play(func() {
		for i, change := range []func(rc *port.RunContext){
			func(rc *port.RunContext) { rc.Kind = core.RunKindEval },
			func(rc *port.RunContext) { rc.Kind = core.RunKindPlayground },
			func(rc *port.RunContext) { rc.OrderKind = core.OrderKindTrial },
		} {
			b.rc = b.run()
			change(&b.rc)
			key := b.key(1, 1)
			b.want("stand-in", b.execute(b.plan("records__update", `{"id":"a"}`), key), port.ToolOK, "", key, 0)
			if n := len(b.host.Tools.StandIns()); n != i+1 {
				t.Errorf("%d stand-ins", n)
			}
			entry := port.UpdateEntry{Task: b.rc.Task, Step: 1, Phase: port.UpdateStart, Text: "started"}
			if err := b.ports.Updates.Write(t.Context(), b.rc, entry); err == nil {
				t.Error("an Updates entry was written")
			}
		}
	})
}

func TestResultIsCutToTheLimitOfItsTool(t *testing.T) {
	tool := Tool{
		Def:    port.ToolDef{Name: "long", Description: "Say much", Schema: []byte(`{}`)},
		Effect: core.EffectReads, Scope: core.ScopeOutside, Limit: port.ToolLimit{MaxResultBytes: 4},
		Do: func([]byte) port.ToolResult { return port.ToolResult{Body: []byte("abc€")} },
	}
	b := newBench(t, tool)
	b.play(func() {
		r := b.execute(b.plan("long", `{}`), b.key(1, 1))
		if string(r.Body) != "abc" || !r.Truncated || r.Label != port.LabelOutsideContent {
			t.Errorf("the result is %+v", r)
		}
	})
}

func TestCatalogueCaps(t *testing.T) {
	tool := func(name string, inCore bool, size int) Tool {
		return Tool{
			Def:    port.ToolDef{Name: name, Description: strings.Repeat("d", size), Schema: []byte(`{}`)},
			Effect: core.EffectReads, Scope: core.ScopeInside, Core: inCore,
		}
	}
	many := func(n int, inCore bool, size int) []Tool {
		var out []Tool
		for i := range n {
			out = append(out, tool("tool_"+strings.Repeat("x", i+1), inCore, size))
		}
		return out
	}
	for name, c := range map[string]struct {
		tools []Tool
		fits  bool
	}{
		"8 core tools":      {many(8, true, 1), true},
		"9 core tools":      {many(9, true, 1), false},
		"40 deferred tools": {many(40, false, 1), true},
		"41 deferred tools": {many(41, false, 1), false},
		"too many bytes":    {many(3, false, 40_000), false},
		"one name twice":    {append(many(1, true, 1), many(1, false, 1)...), false},
	} {
		if _, err := NewTools(NewOwner(core.NewRuntime(), 0), c.tools...); (err == nil) != c.fits {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A core that comes after 300 ms finds an engine that has gone on without it (FG25).
func TestMemoryCoreLaterThanTheEngineWaits(t *testing.T) {
	const limit = 300 * time.Millisecond
	for _, c := range []struct {
		late time.Duration
		want string
	}{{0, "facts"}, {299 * time.Millisecond, "facts"}, {301 * time.Millisecond, "none"}} {
		b := newBench(t)
		b.host.Memory.Set(b.org, AgentGardener, []byte("facts"))
		b.host.Memory.Late(c.late)
		b.play(func() {
			answer := b.copy.NewQueue(1)
			b.copy.Go("memory", func() {
				facts, err := b.ports.Memory.Read(t.Context(), b.rc)
				if err != nil {
					t.Error(err)
				}
				answer.Put(string(facts))
			})
			got := "none"
			if v, ok := answer.Take(limit); ok {
				got = v.(string)
			}
			if got != c.want || b.copy.Steady() != min(c.late, limit) {
				t.Errorf("a core after %s: the engine had %q after %s", c.late, got, b.copy.Steady())
			}
		})
		if b.host.Memory.Reads() != 1 {
			t.Errorf("%d reads", b.host.Memory.Reads())
		}
	}
}

func TestObjectsAndKeysBelongToOneOrganization(t *testing.T) {
	b := newBench(t)
	other := core.OrgID{15: 8}
	b.play(func() {
		if err := b.ports.Objects.Put(t.Context(), b.org, "k", strings.NewReader("one")); err != nil {
			t.Fatal(err)
		}
		if err := b.ports.Objects.Put(t.Context(), b.org, "k", iotest.ErrReader(io.ErrUnexpectedEOF)); err == nil {
			t.Error("half an object was stored")
		}
		r, err := b.ports.Objects.Get(t.Context(), b.org, "k")
		if err != nil {
			t.Fatal(err)
		}
		if data, err := io.ReadAll(r); err != nil || string(data) != "one" {
			t.Errorf("read %q, %v", data, err)
		}
		if _, err := b.ports.Objects.Get(t.Context(), other, "k"); !errors.Is(err, port.ErrNoObject) {
			t.Errorf("another organization: %v", err)
		}

		first, sealed, err := b.ports.KeyRing.DataKey(t.Context(), b.org)
		if err != nil || first != 1 || len(sealed) != 32 {
			t.Fatalf("version %d with %d bytes, %v", first, len(sealed), err)
		}
		b.host.KeyRing.Rotate(b.org)
		second, _, err := b.ports.KeyRing.DataKey(t.Context(), b.org)
		if err != nil || second != 2 {
			t.Errorf("after a rotation: version %d, %v", second, err)
		}
		if opened, err := b.ports.KeyRing.DataKeyVersion(t.Context(), b.org, 1); err != nil || !bytes.Equal(opened, sealed) {
			t.Errorf("the first key does not open any more: %v", err)
		}
		for _, version := range []uint32{0, 3} {
			if _, err := b.ports.KeyRing.DataKeyVersion(t.Context(), b.org, version); !errors.Is(err, port.ErrNoKeyVersion) {
				t.Errorf("version %d was never made: %v", version, err)
			}
		}
		if _, foreign, err := b.ports.KeyRing.DataKey(t.Context(), other); err != nil || bytes.Equal(foreign, sealed) {
			t.Errorf("two organizations share a key: %v", err)
		}
		b.host.KeyRing.Erase(b.org)
		if _, err := b.ports.KeyRing.DataKeyVersion(t.Context(), b.org, 1); !errors.Is(err, ErrErased) || !errors.Is(err, port.ErrNoKeyVersion) {
			t.Errorf("after the erasure: %v", err)
		}
	})
}

func TestProofAnswersInTurnForEachOrder(t *testing.T) {
	b := newBench(t)
	proved := port.ProofResult{State: port.ProofProved, Evidence: port.Evidence{Kind: core.ProofDeliveryOnTime, ID: "report-1"}}
	missing := port.ProofResult{State: port.ProofMissing, Points: []string{"the date is missing"}}
	if err := b.host.Proofs.Set("report-is-there", missing, proved); err != nil {
		t.Fatal(err)
	}
	if err := b.host.Proofs.Set("empty", port.ProofResult{State: port.ProofMissing}); err == nil {
		t.Error("an answer without its points was accepted")
	}
	other := b.run()
	b.play(func() {
		rule := port.DoneRule{Name: "report-is-there", Kind: core.ProofDeliveryOnTime}
		for i, want := range []port.ProofState{port.ProofMissing, port.ProofProved, port.ProofProved} {
			if r, err := b.ports.Proof.Check(t.Context(), b.rc, rule); err != nil || r.State != want {
				t.Errorf("check %d: %+v, %v", i+1, r, err)
			}
		}
		if r, err := b.ports.Proof.Check(t.Context(), other, rule); err != nil || r.State != port.ProofMissing {
			t.Errorf("the first check of another order: %+v, %v", r, err)
		}
		rule.Kind = core.ProofOutsideEvent
		if _, err := b.ports.Proof.Check(t.Context(), b.rc, rule); err == nil {
			t.Error("a proof of the wrong kind was accepted")
		}
		if _, err := b.ports.Proof.Check(t.Context(), b.rc, port.DoneRule{Name: "none"}); !errors.Is(err, ErrNoSuchCheck) {
			t.Errorf("a check that does not exist: %v", err)
		}
	})
}

func TestLiveFramesNeverBlock(t *testing.T) {
	b := newBench(t)
	run := b.rc.Run
	b.host.Live = NewLive(2)
	b.ports = b.host.Connect(b.copy)
	b.play(func() {
		b.ports.Live.Publish(run, []byte("nobody looks"))
		b.host.Live.Watch(run)
		if !b.ports.Live.Watched(run) || b.ports.Live.Watched(core.RunID{}) {
			t.Error("the wrong run is watched")
		}
		frame := []byte("1")
		for range 3 {
			b.ports.Live.Publish(run, frame)
			frame[0]++
		}
	})
	got := b.host.Live.Take(run)
	if len(got) != 2 || string(got[0]) != "1" || string(got[1]) != "2" || b.host.Live.Dropped() != 2 {
		t.Errorf("frames %q, %d dropped", got, b.host.Live.Dropped())
	}
	if !b.host.Live.watching(run) {
		t.Error("taking the frames ended the watching")
	}
}

func TestUpdatesHaveOneEntryPerStepAndItem(t *testing.T) {
	b := newBench(t)
	b.play(func() {
		start := port.UpdateEntry{Task: b.rc.Task, Step: 3, Number: 1, Item: "a", Phase: port.UpdateStart, Tool: "records__update", Text: "Changing a"}
		result := start
		result.Phase, result.Text = port.UpdateResult, "Changed a"
		repeated := start
		repeated.Text = "Changing a again"
		for _, e := range []port.UpdateEntry{start, result, repeated} {
			if err := b.ports.Updates.Write(t.Context(), b.rc, e); err != nil {
				t.Fatal(err)
			}
		}
		two := start
		two.Text = "two\nlines"
		if err := b.ports.Updates.Write(t.Context(), b.rc, two); err == nil {
			t.Error("two lines were accepted")
		}
		for phase, known := range map[port.UpdatePhase]bool{0: false, port.UpdateHostHolds: true, port.UpdateHostHolds + 1: false} {
			e := start
			e.Item, e.Phase = "b", phase
			if err := b.ports.Updates.Write(t.Context(), b.rc, e); (err == nil) != known {
				t.Errorf("an entry with the phase %d: %v", phase, err)
			}
		}
	})
	got := b.host.Updates.Of(b.org, b.rc.Task)
	if len(got) != 3 || got[0].Text != "Changing a again" || got[1].Text != "Changed a" || got[2].Phase != port.UpdateHostHolds {
		t.Errorf("entries %+v", got)
	}
}

func TestAccessTokensTenancyAndRecords(t *testing.T) {
	b := newBench(t)
	b.host.Tenancy = NewTenancy(4)
	b.ports = b.host.Connect(b.copy)
	b.play(func() {
		var unset port.Rights
		if unset != port.RightsNotKnown {
			t.Errorf("the zero value of an answer is %d, want not known", unset)
		}
		if may, _ := b.ports.Access.StillAllowed(t.Context(), b.rc); may != port.RightsAllowed {
			t.Errorf("a new run: %d, want allowed", may)
		}
		b.host.Access.TakeAway(b.rc.Run, "the person left")
		if may, reason := b.ports.Access.StillAllowed(t.Context(), b.rc); may != port.RightsRefused || reason != "the person left" {
			t.Errorf("after the rights were taken away: %d, %q", may, reason)
		}
		b.host.Access.Force(port.RightsNotKnown)
		if may, _ := b.ports.Access.StillAllowed(t.Context(), b.rc); may != port.RightsNotKnown {
			t.Errorf("a host that cannot tell answered %d", may)
		}
		b.host.Access.Unforce()
		if may, _ := b.ports.Access.StillAllowed(t.Context(), b.rc); may != port.RightsRefused {
			t.Errorf("after the host can tell again: %d, want refused", may)
		}

		token, expires, err := b.ports.Tokens.ForRun(t.Context(), b.rc)
		if err != nil || !bytes.Contains(token, []byte("production run "+b.rc.Run.String())) || !expires.After(b.copy.Now()) {
			t.Errorf("token %q until %s, %v", token, expires, err)
		}
		b.rc.Principal = nil
		if _, _, err := b.ports.Tokens.ForRun(t.Context(), b.rc); err == nil {
			t.Error("a run without a principal got a token")
		}

		if shard := b.ports.Tenancy.DataShard(b.org); shard < 0 || shard > 3 || shard != b.ports.Tenancy.DataShard(b.org) {
			t.Errorf("data shard %d", shard)
		}
		b.host.Tenancy.Move(b.org, 9)
		if shard := b.ports.Tenancy.DataShard(b.org); shard != 9 {
			t.Errorf("after a move: data shard %d", shard)
		}

		b.ports.Records.Step(port.StepRecord{Turn: 1})
		b.ports.Records.Timing(port.TimingRecord{Turn: 1})
	})
	if len(b.host.Records.Steps()) != 1 || len(b.host.Records.Timings()) != 1 {
		t.Error("the records did not arrive")
	}
}

// Every method of every port passes a point before it does its work, and a failing one after it where it can fail.
func TestEveryPortHasItsPoints(t *testing.T) {
	b := newBench(t)
	seen := map[string]int{}
	b.w.OnPoint = func(_, point string) error { seen[point]++; return nil }
	b.play(func() {
		ctx, p := t.Context(), b.ports
		_, _ = p.Model.Step(ctx, b.step(dialect.OpenAIChat))
		_, _ = p.Tools.Catalogue(ctx, b.rc.Manifest)
		b.execute(b.plan("records__get", `{}`), b.key(1, 1))
		b.closeKey("records__update", b.key(1, 2))
		_, _ = p.Definitions.Parts(ctx, b.rc.Manifest)
		_, _ = p.Definitions.Model(ctx, b.rc.Manifest, ModelOpenAI())
		p.Definitions.Stopped(b.rc.Manifest)
		_, _ = p.Memory.Read(ctx, b.rc)
		sb := b.bind(b.rc, "")
		b.exec(sb, 3, "bash", `{}`)
		_, _ = p.Sandbox.Save(ctx, sb, true, 0)
		_ = p.Sandbox.SetFlags(ctx, sb, true, nil)
		_, _ = p.Sandbox.Release(ctx, sb)
		_ = p.Objects.Put(ctx, b.org, "k", strings.NewReader(""))
		_, _ = p.Objects.Get(ctx, b.org, "k")
		_, _, _ = p.KeyRing.DataKey(ctx, b.org)
		_, _ = p.KeyRing.DataKeyVersion(ctx, b.org, 1)
		_, _, _ = p.Tokens.ForRun(ctx, b.rc)
		p.Access.StillAllowed(t.Context(), b.rc)
		_, _ = p.Proof.Check(ctx, b.rc, port.DoneRule{})
		p.Live.Watched(b.rc.Run)
		p.Live.Publish(b.rc.Run, nil)
		p.Records.Step(port.StepRecord{})
		p.Records.Timing(port.TimingRecord{})
		_ = p.Updates.Write(ctx, b.rc, port.UpdateEntry{Task: b.rc.Task, Phase: port.UpdateStart, Text: "a"})
		p.Tenancy.DataShard(b.org)
	})
	// Methods that cannot fail have no second point; Step, Start and Check failed here before they had an effect.
	single := []string{
		"model/Step", "proof/Check", "definitions/Stopped", "access/StillAllowed", "live/Watched",
		"live/Publish", "records/Step", "records/Timing", "tenancy/DataShard",
	}
	double := []string{
		"tools/Catalogue", "tools/Plan", "tools/Execute", "tools/CloseKey", "definitions/Parts", "definitions/Model",
		"memory/Read", "sandbox/Bind", "sandbox/Exec", "sandbox/Save", "sandbox/SetFlags", "sandbox/Release",
		"objects/Put", "objects/Get", "keyring/DataKey", "keyring/DataKeyVersion", "tokens/ForRun",
		"updates/Write",
	}
	for _, point := range single {
		if seen[point] == 0 || seen[point+answered] != 0 {
			t.Errorf("%s was passed %d times, its answer %d times", point, seen[point], seen[point+answered])
		}
	}
	for _, point := range double {
		if seen[point] == 0 || seen[point+answered] != seen[point] {
			t.Errorf("%s was passed %d times, its answer %d times", point, seen[point], seen[point+answered])
		}
	}
}
