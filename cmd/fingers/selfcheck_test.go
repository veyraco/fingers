package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/rpc"
)

const (
	checkWords = "before you end, check your work once"
	nearCalls  = "used 80% of its turn limit"
	nearTime   = "used 80% of its time limit"
	nearCost   = "used 80% of its budget limit"
)

// TestCheckBeforeTheEnd: with -check the model is sent back once and its last answer is the one of the run; without it nothing
// changes; after a limit there is no check and the answer that is there stays.
func TestCheckBeforeTheEnd(t *testing.T) {
	for _, c := range []struct {
		name  string
		check bool
		calls int64
		asked int
		out   string
	}{
		{"asked for", true, 0, 2, "Second.\n"},
		{"not asked for", false, 0, 1, "First.\n"},
		{"after a limit", true, 1, 1, "First.\n"},
	} {
		bubble(t, c.name, func(t *testing.T) {
			w := newWorkshop(t.TempDir())
			p := &provider{answers: []said{{text: "First."}, {text: "Second."}, {text: "Third."}}}
			cfg := settingsOf(w.folder)
			cfg.selfCheck, cfg.limits = c.check, rpc.Limits{Turns: c.calls}
			got := task(t, cfg, p, w, "Go.")
			if c.calls == 0 && got.err != nil {
				t.Fatal(got.err)
			}
			requests := p.requests()
			if len(requests) != c.asked || got.out != c.out {
				t.Fatalf("the model was asked %d times and the run wrote %q", len(requests), got.out)
			}
			if c.asked == 2 && (strings.Contains(requests[0], checkWords) || !strings.Contains(requests[1], checkWords)) {
				t.Errorf("the check stands in the wrong request: %s", requests[1])
			}
		})
	}
	bubble(t, "chat", func(t *testing.T) {
		w := newWorkshop(t.TempDir())
		p := &provider{answers: []said{{text: "One."}, {text: "One, checked."}, {text: "Two."}, {text: "Two, checked."}}}
		cfg, out := settingsOf(w.folder), &syncText{}
		cfg.selfCheck = true
		in := strings.NewReader("first\nsecond\n")
		lines := readTyped(in)
		synctest.Wait() // the input is read
		if err := partsOf(p, w).chat(t.Context(), cfg, newTerminal(cfg, in, out, &syncText{}), lines); err != nil {
			t.Fatal(err)
		}
		if len(p.requests()) != 4 || !strings.Contains(out.String(), "Two, checked.") {
			t.Errorf("each message is checked once: %d calls, %q", len(p.requests()), out)
		}
	})
}

// finishing is a run as selfChecker sees it.
type finishing struct {
	engine.Run
	kind     core.OrderKind
	stop     dialect.StopReason
	injected int
}

func (f *finishing) Context() port.RunContext     { return port.RunContext{OrderKind: f.kind} }
func (f *finishing) LastStop() dialect.StopReason { return f.stop }
func (f *finishing) Inject(dialect.Block) error   { f.injected++; return nil }

type ending struct{ engine.Lifecycle }

func (ending) Finish(context.Context, engine.Run) (engine.Verdict, error) { return engine.Ended, nil }

// TestWhatIsNotChecked: a run of the kind answer and an answer that the model did not end itself go the usual way.
func TestWhatIsNotChecked(t *testing.T) {
	for _, c := range []struct {
		name string
		run  finishing
		want int
	}{
		{"a job", finishing{stop: dialect.StopEnd}, 1},
		{"an answer", finishing{kind: core.OrderKindAnswer, stop: dialect.StopEnd}, 0},
		{"cut off", finishing{stop: dialect.StopMaxOutput}, 0},
		{"refused", finishing{stop: dialect.StopRefused}, 0},
	} {
		checker := &selfChecker{Lifecycle: ending{}, stopped: func() bool { return false }}
		for range 2 {
			if _, err := checker.Finish(t.Context(), &c.run); err != nil {
				t.Fatal(err)
			}
		}
		if c.run.injected != c.want {
			t.Errorf("%s was sent back %d times, want %d", c.name, c.run.injected, c.want)
		}
	}
}

// reading asks for one call that needs no yes. The number keeps the calls apart: equal calls in a row end a run.
func reading(n int, use dialect.Usage) said {
	return said{usage: use, calls: []saidCall{{fmt.Sprintf("toolu_%d", n), "read", fmt.Sprintf(`{"path":"a%d"}`, n)}}}
}

