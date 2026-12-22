package fake

import (
	"context"
	"time"

	"github.com/veyraco/fingers/core"
)

// answered ends the name of the point at which a call has had its effect and the caller does not know it yet.
const answered = "/answer"

// waitSlice is the longest a waiting fake goes without looking at its context. A context cannot wake a task of a
// core.Runtime, so this is how late a cancel can be noticed.
const waitSlice = 250 * time.Millisecond

// reach passes a named point. A runtime with the method PointErr can make the call fail there (FG30).
func reach(ctx context.Context, rt core.Runtime, point string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if failing, ok := rt.(interface{ PointErr(name string) error }); ok {
		if err := failing.PointErr(point); err != nil {
			return err
		}
	} else {
		rt.Point(point)
	}
	return ctx.Err()
}

// ask carries one request of an engine copy to the other side: the point before it, the work as one step, the point
// after it. An error at the second point means the work was done and the answer was lost.
func ask[T any](ctx context.Context, rt core.Runtime, point string, work func() (T, error)) (T, error) {
	var none T
	if err := reach(ctx, rt, point); err != nil {
		return none, err
	}
	answer, err := work()
	if err != nil {
		return none, err
	}
	if err := reach(ctx, rt, point+answered); err != nil {
		return none, err
	}
	return answer, nil
}

// tell is ask for a request without an answer.
func tell(ctx context.Context, rt core.Runtime, point string, work func() error) error {
	_, err := ask(ctx, rt, point, func() (struct{}, error) { return struct{}{}, work() })
	return err
}

// pause waits for d on the steady clock and ends early with the context's error.
func pause(ctx context.Context, rt core.Runtime, d time.Duration) error {
	until := rt.Steady() + d
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		left := until - rt.Steady()
		if left <= 0 {
			return nil
		}
		rt.Sleep(min(left, waitSlice))
	}
}

// await takes one value from a queue and ends early with the context's error.
func await(ctx context.Context, q core.Queue) (any, error) {
	for {
		if v, ok := q.Take(waitSlice); ok {
			return v, nil
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
}
