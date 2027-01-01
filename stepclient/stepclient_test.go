package stepclient

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/stepwire"
	"github.com/veyraco/fingers/port"
)

// Every code has the error of port that names its cause, and the error says whether the answer had begun (RC74).
func TestEveryCodeHasItsError(t *testing.T) {
	for code, want := range map[stepwire.Code]func(started bool) error{
		stepwire.CodeBusy:              func(s bool) error { return port.ErrBusy{RetryAfter: 1500 * time.Millisecond, Started: s} },
		stepwire.CodeProviderDown:      func(s bool) error { return port.ErrProviderDown{Started: s} },
		stepwire.CodeLimitReached:      func(s bool) error { return port.ErrLimitReached{Which: port.LimitTokens, Started: s} },
		stepwire.CodeLeaseUnavailable:  func(s bool) error { return port.ErrLeaseUnavailable{Started: s} },
		stepwire.CodeConnectionRemoved: func(s bool) error { return port.ErrConnectionRemoved{Started: s} },
		stepwire.CodeProviderOff:       func(s bool) error { return port.ErrProviderOff{Started: s} },
		stepwire.CodeHandleRejected:    func(s bool) error { return port.ErrHandleRejected{Started: s} },
		stepwire.CodeBadRequest:        func(s bool) error { return port.ErrBadRequest{Detail: "status 400", Started: s} },
		stepwire.CodeTooLong:           func(s bool) error { return port.ErrTooLong{Started: s} },
		stepwire.CodeRouteMoved:        func(s bool) error { return port.ErrRouteMoved{Started: s} },
		stepwire.CodeCut:               func(s bool) error { return port.ErrCut{Started: s} },
		stepwire.CodeCapReached:        func(s bool) error { return port.ErrCapReached{Started: s} },
		stepwire.CodeAuthFailed:        func(s bool) error { return port.ErrAuthFailed{Started: s} },
		stepwire.CodeUnknownModel:      func(s bool) error { return port.ErrUnknownModel{Started: s} },
		stepwire.CodeRenewed:           func(s bool) error { return port.ErrRenewed{Started: s} },
	} {
		for _, started := range []bool{false, true} {
			got := Error(&stepwire.Error{
				Code: code, AnswerStarted: started, RetryAfter: 1500 * time.Millisecond, Limit: stepwire.LimitTokens, Detail: "status 400",
			})
			if got != want(started) {
				t.Errorf("%s, started %t: got %#v, want %#v", code, started, got, want(started))
			}
		}
	}
}

func TestEveryLimitHasItsKind(t *testing.T) {
	for name, want := range map[string]port.LimitKind{
		stepwire.LimitMoney: port.LimitMoney, stepwire.LimitTokens: port.LimitTokens, stepwire.LimitCredits: port.LimitCredits,
	} {
		if got := Error(&stepwire.Error{Code: stepwire.CodeLimitReached, Limit: name}); got != (port.ErrLimitReached{Which: want}) {
			t.Errorf("%s: got %#v", name, got)
		}
	}
}

// What this release does not know is a request that failed for good. The engine asks again about every error that says
// nothing else, so anything but ErrBadRequest would be paid twice.
func TestTheUnknownIsABadRequest(t *testing.T) {
	for name, e := range map[string]stepwire.Error{
		"a newer code":  {Code: "out_of_paper", AnswerStarted: true, Detail: "tray 2"},
		"no code":       {AnswerStarted: true},
		"a newer limit": {Code: stepwire.CodeLimitReached, Limit: "paper", AnswerStarted: true},
	} {
		bad, ok := errors.AsType[port.ErrBadRequest](Error(&e))
		if !ok || !bad.Started || !strings.Contains(bad.Detail, e.Detail) || !strings.Contains(bad.Detail, string(e.Code)) {
			t.Errorf("%s: got %#v", name, Error(&e))
		}
	}
	long := Error(&stepwire.Error{Code: stepwire.Code(strings.Repeat("x\n", 1<<16))})
	if n := len(long.Error()); n > 1024 || strings.Contains(long.Error(), "\n") {
		t.Errorf("a code of 128 KiB gives an error of %d bytes", n)
	}
}

// The files hold the errors of every release of the wire. A code that a new release adds needs an error here, or the
// engine ends the attempt for a reason that nobody reads.
func TestEveryReleaseOfTheWire(t *testing.T) {
	files, err := filepath.Glob("../dialect/stepwire/testdata/v*.json")
	if err != nil || len(files) < 2 {
		t.Fatalf("the files of the wire: %v, %v", files, err)
	}
	for _, name := range files {
		text, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		var release struct {
			Errors []struct{ Name, Value string }
		}
		if err := json.Unmarshal(text, &release); err != nil || len(release.Errors) == 0 {
			t.Fatalf("%s: %d errors, %v", name, len(release.Errors), err)
		}
		for _, c := range release.Errors {
			e, err := stepwire.ParseError(c.Value)
			if err != nil {
				t.Fatalf("%s, %s: %v", name, c.Name, err)
			}
			got := Error(e)
			step, ok := errors.AsType[port.StepError](got)
			if !ok || step.AnswerStarted() != e.AnswerStarted {
				t.Errorf("%s, %s: %#v does not say whether the answer had begun", name, c.Name, got)
			}
			if _, bad := got.(port.ErrBadRequest); bad != (e.Code == stepwire.CodeBadRequest) {
				t.Errorf("%s, %s: got %#v", name, c.Name, got)
			}
		}
	}
}

