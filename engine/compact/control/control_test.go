package control

import (
	"bytes"
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/engine/compact"
	"github.com/veyraco/fingers/fake"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/sim/kernel"
	"github.com/veyraco/fingers/toolcall"
)

// large is a result of about 7,500 tokens. Thirteen of them reach the threshold of the first fake model, 96,000 tokens.
const large = 30_000

// content returns the messages of the request that a run would make now.
func content(r engine.Run) string {
	var out []string
	for _, s := range r.Pieces().Request(0).Sections {
		out = append(out, string(bytes.Join(s.Data, nil)))
	}
	return strings.Join(out, "\n")
}

// A long job compacts once, and the request after it still has twenty facts, although the model wrote a summary without any
// of them (FG26). The prefix and the last turns keep their bytes, and the journal alone gives the same request.
func TestLongJobKeepsItsFacts(t *testing.T) {
	var facts, missing []string
	plan := ""
	for i := range 5 {
		plan += fmt.Sprintf("%d. planned step %c\n", i+1, 'A'+i)
		missing = append(missing, fmt.Sprintf("open point %c", 'A'+i))
		facts = append(facts, fmt.Sprintf("planned step %c", 'A'+i), fmt.Sprintf("open point %c", 'A'+i),
			fmt.Sprintf("- set shelf%d", i), fmt.Sprintf("file%d.txt", i))
	}
	var here, again string
	in := setup{
		body:    large,
		missing: missing,
		deps: func(d *Deps) {
			d.Plan = func(context.Context, port.RunContext) ([]byte, error) { return []byte(plan), nil }
		},
		finish: func(run engine.Run) {
			r := run.(engine.ContextRun)
			here = content(r)
			check(r.Rebuild(r.Transcript()))
			again = content(r)
		},
	}
	play(t, 5*time.Minute, in, func(r *rig) {
		r.says("Done.") // the check finds the open points, which the compaction later takes into its summary
		for i := range 5 {
			tool := "read"
			if i > 2 {
				tool = "edit"
			}
			r.says(fmt.Sprintf("set>shelf%d %s>file%d.txt look>early%d", i, tool, i, i))
		}
		r.looks(13)
		r.says("All is tidy.")
		r.summarizes("Nothing worth a word happened.")
	}, func(r *rig) {
		r.hasEnded(core.OutcomeFinished)
		done, turns := entries[*journalv1.Compacted](r, journal.KindCompacted), r.turns()
		if len(done) != 1 || len(r.questions()) != 1 || len(r.did(Compacted)) != 1 || len(r.did(Failed)) != 0 || len(turns) != 20 {
			t.Fatalf("%d compactions, %d questions, %d turns", len(done), len(r.questions()), len(turns))
		}
		if p := r.did(Compacted)[0]; p.Before <= 96_000 || p.Before > 105_000 || p.After > 40_000 || !p.Continued || p.Usage.Input == 0 {
			t.Errorf("the report is %+v", p)
		}
		if here != again || here == "" {
			t.Error("the request of the run is not the one that its journal gives")
		}

		at := slices.IndexFunc(turns, func(q request) bool { return strings.Contains(q.all(), "Nothing worth a word") })
		if at < 1 {
			t.Fatal("no request has the summary")
		}
		before, after := turns[at-1].messages(), turns[at].messages()
		for _, fact := range facts {
			if !strings.Contains(turns[at].all(), fact) {
				t.Errorf("the fact %q is lost", fact)
			}
		}
		if strings.Contains(turns[at].all(), "early0 word") {
			t.Error("an old result is still there")
		}
		for _, section := range []string{dialect.SectionTools, dialect.SectionSystem} {
			if turns[at].sections[section] != turns[0].sections[section] {
				t.Errorf("the compaction changed the section %s", section)
			}
		}
		if after[0] != before[0] {
			t.Error("the compaction changed the system text")
		}
		cut := slices.IndexFunc(after, func(m string) bool { return strings.Contains(m, "Nothing worth a word") })
		has := func(m string) bool { return strings.Contains(m, ordered) }
		if o := slices.IndexFunc(after, has); o < 0 || o >= cut || after[o] != before[slices.IndexFunc(before, has)] {
			t.Error("the order does not stand word for word in front of the summary")
		}
		kept := after[cut+1 : len(after)-2] // the last two are the answer and the result since the request before
		if len(kept) < 2 || !slices.Equal(kept, before[len(before)-len(kept):]) {
			t.Errorf("%d messages stayed, and they are not the last ones of the request before", len(kept))
		}
		for _, c := range done[0].GetChanges() {
			if !strings.HasPrefix(c.GetKey(), "v1:") || c.GetTarget() == "" || c.GetState() != uint32(core.ChangeDone) {
				t.Errorf("a change of the entry is %v", c)
			}
		}
		if n := len(done[0].GetChanges()); n != 7 {
			t.Errorf("the entry has %d changes, want 7", n)
		}
		calls, spent := done[0].GetCalls(), r.did(Compacted)[0].Usage
		if len(calls) != 1 || calls[0].GetModel() != fake.ModelOpenAI().Model || len(calls[0].GetCallId()) != 16 ||
			!bytes.Equal(calls[0].GetConnectionId(), id(fake.ModelOpenAI())) || calls[0].GetUsage().GetInput() != spent.Input {
			t.Errorf("the entry has the calls %v, and the report %+v", calls, spent)
		}
		r.totalsCountCalls(calls)
	})
}

// id is the connection of a model as the journal writes it.
func id(c port.ConnectionRef) []byte { return c.Connection[:] }

// totalsCountCalls checks that the close entry counts the tokens of the answers and of these calls, and as turns the answers
// alone.
func (r *rig) totalsCountCalls(calls []*journalv1.ModelCall) {
	r.t.Helper()
	answers, closed := entries[*journalv1.Answer](r, journal.KindAnswer), entries[*journalv1.Close](r, journal.KindClose)
	input := uint64(0)
	for _, a := range answers {
		input += a.GetUsage().GetInput()
	}
	for _, c := range calls {
		input += c.GetUsage().GetInput()
	}
	if len(closed) != 1 || closed[0].GetTotals().GetInput() != input || closed[0].GetTotals().GetTurns() != uint32(len(answers)) {
		r.t.Errorf("the run closed with %v, and the journal has %d input tokens in %d turns", closed, input, len(answers))
	}
}

// Every call of a compaction is in its entry, also one that broke off, and the totals count their tokens (point 17).
func TestCallsOfASummary(t *testing.T) {
	play(t, 10*time.Minute, setup{body: large, models: []port.ConnectionRef{fake.ModelAnthropic()}}, func(r *rig) {
		r.looks(8)
		check(r.model.main.Add(fake.Answer{Refuse: port.ErrTooLong{}}))
		r.says("All is tidy.")
		check(r.model.summary.Add(fake.Answer{Parts: []fake.Part{fake.Text("Half")}, Break: port.ErrProviderDown{Started: true}}))
		r.summarizes("Short.")
	}, func(r *rig) {
		r.hasEnded(core.OutcomeFinished)
		done := entries[*journalv1.Compacted](r, journal.KindCompacted)
		if len(done) != 1 {
			t.Fatalf("%d compactions", len(done))
		}
		calls := done[0].GetCalls()
		if len(calls) != 2 || !calls[0].GetUsage().GetEstimated() || calls[1].GetUsage().GetEstimated() ||
			bytes.Equal(calls[0].GetCallId(), calls[1].GetCallId()) || calls[1].GetUsage().GetInput() == 0 {
			t.Fatalf("the entry has the calls %v", calls)
		}
		r.totalsCountCalls(calls)
	})
}

// A call for a summary that says nothing ends like one that broke off, and is made again.
func TestSilentSummary(t *testing.T) {
	play(t, 10*time.Minute, setup{body: large, models: []port.ConnectionRef{fake.ModelAnthropic()}}, func(r *rig) {
		r.looks(8)
		check(r.model.main.Add(fake.Answer{Refuse: port.ErrTooLong{}}))
		r.says("All is tidy.")
		check(r.model.summary.Add(fake.Answer{Parts: []fake.Part{fake.Text("Half"), fake.Text("never")}, Gap: time.Hour}))
		r.summarizes("Short.")
	}, func(r *rig) {
		r.hasEnded(core.OutcomeFinished)
		done := entries[*journalv1.Compacted](r, journal.KindCompacted)
		if len(done) != 1 || len(done[0].GetCalls()) != 2 {
			t.Fatalf("the entries of the compaction are %v", done)
		}
		r.totalsCountCalls(done[0].GetCalls())
	})
}

