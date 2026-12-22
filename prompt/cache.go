package prompt

import (
	"sync"
	"weak"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
)

// prefixKey is all that the bytes of a prefix depend on. The organization is part of it: two organizations never share
// a prefix, also when everything in it is equal. The record is there as a whole, because its switches and caps change the
// bytes, not only its family.
type prefixKey struct {
	org      core.OrgID
	manifest [32]byte
	model    dialect.ModelRecord
}

// cache keeps built prefixes (FG18).
//
//   - Runs that ask for the same prefix at the same moment wait for one encoding.
//   - Prefixes of up to max bytes stay for later runs; the one that was not asked for the longest goes first.
//   - A prefix that left can still be found as long as a run holds it, so a run in progress never causes a second copy
//     and its prefix is never encoded again. The bytes of such a prefix belong to its runs and do not count for max.
//
// Its locks are never held across a call to a port, so a task that waits for one always gets it.
type cache struct {
	max int64

	mu    sync.Mutex
	slots map[prefixKey]*slot
	held  int64  // the bytes of all kept prefixes
	tick  uint64 // counts the calls of get; the order of use
}

type slot struct {
	encode sync.Mutex           // held by the task that looks for the prefix or encodes it
	found  weak.Pointer[Prefix] // changed under both locks

	// Under the lock of the cache.
	kept  *Prefix // nil when it left
	used  uint64
	tasks int // inside get
}

// get returns the prefix of a key, and builds it when nobody has it.
func (c *cache) get(key prefixKey, build func() (*Prefix, error)) (*Prefix, error) {
	c.mu.Lock()
	s := c.slots[key]
	if s == nil {
		s = &slot{}
		c.slots[key] = s
	}
	s.tasks++
	c.mu.Unlock()

	s.encode.Lock()
	defer s.encode.Unlock()
	p, err := s.found.Value(), error(nil)
	built := p == nil
	if built {
		p, err = build()
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	s.tasks--
	if err == nil {
		c.keep(s, p)
	}
	if built {
		c.sweep()
	}
	return p, err
}

// keep notes a use of a prefix and lets others go until the bound holds.
func (c *cache) keep(s *slot, p *Prefix) {
	c.tick++
	s.used = c.tick
	if s.kept == nil {
		s.kept, s.found = p, weak.Make(p)
		c.held += p.size()
	}
	for c.held > c.max {
		var oldest *slot
		for _, other := range c.slots {
			if other.kept != nil && (oldest == nil || other.used < oldest.used) {
				oldest = other
			}
		}
		c.held -= oldest.kept.size()
		oldest.kept = nil
	}
}

// sweep forgets the keys whose prefix nobody holds any more.
func (c *cache) sweep() {
	for key, s := range c.slots {
		if s.kept == nil && s.tasks == 0 && s.found.Value() == nil {
			delete(c.slots, key)
		}
	}
}
