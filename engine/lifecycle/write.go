package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/runstate"
)

const (
	callFor   = 10 * time.Second       // the longest one try may take
	askFor    = 30 * time.Second       // how long a question is asked again
	pauseFrom = 100 * time.Millisecond // the first wait between two tries; each next one is twice as long
	pauseTo   = 2 * time.Second
)

// holds reports whether the copy still holds the run under the epoch of f.
func (l *Lifecycle) holds(ctx context.Context, f core.Fence) bool {
	now, ok := l.d.Lease.Fence(f.Shard)
	return ctx.Err() == nil && ok && now.Epoch == f.Epoch
}

// once calls fn with a context that ends after d.
func (l *Lifecycle) once(ctx context.Context, d time.Duration, fn func(ctx context.Context) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer l.d.RT.After(d, cancel)()
	return fn(ctx)
}

func (l *Lifecycle) pause(try int) { l.d.RT.Sleep(min(pauseFrom<<min(try, 10), pauseTo)) }

// write calls the run store until it has answered, or until the copy has lost the shard: a run whose rows are not written
// must not go on, and nobody else may write them. The refusals of the store are answers. It also carries the reads that a
// decision about the run needs.
func (l *Lifecycle) write(ctx context.Context, f core.Fence, fn func(ctx context.Context) error) error {
	for try := 0; ; try++ {
		err := core.PointErr(l.d.RT, "lifecycle/state")
		if err == nil {
			err = l.once(ctx, callFor, fn)
		}
		switch {
		case errors.Is(err, runstate.ErrFenced):
			return fmt.Errorf("%w: %w", engine.ErrLost, err)
		case err == nil, errors.Is(err, runstate.ErrInput), errors.Is(err, runstate.ErrState), errors.Is(err, runstate.ErrNotFound):
			return err
		}
		if !l.holds(ctx, f) {
			return engine.ErrLost
		}
		l.pause(try)
		if !l.holds(ctx, f) {
			return engine.ErrLost
		}
	}
}

// ask calls fn until it succeeds, for askFor at most. final says which errors are not tried again.
func (l *Lifecycle) ask(ctx context.Context, f core.Fence, point string, fn func(ctx context.Context) error, final ...error) error {
	until := l.d.RT.Steady() + askFor
	for try := 0; ; try++ {
		err := core.PointErr(l.d.RT, point)
		if err == nil {
			err = l.once(ctx, callFor, fn)
		}
		if err == nil {
			return nil
		}
		if !l.holds(ctx, f) {
			return engine.ErrLost
		}
		for _, stop := range final {
			if errors.Is(err, stop) {
				return err
			}
		}
		if l.d.RT.Steady() >= until {
			return err
		}
		l.pause(try)
	}
}

// read returns the accepted entries of a run with plain bodies.
func (l *Lifecycle) read(ctx context.Context, r engine.Run) (entries []journal.Entry, err error) {
	ref := journal.Ref{Org: r.Context().Org, Run: r.Context().Run}
	err = l.ask(ctx, r.Fence(), "lifecycle/read", func(ctx context.Context) error {
		entries, _, err = journal.Load(ctx, l.d.Journal, l.d.Sealer, ref)
		return err
	}, journal.ErrChain, journal.ErrBody)
	return entries, err
}

func (l *Lifecycle) order(ctx context.Context, f core.Fence, org core.OrgID, id core.OrderID) (o runstate.OrderRow, err error) {
	err = l.write(ctx, f, func(ctx context.Context) error {
		o, err = l.d.State.Order(ctx, org, id)
		return err
	})
	return o, err
}

func isLost(err error) bool { return errors.Is(err, engine.ErrLost) }

// after is the verdict that goes with an error: a lost run is nobody's here any more.
func after(err error) engine.Verdict {
	if isLost(err) {
		return engine.Lost
	}
	return engine.Ended
}

// appendEntry writes one entry behind the last one of the run.
func appendEntry(r engine.Run, kind journal.Kind, m proto.Message) (journal.Pos, error) {
	plain, err := journal.EncodeBody(kind, m)
	if err != nil {
		return journal.Pos{}, err
	}
	return r.Append(kind, plain)
}