// A compaction that is needed never waits for a text: when the plan of the job cannot be had, or does not come in planWait,
// the summary is made without it (point 16).
func TestNoPlan(t *testing.T) {
	for name, plan := range map[string]func(rt core.Runtime) func(context.Context, port.RunContext) ([]byte, error){
		"fails": func(core.Runtime) func(context.Context, port.RunContext) ([]byte, error) {
			return func(context.Context, port.RunContext) ([]byte, error) {
				return []byte("half a plan"), errors.New("no plan")
			}
		},
		"does not answer": func(rt core.Runtime) func(context.Context, port.RunContext) ([]byte, error) {
			return func(ctx context.Context, _ port.RunContext) ([]byte, error) {
				for ctx.Err() == nil {
					rt.Sleep(time.Second)
				}
				return []byte("a late plan"), nil
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 5*time.Minute, setup{body: large, deps: func(d *Deps) { d.Plan = plan(d.RT) }}, func(r *rig) {
				r.looks(13)
				r.says("All is tidy.")
				r.summarizes("Short.")
			}, func(r *rig) {
				r.hasEnded(core.OutcomeFinished)
				done, reports := entries[*journalv1.Compacted](r, journal.KindCompacted), r.did(Compacted)
				if len(done) != 1 || len(done[0].GetPlan()) != 0 || len(reports) != 1 || reports[0].PlanErr == nil {
					t.Fatalf("the entries are %v and the reports %+v", done, reports)
				}
				if took := reports[0].Took; name == "does not answer" && (took < planWait || took > planWait+2*time.Second) {
					t.Errorf("the compaction took %s", took)
				}
			})
		})
	}
}

// The points of the last check stay in every later summary, although the notice that told them is long gone (point 16).
func TestOpenPointsAreCarried(t *testing.T) {
	in := setup{body: large, missing: []string{"the total", "the date"}, models: []port.ConnectionRef{fake.ModelAnthropic()}}
	play(t, 10*time.Minute, in, func(r *rig) {
		r.says("Done.")
		for range 2 {
			r.looks(8)
			check(r.model.main.Add(fake.Answer{Refuse: port.ErrTooLong{}}))
		}
		r.says("All is tidy.")
		// A compaction asks twice when it cuts a turn in two, as the message of the check can make it do.
		r.summarizes("Short.", "Short.", "Short.", "Short.")
	}, func(r *rig) {
		r.hasEnded(core.OutcomeFinished)
		done := entries[*journalv1.Compacted](r, journal.KindCompacted)
		if len(done) != 2 {
			t.Fatalf("%d compactions", len(done))
		}
		for _, entry := range done {
			if !slices.Equal(entry.GetOpenPoints(), in.missing) {
				t.Errorf("an entry has the open points %q", entry.GetOpenPoints())
			}
		}
	})
}

// unmarked returns the messages without the cache marks, which move from one request to the next.
func unmarked(messages []string) []string {
	for i := range messages {
		messages[i] = strings.ReplaceAll(messages[i], `,"cache_control":{"type":"ephemeral"}`, "")
	}
	return messages
}

// pictures counts those of a request.
func pictures(q request) int { return strings.Count(q.all(), `"type":"image`) }

// Above twenty pictures in a request of the anthropic_messages family, the oldest ones of tool results give way, ten at a
// time: the order keeps its own, and between two tenths the request only grows (point 20). The other family keeps all.
func TestManyPictures(t *testing.T) {
	const shots = 34
	for name, c := range map[string]struct {
		model port.ConnectionRef
		out   func(taken int) int // the pictures of tool results that are left out after so many were taken
	}{
		"anthropic": {fake.ModelAnthropic(), func(taken int) int {
			if all := taken + 1; all > 20 {
				return min((all-11)/10*10, taken)
			}
			return 0
		}},
		"openai": {fake.ModelOpenAI(), func(int) int { return 0 }},
	} {
		t.Run(name, func(t *testing.T) {
			in := setup{
				models: []port.ConnectionRef{c.model}, pictures: 64,
				record: func(m *port.ModelRecord) { m.Images = true },
			}
			play(t, 5*time.Minute, in, func(r *rig) {
				for i := range shots {
					r.says(fmt.Sprintf("shot>p%d", i))
				}
				r.says("All is tidy.")
			}, func(r *rig) {
				r.hasEnded(core.OutcomeFinished)
				turns := r.turns()
				if len(turns) != shots+1 {
					t.Fatalf("%d turns", len(turns))
				}
				for taken, q := range turns {
					if got, want := pictures(q), 1+taken-c.out(taken); got != want {
						t.Errorf("the request after %d pictures of tools has %d pictures, want %d", taken, got, want)
					}
					if taken > 0 && c.out(taken) == c.out(taken-1) {
						before, after := unmarked(turns[taken-1].messages()), unmarked(q.messages())
						if len(after) < len(before) || !slices.Equal(after[:len(before)], before) {
							t.Errorf("the request after %d pictures does not continue the one before", taken)
						}
					}
				}
				// One report for each step of ten pictures, and none for the requests in between.
				var want, got []int
				for taken := 1; taken <= shots; taken++ {
					if more := c.out(taken) - c.out(taken-1); more > 0 {
						want = append(want, more)
					}
				}
				for _, p := range r.did(PicturesLeftOut) {
					got = append(got, p.Pictures)
				}
				if !slices.Equal(got, want) || len(r.reports) != len(got) {
					t.Errorf("reports of %v pictures, want %v; all reports: %+v", got, want, r.reports)
				}
			})
		})
	}
}

// noted is a run of which only its names are asked.
type noted struct{ engine.ContextRun }

func (noted) Context() port.RunContext { return port.RunContext{} }
func (noted) Turn() core.Turn          { return 7 }

// A request that is built again, for example after a wait in which its memory was given up, leaves the same pictures out and
// reports nothing. After a compaction fewer are left out, and the next ones are reported again.
func TestPicturesAreReportedOnce(t *testing.T) {
	var got []int
	c, s := New(Deps{RT: core.NewRuntime(), Observe: func(p Report) { got = append(got, p.Pictures) }}), &state{}
	for _, omitted := range []int{0, 10, 10, 30, 0, 10} {
		c.leftOut(noted{}, s, omitted)
	}
	if want := []int{10, 20, 10}; !slices.Equal(got, want) {
		t.Errorf("reports of %v pictures, want %v", got, want)
	}
}

// When the engine moves the run to the next model of its manifest, the first request there already leaves the older pictures out
// (point 20): a model that is asked for the first time gets no request that its provider refuses.
func TestManyPicturesAfterAMove(t *testing.T) {
	const shots, before = 34, 30 // the first model goes away after so many pictures of tools
	first, backup := fake.ModelOpenAI(), fake.ModelAnthropic()
	for name, away := range map[string]error{"switched off": port.ErrProviderOff{}, "down": port.ErrProviderDown{}} {
		t.Run(name, func(t *testing.T) {
			in := setup{
				models: []port.ConnectionRef{first, backup}, pictures: 64,
				record: func(m *port.ModelRecord) { m.Images = true },
			}
			play(t, 30*time.Minute, in, func(r *rig) {
				r.model.refuse = func(q request) error {
					if q.Conn == first && len(r.turns()) > before {
						return away
					}
					return nil
				}
				for i := range shots {
					r.says(fmt.Sprintf("shot>p%d", i))
				}
				r.says("All is tidy.")
			}, func(r *rig) {
				r.hasEnded(core.OutcomeFinished)
				moved := slices.DeleteFunc(r.turns(), func(q request) bool { return q.Conn != backup })
				if len(moved) != shots-before+1 {
					t.Fatalf("the backup was asked %d times", len(moved))
				}
				for i, q := range moved { // 31 to 35 pictures with that of the order, so 20 are left out
					if got, want := pictures(q), 1+before+i-20; got != want {
						t.Errorf("request %d to the backup has %d pictures, want %d", i, got, want)
					}
				}
				if did := r.did(PicturesLeftOut); len(did) != 1 || did[0].Pictures != 20 || did[0].Conn != backup {
					t.Errorf("the reports are %+v, want one of 20 pictures", did)
				}
			})
		})
	}
}

// A conversation that is too long for the next model is compacted before that model is asked, and this compaction does not take
// the run back to the model that has just gone away (WI35).
func TestCompactionAfterAMove(t *testing.T) {
	const looks = 8 // about 60,000 tokens: enough for the first model
	first, backup := fake.ModelOpenAI(), fake.ModelAnthropic()
	in := setup{
		body: large, models: []port.ConnectionRef{first, backup},
		record: func(m *port.ModelRecord) {
			if m.Family == dialect.AnthropicMessages {
				m.CompactAt = 40_000
			}
		},
	}
	play(t, 5*time.Minute, in, func(r *rig) {
		r.looks(looks)
		check(r.model.main.Add(fake.Answer{Refuse: port.ErrProviderOff{}}))
		r.says("All is tidy.")
		r.summarizes("Short.")
	}, func(r *rig) {
		r.hasEnded(core.OutcomeFinished)
		if asked := r.questions(); len(asked) != 1 || asked[0].Conn != backup {
			t.Fatalf("%d questions for a summary, want one to the backup", len(asked))
		}
		turns := r.turns()
		if len(turns) != looks+2 {
			t.Fatalf("%d requests", len(turns))
		}
		if last := turns[len(turns)-1]; last.Conn != backup || !strings.Contains(last.all(), "Short.") {
			t.Errorf("the request after the move went to %s, or it is not the short conversation", last.Conn.Model)
		}
	})
}

// counting is a compact.Saver that counts how often the conversation was looked at.
type counting struct {
	compact.SaveNothing
	looks *int
}

func (c counting) PlanPrune([]compact.PieceInfo, int, int) []compact.PruneEdit {
	*c.looks++
	return nil
}

