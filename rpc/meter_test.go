package rpc

import (
	"encoding/json"
	"testing"
)

// The first limit of a Meter stays. A call whose use cannot be read is a call all the same.
func TestMeter(t *testing.T) {
	m := NewMeter(Limits{CostUSD: 1, Turns: 2})
	m.Count(json.RawMessage(`"no use"`))
	if reason, _ := m.Reached(); reason != "" {
		t.Fatalf("reached %s after one call", reason)
	}
	m.Count(json.RawMessage(`{"cost":{"total":0.5}}`))
	m.Count(json.RawMessage(`{"cost":{"total":5}}`))
	m.Expire()
	if reason, numbers := m.Reached(); reason != ReasonCalls || numbers != "2 of 2" {
		t.Errorf("reached %q, %q", reason, numbers)
	}
	select {
	case <-m.Done():
	default:
		t.Error("Done is not closed")
	}
}
