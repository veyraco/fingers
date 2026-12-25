package rpc

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"sync"
	"testing"

	"github.com/veyraco/fingers/toolcall/schema"
)

// contractFile holds the contract of the protocol: a JSON Schema for each kind of record, and what they share under
// "common". It is part of the corpus, so a test that does not find it fails.
const contractFile = "../conformance/rpc/contract.json"

// readContract returns the members of the contract as they stand in the file.
func readContract() (map[string]json.RawMessage, error) {
	text, err := os.ReadFile(contractFile)
	if err != nil {
		return nil, err
	}
	var parts map[string]json.RawMessage
	if err := json.Unmarshal(text, &parts); err != nil {
		return nil, fmt.Errorf("%s: %w", contractFile, err)
	}
	for _, name := range []string{"command", "response", "event", "common"} {
		if len(parts[name]) == 0 {
			return nil, fmt.Errorf("%s has no %q", contractFile, name)
		}
	}
	return parts, nil
}

// contract holds the schemas by the kind of record: command, response and event.
var contract = sync.OnceValues(func() (map[string]*schema.Schema, error) {
	parts, err := readContract()
	if err != nil {
		return nil, err
	}
	schemas := map[string]*schema.Schema{}
	for _, kind := range []string{"command", "response", "event"} {
		all := `{"$defs":{"this":` + string(parts[kind]) + `,"common":` + string(parts["common"]) + `},"$ref":"#/$defs/this"}`
		if schemas[kind], err = schema.Compile([]byte(all)); err != nil {
			return nil, err
		}
	}
	return schemas, nil
})

// fitsContract returns why a record does not fit the contract, or nothing.
func fitsContract(t *testing.T, kind, record string) []schema.Error {
	t.Helper()
	schemas, err := contract()
	if err != nil {
		t.Fatal(err)
	}
	v, err := schema.Parse([]byte(record))
	if err != nil {
		t.Fatal(err)
	}
	problems, err := schemas[kind].Validate(v)
	if err != nil {
		t.Fatal(err)
	}
	return problems
}

// checkRecords holds every record that Serve wrote against the contract.
func checkRecords(t *testing.T, records []object) {
	t.Helper()
	for _, record := range records {
		kind := "event"
		if record["type"] == "response" {
			kind = "response"
		}
		if problems := fitsContract(t, kind, toJSON(t, record)); len(problems) > 0 {
			t.Errorf("a record breaks the contract: %v\n%s", problems[:min(3, len(problems))], toJSON(t, record))
		}
	}
}

// A protocol with a command that the contract does not have, or without one that it has, is another protocol.
func TestCommandsAreThoseOfTheContract(t *testing.T) {
	parts, err := readContract()
	if err != nil {
		t.Fatal(err)
	}
	var command struct {
		AllOf []struct {
			If struct {
				Properties struct {
					Type struct {
						Const string
						Enum  []string
					}
				}
			}
		}
	}
	if err := json.Unmarshal(parts["command"], &command); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, rule := range command.AllOf {
		kind := rule.If.Properties.Type
		if kind.Const != "" {
			names = append(names, kind.Const)
		}
		names = append(names, kind.Enum...)
	}
	slices.Sort(names)
	want := slices.Sorted(slices.Values(append(slices.Clone(commandNames), answerNames...)))
	if !slices.Equal(names, want) {
		t.Errorf("the contract has the commands\n%v\nthis package has\n%v", names, want)
	}
}