// A picture counts with policy.ImageTokens before a request, not by the length of its bytes: six large pictures do not make
// the compaction read the conversation (point 21).
func TestPicturesAreNotBytes(t *testing.T) {
	looks := 0
	in := setup{
		models: []port.ConnectionRef{fake.ModelAnthropic()}, pictures: 200 << 10,
		record: func(m *port.ModelRecord) { m.CompactAt = 40_000 },
		deps:   func(d *Deps) { d.Saver = func(Setup) compact.Saver { return counting{looks: &looks} } },
	}
	play(t, 5*time.Minute, in, func(r *rig) {
		r.model.usage = func(_ request, u *port.Usage) { u.Input = 1000 } // the provider counts a picture by its points
		for i := range 6 {
			r.says(fmt.Sprintf("shot>p%d", i))
		}
		r.says("All is tidy.")
	}, func(r *rig) {
		r.hasEnded(core.OutcomeFinished)
		if looks != 0 || len(r.questions()) != 0 {
			t.Errorf("the conversation was looked at %d times, with %d summaries", looks, len(r.questions()))
		}
	})
}

// A request that holds a picture teaches nothing about text: the provider counts a picture by its points, so its bytes would make
// every later estimate wrong (FG21).
func TestPicturesTeachNothing(t *testing.T) {
	in := setup{models: []port.ConnectionRef{fake.ModelAnthropic()}, pictures: 40 << 10}
	play(t, 5*time.Minute, in, func(r *rig) {
		r.model.usage = func(_ request, u *port.Usage) { u.Input = 20_000 }
		r.says("shot>a")
		r.says("shot>b")
		r.says("All is tidy.")
	}, func(r *rig) {
		r.hasEnded(core.OutcomeFinished)
		conn := in.models[0]
		name, text := conn.Connection.String()+"/"+conn.Model, make([]byte, 8000)
		got, want := r.c.counter(r.rc.Org).Count(name, text), new(core.LearnedCounter).Count(name, text)
		if got != want {
			t.Errorf("8000 bytes count as %d tokens after requests with pictures, want %d as before", got, want)
		}
	})
}

// The summary goes on from the request that the provider has in its cache; with the lever off it is a request of its own
// without tools, and a cheaper model writes it only when the manifest of the run names that model.
func TestWhoWritesTheSummary(t *testing.T) {
	other := fake.ModelAnthropic()
	routed := func(d *Deps) { d.Saver = func(Setup) compact.Saver { return saver{route: other} } }
	for name, c := range map[string]struct {
		in         setup
		continued  bool
		connection port.ConnectionRef
	}{
		"goes on": {setup{}, true, fake.ModelOpenAI()},
		"lever off": {setup{deps: func(d *Deps) {
			d.Levers = func(Setup) Levers { return Levers{} }
		}}, false, fake.ModelOpenAI()},
		"cheaper model":        {setup{deps: routed, models: []port.ConnectionRef{fake.ModelOpenAI(), other}}, false, other},
		"model of nobody":      {setup{deps: routed}, true, fake.ModelOpenAI()},
		"no room for a longer": {setup{record: func(m *port.ModelRecord) { m.Window = 100_000; m.CompactAt = 96_000 }}, false, fake.ModelOpenAI()},
	} {
		t.Run(name, func(t *testing.T) {
			in := c.in
			in.body = large
			play(t, 5*time.Minute, in, func(r *rig) {
				r.looks(15)
				r.says("All is tidy.")
				r.summarizes("Short.")
			}, func(r *rig) {
				r.hasEnded(core.OutcomeFinished)
				asked := r.questions()
				if len(asked) != 1 || asked[0].Conn != c.connection {
					t.Fatalf("%d questions: %+v", len(asked), r.reports)
				}
				at := slices.IndexFunc(r.model.requests, func(q request) bool { return q.summary })
				before := r.model.requests[at-1]
				goesOn := asked[0].follows(before) &&
					asked[0].sections[dialect.SectionTools] == before.sections[dialect.SectionTools]
				if goesOn != c.continued || r.did(Compacted)[0].Continued != c.continued {
					t.Errorf("the question goes on from the request: %t, want %t", goesOn, c.continued)
				}
				if tools := asked[0].sections[dialect.SectionTools]; !c.continued && len(tools) > 2 {
					t.Errorf("the question has the tools %s", tools)
				}
				if strings.Contains(r.turns()[len(r.turns())-1].all(), "You are a context summarization assistant") {
					t.Error("the question stayed in the conversation")
				}
			})
		})
	}
}

// A summary that goes on at the end of the run's request has the effort of the steps: with another one the provider may
// not read the messages in front of it from its cache (FG18).
func TestEffortOfASummary(t *testing.T) {
	in := setup{body: large, settings: &port.RunSettings{Effort: "low"}}
	play(t, 5*time.Minute, in, func(r *rig) {
		r.looks(15)
		r.says("All is tidy.")
		r.summarizes("Short.")
	}, func(r *rig) {
		r.hasEnded(core.OutcomeFinished)
		if len(r.questions()) != 1 || !r.did(Compacted)[0].Continued {
			t.Fatalf("%d questions: %+v", len(r.questions()), r.reports)
		}
		for i, q := range r.model.requests {
			if q.Options.Reasoning != "low" {
				t.Errorf("request %d, a summary %v, has the effort %q", i+1, q.summary, q.Options.Reasoning)
			}
		}
	})
}

// A run that changes from one request family to the other goes on in the same journal, which keeps the whole conversation
// (FG46). A compaction takes it back to the first model of its manifest (WI35).
func TestAnotherFamily(t *testing.T) {
	in := setup{body: 2 * large, models: []port.ConnectionRef{fake.ModelOpenAI(), fake.ModelAnthropic()}}
	play(t, 5*time.Minute, in, func(r *rig) {
		r.says("set>shelf1", "look>first")
		check(r.model.main.Add(fake.Answer{Refuse: port.ErrProviderOff{}}))
		r.looks(12)
		r.says("All is tidy.")
		r.summarizes("Short.")
	}, func(r *rig) {
		r.hasEnded(core.OutcomeFinished)
		turns := r.turns()
		if len(turns) != 16 {
			t.Fatalf("%d requests", len(turns))
		}
		if q := turns[3]; q.Family != dialect.AnthropicMessages || !strings.Contains(q.all(), "result of shelf1") || !strings.Contains(q.all(), "first word") {
			t.Errorf("the first request of the other model speaks %s and lost something", q.Family)
		}
		at := slices.IndexFunc(turns, func(q request) bool { return strings.Contains(q.all(), "Short.") })
		if at < 4 || turns[at-1].Conn != fake.ModelAnthropic() || turns[at].Conn != fake.ModelOpenAI() {
			t.Errorf("after the compaction the run did not go back: request %d", at)
		}
		if answers := entries[*journalv1.Answer](r, journal.KindAnswer); len(answers) != 15 {
			t.Errorf("the journal has %d answers", len(answers))
		}
		results := entries[*journalv1.Results](r, journal.KindResults)
		if len(results) != 14 || string(results[0].GetResults()[0].GetBody()) != "result of shelf1" {
			t.Errorf("the journal has %d entries with results", len(results))
		}
	})
}

// A conversation that the provider calls too long is compacted and asked again, whichever way it says so (GR645, GR672). It
// waits for a provider that is busy, and a second time in a row there is nothing left to summarize.
func TestTooLong(t *testing.T) {
	refused := fake.Answer{Refuse: port.ErrTooLong{}}
	full := fake.Answer{Stop: dialect.StopMaxOutput}
	for name, c := range map[string]struct {
		answers []fake.Answer
		busy    bool
		want    core.Outcome
	}{
		"refused":         {[]fake.Answer{refused}, false, core.OutcomeFinished},
		"window":          {[]fake.Answer{{Parts: []fake.Part{fake.Text("half")}, Stop: dialect.StopWindow}}, false, core.OutcomeFinished},
		"finished answer": {[]fake.Answer{full}, false, core.OutcomeFinished},
		"busy":            {[]fake.Answer{refused}, true, core.OutcomeFinished},
		"twice":           {[]fake.Answer{refused, refused}, false, core.OutcomeFailed},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 5*time.Minute, setup{body: large, models: []port.ConnectionRef{fake.ModelAnthropic()}}, func(r *rig) {
				r.model.usage = func(_ request, u *port.Usage) {
					if name == "finished answer" && len(r.turns()) == 9 && len(r.questions()) == 0 {
						*u = port.Usage{Input: 199_990}
					}
				}
				r.looks(8)
				check(r.model.main.Add(c.answers...))
				r.says("All is tidy.")
				if c.busy {
					check(r.model.summary.Add(fake.Answer{Refuse: port.ErrBusy{RetryAfter: 20 * time.Second}}))
				}
				r.summarizes("Short.")
			}, func(r *rig) {
				r.hasEnded(c.want)
				asked := r.questions()
				done := r.did(Compacted)
				if len(done) != 1 || !done[0].Forced || done[0].Continued {
					t.Fatalf("the compactions are %+v", done)
				}
				if c.busy {
					if len(asked) != 2 || asked[1].at-asked[0].at < 20*time.Second {
						t.Errorf("%d questions, the second one came too early", len(asked))
					}
				} else if len(asked) != 1 {
					t.Errorf("%d questions", len(asked))
				}
				if last := r.turns()[len(r.turns())-1]; !strings.Contains(last.all(), "Short.") || strings.Contains(last.all(), "item0 word") {
					t.Error("the request after the compaction has the old turns")
				}
			})
		})
	}
}

