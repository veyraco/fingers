package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/fake"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/sim/kernel"
)

// returning gives the work back to the model as the life cycle of the product does: with the notice about a failed proof.
type returning struct{ *proving }

func (l returning) Finish(ctx context.Context, r Run) (Verdict, error) {
	proof, err := l.m.ports.Proof.Check(ctx, r.Context(), port.DoneRule{Name: "done", Kind: core.ProofOutsideEvent})
	if err != nil {
		return Ended, err
	}
	if proof.State != port.ProofProved {
		notice := texts.Get("engine/proof_missing.txt") + "\n- the total"
		return Continue, r.Inject(dialect.Block{Kind: dialect.BlockNotice, Text: []byte(notice)})
	}
	return l.proving.Finish(ctx, r)
}

// addReturning starts a copy whose life cycle is returning.
func addReturning(r *rig, name string, id byte) *member {
	life := &proving{r: r}
	life.m = r.add(name, id, Hooks{Lifecycle: returning{life}})
	return life.m
}

// forming makes every model record one of a route that can hold an answer to a form.
type forming struct{ port.Definitions }

func (f forming) Model(ctx context.Context, m port.ManifestRef, c port.ConnectionRef) (port.ModelRecord, error) {
	record, err := f.Definitions.Model(ctx, m, c)
	record.Switches.OutputSchema = true
	return record, err
}

// withoutEffort makes every model record one of a route that takes no effort.
type withoutEffort struct{ port.Definitions }

func (w withoutEffort) Model(ctx context.Context, m port.ManifestRef, c port.ConnectionRef) (port.ModelRecord, error) {
	record, err := w.Definitions.Model(ctx, m, c)
	record.Switches.NoEffort = true
	return record, err
}

// beginning returns the bytes of a request in front of its messages.
func beginning(req port.StepRequest) string {
	var out []byte
	for _, s := range req.Content.Sections {
		if s.Name != dialect.SectionMessages {
			out = append(append(out, s.Name...), bytes.Join(s.Data, nil)...)
		}
	}
	return string(out)
}

func efforts(requests []port.StepRequest) (out []string) {
	for _, req := range requests {
		out = append(out, req.Options.Reasoning)
	}
	return out
}

var formSchema = json.RawMessage(`{"type":"object","properties":{"total":{"type":"string"}},"required":["total"],"additionalProperties":false}`)

// missingThenProved lets the first check of the proof fail.
func missingThenProved(r *rig) {
	check(r.host.Proofs.Set("done",
		port.ProofResult{State: port.ProofMissing, Points: []string{"the total"}},
		port.ProofResult{State: port.ProofProved, Evidence: port.Evidence{Kind: core.ProofOutsideEvent, ID: "reply"}},
	))
}

// The effort of the manifest goes with every step, and the effort after a return with the steps that come after the work
// was given back, on the same model. The change leaves the beginning of the request, and the messages before it, as they
// were (FG18). Without settings the options are those of before.
func TestEffortAndEffortAfterReturn(t *testing.T) {
	for name, c := range map[string]struct {
		settings *port.RunSettings
		want     []string
	}{
		"no settings":         {nil, []string{"", "", ""}},
		"effort":              {&port.RunSettings{Effort: "low"}, []string{"low", "low", "low"}},
		"after a return":      {&port.RunSettings{Effort: "low", EffortAfterReturn: "high"}, []string{"low", "low", "high"}},
		"after a return only": {&port.RunSettings{EffortAfterReturn: "high"}, []string{"", "", "high"}},
	} {
		for _, model := range []port.ConnectionRef{fake.ModelOpenAI(), fake.ModelAnthropic()} {
			t.Run(name+" "+model.Model, func(t *testing.T) {
				play(t, 2, time.Minute, []fake.Tool{tool("read", core.EffectReads, 10*time.Millisecond)}, func(r *rig) func() {
					r.set = c.settings
					r.defs = func(d port.Definitions) port.Definitions { return forming{d} }
					left := 0
					r.watch = func(_ core.RunID, e Event) { left += len(e.LeftOut) }
					addReturning(r, "a", 1)
					j := r.place(nil, model)
					missingThenProved(r)
					check(r.script.Add(r.says("read>1"), r.says("done"), r.says("done")))
					return func() {
						j.ended(core.OutcomeFinished)
						requests := r.script.Requests()
						if got := efforts(requests); !slices.Equal(got, c.want) {
							t.Fatalf("the efforts are %q, want %q", got, c.want)
						}
						for i, req := range requests {
							if req.Options.OutputSchema != nil || req.Options.NoTools || req.Conn != requests[0].Conn {
								t.Errorf("request %d: %+v of %+v", i+1, req.Options, req.Conn)
							}
							if beginning(req) != beginning(requests[0]) {
								t.Errorf("request %d has another beginning", i+1)
							}
						}
						if left != 0 {
							t.Errorf("%d settings were left out of steps that were not due any", left)
						}
						if model == fake.ModelOpenAI() {
							j.grows()
						}
					}
				})
			})
		}
	}
}

