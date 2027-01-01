package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/port"
)

// A route can move from one pool of providers to another while a run is going (GR76, WI35). The hop that notices it
// answers port.ErrRouteMoved with a pool record, and the run goes on with the same pair of its manifest, built for that
// pool. The invariants:
//
//   - The pair never changes for a move. Only what the request is built with does: family, switches and limits.
//   - A limit of the pool never raises one of the catalogue, and a pool never adds an ability.
//   - Reasoning of another family is not sent: the request families leave out what another author wrote.
//   - The journal names the pool of every answer, so a run that is taken up goes on in it when the copy still has its
//     record. Without the record the first step is built as the manifest says and costs one more round trip.
//   - The third move that one step meets counts as a busy provider, so two pools that answer for each other cannot
//     make a run ask without a wait.

const (
	// movesAsBusy is the move of one step that counts as port.ErrBusy.
	movesAsBusy = 3
	// poolsKept is how many pool records one copy remembers.
	poolsKept = 100
)

// poolKey names a record: a record that came for one organization's run serves no other organization.
type poolKey struct {
	org  core.OrgID
	pool string
}

// pools are the records that the runs of one copy were told, the oldest first.
type pools struct {
	mu    sync.Mutex
	kept  map[poolKey]port.PoolRecord
	order []poolKey
}

func (p *pools) put(org core.OrgID, r port.PoolRecord) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.kept == nil {
		p.kept = map[poolKey]port.PoolRecord{}
	}
	key := poolKey{org, r.Pool}
	if _, ok := p.kept[key]; !ok {
		if len(p.order) == poolsKept {
			delete(p.kept, p.order[0])
			p.order = slices.Delete(p.order, 0, 1)
		}
		p.order = append(p.order, key)
	}
	p.kept[key] = r
}

func (p *pools) get(org core.OrgID, pool string) (port.PoolRecord, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	r, ok := p.kept[poolKey{org, pool}]
	return r, ok
}

// usable reports whether the engine can build for a record.
func (e *Engine) usable(p port.PoolRecord) bool {
	return p.Pool != "" && e.d.Families[p.Family] != nil && p.Window > 0 && p.MaxOutput > 0
}

// inPool is the record of the catalogue as it holds for a pool. What the catalogue says about another family than the
// pool's (deferred definitions, cache marks) says nothing about this one, and is off.
func inPool(m dialect.ModelRecord, p port.PoolRecord) dialect.ModelRecord {
	if m.Family != p.Family {
		m.DeferredTools, m.DeferredMaxTools, m.DeferredMaxBytes = false, 0, 0
		m.CacheMarks, m.CacheDefault, m.CacheLong, m.Lead = false, 0, 0, false
	}
	m.Family, m.Switches, m.Images = p.Family, p.Switches, m.Images && p.ImagesIn
	m.Window, m.MaxOutput = lower(m.Window, p.Window), lower(m.MaxOutput, p.MaxOutput)
	if m.CompactAt >= m.Window {
		m.CompactAt = 0
	}
	return m
}

// lower is the smaller of two limits, where 0 in the catalogue means that it names none.
func lower(catalogue, pool uint32) uint32 {
	if catalogue == 0 {
		return pool
	}
	return min(catalogue, pool)
}

// manifestPools takes the records that the manifest came with.
func (a *actor) manifestPools(m *port.Manifest) {
	for _, p := range m.Pools {
		if a.e.usable(p.Pool) {
			a.keepPool(p.Model, p.Pool)
		}
	}
}

func (a *actor) keepPool(c port.ConnectionRef, p port.PoolRecord) {
	kept := maps.Clone(a.pools)
	if kept == nil {
		kept = map[port.ConnectionRef]port.PoolRecord{}
	}
	kept[c] = p
	a.pools = kept
	a.e.pools.put(a.ref.Org, p)
}

// resumePool makes a run that is taken up use the pool that gave its last answer, when this copy still has its record.
func (a *actor) resumePool(c port.ConnectionRef, pool string) {
	if pool == "" || a.pools[c].Pool == pool {
		return
	}
	if p, ok := a.e.pools.get(a.ref.Org, pool); ok {
		a.keepPool(c, p)
	}
}

// Route implements ContextRun. When the definitions are away or unreadable, the run parks at the hook's next return,
// also when the hook goes on without the record.
func (a *actor) Route(ctx context.Context, c port.ConnectionRef) (dialect.ModelRecord, error) {
	model, err := a.recordOf(ctx, c)
	if undefined(err) {
		a.broken = err
	}
	return a.pooled(c, model, err)
}

// pooled puts the pool of the run, if it has one for the pair, into the record.
func (a *actor) pooled(c port.ConnectionRef, model dialect.ModelRecord, err error) (dialect.ModelRecord, error) {
	if p, ok := a.pools[c]; ok && err == nil {
		model = inPool(model, p)
	}
	return model, err
}

// Pool implements ContextRun.
func (a *actor) Pool(c port.ConnectionRef) string { return a.pools[c].Pool }

var errNoPool = errors.New("engine: the pool record names nothing that a request can be built for")

// Moved implements ContextRun.
func (a *actor) Moved(c port.ConnectionRef, pool port.PoolRecord) error {
	if !a.e.usable(pool) {
		return errNoPool
	}
	if !slices.Contains(a.rc.Manifest.Doc.Models, c) {
		return fmt.Errorf("engine: the manifest of the run does not name the model %q of connection %s", c.Model, c.Connection)
	}
	a.keepPool(c, pool)
	if c != a.conn {
		return nil
	}
	p, err := a.conversation()
	if err == nil {
		if err = a.connect(c); err == nil {
			err = a.rebuild(p.blocks)
		}
	}
	if err != nil {
		a.broken = err
	}
	return err
}

// follow goes on in the pool of a route that moved, and asks the same pair again at once. The third move of a step is
// handled as a busy provider, with its wait and its end.
func (a *actor) follow(ctx context.Context, err error, pool port.PoolRecord, try int, keep func() error) (bool, error) {
	a.moves++
	if failure := a.Moved(a.conn, pool); failure != nil {
		return false, failure
	}
	if failure := a.beforeStep(); failure != nil {
		return false, failure
	}
	if a.moves < movesAsBusy {
		return true, nil
	}
	return a.afterWait(ctx, port.ErrBusy{Started: started(err)}, try, keep)
}