// A provider that stays away while a run needs a compaction does not end the attempt (RC74, U81). After five minutes, or at
// once when it is switched off or the connection is gone, the next model of the run's list makes the compaction and the step.
// When none is left, the run parks, unless the provider comes back while the step is still tried: then the compaction is made
// late. An account that is used up, a refused credential and an unknown model park the run at the first question that meets them,
// although there is a next model (WD44).
func TestProviderStaysAway(t *testing.T) {
	first, backup := fake.ModelOpenAI(), fake.ModelAnthropic()
	both := []port.ConnectionRef{first, backup}
	for name, c := range map[string]struct {
		models []port.ConnectionRef
		away   map[port.ConnectionRef]error
		waits  bool // for the first model
		parks  bool
		reason core.ParkReason // zero: core.ParkProviderDown
		note   string          // of the park, when only a person can help: then no other model is asked
		back   time.Duration   // after the refusal; zero: the providers stay away
	}{
		"down, with a backup":       {models: both, away: map[port.ConnectionRef]error{first: port.ErrProviderDown{}}, waits: true},
		"down, without a backup":    {models: both[:1], away: map[port.ConnectionRef]error{first: port.ErrProviderDown{}}, waits: true, parks: true},
		"down, and the backup busy": {models: both, away: map[port.ConnectionRef]error{first: port.ErrProviderDown{}, backup: port.ErrBusy{}}, waits: true, parks: true},
		"switched off":              {models: both, away: map[port.ConnectionRef]error{first: port.ErrProviderOff{}}},
		"route moved":               {models: both, away: map[port.ConnectionRef]error{first: port.ErrRouteMoved{}}},
		"route moved to another pool": {models: both[:1], away: map[port.ConnectionRef]error{first: port.ErrRouteMoved{Pool: &port.PoolRecord{
			Pool: "pool-b", Family: dialect.OpenAIChat, Window: 100_000, MaxOutput: 4_000,
		}}}, waits: true, parks: true},
		"removed, with a backup":    {models: both, away: map[port.ConnectionRef]error{first: port.ErrConnectionRemoved{}}},
		"removed, without a backup": {models: both[:1], away: map[port.ConnectionRef]error{first: port.ErrConnectionRemoved{}}, parks: true, reason: core.ParkConnectionRemoved},
		"used up, with a backup":    {models: both, away: map[port.ConnectionRef]error{first: port.ErrCapReached{}}, parks: true, reason: core.ParkModelConnection, note: "used up"},
		"used up, without a backup": {models: both[:1], away: map[port.ConnectionRef]error{first: port.ErrCapReached{}}, parks: true, reason: core.ParkModelConnection, note: "used up"},
		"sign-in failed":            {models: both, away: map[port.ConnectionRef]error{first: port.ErrAuthFailed{}}, parks: true, reason: core.ParkModelConnection, note: "credential"},
		"unknown model":             {models: both, away: map[port.ConnectionRef]error{first: port.ErrUnknownModel{}}, parks: true, reason: core.ParkModelConnection, note: "does not know the model"},
		"all switched off":          {models: both, away: map[port.ConnectionRef]error{first: port.ErrProviderOff{}, backup: port.ErrProviderOff{}}, parks: true},
		"down for six minutes":      {models: both[:1], away: map[port.ConnectionRef]error{first: port.ErrProviderDown{}}, back: 6 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 30*time.Minute, setup{body: large, models: c.models}, func(r *rig) {
				refused := time.Duration(0)
				r.model.refuse = func(q request) error {
					switch turns := len(r.turns()); {
					case turns < 9:
						return nil
					case turns == 9 && !q.summary:
						refused = q.at
						return port.ErrTooLong{} // and from now on somebody is away
					case c.away[q.Conn] != nil && (c.back == 0 || q.at < refused+c.back):
						return c.away[q.Conn]
					case !q.summary && !strings.Contains(q.all(), "Short."):
						return port.ErrTooLong{}
					}
					return nil
				}
				r.looks(8)
				r.says("All is tidy.")
				r.summarizes("Short.")
			}, func(r *rig) {
				asked, turns, written := r.questions(), r.turns(), len(entries[*journalv1.Compacted](r, journal.KindCompacted))
				if len(asked) == 0 || asked[0].Conn != first {
					t.Fatalf("%d questions, the first one not to the first model", len(asked))
				}
				// Who is away for a reason that no wait takes away is asked once, not a second time in another form.
				if n := len(slices.DeleteFunc(slices.Clone(asked), func(q request) bool { return q.Conn != first })); !c.waits && c.back == 0 && n != 1 {
					t.Errorf("the first model was asked %d times for a summary, want once", n)
				}
				if c.parks {
					if row := r.row(); row.State != core.RunParked || row.ParkReason != cmp.Or(c.reason, core.ParkProviderDown) || written != 0 {
						t.Errorf("the run is %s with the reason %s and has %d compactions", row.State, row.ParkReason, written)
					}
					if c.note == "" {
						return
					}
					if !strings.HasPrefix(r.why, "parked: ") || !strings.Contains(r.why, c.note) {
						t.Errorf("the run ended with %q, want a park whose note has %q", r.why, c.note)
					}
					if slices.ContainsFunc(r.model.requests, func(q request) bool { return q.Conn != first }) {
						t.Error("another model was asked")
					}
					if len(turns) != 9 {
						t.Errorf("%d turns: the model was asked again after it had refused the summary", len(turns))
					}
					return
				}
				r.hasEnded(core.OutcomeFinished)
				if written != 1 {
					t.Errorf("%d compactions", written)
				}
				if c.back > 0 {
					if last := turns[len(turns)-1]; last.at-turns[8].at < c.back || !strings.Contains(last.all(), "Short.") {
						t.Errorf("the last of %d turns came %v after the refusal, or it is not the short conversation", len(turns), last.at-turns[8].at)
					}
					return
				}
				if len(turns) != 10 || turns[9].Conn != backup || !strings.Contains(turns[9].all(), "Short.") {
					t.Fatalf("%d turns, and the last one is not the short conversation for the backup", len(turns))
				}
				last := asked[len(asked)-1]
				if last.Conn != backup {
					t.Error("the backup did not write the summary")
				}
				waited := last.at - asked[0].at
				if c.waits && (waited < 4*time.Minute || waited > 6*time.Minute) || !c.waits && waited > 10*time.Second {
					t.Errorf("the backup was asked %v after the first model", waited)
				}
			})
		})
	}
}

// The same three errors park the run also when the conversation still fits, and only a summary was due (WD44).
func TestTheOwnModelNeedsAPerson(t *testing.T) {
	for _, refuse := range []error{port.ErrCapReached{}, port.ErrAuthFailed{}, port.ErrUnknownModel{}} {
		t.Run(fmt.Sprintf("%T", refuse), func(t *testing.T) {
			play(t, 5*time.Minute, setup{body: large, models: []port.ConnectionRef{fake.ModelOpenAI(), fake.ModelAnthropic()}}, func(r *rig) {
				r.looks(15)
				check(r.model.summary.Add(fake.Answer{Refuse: refuse}))
			}, func(r *rig) {
				if row := r.row(); row.State != core.RunParked || row.ParkReason != core.ParkModelConnection {
					t.Errorf("the run is %s with the reason %s", row.State, row.ParkReason)
				}
				if last := r.model.requests[len(r.model.requests)-1]; len(r.questions()) != 1 || !last.summary || last.Conn != fake.ModelOpenAI() {
					t.Errorf("%d questions for a summary, and the last request went to %s", len(r.questions()), last.Conn.Model)
				}
			})
		})
	}
}

// A summary that meets a renewed credential is asked once more, and a second renewal is a refused credential.
func TestASummaryAndARenewedCredential(t *testing.T) {
	for renewals, parks := range map[int]bool{1: false, 2: true} {
		t.Run(fmt.Sprint(renewals), func(t *testing.T) {
			play(t, 5*time.Minute, setup{body: large, models: []port.ConnectionRef{fake.ModelOpenAI()}}, func(r *rig) {
				r.looks(15)
				r.says("All is tidy.")
				for range renewals {
					check(r.model.summary.Add(fake.Answer{Refuse: port.ErrRenewed{}}))
				}
				r.summarizes("Short.")
			}, func(r *rig) {
				if n := len(r.questions()); n != 2 {
					t.Errorf("%d questions for a summary, want 2", n)
				}
				row := r.row()
				if parked := row.State == core.RunParked && row.ParkReason == core.ParkModelConnection; parked != parks {
					t.Errorf("the run is %s with the reason %s", row.State, row.ParkReason)
				}
				if !parks {
					r.hasEnded(core.OutcomeFinished)
					// The try that met the renewal sent nothing that was answered: it is no call of the compaction.
					done := entries[*journalv1.Compacted](r, journal.KindCompacted)
					if len(done) != 1 {
						t.Fatalf("%d compactions", len(done))
					}
					calls := done[0].GetCalls()
					if len(calls) != 1 {
						t.Errorf("the entry has the calls %v, want one", calls)
					}
					r.totalsCountCalls(calls)
				}
			})
		})
	}
}

