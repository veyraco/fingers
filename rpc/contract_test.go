package rpc

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"sync"
	"testing"

	"github.com/veyraco/fingers/toolcall/schema"
)

// The frozen code holds the contract of the protocol as JSON Schemas, in a file of TypeScript. The tests that need them
// are skipped once the frozen code has left the repository.
const contractFile = "../legacy/ts/packages/coding-agent/src/modes/rpc/managed/contract-schemas.ts"

var contractLiteral = regexp.MustCompile(`(?s)export const (\w+)Schema: JsonSchema = (\{.*?\n\});`)

// contract holds the schemas by the kind of record: command, response and event. It is nil when there is no file.
var contract = sync.OnceValues(func() (map[string]*schema.Schema, error) {
	text, err := os.ReadFile(contractFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	literals := map[string]string{}
	for _, m := range contractLiteral.FindAllSubmatch(text, -1) {
		literals[string(m[1])] = string(m[2])
	}
	schemas := map[string]*schema.Schema{}
	for _, kind := range []string{"command", "response", "event"} {
		if literals[kind] == "" || literals["common"] == "" {
			return nil, errors.New("the contract has another form: no " + kind)
		}
		all := `{"$defs":{"this":` + literals[kind] + `,"common":` + literals["common"] + `},"$ref":"#/$defs/this"}`
		if schemas[kind], err = schema.Compile([]byte(all)); err != nil {
			return nil, err
		}
	}
	return schemas, nil
})

// fitsContract returns why a record does not fit the contract, or nothing. known is false without the contract.
func fitsContract(t *testing.T, kind, record string) (problems []schema.Error, known bool) {
	t.Helper()
	schemas, err := contract()
	if err != nil {
		t.Fatal(err)
	}
	if schemas == nil {
		return nil, false
	}
	v, err := schema.Parse([]byte(record))
	if err != nil {
		t.Fatal(err)
	}
	problems, err = schemas[kind].Validate(v)
	if err != nil {
		t.Fatal(err)
	}
	return problems, true
}

// checkRecords holds every record that Serve wrote against the contract.
func checkRecords(t *testing.T, records []object) {
	t.Helper()
	for _, record := range records {
		kind := "event"
		if record["type"] == "response" {
			kind = "response"
		}
		if problems, _ := fitsContract(t, kind, toJSON(t, record)); len(problems) > 0 {
			t.Errorf("a record breaks the contract: %v\n%s", problems[:min(3, len(problems))], toJSON(t, record))
		}
	}
}

// A protocol with a command that the contract does not have, or without one that it has, is another protocol.
func TestCommandsAreThoseOfTheContract(t *testing.T) {
	text, err := os.ReadFile(contractFile)
	if errors.Is(err, fs.ErrNotExist) {
		t.Skip("the frozen code has left the repository")
	} else if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, m := range contractLiteral.FindAllSubmatch(text, -1) {
		if string(m[1]) != "command" {
			continue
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
		if err := json.Unmarshal(m[2], &command); err != nil {
			t.Fatal(err)
		}
		for _, rule := range command.AllOf {
			kind := rule.If.Properties.Type
			if kind.Const != "" {
				names = append(names, kind.Const)
			}
			names = append(names, kind.Enum...)
		}
	}
	slices.Sort(names)
	want := slices.Sorted(slices.Values(append(slices.Clone(commandNames), answerNames...)))
	if !slices.Equal(names, want) {
		t.Errorf("the contract has the commands\n%v\nthis package has\n%v", names, want)
	}
}
