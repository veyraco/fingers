package mem_test

import (
	"context"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/runstate/mem"
	"github.com/veyraco/fingers/runstate/storetest"
)

func proofRun(t *testing.T, breaks func(*storetest.Harness)) {
	storetest.Run(t, func(t *testing.T, clock core.Clock, shards uint16) storetest.Harness {
		db := mem.New(clock, shards)
		h := storetest.Harness{Store: db.Connect(host{Runtime: core.NewRuntime()}), Platform: db}
		breaks(&h)
		return h
	})
}

type forgets struct{ storetest.Platform }

func (forgets) KeepRequest(core.OrgID, core.OrderID, string) error { return nil }

func TestProofAStoreThatForgetsARequest(t *testing.T) {
	proofRun(t, func(h *storetest.Harness) { h.Platform = forgets{h.Platform} })
}

type charges struct{ runstate.Store }

func (s charges) CrashInterval(ctx context.Context, f core.Fence, in runstate.CrashInput) error {
	_, _ = s.Store.BeginRun(ctx, f, in.Org, in.Run)
	return s.Store.CrashInterval(ctx, f, in)
}

func (s charges) PauseInterval(ctx context.Context, f core.Fence, org core.OrgID, run core.RunID, at time.Time) error {
	_, _ = s.Store.BeginRun(ctx, f, org, run)
	return s.Store.PauseInterval(ctx, f, org, run, at)
}

func TestProofAStoreThatChargesBeforeTheBegin(t *testing.T) {
	proofRun(t, func(h *storetest.Harness) { h.Store = charges{h.Store} })
}

type keepsTries struct{ runstate.Store }

func (keepsTries) ReturnTry(context.Context, core.Fence, core.OrgID, core.RunID) error { return nil }

func TestProofAStoreThatKeepsATry(t *testing.T) {
	proofRun(t, func(h *storetest.Harness) { h.Store = keepsTries{h.Store} })
}