// A job with a form gives its final answer in a step without tools, which takes the form: when the model ends early it is
// asked for it once, also after its work was given back, and at the step limit the last step is that one.
func TestOutputFormOfAJob(t *testing.T) {
	for name, c := range map[string]struct {
		limit   uint32
		says    []string
		noTools []bool
	}{
		"ends early": {
			says: []string{"read>1", "done", "done", "done", "done"}, noTools: []bool{false, false, true, false, true},
		},
		"at the step limit": {limit: 2, says: []string{"read>1", "done"}, noTools: []bool{false, true}},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 2, 3*time.Minute, []fake.Tool{tool("read", core.EffectReads, 10*time.Millisecond)}, func(r *rig) func() {
				r.set = &port.RunSettings{StepLimit: c.limit, OutputSchema: formSchema}
				r.defs = func(d port.Definitions) port.Definitions { return forming{d} }
				if c.limit == 0 { // the work is given back once
					addReturning(r, "a", 1)
					missingThenProved(r)
				} else {
					r.add("a", 1, Hooks{})
				}
				j := r.place(nil)
				for _, say := range c.says {
					check(r.script.Add(r.says(say)))
				}
				return func() {
					j.ended(core.OutcomeFinished)
					var noTools []bool
					for i, req := range r.script.Requests() {
						noTools = append(noTools, req.Options.NoTools)
						if (req.Options.OutputSchema != nil) != req.Options.NoTools {
							t.Errorf("request %d: %+v", i+1, req.Options)
						}
					}
					if !slices.Equal(noTools, c.noTools) {
						t.Errorf("the steps without tools are %v, want %v", noTools, c.noTools)
					}
				}
			})
		})
	}
}

// A copy that takes the run over reads from the journal that the answer took the form, and asks for it no second time.
func TestOutputFormIsNotAskedTwice(t *testing.T) {
	play(t, 5, 10*time.Minute, nil, func(r *rig) func() {
		r.set = &port.RunSettings{OutputSchema: formSchema}
		r.defs = func(d port.Definitions) port.Definitions { return forming{d} }
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		r.w.OnPoint("a", "engine/journaled", kernel.KillHere().OnlyNth(3)) // behind the entry of the formed answer
		r.when("journal open", time.Minute, func() { r.add("b", 2, Hooks{}) })
		check(r.script.Add(r.says(allDone), r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			if n := len(r.script.Requests()); n != 2 {
				t.Errorf("the model was asked %d times: %s", n, j.kinds())
			}
		}
	})
}

// A copy that takes the run up reads from the journal that the work was given back.
func TestEffortAfterReturnIsKeptByTheNextCopy(t *testing.T) {
	play(t, 5, 3*time.Minute, []fake.Tool{tool("read", core.EffectReads, 3*time.Second)}, func(r *rig) func() {
		r.set = &port.RunSettings{Effort: "low", EffortAfterReturn: "high"}
		m := addReturning(r, "a", 1)
		j := r.place(nil)
		missingThenProved(r)
		check(r.script.AddFor(j.rc.Run, r.says("done"), r.says("read>1"), r.says("done")))
		r.when("call read", 500*time.Millisecond, func() {
			r.w.Kill(m.name)
			addReturning(r, "b", 2)
		})
		return func() {
			j.ended(core.OutcomeFinished)
			if got, want := efforts(r.script.Requests()), []string{"low", "high", "high"}; !slices.Equal(got, want) {
				t.Errorf("the efforts are %q, want %q", got, want)
			}
			opened := 0
			for _, e := range j.entries() {
				if e.Kind == journal.KindOpen {
					opened++
				}
			}
			if opened != 2 {
				t.Errorf("no second copy took the run: %s", j.kinds())
			}
		}
	})
}

// A route that takes no effort is sent none: no step names a level and no answer records one, and the event of every
// answer whose step was due a level says that it was left out.
func TestARouteWithoutEffort(t *testing.T) {
	for name, c := range map[string]struct {
		settings *port.RunSettings
		left     []string // what is left out of each of the three steps
	}{
		"no settings":         {nil, []string{"", "", ""}},
		"effort":              {&port.RunSettings{Effort: "low"}, []string{"effort", "effort", "effort"}},
		"after a return":      {&port.RunSettings{Effort: "low", EffortAfterReturn: "high"}, []string{"effort", "effort", "effort"}},
		"after a return only": {&port.RunSettings{EffortAfterReturn: "high"}, []string{"", "", "effort"}},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 2, time.Minute, []fake.Tool{tool("read", core.EffectReads, 10*time.Millisecond)}, func(r *rig) func() {
				r.set = c.settings
				r.defs = func(d port.Definitions) port.Definitions { return withoutEffort{d} }
				left := map[string]string{} // by the message, which for an answer is the id of the model call
				r.watch = func(_ core.RunID, e Event) {
					if len(e.LeftOut) > 0 {
						left[e.Message] = strings.Join(e.LeftOut, ",")
					}
				}
				addReturning(r, "a", 1)
				j := r.place(nil)
				missingThenProved(r)
				check(r.script.Add(r.says("read>1"), r.says("done"), r.says("done")))
				return func() {
					j.ended(core.OutcomeFinished)
					requests := r.script.Requests()
					if got := efforts(requests); !slices.Equal(got, []string{"", "", ""}) {
						t.Errorf("the efforts are %q, want none", got)
					}
					want := map[string]string{}
					for i, level := range c.left {
						if level != "" {
							want[requests[i].Call.String()] = level
						}
					}
					if !maps.Equal(left, want) {
						t.Errorf("left out %q, want %q", left, want)
					}
					answers := 0
					for _, e := range j.entries() {
						if e.Kind != journal.KindAnswer {
							continue
						}
						answers++
						if level := must(journal.DecodeBody(e.Kind, e.Body)).(*journalv1.Answer).GetThinkingLevel(); level != "" {
							t.Errorf("answer %d records the level %q, which was not sent", answers, level)
						}
					}
					if answers != 3 {
						t.Errorf("%d answers in the journal: %s", answers, j.kinds())
					}
				}
			})
		})
	}
}

