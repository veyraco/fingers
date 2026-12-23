package fake

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/fake/internal/reader"
	"github.com/veyraco/fingers/port"
)

var families = []string{dialect.OpenAIChat, dialect.AnthropicMessages}

// arrival is one piece of a stream and the time at which Read returned it.
type arrival struct {
	at   time.Duration
	text string
}

// drain reads a stream to its end.
func drain(clock core.Clock, s port.StepStream) ([]arrival, error) {
	var out []arrival
	begun, buffer := clock.Steady(), make([]byte, 1<<16)
	for {
		n, err := s.Read(buffer)
		if n > 0 {
			out = append(out, arrival{clock.Steady() - begun, string(buffer[:n])})
		}
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
	}
}

// Every part of a scripted answer comes back from the bytes of both families.
func TestScriptedAnswerInBothFamilies(t *testing.T) {
	answer := Answer{
		Parts: []Part{
			Thinking("The person "), Thinking("asks."), Text("I look "), Text("at \"both\" <files>.\n"),
			{Kind: PartRaw, Text: `{"note": 1}`},
			Call("call_1", "read", `{"path":"a"}`), Call("call_2", "read", `{"path":`), Text("Then I answer."),
		},
		Usage: port.Usage{Input: 100, CachedInput: 4000, Output: 25},
	}
	want := []reader.Event{
		{Kind: reader.Thinking, Block: 0, Text: "The person asks."},
		{Kind: reader.Text, Block: 1, Text: "I look at \"both\" <files>.\n"},
		{Kind: reader.Raw, Text: `{"note":1}`},
		{Kind: reader.Call, Block: 2, ID: "call_1", Tool: "read", Text: `{"path":"a"}`},
		{Kind: reader.Call, Block: 3, ID: "call_2", Tool: "read", Text: `{"path":`},
		{Kind: reader.Text, Block: 4, Text: "Then I answer."},
	}
	stops := map[string]string{dialect.OpenAIChat: "tool_calls", dialect.AnthropicMessages: "tool_use"}
	for _, family := range families {
		t.Run(family, func(t *testing.T) {
			b := newBench(t)
			model, err := NewScripted(nil, answer)
			if err != nil {
				t.Fatal(err)
			}
			b.play(func() {
				s, err := model.Connect(b.copy).Step(t.Context(), b.step(family))
				if err != nil {
					t.Fatal(err)
				}
				if _, ok := s.Usage(); ok {
					t.Error("there is a usage before the end")
				}
				pieces, err := drain(b.copy, s)
				if err != nil {
					t.Fatal(err)
				}
				r, got := reader.New(family), []reader.Event{}
				for _, p := range pieces {
					events, err := r.Feed([]byte(p.text))
					if err != nil {
						t.Fatal(err)
					}
					for _, e := range events {
						if last := len(got) - 1; last >= 0 && e.Kind != reader.Raw && got[last].Kind == e.Kind && got[last].Block == e.Block {
							got[last].Text += e.Text
						} else {
							got = append(got, e)
						}
					}
				}
				if !slices.Equal(got, want) {
					t.Errorf("got  %+v\nwant %+v", got, want)
				}
				if !r.Complete || r.Stop != stops[family] || r.Input != 100 || r.Cached != 4000 || r.Output != 25 {
					t.Errorf("the end is %+v", r)
				}
				if u, ok := s.Usage(); !ok || u != answer.Usage {
					t.Errorf("usage %+v, %t", u, ok)
				}
			})
		})
	}
}

