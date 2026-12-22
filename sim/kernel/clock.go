package kernel

import "time"

// million is the base of a clock rate: a skew is given in parts per million.
const million = 1_000_000

// MinSkew and MaxSkew bound the skew of a group's steady clock, in parts per million:
// a clock runs at no less than half and no more than twice the true rate.
const (
	MinSkew = -500_000
	MaxSkew = 1_000_000
)

// horizon is the longest wait the kernel keeps apart; a longer one is cut to it. It keeps
// every sum of times far from the end of the number range.
const horizon = time.Duration(1) << 56

// scale returns how far a clock with the given skew moves while true time moves by dt.
// It never falls when dt rises, and it is exact to one nanosecond.
func scale(dt time.Duration, ppm int64) time.Duration {
	n := int64(dt)
	return time.Duration(n + (n/million)*ppm + (n%million)*ppm/million)
}

// unscale returns the shortest true time after which a clock with the given skew has
// moved by at least need.
func unscale(need time.Duration, ppm int64) time.Duration {
	if need <= 0 {
		return 0
	}
	n, rate := int64(need), million+ppm
	dt := time.Duration((n/rate)*million + (n%rate)*million/rate)
	for scale(dt, ppm) < need {
		dt++
	}
	for dt > 0 && scale(dt-1, ppm) >= need {
		dt--
	}
	return dt
}

// timer is one future event: it wakes a waiting task, or starts the function of After
// as a task of its own.
type timer struct {
	due   time.Duration // on the steady clock of g; on true time when g is nil
	seq   uint64        // order of creation, which settles equal times
	g     *group
	wake  *task  // the task to wake, or nil
	fn    func() // the function of After, or nil
	name  string // the name of the task that runs fn
	child *task  // the task that runs fn, once the timer fired
	dead  bool   // cancelled, or its task was woken another way
}

// timerHeap is a binary heap of timers, the earliest first.
type timerHeap []*timer

// before reports whether a fires before b.
func before(a, b *timer) bool {
	if a.due != b.due {
		return a.due < b.due
	}
	return a.seq < b.seq
}

// push adds a timer.
func (h *timerHeap) push(t *timer) {
	s := append(*h, t)
	i := len(s) - 1
	for i > 0 {
		p := (i - 1) / 2
		if !before(s[i], s[p]) {
			break
		}
		s[i], s[p] = s[p], s[i]
		i = p
	}
	*h = s
}

// pop removes and returns the earliest timer. The heap must not be empty.
func (h *timerHeap) pop() *timer {
	s := *h
	top := s[0]
	last := len(s) - 1
	s[0] = s[last]
	s[last] = nil
	s = s[:last]
	i := 0
	for {
		l := 2*i + 1
		if l >= last {
			break
		}
		m := l
		if r := l + 1; r < last && before(s[r], s[l]) {
			m = r
		}
		if !before(s[m], s[i]) {
			break
		}
		s[i], s[m] = s[m], s[i]
		i = m
	}
	*h = s
	return top
}

// head returns the earliest timer that is still wanted, or nil. It drops dead timers on
// its way.
func (h *timerHeap) head() *timer {
	for len(*h) > 0 {
		if t := (*h)[0]; !t.dead {
			return t
		}
		h.pop()
	}
	return nil
}

// steady returns the group's steady clock at the present true time.
func (g *group) steady() time.Duration {
	return g.baseSteady + scale(g.w.now-g.baseTrue, g.ppm)
}

// trueTime returns the earliest true time, not before now, at which the group's steady
// clock shows at least due.
func (g *group) trueTime(due time.Duration) time.Duration {
	if due <= g.steady() {
		return g.w.now
	}
	return g.baseTrue + unscale(due-g.baseSteady, g.ppm)
}
