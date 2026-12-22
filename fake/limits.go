package fake

import (
	"fmt"
	"sync"

	"github.com/veyraco/fingers/port"
)

// Limits counts model steps against limits, as the last hop of the model path does (GR101, MT8). A model that was
// given one refuses a step once a limit has reached its stop point and reports the used fractions after every step.
// One Limits serves any number of models and engine copies.
type Limits struct {
	mu   sync.Mutex
	kind [4]limit // by port.LimitKind; the first is not used
}

type limit struct {
	size, used, stop float64
	perToken         float64
}

// NewLimits returns Limits that limit nothing.
func NewLimits() *Limits { return &Limits{} }

// Set limits one kind. A step costs perToken units for each token, whatever its kind, so 1 limits the tokens
// themselves. stop is the fraction at which a running job stops: 1.2, or 1 when it must stop at the limit.
func (l *Limits) Set(kind port.LimitKind, size, perToken, stop float64) error {
	if kind < port.LimitMoney || kind > port.LimitCredits {
		return fmt.Errorf("fake: there is no limit of kind %d", kind)
	}
	if size <= 0 || perToken < 0 || stop < 1 {
		return fmt.Errorf("fake: a limit needs a size above 0, a cost of at least 0 and a stop point of at least 1")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.kind[kind] = limit{size: size, perToken: perToken, stop: stop, used: l.kind[kind].used}
	return nil
}

// Use adds what other work has used.
func (l *Limits) Use(kind port.LimitKind, units float64) {
	if kind < port.LimitMoney || kind > port.LimitCredits {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.kind[kind].used += units
}

// Snapshot returns the used fractions and the stop points now in force.
func (l *Limits) Snapshot() port.LimitSnapshot {
	l.mu.Lock()
	defer l.mu.Unlock()
	return port.LimitSnapshot{
		Money:   l.kind[port.LimitMoney].use(),
		Tokens:  l.kind[port.LimitTokens].use(),
		Credits: l.kind[port.LimitCredits].use(),
	}
}

func (l limit) use() port.LimitUse {
	if l.size == 0 {
		return port.LimitUse{}
	}
	return port.LimitUse{Set: true, Used: float32(l.used / l.size), Stop: float32(l.stop)}
}

// add counts one step.
func (l *Limits) add(u port.Usage) {
	tokens := float64(u.Input + u.CachedInput + u.CacheWrite + u.Output)
	l.mu.Lock()
	defer l.mu.Unlock()
	for kind := range l.kind {
		l.kind[kind].used += tokens * l.kind[kind].perToken
	}
}

// refuse returns the error for a step that may not begin, or nil.
func (l *Limits) refuse() error {
	now := l.Snapshot()
	switch {
	case now.Money.Reached():
		return port.ErrLimitReached{Which: port.LimitMoney}
	case now.Tokens.Reached():
		return port.ErrLimitReached{Which: port.LimitTokens}
	case now.Credits.Reached():
		return port.ErrLimitReached{Which: port.LimitCredits}
	}
	return nil
}
