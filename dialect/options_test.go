package dialect_test

import (
	"encoding/json"
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/anthropic"
	"github.com/veyraco/fingers/dialect/openaichat"
)

// plainFamily has the methods that dialect/v0.2.0 asks of a family and no other.
type plainFamily struct{}

func (plainFamily) Name() string { return "plain" }
func (plainFamily) EncodePrefix(dialect.StableParts, []dialect.ToolDef, dialect.ModelRecord) (dialect.Prefix, error) {
	return dialect.Prefix{}, nil
}
func (plainFamily) EncodePiece(dialect.Block) ([]byte, error)                      { return nil, nil }
func (plainFamily) Assemble(dialect.Prefix, [][]byte) dialect.Content              { return dialect.Content{} }
func (plainFamily) Frame(dialect.CallOptions, []byte, dialect.Content) net.Buffers { return nil }
func (plainFamily) NewReader(dialect.ModelRecord) dialect.StreamReader             { return nil }

// A family that another module wrote for dialect/v0.2.0 is still one.
var _ dialect.Family = plainFamily{}

// TestOptionsCanStillBeCompared: these types were comparable in dialect/v0.2.0, and a program that uses == on them must
// still compile. The compiler checks it.
func TestOptionsCanStillBeCompared(t *testing.T) {
	if !isZero(dialect.StepOptions{}) || !isZero(dialect.CallOptions{}) || !isZero(dialect.ModelRecord{}) {
		t.Error("a zero value differs from itself")
	}
}

func isZero[T comparable](v T) bool {
	var zero T
	return v == zero
}

func stops(s ...string) *dialect.StopSequences { return (*dialect.StopSequences)(&s) }

func schema(s string) *dialect.OutputSchema { return &dialect.OutputSchema{Schema: json.RawMessage(s)} }

// TestNoOptionIsDroppedInSilence: a request that asks for what the family or the model lacks is refused, with the error
// that the family has for a request it cannot write.
func TestNoOptionIsDroppedInSilence(t *testing.T) {
	const object = `{"type":"object"}`
	most := strings.Repeat("s", dialect.MaxStopBytes)
	largest := `{"title":"` + strings.Repeat("d", dialect.MaxOutputSchemaBytes-len(`{"title":""}`)) + `"}`
	takesSchema := dialect.Switches{OutputSchema: true}
	for name, c := range map[string]struct {
		stop     *dialect.StopSequences
		schema   *dialect.OutputSchema
		switches dialect.Switches
		ok       bool
	}{
		"nothing asked":                     {ok: true},
		"nothing asked of a bare model":     {switches: dialect.Switches{NoStop: true}, ok: true},
		"stop sequences":                    {stop: stops("END", "\n"), ok: true},
		"an empty list":                     {stop: stops(), switches: dialect.Switches{NoStop: true}, ok: true},
		"a model without stop sequences":    {stop: stops("END"), switches: dialect.Switches{NoStop: true}},
		"a schema":                          {schema: schema(object), switches: takesSchema, ok: true},
		"a provider without schemas":        {schema: schema(object)},
		"both":                              {stop: stops("END"), schema: schema(object), switches: takesSchema, ok: true},
		"the most stop sequences":           {stop: stops(most, most, most, most), ok: true},
		"one stop sequence too many":        {stop: stops("a", "b", "c", "d", "e")},
		"a stop sequence one byte too long": {stop: stops(most + "s")},
		"an empty stop sequence":            {stop: stops("END", "")},
		"a stop sequence that is not UTF-8": {stop: stops("secret\xff")},
		"the largest schema":                {schema: schema(largest), switches: takesSchema, ok: true},
		"spaces between the parts are free": {schema: schema(strings.Repeat(" ", 99) + largest + "\n"), switches: takesSchema, ok: true},
		"a schema one byte too large":       {schema: schema(largest[:len(largest)-2] + `d"}`), switches: takesSchema},
		"a schema of no bytes":              {schema: schema(""), switches: takesSchema},
		"a schema that is no object":        {schema: schema("true"), switches: takesSchema},
		"a schema that is no JSON":          {schema: schema(`{"secret":`), switches: takesSchema},
		"a schema with more behind it":      {schema: schema(object + `,"model":"secret"`), switches: takesSchema},
		"a schema with a byte beyond UTF-8": {schema: schema("{\"title\":\"\xff\"}"), switches: takesSchema},
	} {
		o := dialect.CallOptions{Switches: c.switches, StepOptions: dialect.StepOptions{Stop: c.stop, OutputSchema: c.schema}}
		for _, f := range []struct {
			family  dialect.Family
			refusal error
		}{{openaichat.Family{}, openaichat.ErrRequest}, {anthropic.Family{}, anthropic.ErrRequest}} {
			err := dialect.CheckOptions(f.family, o)
			switch {
			case c.ok && err != nil:
				t.Errorf("%s: %s refuses: %v", name, f.family.Name(), err)
			case !c.ok && !errors.Is(err, f.refusal):
				t.Errorf("%s: %s says %v, want an ErrRequest", name, f.family.Name(), err)
			case err != nil && strings.Contains(err.Error(), "secret"):
				t.Errorf("%s: the error repeats the option: %v", name, err)
			}
		}
		asks := c.stop != nil && len(*c.stop) > 0 || c.schema != nil
		if err := dialect.CheckOptions(plainFamily{}, o); (err != nil) != asks {
			t.Errorf("%s: a family without these options says %v", name, err)
		}
	}
}
