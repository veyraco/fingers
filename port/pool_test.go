package port

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
)

// The record of a pool comes back from a manifest as it went in, with every switch that exists.
func TestManifestKeepsThePoolRecord(t *testing.T) {
	record := PoolRecord{Pool: "pool-b", Family: "openai_chat", Window: 200_000, MaxOutput: 8_000, ImagesIn: true}
	switches := reflect.ValueOf(&record.Switches).Elem()
	for i := range switches.NumField() {
		switch f := switches.Field(i); f.Kind() {
		case reflect.Bool:
			f.SetBool(true)
		case reflect.String:
			f.SetString(switches.Type().Field(i).Name)
		default:
			t.Fatalf("a switch of the kind %s", f.Kind())
		}
	}
	doc := Manifest{Format: 1, Pools: []ManifestPool{{Model: ConnectionRef{Connection: ConnectionID{15: 1}, Model: "m"}, Pool: record}}}
	text, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	var back Manifest
	if err := json.Unmarshal(text, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back.Pools, doc.Pools) {
		t.Errorf("got %+v, want %+v from %s", back.Pools, doc.Pools, text)
	}
}

// The switch for a route without effort is stored under its name of the step wire and comes back from it.
func TestTheStoredNameOfNoEffort(t *testing.T) {
	record := PoolRecord{}
	record.Switches.NoEffort = true
	text, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(text, []byte(`"no_effort":true`)) {
		t.Errorf("the switch is not stored as no_effort: %s", text)
	}
	var back PoolRecord
	if err := json.Unmarshal(text, &back); err != nil {
		t.Fatal(err)
	}
	if !back.Switches.NoEffort {
		t.Errorf("the switch is lost on the way back: %s", text)
	}
}