// A cheaper model that only writes summaries never parks the run (WD44). The run's own model writes the summary, the report names
// the error, and after an error that a person has to put right that model is not asked again in this run.
func TestTheCheaperModelIsRefused(t *testing.T) {
	cheap := fake.ModelAnthropic()
	moved := port.ErrRouteMoved{Pool: &port.PoolRecord{
		Pool: "pool-b", Family: dialect.AnthropicMessages, Window: 200_000, MaxOutput: 8_000,
	}}
	for name, c := range map[string]struct {
		refuse error
		once   bool
		each   int // how often the cheaper model is asked for one summary
	}{
		"used up":        {port.ErrCapReached{}, true, 1},
		"sign-in failed": {port.ErrAuthFailed{}, true, 1},
		"unknown model":  {port.ErrUnknownModel{}, true, 1},
		"busy":           {port.ErrBusy{}, false, 1}, // it may answer the next time
		// A move is followed and asked at once; the third move gives the summary to the run's own model.
		"route moved to another pool": {moved, false, movesAsBusy},
	} {
		t.Run(name, func(t *testing.T) {
			in := setup{body: large, models: []port.ConnectionRef{fake.ModelOpenAI(), cheap}, deps: func(d *Deps) {
				d.Saver = func(Setup) compact.Saver { return saver{route: cheap} }
			}}
			play(t, 5*time.Minute, in, func(r *rig) {
				r.model.refuse = func(q request) error {
					if q.Conn == cheap {
						return c.refuse
					}
					return nil
				}
				r.looks(26)
				r.says("All is tidy.")
				r.summarizes("Short.", "Shorter.", "Shortest.")
			}, func(r *rig) {
				r.hasEnded(core.OutcomeFinished)
				done, asked := r.did(Compacted), 0
				questions := r.questions()
				for i, q := range questions {
					if q.Conn != cheap {
						continue
					}
					asked++
					if i+1 == len(questions) || questions[i+1].at != q.at {
						t.Errorf("the question %d was not followed by another one without a wait", i)
					}
				}
				if want := map[bool]int{true: 1, false: c.each * len(done)}[c.once]; len(done) < 2 || asked != want {
					t.Fatalf("%d compactions, and the cheaper model was asked %d times", len(done), asked)
				}
				for i, p := range done {
					if named := errors.Is(p.RouteErr, c.refuse); p.Conn != fake.ModelOpenAI() || named != (i == 0 || !c.once) {
						t.Errorf("the report %d is %+v", i, p)
					}
				}
			})
		})
	}
}

// What the calls of a compaction cost is added up. The AI credits are known only when every call said them (FP2).
func TestCostOfASummary(t *testing.T) {
	said := func(milli uint64) port.Usage {
		return port.Usage{Input: 10, CachedInput: 1, CacheWrite: 2, Output: 3, AICredits: port.AICredits{Known: true, Milli: milli}}
	}
	for name, c := range map[string]struct {
		calls []port.Usage
		want  port.AICredits
	}{
		"every call said it": {[]port.Usage{said(700), said(0), said(5)}, port.AICredits{Known: true, Milli: 705}},
		"the first did not":  {[]port.Usage{{Input: 10, CachedInput: 1, CacheWrite: 2, Output: 3}, said(5)}, port.AICredits{}},
		"the last did not":   {[]port.Usage{said(5), {Input: 10, CachedInput: 1, CacheWrite: 2, Output: 3}}, port.AICredits{}},
	} {
		var r Report
		for _, u := range c.calls {
			r.count(u)
		}
		n := uint64(len(c.calls))
		if want := (port.Usage{Input: 10 * n, CachedInput: n, CacheWrite: 2 * n, Output: 3 * n, AICredits: c.want}); r.Usage != want {
			t.Errorf("%s: the report has %+v, want %+v", name, r.Usage, want)
		}
	}
}

// A model that finds every step too long and never gives a summary does not hold its run for ever: after the third time in
// a turn without a compaction the run parks, and its attempt does not fail. The park says that the conversation is too
// long, not that a provider is away, and names no time to look again.
//
// A person's message lets the run go on, and nothing that was counted before holds it: the step is asked and refused as
// often as the first time, and with a model that answers, the summary is made.
func TestNeverASummary(t *testing.T) {
	type park struct {
		why              core.ParkReason
		due              bool
		turns, questions int
	}
	var parks []park
	healed := false
	play(t, 2*time.Hour, setup{body: large}, func(r *rig) {
		parks, healed = nil, false
		r.model.refuse = func(q request) error {
			switch {
			case healed: // the step is too long until there is a summary
				if !q.summary && len(r.did(Compacted)) == 0 {
					return port.ErrTooLong{}
				}
				return nil
			case q.summary:
				return port.ErrProviderOff{}
			case len(r.turns()) > 8:
				return port.ErrTooLong{}
			}
			return nil
		}
		r.looks(8)
		rt, own := r.w.Runtime("test"), core.NewRuntime()
		rt.Go("person", func() {
			sealer := journal.NewSealer(own, r.host.KeyRing.Connect(own))
			for i := range 2 {
				for r.row().State != core.RunParked {
					rt.Sleep(time.Second)
				}
				row := r.row()
				parks = append(parks, park{row.ParkReason, !row.DueAt.IsZero(), len(r.turns()), len(r.questions())})
				if i == 1 { // now the provider makes a summary, and then takes the step
					healed = true
					r.summarizes("Short.", "Shorter.", "Shortest.")
					r.says("All is tidy.")
				}
				body := must(journal.SealSignal(sealer, r.ref, []byte("Go on with the spring.")))
				check(r.kept.Put(context.Background(), r.ref, journal.Signal{ID: [16]byte{byte(i + 1)}, Kind: journal.SignalSteer, Body: body}))
				must(r.db.NoteSignal(r.rc.Org, r.rc.Run))
				check(r.db.ResumeRun(r.rc.Org, r.rc.Run, r.rc.Handle))
				r.e.Wake(r.rc.Org, r.rc.Run, core.ShardOf(r.rc.Run, shards), engine.WakeResume)
			}
		})
	}, func(r *rig) {
		if len(parks) != 2 {
			t.Fatalf("the run parked %d times, want twice", len(parks))
		}
		for i, p := range parks {
			if p.why != core.ParkConversationTooLong || p.due {
				t.Errorf("park %d is for %s, with a due time: %t", i+1, p.why, p.due)
			}
		}
		first, second := parks[0], parks[1]
		if first.turns != 12 { // eight answers, and the ninth step four times
			t.Errorf("%d turns, want the refused step asked again three times", first.turns)
		}
		if second.turns != first.turns+4 || second.questions <= first.questions {
			t.Errorf("after the message: %d more turns and %d more questions for a summary, want the step four times again",
				second.turns-first.turns, second.questions-first.questions)
		}
		r.hasEnded(core.OutcomeFinished)
		if n := len(entries[*journalv1.Compacted](r, journal.KindCompacted)); n != 1 {
			t.Errorf("%d compactions, want one after the second message", n)
		}
		if turns := r.turns(); !strings.Contains(turns[len(turns)-1].all(), "Go on with the spring.") {
			t.Error("the message of the person is not in the last request")
		}
	})
}