func TestScriptedErrors(t *testing.T) {
	b := newBench(t)
	busy := port.ErrBusy{RetryAfter: time.Second}
	down, cut := port.ErrProviderDown{Started: true}, port.ErrCut{Started: true}
	model, err := NewScripted(nil,
		Answer{Refuse: busy},
		Answer{Parts: []Part{Text("Half an ")}, Break: down},
		Answer{Parts: []Part{Text("Half an ")}, Failure: "overloaded"},
		Answer{Break: ErrStreamBroke},
		Answer{Parts: []Part{Text("Half an ")}, Break: cut, Usage: port.Usage{Input: 7, Output: 2}},
	)
	if err != nil {
		t.Fatal(err)
	}
	b.play(func() {
		stepper := model.Connect(b.copy)
		if _, err := stepper.Step(t.Context(), b.step(dialect.OpenAIChat)); err != busy {
			t.Errorf("a refused step: %v", err)
		}

		s, err := stepper.Step(t.Context(), b.step(dialect.OpenAIChat))
		if err != nil {
			t.Fatal(err)
		}
		if got, err := drain(b.copy, s); err != down || len(got) == 0 {
			t.Errorf("a broken answer: %v after %d pieces", err, len(got))
		}
		if _, ok := s.Usage(); ok {
			t.Error("a broken answer has a usage")
		}

		for _, family := range families[1:] {
			s, err := stepper.Step(t.Context(), b.step(family))
			if err != nil {
				t.Fatal(err)
			}
			got, err := drain(b.copy, s)
			r := reader.New(family)
			for _, p := range got {
				if _, err := r.Feed([]byte(p.text)); err != nil {
					t.Fatal(err)
				}
			}
			if err != nil || r.Failure != "overloaded" || r.Complete {
				t.Errorf("an error inside the stream: %v, %+v", err, r)
			}
		}

		s, err = stepper.Step(t.Context(), b.step(dialect.OpenAIChat))
		if err != nil {
			t.Fatal(err)
		}
		if got, err := drain(b.copy, s); !errors.Is(err, ErrStreamBroke) || len(got) != 0 {
			t.Errorf("a stream that broke at once: %v after %d pieces", err, len(got))
		}

		if s, err = stepper.Step(t.Context(), b.step(dialect.OpenAIChat)); err != nil {
			t.Fatal(err)
		}
		if got, err := drain(b.copy, s); err != cut || len(got) == 0 {
			t.Errorf("a cut answer: %v after %d pieces", err, len(got))
		}
		if u, ok := s.Usage(); !ok || u != (port.Usage{Input: 7, Output: 2}) {
			t.Errorf("a cut answer counts %+v, %t", u, ok)
		}

		if _, err := stepper.Step(t.Context(), b.step(dialect.OpenAIChat)); !errors.As(err, new(port.ErrBadRequest)) {
			t.Errorf("a step after the last answer: %v", err)
		}
	})

	for name, wrong := range map[string]Answer{
		"refusal after the start":  {Refuse: port.ErrBusy{Started: true}},
		"refusal with an answer":   {Refuse: busy, Parts: []Part{Text("a")}},
		"break without the start":  {Parts: []Part{Text("a")}, Break: port.ErrProviderDown{}},
		"break before the start":   {Break: down},
		"two ends":                 {Break: ErrStreamBroke, Failure: "a"},
		"call without an id":       {Parts: []Part{{Kind: PartCall, Tool: "read"}}},
		"raw event without object": {Parts: []Part{{Kind: PartRaw, Text: "1"}}},
	} {
		if _, err := NewScripted(nil, wrong); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestScriptOfARunIsItsOwn(t *testing.T) {
	b := newBench(t)
	model, err := NewScripted(nil, Answer{Parts: []Part{Text("common")}})
	if err != nil {
		t.Fatal(err)
	}
	other := b.run()
	if err := model.AddFor(other.Run, Answer{Parts: []Part{Text("own")}}); err != nil {
		t.Fatal(err)
	}
	b.play(func() {
		for run, want := range map[core.RunID]string{b.rc.Run: "common", other.Run: "own"} {
			req := b.step(dialect.OpenAIChat)
			req.Run = run
			s, err := model.Connect(b.copy).Step(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			got, err := drain(b.copy, s)
			if err != nil || !slices.ContainsFunc(got, func(a arrival) bool { return bytes.Contains([]byte(a.text), []byte(want)) }) {
				t.Errorf("run %s got %v, %v", run, got, err)
			}
		}
	})
	if n := len(model.Requests()); n != 2 || model.Left() != 0 {
		t.Errorf("%d requests, %d answers left", n, model.Left())
	}
}

func TestStepThatNoHopWouldTake(t *testing.T) {
	b := newBench(t)
	model, err := NewScripted(nil, Answer{})
	if err != nil {
		t.Fatal(err)
	}
	b.play(func() {
		for name, spoil := range map[string]func(*port.StepRequest){
			"no run":          func(r *port.StepRequest) { r.Run = core.RunID{} },
			"no root order":   func(r *port.StepRequest) { r.RootOrder = core.OrderID{} },
			"no family":       func(r *port.StepRequest) { r.Family = "" },
			"no output":       func(r *port.StepRequest) { r.MaxOutput = 0 },
			"no messages":     func(r *port.StepRequest) { r.Content = dialect.Content{} },
			"unknown section": func(r *port.StepRequest) { r.Content.Sections[0].Name = "body" },
		} {
			req := b.step(dialect.OpenAIChat)
			spoil(&req)
			if _, err := model.Connect(b.copy).Step(t.Context(), req); !errors.As(err, new(port.ErrBadRequest)) {
				t.Errorf("%s: %v", name, err)
			}
		}
	})
	if model.Left() != 1 {
		t.Error("a refused step used up an answer")
	}
}

// A limit is seen at 80% and stops the work at its stop point, not before (FG45, GR101).
func TestLimitsCrossTheNoticeAndTheStop(t *testing.T) {
	for _, c := range []struct {
		stop  float64
		steps int
	}{{1.2, 6}, {1, 5}} {
		b := newBench(t)
		limits := NewLimits()
		if err := limits.Set(b.org, port.LimitTokens, 1000, 1, c.stop); err != nil {
			t.Fatal(err)
		}
		if err := limits.Set(b.org, port.LimitMoney, 1000, 0.5, 1.2); err != nil {
			t.Fatal(err)
		}
		answer := Answer{Parts: []Part{Text("ok")}, Usage: port.Usage{Input: 100, CachedInput: 60, CacheWrite: 10, Output: 30}}
		model, err := NewScripted(limits, slices.Repeat([]Answer{answer}, 10)...)
		if err != nil {
			t.Fatal(err)
		}
		b.play(func() {
			stepper := model.Connect(b.copy)
			for i := 1; ; i++ {
				s, err := stepper.Step(t.Context(), b.step(dialect.OpenAIChat))
				if i > c.steps {
					if want := (port.ErrLimitReached{Which: port.LimitTokens}); err != want {
						t.Errorf("stop %g, step %d: %v, want %v", c.stop, i, err, want)
					}
					return
				}
				if err != nil {
					t.Fatalf("stop %g, step %d: %v", c.stop, i, err)
				}
				if _, err := drain(b.copy, s); err != nil {
					t.Fatal(err)
				}
				u, _ := s.Usage()
				now := u.Limits
				if noticed := now.Tokens.Used >= 0.8; noticed != (i >= 4) {
					t.Errorf("after %d steps %g is used", i, now.Tokens.Used)
				}
				if now.Tokens.Reached() != (i == c.steps) || now.Money.Reached() || !now.Money.Set || now.Credits.Set {
					t.Errorf("stop %g, after %d steps: %+v", c.stop, i, now)
				}
			}
		})
	}
}

// A step that is given up is still counted, once.
func TestClosedStepIsCounted(t *testing.T) {
	b := newBench(t)
	limits := NewLimits()
	if err := limits.Set(b.org, port.LimitTokens, 100, 1, 1.2); err != nil {
		t.Fatal(err)
	}
	model, err := NewScripted(limits, Answer{Parts: []Part{Text("a"), Text("b")}, Usage: port.Usage{Output: 50}})
	if err != nil {
		t.Fatal(err)
	}
	b.play(func() {
		s, err := model.Connect(b.copy).Step(t.Context(), b.step(dialect.OpenAIChat))
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := s.Close(); err != nil {
				t.Error(err)
			}
			if _, err := s.Read(make([]byte, 10)); err != ErrStreamClosed {
				t.Errorf("a read after Close: %v", err)
			}
		}
		if used := limits.Snapshot(b.org).Tokens.Used; used != 0.5 {
			t.Errorf("%g of the limit is used", used)
		}
		if _, ok := s.Usage(); ok {
			t.Error("a closed stream has a usage")
		}
	})
}

// limitedModels returns both kinds of models with the same Limits. Each of their answers costs 250 tokens.
func limitedModels(t *testing.T, limits *Limits) map[string]Model {
	t.Helper()
	answer := Answer{Parts: []Part{Text("a"), Text("b")}, Usage: port.Usage{Output: 250}}
	scripted, err := NewScripted(limits, slices.Repeat([]Answer{answer}, 2)...)
	if err != nil {
		t.Fatal(err)
	}
	recording, err := Record("counted", dialect.OpenAIChat, answer)
	if err != nil {
		t.Fatal(err)
	}
	recorded, err := NewRecorded(NoDelay, limits, recording)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]Model{"scripted": scripted, "recorded": recorded}
}

// A step counts for the organization it names. One that has reached its stop point does not stop another.
func TestLimitsBelongToOneOrganization(t *testing.T) {
	other := core.OrgID{15: 8}
	for _, kind := range []string{"scripted", "recorded"} {
		b := newBench(t)
		limits := NewLimits()
		for _, org := range []core.OrgID{b.org, other} {
			if err := limits.Set(org, port.LimitTokens, 1000, 1, 1.2); err != nil {
				t.Fatal(err)
			}
		}
		limits.Use(b.org, port.LimitTokens, 1000)
		b.play(func() {
			stepper := limitedModels(t, limits)[kind].Connect(b.copy)
			for _, c := range []struct {
				org  core.OrgID
				used float32
			}{{b.org, 1.25}, {other, 0.25}} {
				req := b.step(dialect.OpenAIChat)
				req.Org = c.org
				s, err := stepper.Step(t.Context(), req)
				if err != nil {
					t.Fatalf("%s, organization %s: %v", kind, c.org, err)
				}
				if _, err := drain(b.copy, s); err != nil {
					t.Fatal(err)
				}
				if u, _ := s.Usage(); u.Limits.Tokens.Used != c.used {
					t.Errorf("%s, organization %s: %g is used, want %g", kind, c.org, u.Limits.Tokens.Used, c.used)
				}
			}
			if _, err := stepper.Step(t.Context(), b.step(dialect.OpenAIChat)); err != (port.ErrLimitReached{Which: port.LimitTokens}) {
				t.Errorf("%s: a step past the stop point: %v", kind, err)
			}
		})
	}
}

// A step that the model took is counted once, whatever becomes of its answer (K7).
func TestStepIsCountedWhenTheModelTakesIt(t *testing.T) {
	for name, c := range map[string]struct {
		point string
		nth   int
		kill  bool // the engine copy dies there; else the point fails
		used  float32
	}{
		"the request is lost":             {pointStep, 1, false, 0},
		"the answer is lost":              {pointStep + answered, 1, false, 0.25},
		"the copy dies before the answer": {pointStep + answered, 1, true, 0.25},
		"the stream breaks":               {pointRead, 2, false, 0.25},
		"the copy dies in the stream":     {pointRead, 2, true, 0.25},
		"the whole answer arrives":        {"", 1, false, 0.25},
	} {
		for _, kind := range []string{"scripted", "recorded"} {
			b := newBench(t)
			limits := NewLimits()
			if err := limits.Set(b.org, port.LimitTokens, 1000, 1, 1.2); err != nil {
				t.Fatal(err)
			}
			passed := 0
			b.w.OnPoint = func(_, point string) error {
				if point != c.point {
					return nil
				}
				if passed++; passed != c.nth {
					return nil
				}
				if c.kill {
					b.copy.Kill()
					return nil
				}
				return errors.New("the network failed")
			}
			stepper := limitedModels(t, limits)[kind].Connect(b.copy)
			ended := b.w.Run(b.copy, func() {
				if s, err := stepper.Step(t.Context(), b.step(dialect.OpenAIChat)); err == nil {
					_, _ = drain(b.copy, s)
				}
			})
			if used := limits.Snapshot(b.org).Tokens.Used; used != c.used || ended == c.kill {
				t.Errorf("%s, %s: %g of the limit is used, want %g; the copy came to its end: %t", name, kind, used, c.used, ended)
			}
		}
	}
}

func readRecording(t *testing.T, path string) *Recording {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	r, err := ParseRecording(data)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return r
}

// The documented file plays with the times it holds, and with none of them when no delay is asked for.
func TestRecordedTiming(t *testing.T) {
	r := readRecording(t, "testdata/recording.json")
	want := []time.Duration{420 * time.Millisecond, 455500 * time.Microsecond, 455500 * time.Microsecond, 910 * time.Millisecond}
	for _, pace := range []Pace{RealTime, NoDelay} {
		model, err := NewRecorded(pace, nil, r)
		if err != nil {
			t.Fatal(err)
		}
		b := newBench(t)
		b.play(func() {
			b.copy.Sleep(time.Second)
			s, err := model.Connect(b.copy).Step(t.Context(), b.step(r.Family))
			if err != nil {
				t.Fatal(err)
			}
			got, err := drain(b.copy, s)
			if err != nil || len(got) != len(want) {
				t.Fatalf("pace %d: %d pieces, %v", pace, len(got), err)
			}
			for i, a := range got {
				if due := want[i]; pace == RealTime && a.at != due || pace == NoDelay && a.at != 0 {
					t.Errorf("pace %d: piece %d came at %s", pace, i+1, a.at)
				}
			}
			end := b.copy.Steady() - time.Second
			if pace == RealTime && end != r.Duration() || pace == NoDelay && end != 0 {
				t.Errorf("pace %d: the stream ended after %s", pace, end)
			}
			if u, ok := s.Usage(); !ok || (u != port.Usage{Input: 31, CachedInput: 2048, Output: 9}) {
				t.Errorf("usage %+v, %t", u, ok)
			}
		})
	}
}

// Close and a cancel end a Read that waits for its piece.
func TestWaitingReadCanBeEnded(t *testing.T) {
	model, err := NewScripted(nil, Answer{Wait: time.Hour}, Answer{Wait: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	b := newBench(t)
	b.play(func() {
		s, err := model.Connect(b.copy).Step(t.Context(), b.step(dialect.OpenAIChat))
		if err != nil {
			t.Fatal(err)
		}
		b.copy.After(100*time.Millisecond, func() { _ = s.Close() })
		if _, err := drain(b.copy, s); err != ErrStreamClosed || b.copy.Steady() != 100*time.Millisecond {
			t.Errorf("a closed read ended with %v after %s", err, b.copy.Steady())
		}

		ctx, cancel := context.WithCancel(t.Context())
		if s, err = model.Connect(b.copy).Step(ctx, b.step(dialect.OpenAIChat)); err != nil {
			t.Fatal(err)
		}
		begun := b.copy.Steady()
		b.copy.After(100*time.Millisecond, cancel)
		if _, err := drain(b.copy, s); !errors.Is(err, context.Canceled) || b.copy.Steady()-begun > 100*time.Millisecond+waitSlice {
			t.Errorf("a cancelled read ended with %v after %s", err, b.copy.Steady()-begun)
		}
	})
}

// Every stream of the conformance corpus plays byte for byte, and survives a round trip through the file format.
func TestCorpusStreamsPlay(t *testing.T) {
	paths, err := filepath.Glob("../conformance/dialect/streams/*.json")
	if err != nil || len(paths) == 0 {
		t.Fatalf("the corpus has no streams: %v", err)
	}
	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			first := readRecording(t, path)
			file, err := first.Marshal("a stream of the corpus")
			if err != nil {
				t.Fatal(err)
			}
			second, err := ParseRecording(file)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(first, second) {
				t.Error("the round trip changed the stream")
			}
			model, err := NewRecorded(NoDelay, nil, second)
			if err != nil {
				t.Fatal(err)
			}
			b := newBench(t)
			b.play(func() {
				s, err := model.Connect(b.copy).Step(t.Context(), b.step(first.Family))
				if err != nil {
					t.Fatal(err)
				}
				got, err := drain(b.copy, s)
				var data []byte
				for _, a := range got {
					data = append(data, a.text...)
				}
				if !bytes.Equal(data, first.tape.data) || !errors.Is(err, first.tape.fail) {
					t.Errorf("%d of %d bytes, then %v", len(data), len(first.tape.data), err)
				}
			})
		})
	}
}

