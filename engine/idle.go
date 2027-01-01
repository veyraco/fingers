package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
)

// modelIdle is how long a model step waits for a sign of life of the provider when the host sets no time
// (docs/architecture/limits-and-clock.md). It is an estimate.
const modelIdle = 120 * time.Second

// errSilent marks the failure of a step that the limit on silence ended. It tells a silence from every other break
// (FG31): three in a row of a step leave the model (actor.afterWait).
var errSilent = errors.New("the model sent nothing")

// Idle returns next with a limit on silence; zero or less is 120 s. The time runs while a step waits for the provider:
// from the sending of the request until Step returns, and inside each Read of the stream. Every return starts it again,
// so a byte of any kind, a ping too, is a sign of life, and an answer that is written slowly is never ended. Nothing is
// counted while the caller is busy with what it has read.
//
// When the time is over, the context of the step is cancelled, which ends the call at the provider, and the step fails
// with a port.ErrProviderDown: a broken answer like any other. The end of the caller's own context stays what it is.
//
// New puts it in front of the model of a run. Whoever else asks a model for a run puts it in front of its own.
func Idle(next port.ModelStepper, rt core.Runtime, after time.Duration) port.ModelStepper {
	if after <= 0 {
		after = modelIdle
	}
	return idleStepper{next, rt, after}
}

type idleStepper struct {
	next  port.ModelStepper
	rt    core.Runtime
	after time.Duration
}

// Step implements port.ModelStepper.
func (s idleStepper) Step(ctx context.Context, req port.StepRequest) (port.StepStream, error) {
	call, cancel := context.WithCancel(ctx)
	w := &idleStream{caller: ctx, cancel: cancel, rt: s.rt, after: s.after}
	w.end = func() {
		w.silent.Store(true)
		cancel()
	}
	stop := s.rt.After(s.after, w.end)
	stream, err := s.next.Step(call, req)
	stop()
	if err != nil {
		cancel()
		return nil, w.why(err)
	}
	w.StepStream = stream
	return w, nil
}

// idleStream is the stream of one step under the limit on silence.
type idleStream struct {
	port.StepStream
	caller context.Context
	cancel context.CancelFunc
	rt     core.Runtime
	after  time.Duration
	end    func()      // what the timer runs
	silent atomic.Bool // the time was over: the timer runs in a task of its own
	began  bool        // a byte of the answer has arrived
}

// Read implements port.StepStream.
func (w *idleStream) Read(p []byte) (int, error) {
	stop := w.rt.After(w.after, w.end)
	n, err := w.StepStream.Read(p)
	stop()
	w.began = w.began || n > 0
	if err != nil {
		err = w.why(err)
	}
	return n, err
}

// why is the error of the step or of its stream. After a silence, whatever the cancelled call says gives way to the
// silence: a context error would read as a stop. An answer that came to its end or was cut keeps that.
func (w *idleStream) why(err error) error {
	if !w.silent.Load() || w.caller.Err() != nil || errors.Is(err, io.EOF) || isA[port.ErrCut](err) {
		return err
	}
	down := port.ErrProviderDown{Started: w.began}
	return fmt.Errorf("%w: %w for %g seconds", down, errSilent, w.after.Seconds())
}

// Close implements port.StepStream.
func (w *idleStream) Close() error {
	err := w.StepStream.Close()
	w.cancel()
	return err
}