// The step limit of a manifest lowers the limit that holds without it and never raises it; for an answer the stricter of
// both holds, and the last step of the run is the one without tools.
func TestStepLimit(t *testing.T) {
	for name, c := range map[string]struct {
		turns  int
		limit  uint32
		answer bool
		want   int
	}{
		"lower than the engine's":        {turns: 10, limit: 3, want: 3},
		"higher than the engine's":       {turns: 3, limit: 100, want: 3},
		"an answer under its own limit":  {limit: 3, answer: true, want: 3},
		"an answer over its own limit":   {limit: 100, answer: true, want: answerSteps},
		"an answer without a step limit": {answer: true, want: answerSteps},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 2, 3*time.Minute, []fake.Tool{tool("read", core.EffectReads, 10*time.Millisecond)}, func(r *rig) func() {
				r.config.Turns = c.turns
				r.set = &port.RunSettings{StepLimit: c.limit}
				r.add("a", 1, Hooks{})
				j := r.place(func(o *runstate.OrderRow) {
					if c.answer {
						o.Kind = core.OrderKindAnswer
					}
				})
				for i := range answerSteps + 2 {
					check(r.script.Add(r.says("read>" + string(rune('a'+i)))))
				}
				return func() {
					requests := r.script.Requests()
					if len(requests) != c.want {
						t.Fatalf("%d requests of run %s, want %d", len(requests), j.rc.Run, c.want)
					}
					if last := requests[len(requests)-1].Options.NoTools; last != c.answer {
						t.Errorf("the last step has no tools: %v, want %v", last, c.answer)
					}
				}
			})
		})
	}
}

