package main

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
)

// runHistory is how many days everything stays that a run has stored. It is a guess: a platform takes the number of its plan.
const runHistory = 30

// datedObjects stands in front of the object store and chooses for each object how many days it stays. port.Objects.Put names no
// days, so they come from the place of the object: all that lies below org/<organization>/runs/<run>/ gets the same. The record
// of a run and the entries that could not be read (lifecycle.RecordKey, lifecycle.UnreadableKey) then go together.
//
// The store behind it is in memory and ends with the program, so the days are only noted. A store that lasts would get them with
// the object.
type datedObjects struct {
	port.Objects

	mu   sync.Mutex
	days map[string]int // by key, which has the organization in it
}

func newDatedObjects(store port.Objects) *datedObjects {
	return &datedObjects{Objects: store, days: map[string]int{}}
}

// Put implements port.Objects. It refuses an object at a place without a rule: nobody would ever delete it.
func (o *datedObjects) Put(ctx context.Context, org core.OrgID, key string, r io.Reader) error {
	days, ok := historyOf(org, key)
	if !ok {
		return fmt.Errorf("no rule says how long the object %q stays", key)
	}
	if err := o.Objects.Put(ctx, org, key, r); err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.days[key] = days
	return nil
}

// daysOf returns the days of a stored object, and 0 when there is none.
func (o *datedObjects) daysOf(key string) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.days[key]
}

// historyOf returns the days for a place, and false when it is not below a run of the organization.
func historyOf(org core.OrgID, key string) (int, bool) {
	rest, ok := strings.CutPrefix(key, fmt.Sprintf("org/%s/runs/", org))
	run, name, below := strings.Cut(rest, "/")
	if !ok || !below || run == "" || name == "" {
		return 0, false
	}
	if strings.HasPrefix(name, "unreadable") {
		return runHistory * 3, true
	}
	return runHistory, true
}