// A conversation that stays too long because the summary failed for a passing reason waits for the clock and not for a
// person: it parks as a provider that is away, with the time that the provider named. When another model cannot make the
// summary at all, the passing failure still counts, since time can help. A model that does not answer for good is not
// passing, and what the hook found last counts.
func TestSummaryFailsInPassing(t *testing.T) {
	first, backup := fake.ModelOpenAI(), fake.ModelAnthropic()
	one, both := []port.ConnectionRef{first}, []port.ConnectionRef{first, backup}
	hour := port.ErrBusy{RetryAfter: time.Hour}
	// says is what a model answers to the question for a summary, the n-th time that it is asked.
	type says = map[port.ConnectionRef]func(n int) error
	always := func(err error) func(int) error { return func(int) error { return err } }
	for name, c := range map[string]struct {
		models []port.ConnectionRef
		says   says
		reason core.ParkReason
		due    time.Duration // from the park on; zero: none
	}{
		"busy with a long wait":  {models: one, says: says{first: always(hour)}, reason: core.ParkProviderDown, due: time.Hour},
		"busy with a short wait": {models: one, says: says{first: always(port.ErrBusy{RetryAfter: 10 * time.Second})}, reason: core.ParkProviderDown, due: time.Minute},
		"away":                   {models: one, says: says{first: always(port.ErrProviderDown{})}, reason: core.ParkProviderDown},
		"a broken answer":        {models: one, says: says{first: always(&dialect.StreamError{Fault: dialect.FaultRetry})}, reason: core.ParkProviderDown},
		"one busy, one cannot": {
			models: both, says: says{first: always(hour), backup: always(port.ErrBadRequest{})},
			reason: core.ParkProviderDown, due: time.Hour,
		},
		"one busy, one switched off": {
			models: both, says: says{first: always(hour), backup: always(port.ErrProviderOff{})},
			reason: core.ParkProviderDown, due: time.Hour,
		},
		"one switched off, one busy": {
			models: both, says: says{first: always(port.ErrProviderOff{}), backup: always(hour)},
			reason: core.ParkProviderDown, due: time.Hour,
		},
		"two busy, the earlier time": {
			models: both, says: says{first: always(port.ErrBusy{RetryAfter: 3 * time.Hour}), backup: always(hour)},
			reason: core.ParkProviderDown, due: time.Hour,
		},
		"all switched off": {
			models: both, says: says{first: always(port.ErrProviderOff{}), backup: always(port.ErrProviderOff{})},
			reason: core.ParkConversationTooLong,
		},
		"busy, and then switched off": {
			models: one,
			says: says{first: func(n int) error {
				if n < 3 {
					return hour
				}
				return port.ErrProviderOff{}
			}},
			reason: core.ParkConversationTooLong,
		},
	} {
		t.Run(name, func(t *testing.T) {
			var why core.ParkReason
			var due time.Duration
			var before int
			healed := false
			play(t, 2*time.Hour, setup{body: large, models: c.models}, func(r *rig) {
				why, due, before, healed = 0, 0, 0, false
				asked := map[port.ConnectionRef]int{}
				r.model.refuse = func(q request) error {
					switch {
					case healed:
						if !q.summary && len(r.did(Compacted)) == 0 {
							return port.ErrTooLong{}
						}
						return nil
					case q.summary:
						asked[q.Conn]++
						return c.says[q.Conn](asked[q.Conn])
					case len(r.turns()) > 8:
						return port.ErrTooLong{}
					}
					return nil
				}
				r.looks(8)
				rt := r.w.Runtime("test")
				rt.Go("clock", func() {
					for r.row().State != core.RunParked {
						rt.Sleep(time.Second)
					}
					row := r.row()
					why, before = row.ParkReason, len(r.questions())
					if !row.DueAt.IsZero() {
						due = row.DueAt.Sub(rt.Now())
					}
					healed = true
					r.summarizes("Short.", "Shorter.", "Shortest.")
					r.says("All is tidy.")
					check(r.db.ResumeRun(r.rc.Org, r.rc.Run, r.rc.Handle))
					r.e.Wake(r.rc.Org, r.rc.Run, core.ShardOf(r.rc.Run, shards), engine.WakeResume)
				})
			}, func(r *rig) {
				if why != c.reason {
					t.Errorf("the run parked for %s, want %s", why, c.reason)
				}
				if c.due == 0 && due != 0 || c.due != 0 && (due > c.due || due < c.due-10*time.Second) {
					t.Errorf("the park is due in %v, want %v", due, c.due)
				}
				// A run that goes on asks for the summary anew, and with a model that answers it finishes.
				r.hasEnded(core.OutcomeFinished)
				if len(r.questions()) <= before {
					t.Error("no new question for a summary")
				}
			})
		})
	}
}

// A summary that came ends the matter of the failures before it: when the request that it has made is still too long, the
// attempt ends as after any compaction, and the run does not wait.
func TestSummaryCameAfterABusyOne(t *testing.T) {
	play(t, 5*time.Minute, setup{body: large}, func(r *rig) {
		asked := 0
		r.model.refuse = func(q request) error {
			if q.summary {
				if asked++; asked == 1 {
					return port.ErrBusy{RetryAfter: time.Hour}
				}
				return nil
			}
			if len(r.turns()) > 8 {
				return port.ErrTooLong{}
			}
			return nil
		}
		r.looks(8)
		r.summarizes("Short.", "Shorter.")
	}, func(r *rig) {
		r.hasEnded(core.OutcomeFailed)
		if n := len(entries[*journalv1.Compacted](r, journal.KindCompacted)); n != 1 {
			t.Errorf("%d compactions", n)
		}
	})
}

// askedTwice is a hook that, after the first conversation that is too long, asks the compaction about the same step once
// more and keeps what it then met.
type askedTwice struct {
	engine.ContextControl
	asked bool
	met   error
}

func (h *askedTwice) OnModelError(ctx context.Context, r engine.ContextRun, err error, try int) (time.Duration, bool, error) {
	wait, giveUp, met := h.ContextControl.OnModelError(ctx, r, err, try)
	if _, long := errors.AsType[port.ErrTooLong](err); long && !h.asked {
		h.asked = true
		_, _, h.met = h.ContextControl.OnModelError(ctx, r, err, try+1)
	}
	return wait, giveUp, met
}

// A summary that a later model wrote ends the matter of the model that was busy before it: when the step is still too long
// and no model fails in passing then, the compaction does not say that one did, which would park the run as a provider that
// is away.
func TestASummaryForgetsTheModelBeforeIt(t *testing.T) {
	first, backup := fake.ModelOpenAI(), fake.ModelAnthropic()
	var h *askedTwice
	asked := map[port.ConnectionRef]int{}
	in := setup{body: large, models: []port.ConnectionRef{first, backup}, hook: func(c engine.ContextControl) engine.ContextControl {
		h = &askedTwice{ContextControl: c}
		clear(asked)
		return h
	}}
	play(t, 5*time.Minute, in, func(r *rig) {
		long := false
		r.model.refuse = func(q request) error {
			switch {
			case q.summary:
				asked[q.Conn]++
				if q.Conn == first {
					return port.ErrBusy{RetryAfter: time.Hour}
				}
				if asked[q.Conn] > 1 {
					return port.ErrProviderOff{}
				}
			case len(r.turns()) > 8 && !long:
				long = true
				return port.ErrTooLong{}
			}
			return nil
		}
		r.looks(8)
		r.summarizes("Short.")
		r.says("All is tidy.")
	}, func(r *rig) {
		r.hasEnded(core.OutcomeFinished)
		if asked[first] == 0 || asked[backup] == 0 || len(entries[*journalv1.Compacted](r, journal.KindCompacted)) != 1 {
			t.Fatalf("the summary questions were %v", asked)
		}
		if h.met != nil {
			t.Errorf("the second question met %v", h.met)
		}
	})
}

// When the provider refuses the request that a compaction has just made, nothing is left to summarize: the attempt ends
// and no second summary is paid for.
func TestTooLongAfterCompaction(t *testing.T) {
	play(t, 5*time.Minute, setup{body: large}, func(r *rig) {
		r.looks(13)
		check(r.model.main.Add(fake.Answer{Refuse: port.ErrTooLong{}}))
		r.summarizes("Short.", "Shorter.")
	}, func(r *rig) {
		r.hasEnded(core.OutcomeFailed)
		if len(r.questions()) != 1 || len(r.reports) != 1 || len(r.turns()) != 14 {
			t.Errorf("%d questions, %d reports, %d turns", len(r.questions()), len(r.reports), len(r.turns()))
		}
	})
}

// When what must stay fills the context, a compaction ends with an error and asks no model: the run goes on while its
// requests are taken, and ends when they are not. It never tries for ever.
func TestNothingToSummarize(t *testing.T) {
	in := setup{record: func(m *port.ModelRecord) { m.CompactAt = 300 }}
	play(t, 5*time.Minute, in, func(r *rig) {
		r.says("look>a")
		refused := fake.Answer{Refuse: port.ErrTooLong{}}
		check(r.model.main.Add(refused, refused, refused, refused, refused))
	}, func(r *rig) {
		r.hasEnded(core.OutcomeFailed)
		if n := len(r.turns()); n != 2 { // the answer, and the step that was refused once
			t.Errorf("%d turns, want no second try of the refused step", n)
		}
		if n := len(r.questions()); n != 0 {
			t.Errorf("%d questions", n)
		}
		if n := len(entries[*journalv1.Compacted](r, journal.KindCompacted)); n != 0 {
			t.Errorf("%d compactions", n)
		}
		failed := r.did(Failed)
		if len(failed) == 0 || len(failed) > 3 {
			t.Errorf("%d compactions failed", len(failed))
		}
		for _, p := range failed {
			if !errors.Is(p.Err, errCut) {
				t.Errorf("a compaction failed with %v", p.Err)
			}
		}
	})
}

// What was said before the job has the turn 0. A cut inside of it takes all of it and no word of the job; without a word of the
// job there is no cut.
func TestCutInTurnZero(t *testing.T) {
	const keep = 400
	user, answer, order := dialect.BlockUser, dialect.BlockAnswer, dialect.BlockOrder
	for _, c := range []struct {
		name              string
		kinds             []dialect.BlockKind
		tokens            []int
		turns             []core.Turn
		start, turn, kept int
		err               error
	}{
		{
			name: "several short ones", kinds: []dialect.BlockKind{user, answer, user, answer, order},
			tokens: []int{300, 300, 300, 300, 50}, turns: []core.Turn{0, 0, 0, 0, 1}, turn: 4, kept: 4,
		},
		{
			name: "one long one", kinds: []dialect.BlockKind{user, order},
			tokens: []int{5000, 50}, turns: []core.Turn{0, 1}, turn: 1, kept: 1,
		},
		{
			name: "only turn 0", kinds: []dialect.BlockKind{user, answer, user},
			tokens: []int{300, 300, 300}, turns: []core.Turn{0, 0, 0}, err: errCut,
		},
		{
			name: "after a summary", kinds: []dialect.BlockKind{dialect.BlockSummary, user, answer, order},
			tokens: []int{300, 300, 300, 50}, turns: []core.Turn{0, 0, 0, 1}, start: 1, turn: 3, kept: 3,
		},
		{
			name: "the job is long itself", kinds: []dialect.BlockKind{user, answer, order, answer},
			tokens: []int{300, 300, 50, 5000}, turns: []core.Turn{0, 0, 1, 1}, turn: 2, kept: 2,
		},
		{
			name: "one long turn of the job", kinds: []dialect.BlockKind{order, answer},
			tokens: []int{50, 5000}, turns: []core.Turn{1, 1}, err: errCut,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			var infos []compact.PieceInfo
			for i, kind := range c.kinds {
				infos = append(infos, compact.PieceInfo{Kind: kind, Tokens: c.tokens[i]})
			}
			start, turn, kept, err := cutOf(infos, c.turns, keep)
			if start != c.start || turn != c.turn || kept != c.kept || !errors.Is(err, c.err) {
				t.Errorf("the cut is %d, %d, %d, %v, want %d, %d, %d, %v", start, turn, kept, err, c.start, c.turn, c.kept, c.err)
			}
		})
	}
}