// TestNoticeNearALimitInRun: at 80 % of a limit of the person the model is told, once, in the next request.
func TestNoticeNearALimitInRun(t *testing.T) {
	calls := make([]said, 0, 10)
	for n := range 9 {
		calls = append(calls, reading(n, dialect.Usage{}))
	}
	for _, c := range []struct {
		name    string
		limits  rpc.Limits
		answers []said
		takes   time.Duration // of a tool call
		words   string
		first   int // the first request that has the notice
	}{
		{"calls", rpc.Limits{Turns: 10}, append(calls, said{text: "Done."}), 0, nearCalls, 9},
		{"cost", rpc.Limits{CostUSD: 1}, []said{reading(1, dialect.Usage{Output: 55_000}), {text: "Done."}}, 0, nearCost, 2},
		{"time", rpc.Limits{Duration: 10 * time.Second}, []said{reading(1, dialect.Usage{}), {text: "Done."}}, 9 * time.Second,
			nearTime, 2},
	} {
		bubble(t, c.name, func(t *testing.T) {
			w := newWorkshop(t.TempDir())
			w.does = func(string, string, json.RawMessage) (string, bool) {
				time.Sleep(c.takes)
				return "text", false
			}
			p := &provider{answers: c.answers}
			cfg := settingsOf(w.folder)
			cfg.limits = c.limits
			got := task(t, cfg, p, w, "Go.")
			requests := p.requests()
			if len(requests) != len(c.answers) {
				t.Fatalf("the model was asked %d times: %v", len(requests), got.err)
			}
			for i, r := range requests {
				want := 0
				if i+1 >= c.first {
					want = 1
				}
				if n := strings.Count(r, c.words); n != want {
					t.Errorf("request %d has the notice %d times, want %d", i+1, n, want)
				}
			}
		})
	}
}

// TestNoticeNearALimitInChat: the count of chat is that of the session, and the job of a later message is told too.
func TestNoticeNearALimitInChat(t *testing.T) {
	bubble(t, "two messages", func(t *testing.T) {
		w := newWorkshop(t.TempDir())
		p := &provider{answers: []said{reading(1, dialect.Usage{}), reading(2, dialect.Usage{}), reading(3, dialect.Usage{}),
			{text: "One."}, {text: "Two."}}}
		cfg := settingsOf(w.folder)
		cfg.limits = rpc.Limits{Turns: 5}
		in := strings.NewReader("first\nsecond\n")
		lines := readTyped(in)
		synctest.Wait() // the input is read
		err := partsOf(p, w).chat(t.Context(), cfg, newTerminal(cfg, in, &syncText{}, io.Discard), lines)
		stoppedAtLimit(t, err, "5 of 5")
		requests := p.requests()
		if len(requests) != 5 || strings.Contains(requests[3], nearCalls) || strings.Count(requests[4], nearCalls) != 1 {
			t.Fatalf("the model was asked %d times; the last request: %s", len(requests), requests[len(requests)-1])
		}
	})
}

// hooked runs a function when an event of a kind is written.
type hooked struct {
	syncText
	on   string
	does func()
}

func (h *hooked) Write(line []byte) (int, error) {
	if h.does != nil && strings.Contains(string(line), h.on) {
		does := h.does
		h.does = nil
		does()
	}
	return h.syncText.Write(line)
}

// TestTheFirstJobHasTheModelOfSend: a model that is chosen after the message was taken counts from the next job on.
func TestTheFirstJobHasTheModelOfSend(t *testing.T) {
	bubble(t, "set in between", func(t *testing.T) {
		w := newWorkshop(t.TempDir())
		p := &provider{answers: []said{{text: "One."}, {text: "Two."}}}
		cfg := settingsOf(w.folder)
		other := cfg.Models[0]
		other.ID = "claude-other"
		cfg.Models = append(cfg.Models, other)
		cfg.json = true
		out := &hooked{on: `"agent_start"`}
		agent, end, err := partsOf(p, w).begin(t.Context(), cfg, newTerminal(cfg, strings.NewReader(""), out, io.Discard))
		if err != nil {
			t.Fatal(err)
		}
		out.does = func() {
			if err := agent.SetModel(t.Context(), other.Provider, other.ID); err != nil {
				t.Error(err)
			}
		}
		for _, text := range []string{"first", "second"} {
			if err := agent.say(t.Context(), text); err != nil {
				t.Fatal(err)
			}
		}
		if err := end(); err != nil {
			t.Fatal(err)
		}
		requests := p.requests()
		if len(requests) != 2 || strings.Contains(requests[0], other.ID) || !strings.Contains(requests[1], other.ID) {
			t.Errorf("the models of the two jobs are wrong: %q", requests)
		}
	})
}

// TestOnlyAClearAnswer: a line that is neither a yes nor a clear no is a no, and the person is told that it went nowhere.
func TestOnlyAClearAnswer(t *testing.T) {
	for _, c := range []struct {
		line      string
		yes, told bool
	}{
		{"y", true, false}, {" YES ", true, false}, {"n", false, false}, {"No", false, false}, {"", false, false},
		{"yes please", false, true}, {"also add a test", false, true},
	} {
		errs := &syncText{}
		link := &terminal{errs: errs}
		if got := link.decide(c.line); got != c.yes {
			t.Errorf("%q is %v", c.line, got)
		}
		if told := strings.Contains(errs.String(), "not sent: "+c.line); told != c.told {
			t.Errorf("%q: the person read %q", c.line, errs.String())
		}
	}
}