// What Record makes is what its file holds: also for an answer that breaks, and for times below a microsecond.
func TestRecordSurvivesTheFile(t *testing.T) {
	whole := Answer{
		Parts: []Part{Text("a"), Text("b"), Text("c")}, Usage: port.Usage{Input: 10, CachedInput: 5, Output: 3},
		Wait: 1500 * time.Nanosecond, Gap: 700 * time.Nanosecond,
	}
	failed, broken := whole, whole
	failed.Failure = "overloaded"
	broken.Break = port.ErrProviderDown{Started: true}
	for name, answer := range map[string]Answer{"whole": whole, "with an error": failed, "broken": broken} {
		for _, family := range families {
			first, err := Record("r", family, answer)
			if err != nil {
				t.Fatal(err)
			}
			file, err := first.Marshal("an answer")
			if err != nil {
				t.Fatal(err)
			}
			second, err := ParseRecording(file)
			if err != nil {
				t.Fatalf("%s, %s: %v", name, family, err)
			}
			if !reflect.DeepEqual(first, second) {
				t.Errorf("%s, %s: the file changed the stream from %+v to %+v", name, family, first.tape, second.tape)
			}
		}
	}
	if _, err := Record("r", dialect.OpenAIChat, Answer{Break: ErrStreamBroke}); err == nil {
		t.Error("an answer without a byte was recorded")
	}
}