// A summary that is no summary replaces nothing, and the run goes on with all it had (DV-53).
func TestBadSummary(t *testing.T) {
	play(t, 5*time.Minute, setup{body: large}, func(r *rig) {
		r.looks(13)
		r.says("All is tidy.")
		check(r.model.summary.Add(
			fake.Answer{Parts: []fake.Part{fake.Call("x", "look", `{"id":"x"}`)}},
			fake.Answer{Parts: []fake.Part{fake.Text("Only ha")}, Stop: dialect.StopMaxOutput},
		))
	}, func(r *rig) {
		r.hasEnded(core.OutcomeFinished)
		if n := len(entries[*journalv1.Compacted](r, journal.KindCompacted)); n != 0 || len(r.did(Failed)) != 1 || len(r.questions()) != 2 {
			t.Errorf("%d compactions, %d questions", n, len(r.questions()))
		}
		last := r.turns()[len(r.turns())-1].all()
		if !strings.Contains(last, "item0 word") || strings.Contains(last, "summarization") {
			t.Error("the last request is not the whole conversation")
		}
	})
}

// A stop ends the wait for a summary within two seconds, and nothing of the compaction is written (DV-02, FG54).
func TestStopDuringSummary(t *testing.T) {
	stopped := time.Duration(0)
	play(t, 5*time.Minute, setup{body: large}, func(r *rig) {
		stopped = 0
		r.looks(15)
		check(r.model.summary.Add(fake.Answer{Parts: []fake.Part{fake.Text("Late.")}, Wait: time.Minute}))
		rt := r.w.Runtime("test")
		rt.Go("stop", func() {
			for len(r.questions()) == 0 {
				rt.Sleep(20 * time.Millisecond)
			}
			rt.Sleep(time.Second)
			stopped = r.w.Now()
			check(r.kept.Put(context.Background(), r.ref, journal.Signal{ID: [16]byte{1}, Kind: journal.SignalStop}))
			must(r.db.NoteSignal(r.rc.Org, r.rc.Run))
			r.e.Wake(r.rc.Org, r.rc.Run, core.ShardOf(r.rc.Run, shards), engine.WakeSignal)
		})
	}, func(r *rig) {
		r.hasEnded(core.OutcomeStopped)
		if took := r.ended - stopped; stopped == 0 || took > 2*time.Second {
			t.Errorf("the run ended %v after the stop", took)
		}
		if n := len(entries[*journalv1.Compacted](r, journal.KindCompacted)); n != 0 || len(r.questions()) != 1 {
			t.Errorf("%d compactions, %d questions", n, len(r.questions()))
		}
	})
}

// An emergency stop, or a right that is taken away, holds back every model step of a compaction as well (AD21, RC93). It comes in
// the wait before the next try, while the first of the two calls of a summary runs, and while an answer comes that is no summary, so
// that the question would go out in its other form. No question and no request of a turn follows, nothing of the compaction is written,
// and the run parks with the reason: the emergency stop when both hold.
func TestANoDuringACompaction(t *testing.T) {
	const whyNot = "nobody may do this now"
	refused := fake.Answer{Refuse: port.ErrTooLong{}}
	slowly := func(p fake.Part) fake.Answer { return fake.Answer{Parts: []fake.Part{p}, Wait: 10 * time.Second} }
	for name, c := range map[string]struct {
		missing []string
		script  func(r *rig)
		first   fake.Answer // to the first question; the no comes five seconds after it
	}{
		"between two tries": {script: func(r *rig) {
			r.looks(8)
			check(r.model.main.Add(refused))
		}, first: fake.Answer{Refuse: port.ErrBusy{RetryAfter: 20 * time.Second}}},
		"between the calls of a summary": {missing: []string{"The list of the seeds is not there."}, script: func(r *rig) {
			r.looks(4)
			r.says("All is tidy.")
			for i := range 6 {
				r.says(fmt.Sprintf("look>other%d", i))
			}
			check(r.model.main.Add(refused))
		}, first: slowly(fake.Text("Half."))},
		"before the other form": {script: func(r *rig) { r.looks(13) }, first: slowly(fake.Call("x", "look", `{"id":"x"}`))},
	} {
		for kind, no := range map[string]struct {
			stop, right bool
			why         core.ParkReason
		}{
			"an emergency stop": {stop: true, why: core.ParkEmergencyStop},
			"a right":           {right: true, why: core.ParkNeedsApprovalAgain},
			"both":              {stop: true, right: true, why: core.ParkEmergencyStop},
		} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				play(t, 5*time.Minute, setup{body: large, missing: c.missing}, func(r *rig) {
					c.script(r)
					r.says("All is tidy.")
					check(r.model.summary.Add(c.first))
					r.summarizes("Short.", "Short.")
					rt := r.w.Runtime("test")
					rt.Go("no", func() {
						for len(r.questions()) == 0 {
							rt.Sleep(20 * time.Millisecond)
						}
						rt.Sleep(5 * time.Second)
						if no.right {
							r.host.Access.TakeAway(r.rc.Run, whyNot)
						}
						if no.stop {
							r.host.Definitions.Stop(fake.AgentGardener, whyNot)
						}
					})
				}, func(r *rig) {
					if row := r.row(); row.State != core.RunParked || row.ParkReason != no.why || !strings.Contains(r.why, whyNot) {
						t.Errorf("the run is %s with the reason %s, want it parked for %s", row.State, row.ParkReason, no.why)
					}
					if n := len(r.questions()); n != 1 {
						t.Errorf("%d questions, want the first one only", n)
					}
					if last := r.model.requests[len(r.model.requests)-1]; !last.summary {
						t.Error("the model was asked for a turn after the no")
					}
					if n := len(entries[*journalv1.Compacted](r, journal.KindCompacted)); n != 0 {
						t.Errorf("%d compactions", n)
					}
				})
			})
		}
	}
}

// saver is a compact.Saver with a simple rule: every old result becomes a note.
type saver struct {
	compact.SaveNothing
	route port.ConnectionRef
	prune bool
}

func (s saver) RouteModel(compact.SubTask) (port.ConnectionRef, bool) {
	return s.route, s.route != port.ConnectionRef{}
}

func (s saver) PlanPrune(pieces []compact.PieceInfo, _, _ int) (out []compact.PruneEdit) {
	if !s.prune {
		return nil
	}
	left := 2
	for i := len(pieces) - 1; i >= 0; i-- {
		if !pieces[i].ToolResult {
			continue
		}
		if left--; left >= 0 {
			continue
		}
		edit := compact.PruneEdit{Index: i, References: make([]string, len(pieces[i].Results))}
		for j, r := range pieces[i].Results {
			edit.References[j] = "[earlier result of " + r.Tool + "]" // also for one with Keep, which the control must not take
		}
		out = append(out, edit)
	}
	return out
}

// Old results become notes before a compaction is needed. Every call keeps its one result, a change is never replaced, and
// later requests go on from the shorter one. The journal keeps the results.
func TestPruning(t *testing.T) {
	for name, on := range map[string]bool{"on": true, "off": false} {
		t.Run(name, func(t *testing.T) {
			in := setup{body: large, deps: func(d *Deps) {
				d.Saver = func(Setup) compact.Saver { return saver{prune: true} }
				d.Levers = func(Setup) Levers { l := AllLevers(); l.Prune = on; return l }
			}}
			play(t, 5*time.Minute, in, func(r *rig) {
				for i := range 9 {
					r.says(fmt.Sprintf("set>shelf%d look>item%d", i, i))
				}
				r.says("All is tidy.")
			}, func(r *rig) {
				r.hasEnded(core.OutcomeFinished)
				turns := r.turns()
				last := turns[len(turns)-1].all()
				if got := strings.Contains(last, "[earlier result of look]"); got != on || len(r.did(Pruned)) > 0 != on || len(r.did(Compacted)) != 0 {
					t.Fatalf("notes: %t, reports %+v", got, r.reports)
				}
				if on == strings.Contains(last, "item0 word") {
					t.Error("the first result is there although it is a note, or the other way round")
				}
				for i := range 9 {
					look := fmt.Sprintf(`"tool_call_id":"call-look-item%d"`, i)
					if !strings.Contains(last, fmt.Sprintf("result of shelf%d", i)) || strings.Count(last, look) != 1 {
						t.Errorf("turn %d lost a result", i+1)
					}
				}
				breaks := 0
				for i := 1; i < len(turns); i++ {
					if !turns[i].follows(turns[i-1]) {
						breaks++
					}
				}
				if breaks != len(r.did(Pruned)) {
					t.Errorf("%d requests do not go on from the one before, and %d times something was pruned", breaks, len(r.did(Pruned)))
				}
				if body := entries[*journalv1.Results](r, journal.KindResults)[0].GetResults()[1].GetBody(); on && len(body) < large {
					t.Error("the journal lost a result")
				}
			})
		})
	}
}

