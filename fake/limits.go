package fake

import (
	"fmt"
	"sync"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
)

// Limits counts model steps against limits, as the last hop of the model path does (GR101, MT8). A model that was
// given one refuses a step once a limit has reached its stop point and reports the used fractions after every step.
// Each organization has its own limits and its own count: a step counts for port.StepRequest.Org. One Limits serves any
// number of organizations, models and engine copies.
type Limits struct {
	mu   sync.Mutex
	orgs map[core.OrgID]*orgLimits // only organizations that Set or Use named
}

// orgLimits holds the limits of one organization by port.LimitKind; the first is not used.
type orgLimits [4]limit

type limit struct {
	size, used, stop float64
	perToken         float64
}

// NewLimits returns Limits that limit nothing.
func NewLimits() *Limits { return &Limits{orgs: map[core.OrgID]*orgLimits{}} }

// Set limits one kind for an organization. A step costs perToken units for each token, whatever its kind, so 1 limits the tokens
// themselves. stop is the fraction at which a running job stops: 1.2, or 1 when it must stop at the limit.
func (l *Limits) Set(org core.OrgID, kind port.LimitKind, size, perToken, stop float64) error {
	if kind < port.LimitMoney || kind > port.LimitCredits {
		return fmt.Errorf("fake: there is no limit of kind %d", kind)
	}
	if size <= 0 || perToken < 0 || stop < 1 {
		return fmt.Errorf("fake: a limit needs a size above 0, a cost of at least 0 and a stop point of at least 1")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	limits := l.of(org)
	limits[kind] = limit{size: size, perToken: perToken, stop: stop, used: limits[kind].used}
	return nil
}

// of returns the limits of an organization and makes them when there are none. The caller holds mu.
func (l *Limits) of(org core.OrgID) *orgLimits {
	limits := l.orgs[org]
	if limits == nil {
		limits = &orgLimits{}
		l.orgs[org] = limits
	}
	return limits
}

// Use adds what other work of an organization has used.
func (l *Limits) Use(org core.OrgID, kind port.LimitKind, units float64) {
	if kind < port.LimitMoney || kind > port.LimitCredits {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.of(org)[kind].used += units
}

// Snapshot returns the used fractions and the stop points now in force for an organization.
func (l *Limits) Snapshot(org core.OrgID) port.LimitSnapshot {
	l.mu.Lock()
	defer l.mu.Unlock()
	limits := l.orgs[org]
	if limits == nil {
		return port.LimitSnapshot{}
	}
	return port.LimitSnapshot{
		Money:   limits[port.LimitMoney].use(),
		Tokens:  limits[port.LimitTokens].use(),
		Credits: limits[port.LimitCredits].use(),
	}
}

func (l limit) use() port.LimitUse {
	if l.size == 0 {
		return port.LimitUse{}
	}
	return port.LimitUse{Set: true, Used: float32(l.used / l.size), Stop: float32(l.stop)}
}

// add counts one step of an organization.
func (l *Limits) add(org core.OrgID, u port.Usage) {
	tokens := float64(u.Input + u.CachedInput + u.CacheWrite + u.Output)
	l.mu.Lock()
	defer l.mu.Unlock()
	limits := l.orgs[org]
	if limits == nil {
		return // no limit is set and nothing was used, so a step costs nothing
	}
	for kind := range limits {
		limits[kind].used += tokens * limits[kind].perToken
	}
}

// refuse returns the error for a step of an organization that may not begin, or nil.
func (l *Limits) refuse(org core.OrgID) error {
	now := l.Snapshot(org)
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
