package fake

import (
	"testing"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/fake/internal/virtual"
	"github.com/veyraco/fingers/port"
)

// bench is one host, one engine copy and one run of it.
type bench struct {
	t     *testing.T
	w     *virtual.World
	host  *Host
	copy  *virtual.Copy
	ports Ports
	ids   *core.IDSource
	org   core.OrgID
	rc    port.RunContext
}

func newBench(t *testing.T, tools ...Tool) *bench {
	t.Helper()
	b := &bench{t: t, w: virtual.New(), org: core.OrgID{15: 7}}
	model, err := NewScripted(nil)
	if err != nil {
		t.Fatal(err)
	}
	if b.host, err = NewHost(b.w.Copy("host"), model, tools...); err != nil {
		t.Fatal(err)
	}
	b.copy = b.w.Copy("engine-1")
	b.ports = b.host.Connect(b.copy)
	b.ids = core.NewIDs(b.w.Copy("test"))
	b.rc = b.run()
	return b
}

// run returns the context of a new run.
func (b *bench) run() port.RunContext {
	b.t.Helper()
	m, err := b.host.Definitions.Manifest(b.org, AgentGardener, JobAnswer)
	if err != nil {
		b.t.Fatal(err)
	}
	rc, err := b.host.Run(b.ids, b.org, m)
	if err != nil {
		b.t.Fatal(err)
	}
	return rc
}

// play runs f as the engine copy and fails the test when it hangs.
func (b *bench) play(f func()) {
	b.t.Helper()
	if !b.w.Run(b.copy, f) {
		b.t.Fatal("the engine copy waits for something that never happens")
	}
}

// key returns the key of a call of the bench's run.
func (b *bench) key(turn core.Turn, call uint16) core.ToolKey {
	return core.ToolKey{Org: b.rc.Org, Run: b.rc.Run, Epoch: 1, Turn: turn, Call: call}
}

// plan plans a call of the engine's own loop and fails the test when it is refused.
func (b *bench) plan(tool, arguments string) port.ToolPlan {
	b.t.Helper()
	p, err := b.ports.Tools.Plan(b.t.Context(), b.rc, port.ToolCall{
		Number: 1, ProviderID: "call_1", Tool: tool, Arguments: []byte(arguments), Origin: port.OriginEngineLoop,
	})
	if err != nil {
		b.t.Fatalf("plan %s %s: %v", tool, arguments, err)
	}
	return p
}

// step returns a model step that every last hop would take.
func (b *bench) step(family string) port.StepRequest {
	b.t.Helper()
	call, err := b.ids.New()
	if err != nil {
		b.t.Fatal(err)
	}
	conn := ModelOpenAI()
	if family == dialect.AnthropicMessages {
		conn = ModelAnthropic()
	}
	return port.StepRequest{
		Handle: b.rc.Handle, Org: b.rc.Org, Run: b.rc.Run, RootOrder: b.rc.RootOrder, Call: call, Conn: conn,
		Family: family, MaxOutput: 1000,
		Content: dialect.Content{Sections: []dialect.Section{{Name: dialect.SectionMessages, Data: [][]byte{[]byte("[]")}}}},
	}
}
