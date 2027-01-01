package main

import (
	"encoding/json"
	"os"
	"testing"
)

// TestExamplePrices: the example price file is read by the program and names the model of the example settings. Its
// figures are placeholders.
func TestExamplePrices(t *testing.T) {
	p, err := readPrices("example/prices.placeholder.json")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile("example/settings.json")
	if err != nil {
		t.Fatal(err)
	}
	var settings struct {
		Models []struct{ Provider, ID string }
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		t.Fatal(err)
	}
	if len(settings.Models) != 1 {
		t.Fatalf("the example settings name %d models", len(settings.Models))
	}
	if name := settings.Models[0].Provider + "/" + settings.Models[0].ID; p.cost([]tokens{{Model: name, Input: 1, CachedInput: 1, CacheWrite: 1, Output: 1}}) == nil {
		t.Errorf("the example prices give no cost for %s", name)
	}
}