// The form of the output is sent with the step that may call no tool and with no other. A route that takes no form gets
// the request without it, and the event of the answer says so.
func TestOutputForm(t *testing.T) {
	for name, takes := range map[string]bool{"a route with forms": true, "a route without": false} {
		t.Run(name, func(t *testing.T) {
			play(t, 2, time.Minute, []fake.Tool{tool("read", core.EffectReads, 10*time.Millisecond)}, func(r *rig) func() {
				r.set = &port.RunSettings{StepLimit: 2, OutputSchema: formSchema}
				if takes {
					r.defs = func(d port.Definitions) port.Definitions { return forming{d} }
				}
				left := map[string]string{} // by the message, which for an answer is the id of the model call
				r.watch = func(_ core.RunID, e Event) {
					if len(e.LeftOut) > 0 {
						left[e.Message] = strings.Join(e.LeftOut, ",")
					}
				}
				r.add("a", 1, Hooks{})
				r.place(func(o *runstate.OrderRow) { o.Kind = core.OrderKindAnswer })
				check(r.script.Add(r.says("read>1"), r.says("done")))
				return func() {
					requests := r.script.Requests()
					if len(requests) != 2 {
						t.Fatalf("%d requests", len(requests))
					}
					if first := requests[0].Options; first.OutputSchema != nil || first.NoTools {
						t.Errorf("a step with tools: %+v", first)
					}
					got, want := requests[1].Options.OutputSchema, map[string]string{requests[1].Call.String(): OutputForm}
					if takes {
						want = map[string]string{}
						if got == nil || !requests[1].Options.NoTools || !bytes.Contains(got.Schema, []byte(`"total"`)) {
							t.Errorf("the last step: %+v", requests[1].Options)
						}
					} else if got != nil {
						t.Errorf("the route takes no form: %s", got.Schema)
					}
					if !maps.Equal(left, want) {
						t.Errorf("left out %q, want %q", left, want)
					}
				}
			})
		})
	}
}

// The core tools of a manifest are the ones whose full definitions the first request holds; the others stay in the index.
func TestCoreTools(t *testing.T) {
	tools := []fake.Tool{tool("read", core.EffectReads, time.Millisecond), tool("look", core.EffectReads, time.Millisecond)}
	play(t, 2, time.Minute, tools, func(r *rig) func() {
		r.set = &port.RunSettings{CoreTools: []string{"look"}}
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says("done")))
		return func() {
			j.ended(core.OutcomeFinished)
			var all []byte
			for _, s := range r.script.Requests()[0].Content.Sections {
				all = append(all, bytes.Join(s.Data, nil)...)
			}
			got := string(all)
			if !strings.Contains(got, `"name":"look"`) || strings.Contains(got, `"name":"read"`) {
				t.Errorf("the definitions: %s", got)
			}
			if !strings.Contains(got, "- read: The tool read") {
				t.Errorf("no line for the tool that left the core set: %s", got)
			}
		}
	})
}

// A setting that nothing could carry out is refused when the run starts: the run parks and asks no model.
func TestSettingsRefusedAtTheStart(t *testing.T) {
	for name, settings := range map[string]port.RunSettings{
		"a tool the run does not have": {CoreTools: []string{"read", "nothing"}},
		"no effort":                    {Effort: "loud"},
		"no form":                      {OutputSchema: json.RawMessage(`[1]`)},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 2, time.Minute, []fake.Tool{tool("read", core.EffectReads, time.Millisecond)}, func(r *rig) func() {
				r.set = &settings
				r.add("a", 1, Hooks{})
				j := r.place(nil)
				return func() {
					j.parked(core.ParkDefinitionUnreadable)
					if n := len(r.script.Requests()); n != 0 {
						t.Errorf("%d requests", n)
					}
				}
			})
		})
	}
}

// unpaired is a tool gateway without the two general tools: every tool it has stands in its core set.
type unpaired struct{ port.ToolGateway }

func (u unpaired) Catalogue(ctx context.Context, m port.ManifestRef) (port.ToolCatalogue, error) {
	catalogue, err := u.ToolGateway.Catalogue(ctx, m)
	catalogue.Search, catalogue.Run = dialect.ToolDef{}, dialect.ToolDef{}
	return catalogue, err
}

// Without the general pair and on a route without deferred definitions, a tool that core_tools leaves out cannot be
// reached: the settings are refused when the run starts, like every other setting that nothing could carry out.
func TestCoreToolsThatLeaveAToolOutOfReach(t *testing.T) {
	tools := []fake.Tool{tool("read", core.EffectReads, time.Millisecond), tool("look", core.EffectReads, time.Millisecond)}
	play(t, 2, time.Minute, tools, func(r *rig) func() {
		r.set = &port.RunSettings{CoreTools: []string{"look"}}
		r.gateway = func(g port.ToolGateway) port.ToolGateway { return unpaired{g} }
		r.add("a", 1, Hooks{})
		j := r.place(nil, fake.ModelOpenAI())
		check(r.script.Add(r.says("done")))
		return func() {
			j.parked(core.ParkDefinitionUnreadable)
			if n := len(r.script.Requests()); n != 0 {
				t.Errorf("%d requests", n)
			}
		}
	})
}

// marked is a sandbox that marks what a command wrote as outside content, as a sandbox session does.
type marked struct{ *terminal }

func (s marked) Exec(ctx context.Context, r Run, p port.ToolPlan, key core.ToolKey) (port.ToolResult, error) {
	result, err := s.terminal.Exec(ctx, r, p, key)
	result.Label = port.LabelOutsideContent
	return result, err
}

