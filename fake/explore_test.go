package fake

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/sim/kernel"
)

// Two engine copies send the same four calls, as an old holder of a run and the next one can. The network loses or
// delays requests and answers, and one copy may be killed anywhere. Whatever happens, each key changes something
// once, and everyone who gets an answer gets the same one.
func TestOwnerRuleUnderTheSimulator(t *testing.T) {
	report := kernel.Explore(kernel.Scenario{Name: "owner-rule", Until: 2 * time.Minute, Build: buildOwnerRule}, kernel.Seeds(1, 300), 1)
	if !report.OK() {
		t.Error(report)
	}
}

func buildOwnerRule(w *kernel.World) {
	const calls = 4
	plan := w.Rand()
	machine := w.Runtime("host")
	inside, _ := changing("records__set", core.ScopeInside, time.Duration(plan.IntN(3))*time.Second)
	outside, _ := changing("post__send", core.ScopeOutside, 0)
	model, err := NewScripted(nil)
	if err != nil {
		panic(err)
	}
	host, err := NewHost(machine, model, inside, outside)
	if err != nil {
		panic(err)
	}
	org := core.OrgID{1}
	m, err := host.Definitions.Manifest(org, AgentGardener, JobTidy)
	if err != nil {
		panic(err)
	}
	rc, err := host.Run(core.NewIDs(machine), org, m)
	if err != nil {
		panic(err)
	}

	key := func(call int) core.ToolKey {
		return core.ToolKey{Org: org, Run: rc.Run, Epoch: 1, Turn: 1, Call: uint16(call)}
	}
	names := []string{"copy-a", "copy-b"}
	answers := map[int][]string{} // by call
	done := map[string]int{}
	for _, name := range names {
		rt := w.Runtime(name)
		gateway := host.Tools.Connect(rt)
		for call := 1; call <= calls; call++ {
			rt.Go("call", func() {
				for {
					tool := []string{"records__set", "post__send"}[call%2]
					p, err := gateway.Plan(context.Background(), rc, port.ToolCall{
						Number: uint16(call), ProviderID: "c", Tool: tool, Arguments: []byte(`{"id":"a"}`), Origin: port.OriginEngineLoop,
					})
					if err == nil {
						var r port.ToolResult
						if r, err = gateway.Execute(context.Background(), rc, p, key(call)); err == nil {
							answers[call] = append(answers[call], string(r.Body))
							done[name]++
							return
						}
					}
					rt.Sleep(time.Second)
				}
			})
		}
	}

	point := []string{"tools/Execute", "tools/Execute/answer"}[plan.IntN(2)]
	fault := []kernel.Fault{kernel.Fail(), kernel.Delay(5 * time.Second), kernel.KillHere()}[plan.IntN(3)]
	w.OnPoint(names[plan.IntN(2)], point, fault.OnlyNth(1+plan.IntN(calls)))

	w.Check("one change for each key", func() error {
		for call := 1; call <= calls; call++ {
			if n := host.Owner.ChangesOf(key(call)); n > 1 || n == 0 && len(answers[call]) > 0 {
				return fmt.Errorf("call %d changed something %d times", call, n)
			}
			for _, body := range answers[call] {
				if body != answers[call][0] {
					return fmt.Errorf("call %d was answered with %q", call, answers[call])
				}
			}
		}
		return nil
	})
	w.Check("every copy gets its answers", func() error {
		for _, name := range names {
			if w.Now() > time.Minute && !w.Killed(name) && done[name] != calls {
				return errors.New(name + " still waits")
			}
		}
		return nil
	})
}
