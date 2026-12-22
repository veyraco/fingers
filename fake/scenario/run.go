package scenario

import (
	"errors"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake/internal/virtual"
)

// ErrNeverEnded means a run of the scenario was still under way when nothing could end it any more, or after an hour
// of simulated time.
var ErrNeverEnded = errors.New("scenario: the run never ended")

const longest = time.Hour

// Run plays a scenario against the loop that build returns and says what happened. It brings its own runtime with
// simulated time: tasks run one at a time, in the order in which they became ready. When the play is over, everything
// the loop still runs in the background is ended.
func Run(s *Scenario, build func(rt core.Runtime, p *Player) Loop) (Outcome, error) {
	w := virtual.New()
	w.Limit = longest
	rt := w.Copy("engine")
	p, err := New(rt, s)
	if err != nil {
		return Outcome{}, err
	}
	var out Outcome
	if !w.Run(rt, func() {
		out, err = p.Play(build(rt, p))
		w.Halt()
	}) {
		return Outcome{}, ErrNeverEnded
	}
	return out, err
}
