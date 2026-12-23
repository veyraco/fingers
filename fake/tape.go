package fake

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

// ErrStreamClosed is what a stream returns that its reader has closed.
var ErrStreamClosed = errors.New("fake: the stream was closed by its reader")

// ErrStreamBroke is what a stream returns that ended in the middle, as when a connection is reset.
var ErrStreamBroke = errors.New("fake: the stream broke")

// The points of a model step.
const (
	pointStep = "model/Step"
	pointRead = "model/Read" // before each piece that arrives, and before the end
)

// tape is one answer as the bytes of a provider's stream. It never changes, so any number of streams read the same
// one at the same time and none of them holds a copy.
type tape struct {
	data   []byte
	pieces []piece
	endAt  time.Duration
	fail   error // what comes in place of the end of the stream; nil for a whole answer
	usage  port.Usage
}

// piece is what arrives at one moment: the bytes up to end, at the time at after the request.
type piece struct {
	end int
	at  time.Duration
}

func (t *tape) add(at time.Duration, data []byte) {
	t.endAt = at
	if len(data) > 0 {
		t.data = append(t.data, data...)
		t.pieces = append(t.pieces, piece{end: len(t.data), at: at})
	}
}

// stream reads one tape for one step. Read is called by one task; Close may be called by another.
type stream struct {
	ctx    context.Context
	rt     core.Runtime
	tape   *tape
	begun  time.Duration
	wake   core.Queue // nil without timing: such a stream never waits
	meter  *Limits
	org    core.OrgID // whose limits the step counts against
	closed atomic.Bool

	at    int   // bytes read
	next  int   // the first piece that has not arrived
	ready int   // bytes that have arrived
	err   error // how the stream ended
	usage port.Usage
}

var _ port.StepStream = (*stream)(nil)

// newStream begins the answer to a step that the model took, and counts the step against the limits of its organization.
// It is counted here, with all of its answer, because the other side has been asked for all of it: a step whose answer
// is lost, that breaks, that is closed, or whose engine copy dies was still made (K7).
func newStream(ctx context.Context, rt core.Runtime, t *tape, timed bool, meter *Limits, org core.OrgID) *stream {
	s := &stream{ctx: ctx, rt: rt, tape: t, meter: meter, org: org}
	if meter != nil {
		meter.add(org, t.usage)
	}
	if timed {
		s.begun = rt.Steady()
		s.wake = rt.NewQueue(1)
	}
	return s
}

// Read returns bytes of one piece at a time, as the provider cut them, and waits until the piece arrives.
func (s *stream) Read(p []byte) (int, error) {
	if s.closed.Load() {
		return 0, ErrStreamClosed
	}
	if s.err != nil {
		return 0, s.err
	}
	if len(p) == 0 {
		return 0, nil
	}
	if s.at == s.ready {
		if err := s.arrive(); err != nil {
			if s.closed.Load() {
				err = ErrStreamClosed
			}
			s.err = err
			return 0, err
		}
	}
	n := copy(p, s.tape.data[s.at:s.ready])
	s.at += n
	return n, nil
}

// arrive waits for the next piece, or for the end.
func (s *stream) arrive() error {
	t := s.tape
	if s.next < len(t.pieces) {
		next := t.pieces[s.next]
		if err := s.until(next.at); err != nil {
			return err
		}
		s.next++
		s.ready = next.end
		return nil
	}
	if err := s.until(t.endAt); err != nil {
		return err
	}
	if t.fail != nil && !isCut(t.fail) {
		return t.fail
	}
	s.usage = t.usage
	if s.meter != nil {
		s.usage.Limits = s.meter.Snapshot(s.org)
	}
	if t.fail != nil {
		return t.fail
	}
	return io.EOF
}

// isCut reports whether an answer ended because a limit cut it. Such an answer has a count, as a whole one has.
func isCut(err error) bool {
	_, cut := errors.AsType[port.ErrCut](err)
	return cut
}

// until waits for a moment of the tape and passes the point there.
func (s *stream) until(at time.Duration) error {
	for s.wake != nil && !s.closed.Load() {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		left := s.begun + at - s.rt.Steady()
		if left <= 0 {
			break
		}
		s.wake.Take(min(left, waitSlice))
	}
	if s.closed.Load() {
		return ErrStreamClosed
	}
	if err := reach(s.ctx, s.rt, pointRead); err != nil {
		if s.ctx.Err() != nil {
			return s.ctx.Err()
		}
		return fmt.Errorf("%w: %w", ErrStreamBroke, err)
	}
	return nil
}

// Usage returns the count of the step. There is one only when the stream came to its end or was cut.
func (s *stream) Usage() (port.Usage, bool) { return s.usage, s.err == io.EOF || isCut(s.err) }

// Close ends the step. A Read that waits returns at once.
func (s *stream) Close() error {
	if s.closed.Swap(true) {
		return nil
	}
	if s.wake != nil {
		s.wake.Put(struct{}{})
	}
	return nil
}