// A tool of a sandbox that core_tools leaves out is called through the general tool on a route without deferred
// definitions. After the loss of the sandbox its call is listed like any other, and that of another tool is not.
func TestSandboxCallsThroughTheGeneralTool(t *testing.T) {
	play(t, 2, 10*time.Minute, []fake.Tool{shell(), sets(time.Second), looks(0)}, func(r *rig) func() {
		r.set = &port.RunSettings{CoreTools: []string{"look"}}
		var listed []string
		m := new(*member)
		box := marked{&terminal{m: m, code: func(c *inside) {
			if c.name != "two" {
				return
			}
			calls, err := c.run.(LostWork).SandboxCalls(c.ctx, 0)
			if err != nil {
				t.Error(err)
			}
			for _, call := range calls {
				listed = append(listed, call.Plan.Tool+" "+call.Plan.Target)
				if call.Plan.Origin != port.OriginEngineLoop {
					t.Errorf("the listed call %s came from %d", call.Plan.Tool, call.Plan.Origin)
				}
			}
		}}}
		*m = r.add("a", 1, Hooks{Sandbox: box})
		j := r.place(nil, fake.ModelOpenAI())
		general := func(id, tool, target string) fake.Part {
			return fake.Call(id, "tools__run", `{"name":"`+tool+`","arguments":`+arguments(target)+`}`)
		}
		first := r.says()
		first.Parts = []fake.Part{general("call_1", "shell", "one"), general("call_2", "set", "a")}
		second := r.says()
		second.Parts = []fake.Part{general("call_3", "shell", "two")}
		check(r.script.Add(first, second, r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			if want := []string{"shell one"}; !slices.Equal(listed, want) {
				t.Errorf("the calls of the sandbox are %q, want %q", listed, want)
			}
		}
	})
}

// withdrawn is a tool gateway that no longer has the shell once gone says so.
type withdrawn struct {
	port.ToolGateway
	gone *bool
}

func (w withdrawn) Catalogue(ctx context.Context, m port.ManifestRef) (port.ToolCatalogue, error) {
	catalogue, err := w.ToolGateway.Catalogue(ctx, m)
	if !*w.gone {
		return catalogue, err
	}
	shell := func(d port.ToolDef) bool { return d.Name == "shell" }
	catalogue.Core = slices.DeleteFunc(slices.Clone(catalogue.Core), shell)
	catalogue.Deferred = slices.DeleteFunc(slices.Clone(catalogue.Deferred), shell)
	catalogue.Limits = maps.Clone(catalogue.Limits)
	delete(catalogue.Limits, "shell")
	return catalogue, err
}

// A call through the general tool that cannot be planned a second time is listed under the name of the tool that it
// asked for: whoever reads the list is told what is not run again.
func TestAnUnplannedCallThroughTheGeneralTool(t *testing.T) {
	play(t, 2, 10*time.Minute, []fake.Tool{shell(), looks(0)}, func(r *rig) func() {
		r.set = &port.RunSettings{CoreTools: []string{"look"}}
		gone := new(bool)
		r.gateway = func(g port.ToolGateway) port.ToolGateway { return withdrawn{g, gone} }
		var listed []string
		m := new(*member)
		box := marked{&terminal{m: m, code: func(c *inside) {
			if c.name != "two" {
				return
			}
			*gone = true
			calls, err := c.run.(LostWork).SandboxCalls(c.ctx, 0)
			*gone = false
			if err != nil {
				t.Error(err)
			}
			for _, call := range calls {
				listed = append(listed, fmt.Sprintf("%s %t", call.Plan.Tool, call.Unplanned))
				if call.Plan.Origin != port.OriginEngineLoop {
					t.Errorf("the listed call %s came from %d", call.Plan.Tool, call.Plan.Origin)
				}
			}
		}}}
		*m = r.add("a", 1, Hooks{Sandbox: box})
		j := r.place(nil, fake.ModelOpenAI())
		general := func(id, target string) fake.Part {
			return fake.Call(id, "tools__run", `{"name":"shell","arguments":`+arguments(target)+`}`)
		}
		first := r.says()
		first.Parts = []fake.Part{general("call_1", "one")}
		second := r.says()
		second.Parts = []fake.Part{general("call_2", "two")}
		check(r.script.Add(first, second, r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			if want := []string{"shell true"}; !slices.Equal(listed, want) {
				t.Errorf("the calls of the sandbox are %q, want %q", listed, want)
			}
		}
	})
}
