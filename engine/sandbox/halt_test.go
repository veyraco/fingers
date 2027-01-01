package sandbox

import (
	"context"
	"testing"

	"github.com/veyraco/fingers/port"
)

// A command that runs again does not run under the context of one call, and still says why it ended
// (port.SandboxBroker.Exec). A halted run sends no further command.
func TestRepeatedCommandKnowsWhyItEnded(t *testing.T) {
	for name, cause := range map[string]error{"a stop": port.ErrStopped, "a loss": port.ErrLost} {
		t.Run(name, func(t *testing.T) {
			onBench(t, func(b *bench) {
				l := b.losing()
				var causes []error
				b.broker.execs = func(ctx context.Context) error {
					if l.open == 0 { // not a repeated command
						return nil
					}
					l.halt(cause)
					causes = append(causes, context.Cause(ctx))
					return ctx.Err()
				}
				for _, command := range []string{"first", "second"} {
					if _, err := l.does("bash", `{"command":"`+command+`"}`); err != nil {
						t.Fatal(err)
					}
				}
				l.lose()
				// How the calls end is not asked here. The second one finds the repeat still owed and the run halted.
				_, _ = l.does("write", `{"path":"notes","content":"x"}`)
				_, _ = l.does("read", `{"path":"notes"}`)
				if len(causes) != 1 || causes[0] != cause {
					t.Errorf("the repeated commands ended with the causes %v, want %v once", causes, cause)
				}
			})
		})
	}
}

// The box of an older epoch ends with the loss: what still runs for it belongs to the next holder.
func TestReplacedBoxEndsWithTheLoss(t *testing.T) {
	onBench(t, func(b *bench) {
		r := b.run()
		old, err := b.s.box(r)
		check(err)
		work := old.during()
		r.fence.Epoch++
		_, err = b.s.box(r)
		check(err)
		if cause := context.Cause(work); cause != port.ErrLost {
			t.Errorf("the cause is %v", cause)
		}
	})
}

// A box that is dropped because this copy does not hold the run any more ends with the loss too.
func TestBoxOfALostRunEndsWithTheLoss(t *testing.T) {
	onBench(t, func(b *bench) {
		l := b.losing()
		if _, err := l.does("write", `{"path":"notes","content":"x"}`); err != nil {
			t.Fatal(err)
		}
		work := b.s.known(l).during()
		b.lost = true
		_, err := b.s.Release(context.Background(), l)
		check(err)
		if cause := context.Cause(work); cause != port.ErrLost {
			t.Errorf("the cause is %v", cause)
		}
	})
}