// Estimates follow what the provider counts (FG21). What one organization taught, no other one gets (GR608).
func TestLearning(t *testing.T) {
	for name, on := range map[string]bool{"on": true, "off": false} {
		t.Run(name, func(t *testing.T) {
			in := setup{body: large, deps: func(d *Deps) {
				d.Levers = func(Setup) Levers { l := AllLevers(); l.Learn = on; return l }
			}}
			play(t, 5*time.Minute, in, func(r *rig) {
				r.model.perToken = 2
				r.looks(4)
				r.says("All is tidy.")
			}, func(r *rig) {
				r.hasEnded(core.OutcomeFinished)
				first := fake.ModelOpenAI()
				text := make([]byte, 8000)
				count := func(org core.OrgID) int {
					return r.c.counter(org).Count(first.Connection.String()+"/"+first.Model, text)
				}
				got := count(r.rc.Org)
				if on && (got < 3900 || got > 4100) || !on && got != 2000 {
					t.Errorf("8,000 bytes count as %d tokens", got)
				}
				if got := count(core.OrgID{2}); got != 2000 {
					t.Errorf("another organization counts %d tokens", got)
				}
			})
		})
	}
}

// The counter of an organization goes ten minutes after its last run here, and a run that works for longer keeps it (GR608).
func TestCountersAreDropped(t *testing.T) {
	w := kernel.New(1)
	rt := w.Runtime("a")
	c, org, other := New(Deps{RT: rt}), core.OrgID{1}, core.OrgID{2}
	text := make([]byte, 8000)
	rt.Go("test", func() {
		c.counter(org).Learn("m", 8000, 4000)
		rt.Sleep(keepCounter)
		run := &state{counter: c.counter(org)}
		if n := run.counter.Count("m", text); n != 4000 {
			t.Errorf("after ten minutes the count is %d", n)
		}
		for range 3 {
			rt.Sleep(keepCounter - time.Second)
			c.use(org, run)
			c.counter(other)
		}
		if c.counter(org) != run.counter {
			t.Error("a run at work lost its counter")
		}
		rt.Sleep(keepCounter + noteUse)
		c.counter(other)
		if len(c.counters) != 1 {
			t.Errorf("%d counters are left", len(c.counters))
		}
		c.use(org, run)
		if c.counter(org) != run.counter {
			t.Error("the counter of a run that goes on was not taken back")
		}
	})
	if err := w.Run(2 * time.Hour); err != nil {
		t.Fatal(err)
	}
}

// seen notes what the control tells the saver about a result.
type seen struct {
	compact.SaveNothing
	call compact.ToolCallInfo
	full string
}

func (s *seen) ToolResult(call compact.ToolCallInfo, body []byte, full string) ([]byte, bool) {
	s.call, s.full = call, full
	return []byte("short"), true
}

// withTools is a run with one saver and the tools of its manifest.
type withTools struct {
	engine.ContextRun
	tools []string
	note  any
}

func (r *withTools) Context() port.RunContext {
	return port.RunContext{Manifest: port.ManifestRef{Doc: &port.Manifest{Tools: r.tools}}}
}
func (r *withTools) Connection() port.ConnectionRef { return port.ConnectionRef{} }
func (r *withTools) Note() *any                     { return &r.note }
func (r *withTools) Model() dialect.ModelRecord     { return r.note.(*state).model }

// Results are made shorter without losing anything: JSON loses only white space, and the saver learns the place of the
// whole text and the hash of a file only from the tools of the tool host. It learns the place only when the run can open
// it (GR659).
func TestResult(t *testing.T) {
	hash := strings.Repeat("ab", 32)
	details := []byte(`{"contentHash":"` + hash + `","full":"/out/1.txt"}`)
	for name, c := range map[string]struct {
		plan   port.ToolPlan
		status port.ToolStatus
		body   string
		off    bool     // the saver is off
		tools  []string // of the run; nil: read and bash

		want, target, full string
		hashed             bool
	}{
		"json":         {plan: port.ToolPlan{Tool: "orders"}, body: "{\n  \"a\": [1.50, \"x  y\"]\n}\n", off: true, want: `{"a":[1.50,"x  y"]}`},
		"no json":      {plan: port.ToolPlan{Tool: "orders"}, body: "[a]  b", off: true, want: "[a]  b"},
		"json in file": {plan: port.ToolPlan{Tool: "read"}, body: "{ }", off: true, want: "{ }"},
		"json of box":  {plan: port.ToolPlan{Tool: "list", Sandbox: true}, body: "{ }", off: true, want: "{ }"},
		"read": {
			plan: port.ToolPlan{Tool: "read", Canonical: []byte(`{"path":"a.txt"}`)}, status: port.ToolOK, body: "text",
			want: "short", target: "a.txt", full: "/out/1.txt", hashed: true,
		},
		"failed read": {
			plan: port.ToolPlan{Tool: "read", Canonical: []byte(`{"path":"a.txt"}`)}, status: port.ToolError, body: "text",
			want: "short", target: "a.txt", full: "/out/1.txt",
		},
		"no way to read it": {
			plan: port.ToolPlan{Tool: "grep", Canonical: []byte(`{"pattern":"x"}`)}, status: port.ToolOK, body: "text",
			tools: []string{"grep", "look"}, want: "short", hashed: true,
		},
		"other tool": {plan: port.ToolPlan{Tool: "orders", Target: "o1"}, status: port.ToolOK, body: "text", want: "short", target: "o1"},
	} {
		sv := &seen{}
		s := &state{levers: AllLevers(), saver: sv}
		s.levers.Results = !c.off
		run := &withTools{tools: c.tools, note: s}
		if c.tools == nil {
			run.tools = []string{"read", "bash"}
		}
		got := new(Control).Result(run, toolcall.Planned{Plan: c.plan}, port.ToolResult{Status: c.status, Body: []byte(c.body), Details: details})
		if string(got) != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
		if sv.call.Target != c.target || sv.full != c.full || (hex.EncodeToString(sv.call.ContentHash[:]) == hash) != c.hashed {
			t.Errorf("%s: the saver was told %+v and %q", name, sv.call, sv.full)
		}
	}
	run := &withTools{note: &state{saver: compact.SaveNothing{}}}
	if got := new(Control).Result(run, toolcall.Planned{Plan: port.ToolPlan{Tool: "orders"}}, port.ToolResult{Body: []byte("{ }")}); string(got) != "{ }" {
		t.Errorf("with every lever off the result became %q", got)
	}
}

// hooked is a run as far as state reads it.
type hooked struct {
	engine.ContextRun
	rc    port.RunContext
	conn  port.ConnectionRef
	model dialect.ModelRecord
	note  any
}

func (h *hooked) Context() port.RunContext       { return h.rc }
func (h *hooked) Connection() port.ConnectionRef { return h.conn }
func (h *hooked) Model() dialect.ModelRecord     { return h.model }
func (h *hooked) Note() *any                     { return &h.note }

// One Control serves the runs of many organizations, so the levers are asked for the run, with its manifest, and not for
// the model alone (FG26). The answer is kept per run and pair of connection and record.
func TestLeversAreAskedForTheRun(t *testing.T) {
	asked := 0
	c := New(Deps{RT: kernel.New(1).Runtime("a"), Levers: func(s Setup) Levers {
		asked++
		l := AllLevers()
		l.Prune = s.Run.Manifest.Doc != nil && slices.Contains(s.Run.Manifest.Doc.Tools, "look")
		l.Route = s.Conn == fake.ModelOpenAI()
		l.Learn = s.Model.Window > 100_000
		return l
	}})
	run := func(org byte, tools ...string) *hooked {
		id := core.OrgID{org}
		return &hooked{
			rc: port.RunContext{
				Org: id, Run: core.RunID{org}, Manifest: port.ManifestRef{Org: id, Doc: &port.Manifest{Tools: tools}},
			},
			conn: fake.ModelOpenAI(), model: dialect.ModelRecord{Window: 200_000},
		}
	}
	first, second := run(1, "look"), run(2)
	answer := func(h *hooked, times int, prune, route, learn bool) {
		t.Helper()
		got, want := c.state(h).levers, AllLevers()
		want.Prune, want.Route, want.Learn = prune, route, learn
		if got != want || asked != times {
			t.Errorf("run %d: %+v after %d questions, want %+v after %d", h.rc.Run[0], got, asked, want, times)
		}
	}
	answer(first, 1, true, true, true)
	answer(second, 2, false, true, true)
	answer(first, 2, true, true, true) // the same pair: the answer is remembered
	first.conn = fake.ModelAnthropic()
	answer(first, 3, true, false, true)
	first.model.Window = 100_000 // the same connection with another record
	answer(first, 4, true, false, false)
	answer(second, 4, false, true, true)
}

// Without Deps.Levers every lever is on (FG26).
func TestNoLeversMeansAll(t *testing.T) {
	c := New(Deps{RT: kernel.New(1).Runtime("a")})
	h := &hooked{conn: fake.ModelOpenAI(), model: dialect.ModelRecord{Window: 200_000}}
	if got := c.state(h).levers; got != AllLevers() {
		t.Errorf("levers %+v, want all of them", got)
	}
}
