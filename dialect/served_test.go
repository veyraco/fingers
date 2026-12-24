package dialect_test

import (
	"testing"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/anthropic"
	"github.com/veyraco/fingers/dialect/openaichat"
)

// silentReader has the methods that dialect/v0.3.0 asks of a reader and no other.
type silentReader struct{}

func (silentReader) Feed([]byte, func(dialect.Event)) error { return nil }
func (silentReader) Complete() bool                         { return false }

// tellingReader is a reader of another module that also says who serves.
type tellingReader struct{ silentReader }

func (tellingReader) Served() dialect.Served {
	return dialect.Served{Model: "m", Tier: dialect.TierBatch}
}

func TestServedBy(t *testing.T) {
	if got := dialect.ServedBy(tellingReader{}); got != (dialect.Served{Model: "m", Tier: dialect.TierBatch}) {
		t.Errorf("a reader that says it: %+v", got)
	}
	if got := dialect.ServedBy(silentReader{}); got != (dialect.Served{}) {
		t.Errorf("a reader that cannot say: %+v", got)
	}
	if got := dialect.ServedBy(nil); got != (dialect.Served{}) {
		t.Errorf("no reader: %+v", got)
	}
}

// Both families of this module read who serves.
func TestTheReadersOfTheFamiliesSayWhoServes(t *testing.T) {
	for _, family := range []dialect.Family{openaichat.Family{}, anthropic.Family{}} {
		if _, ok := family.NewReader(dialect.ModelRecord{}).(dialect.ServedReader); !ok {
			t.Errorf("the reader of %s is no ServedReader", family.Name())
		}
	}
}
