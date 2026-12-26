package openairesponses_test

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/openairesponses"
)

// decode feeds the chunks to a new reader and writes what comes out, one line for each event.
func decode(chunks ...[]byte) string {
	r := openairesponses.Family{}.NewReader(record(dialect.Switches{}))
	var out strings.Builder
	emit := func(e dialect.Event) {
		switch e.Kind {
		case dialect.EventTextDelta:
			fmt.Fprintf(&out, "text %q\n", e.Text)
		case dialect.EventReasoning:
			if len(e.Opaque) > 0 {
				fmt.Fprintf(&out, "reasoning opaque %s\n", e.Opaque)
			} else {
				fmt.Fprintf(&out, "reasoning text %q\n", e.Text)
			}
		case dialect.EventToolCallStart:
			fmt.Fprintf(&out, "call_start %d id=%s tool=%s\n", e.Index, e.CallID, e.Tool)
		case dialect.EventToolCallArgs:
			fmt.Fprintf(&out, "args %d %q\n", e.Index, e.Text)
		case dialect.EventToolCallEnd:
			fmt.Fprintf(&out, "end %d\n", e.Index)
		case dialect.EventUsage:
			u := e.Usage
			fmt.Fprintf(&out, "usage in=%d cached=%d write=%d out=%d reasoning=%d\n",
				u.Input, u.CachedInput, u.CacheWrite, u.Output, u.Reasoning)
		case dialect.EventStop:
			fmt.Fprintf(&out, "stop %d\n", e.Stop)
		}
	}
	for _, chunk := range chunks {
		// The caller may use its buffer again as soon as Feed returns.
		own := append([]byte(nil), chunk...)
		err := r.Feed(own, emit)
		clear(own)
		if err != nil {
			var fault *dialect.StreamError
			if !errors.As(err, &fault) {
				return err.Error()
			}
			fmt.Fprintf(&out, "error %d %s\n", fault.Fault, fault.Detail)
			break
		}
	}
	served := dialect.ServedBy(r)
	fmt.Fprintf(&out, "complete=%t model=%s tier=%d\n", r.Complete(), served.Model, served.Tier)
	return out.String()
}

// The streams of dialect v0.6.0, whole, cut in two at every byte and one byte at a time.
func TestTheStreamsOfTheFamily(t *testing.T) {
	for _, name := range []string{
		"text", "tools", "max_output", "filtered", "refusal", "failed", "error", "error_nested", "error_sequence", "broken",
	} {
		t.Run(name, func(t *testing.T) {
			in, err := os.ReadFile("testdata/v0.6.0/" + name + ".sse")
			if err != nil {
				t.Fatal(err)
			}
			want, err := os.ReadFile("testdata/v0.6.0/" + name + ".events")
			if err != nil {
				t.Fatal(err)
			}
			if got := decode(in); got != string(want) {
				t.Fatalf("got\n%swant\n%s", got, want)
			}
			for at := range in {
				if got := decode(in[:at], in[at:]); got != string(want) {
					t.Fatalf("cut at %d: got\n%s", at, got)
				}
			}
			bytewise := make([][]byte, len(in))
			for i := range in {
				bytewise[i] = in[i : i+1]
			}
			if got := decode(bytewise...); got != string(want) {
				t.Fatalf("byte by byte: got\n%s", got)
			}
		})
	}
}

func TestAChunkThatIsNotJSON(t *testing.T) {
	got := decode([]byte("data: {\"type\":\n\n"))
	if !strings.HasPrefix(got, fmt.Sprintf("error %d ", dialect.FaultRetry)) {
		t.Errorf("got %q", got)
	}
}