func TestRecordingsThatAreRefused(t *testing.T) {
	const usage = `"usage":{"input":1,"cached_input":0,"cache_write":0,"output":1}`
	for name, body := range map[string]string{
		"times that go back": `"pieces":[{"us":2,"text":"a"},{"us":1,"text":"b"}],"end":{"us":2,"how":"closed"},` + usage,
		"an early end":       `"pieces":[{"us":2,"text":"a"}],"end":{"us":1,"how":"closed"},` + usage,
		"a piece of nothing": `"pieces":[{"us":2}],"end":{"us":2,"how":"closed"},` + usage,
		"no usage":           `"pieces":[{"us":2,"text":"a"}],"end":{"us":2,"how":"closed"}`,
		"a counted loss":     `"pieces":[{"us":2,"text":"a"}],"end":{"us":2,"how":"reset"},` + usage,
		"no end":             `"pieces":[{"us":0,"text":"a"}],` + usage,
		"an endless piece":   `"pieces":[{"us":9223372036854776,"text":"a"}],"end":{"us":9223372036854776,"how":"closed"},` + usage,
		"an endless stream":  `"pieces":[{"us":2,"text":"a"}],"end":{"us":9223372036854776,"how":"closed"},` + usage,
		"an unknown field":   `"speed":1,"pieces":[{"us":2,"text":"a"}],"end":{"us":2,"how":"closed"},` + usage,
	} {
		file := `{"format":"fingers.recording.v1","name":"n","family":"openai_chat","about":"",` + body + `}`
		if _, err := ParseRecording([]byte(file)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

// replay runs turns of a run against the zero-delay model and returns the bytes it read.
func replay(stepper port.ModelStepper, req port.StepRequest, turns int) (size int, err error) {
	buffer := make([]byte, 4096)
	for range turns {
		s, err := stepper.Step(context.Background(), req)
		if err != nil {
			return size, err
		}
		for {
			n, err := s.Read(buffer)
			size += n
			if err == io.EOF {
				break
			}
			if err != nil {
				return size, err
			}
		}
	}
	return size, nil
}

func speedModel(t testing.TB) *Recorded {
	t.Helper()
	turns, err := SampleTurns(dialect.OpenAIChat)
	if err != nil {
		t.Fatal(err)
	}
	model, err := NewRecorded(NoDelay, nil, turns...)
	if err != nil {
		t.Fatal(err)
	}
	return model
}

// The model must feed 20,000 turns a second, or a benchmark of the engine would measure the model. It is far above
// that, so the best of a few short runs decides without depending on a quiet machine.
func TestZeroDelaySpeed(t *testing.T) {
	const turns, need = 10_000, 20_000
	req, stepper := newBench(t).step(dialect.OpenAIChat), speedModel(t).Connect(core.NewRuntime())
	best := 0.0
	for range 5 {
		begun := time.Now()
		if _, err := replay(stepper, req, turns); err != nil {
			t.Fatal(err)
		}
		if best = max(best, turns/time.Since(begun).Seconds()); best >= need {
			break
		}
	}
	t.Logf("%.0f turns a second", best)
	if best < need {
		t.Errorf("%.0f turns a second, want at least %d", best, need)
	}
}

// Thousands of streams share the bytes of a recording: a step costs a few small objects, not a copy.
func TestReplayAllocatesLittle(t *testing.T) {
	req, stepper := newBench(t).step(dialect.OpenAIChat), speedModel(t).Connect(core.NewRuntime())
	perTurn := testing.AllocsPerRun(1000, func() {
		if _, err := replay(stepper, req, 1); err != nil {
			t.Fatal(err)
		}
	})
	if perTurn > 8 {
		t.Errorf("%.0f allocations for one turn", perTurn)
	}
}

func BenchmarkRecordedNoDelay(b *testing.B) {
	stepper := speedModel(b).Connect(core.NewRuntime())
	req := port.StepRequest{
		Org: core.OrgID{1}, Run: core.RunID{1}, RootOrder: core.OrderID{1}, Call: core.CallID{1}, Conn: ModelOpenAI(),
		Family: dialect.OpenAIChat, MaxOutput: 1000,
		Content: dialect.Content{Sections: []dialect.Section{{Name: dialect.SectionMessages, Data: [][]byte{[]byte("[]")}}}},
	}
	b.ReportAllocs()
	size, err := replay(stepper, req, b.N)
	if err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(size / max(b.N, 1)))
}
