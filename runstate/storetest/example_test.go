package storetest_test

import (
	"testing"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/runstate/storetest"
)

// How the test of another store uses the package. open stands for the store's own way to make an empty one.
func ExampleRun() {
	var open func(t *testing.T, clock core.Clock, shards uint16) (runstate.Store, storetest.Platform)

	test := func(t *testing.T) {
		storetest.Run(t, func(t *testing.T, clock core.Clock, shards uint16) storetest.Harness {
			store, platform := open(t, clock, shards)
			return storetest.Harness{Store: store, Platform: platform}
		})
	}
	_ = test
}