// A hop answers over HTTP: a step that failed before the first byte has a status and the header Veyra-Error, one that
// failed later has the trailer of that name. What the engine gets from either is the error of port with everything that
// the hop said.
func TestTheErrorOfAHopReachesTheEngine(t *testing.T) {
	resets := time.UnixMilli(1_900_000_000_000).UTC()
	for name, c := range map[string]struct {
		said stepwire.Error
		want error
	}{
		"a renewed credential": {stepwire.Error{Code: stepwire.CodeRenewed}, port.ErrRenewed{}},
		"a used up plan": {
			stepwire.Error{Code: stepwire.CodeCapReached, Plan: true, ResetsAt: resets},
			port.ErrCapReached{Plan: true, ResetsAt: resets},
		},
		"a plan with no time": {stepwire.Error{Code: stepwire.CodeCapReached, Plan: true}, port.ErrCapReached{Plan: true}},
		"a used up account":   {stepwire.Error{Code: stepwire.CodeCapReached}, port.ErrCapReached{}},
		"a plan that ran out in an answer": {
			stepwire.Error{Code: stepwire.CodeCapReached, Plan: true, ResetsAt: resets, AnswerStarted: true},
			port.ErrCapReached{Started: true, Plan: true, ResetsAt: resets},
		},
	} {
		hop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if !c.said.AnswerStarted {
				w.Header().Set(stepwire.HeaderError, c.said.Value())
				w.WriteHeader(c.said.Status())
				return
			}
			w.Header().Set("Trailer", stepwire.HeaderError)
			_, _ = io.WriteString(w, "the start of an answer")
			w.Header().Set(stepwire.HeaderError, c.said.Value())
		}))
		response, err := http.Post(hop.URL+stepwire.Path, "application/octet-stream", nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.Copy(io.Discard, response.Body) // the trailer follows the body
		if err := errors.Join(err, response.Body.Close()); err != nil {
			t.Fatal(err)
		}
		text := response.Header.Get(stepwire.HeaderError)
		if c.said.AnswerStarted {
			text = response.Trailer.Get(stepwire.HeaderError)
		}
		hop.Close()
		e, err := stepwire.ParseError(text)
		if err != nil {
			t.Fatalf("%s: %q: %v", name, text, err)
		}
		if got := Error(e); got != c.want {
			t.Errorf("%s: got %#v, want %#v", name, got, c.want)
		}
	}
}

// The numbers go over as they are. A trailer without AI credits does not say that the step used none.
func TestUsage(t *testing.T) {
	credits := func(n uint64) *uint64 { return &n }
	wire := stepwire.Usage{
		Input: 1, CachedInput: 2, CacheWrite: 3, Output: 4, Estimated: true, AICreditsMilli: credits(12345),
		Limits: stepwire.Limits{Money: &stepwire.Limit{Used: 0.5, Stop: 1.5}, Credits: &stepwire.Limit{Stop: 1}},
	}
	want := port.Usage{
		Input: 1, CachedInput: 2, CacheWrite: 3, Output: 4, Estimated: true, AICredits: port.AICredits{Known: true, Milli: 12345},
		Limits: port.LimitSnapshot{Money: port.LimitUse{Set: true, Used: 0.5, Stop: 1.5}, Credits: port.LimitUse{Set: true, Stop: 1}},
	}
	if got := Usage(wire); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if got := Usage(stepwire.Usage{Limits: stepwire.Limits{Tokens: &stepwire.Limit{Used: 1, Stop: 1}}}).Limits; got != (port.LimitSnapshot{
		Tokens: port.LimitUse{Set: true, Used: 1, Stop: 1},
	}) {
		t.Errorf("the limit of tokens is %+v", got)
	}
	if got := Usage(stepwire.Usage{}).AICredits; got.Known {
		t.Errorf("a trailer without AI credits gives %+v", got)
	}
	if got := Usage(stepwire.Usage{AICreditsMilli: credits(0)}).AICredits; got != (port.AICredits{Known: true}) {
		t.Errorf("a step without AI credits gives %+v", got)
	}
	// A field that the wire gets and nobody carries over would be lost without a sign.
	if n := reflect.TypeFor[stepwire.Usage]().NumField(); n != 7 {
		t.Errorf("the usage of the wire has %d fields: carry the new one over", n)
	}
}

// The pool record of a route that moved reaches the engine whole.
func TestThePoolRecordIsHandedOn(t *testing.T) {
	switches := dialect.Switches{ReasoningField: "reasoning_content", StrictTools: true}
	err := Error(&stepwire.Error{Code: stepwire.CodeRouteMoved, Pool: &stepwire.PoolRecord{
		Pool: "pool-b", Family: "openai_chat", Switches: switches, Window: 100, MaxOutput: 10, ImagesIn: true,
	}})
	moved, ok := errors.AsType[port.ErrRouteMoved](err)
	want := port.PoolRecord{Pool: "pool-b", Family: "openai_chat", Switches: switches, Window: 100, MaxOutput: 10, ImagesIn: true}
	if !ok || moved.Pool == nil || *moved.Pool != want {
		t.Errorf("got %#v", err)
	}
	if n := reflect.TypeFor[stepwire.PoolRecord]().NumField(); n != reflect.TypeFor[port.PoolRecord]().NumField() {
		t.Errorf("the pool record of the wire has %d fields: carry the new one over", n)
	}
}
