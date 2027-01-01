package rpc

import (
	"encoding/json"
	"strconv"
	"sync"
	"time"
)

// meter is the one count of model calls and of their use, held against Limits (D4). Serve has one for the process, and a Meter is
// one for a program that runs an agent without Serve.
type meter struct {
	turns int64
	total totals
	limit *reached
}

// over reports the first of the limits that the count has reached. A call without a price cannot reach the limit of the cost.
func (m *meter) over(limits Limits, priced bool) (reason, title, numbers string, hit bool) {
	number := func(n int64) string { return strconv.FormatInt(n, 10) }
	switch {
	case priced && limits.CostUSD > 0 && m.total.Cost.Total >= limits.CostUSD:
		return "max_cost_reached", "max cost reached", dollars(m.total.Cost.Total) + " of " + dollars(limits.CostUSD), true
	case limits.OutputTokens > 0 && m.total.Tokens.Output >= limits.OutputTokens:
		return "max_output_tokens_reached", "max output tokens reached",
			number(m.total.Tokens.Output) + " of " + number(limits.OutputTokens), true
	case limits.Turns > 0 && m.turns >= limits.Turns:
		return "max_turns_reached", "max turns reached", number(m.turns) + " of " + number(limits.Turns), true
	}
	return "", "", "", false
}

// Reason says which limit of a Meter was reached (D4). The words are the stop reasons of the protocol.
type Reason string

// The limits that a Meter can reach.
const (
	ReasonCost     Reason = "max_cost_reached"
	ReasonCalls    Reason = "max_turns_reached"
	ReasonDuration Reason = "max_duration_reached"
)

// Meter holds the model calls of a program that runs an agent without Serve against Limits (D4). It counts as Serve does, with one
// difference: every call that it is told of is a turn, also one that brought no answer, such as the call for a summary. The first
// limit that is reached stays, and nothing takes it back. It keeps no clock: who has one calls Expire when Limits.Duration is over.
// It is safe for use by several tasks.
type Meter struct {
	limits Limits
	done   chan struct{}

	mu      sync.Mutex
	m       meter
	numbers string
}

// NewMeter returns a meter that has counted nothing. The caller makes sure that the model has a price before it sets a limit of
// the cost.
func NewMeter(limits Limits) *Meter { return &Meter{limits: limits, done: make(chan struct{})} }

// Limits returns the limits of the meter.
func (m *Meter) Limits() Limits { return m.limits }

// Count counts one model call. use is the usage object of the protocol; what has another form or cannot be counts as nothing, but
// the call counts.
func (m *Meter) Count(use json.RawMessage) {
	var u usage
	if json.Unmarshal(use, &u) != nil {
		u = usage{}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.m.turns++
	m.m.total.add(totalsOf(&u))
	if m.m.limit != nil {
		return
	}
	if reason, title, numbers, hit := m.m.over(m.limits, true); hit {
		m.reach(reason, title, numbers)
	}
}

// Expire says that the longest time is over.
func (m *Meter) Expire() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.m.limit == nil {
		m.reach("max_duration_reached", "max duration reached", m.limits.Duration.Round(time.Millisecond).String())
	}
}

// reach marks the limit. The caller holds mu and has found that none was reached before.
func (m *Meter) reach(reason, title, numbers string) {
	m.m.limit, m.numbers = &reached{reason: reason, title: title}, numbers
	close(m.done)
}

// Done is closed when a limit is reached.
func (m *Meter) Done() <-chan struct{} { return m.done }

// Reached returns the limit that was reached and its numbers, such as "3 of 3". The reason is empty while none was.
func (m *Meter) Reached() (reason Reason, numbers string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.m.limit == nil {
		return "", ""
	}
	return Reason(m.m.limit.reason), m.numbers
}
