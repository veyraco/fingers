package control

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/openairesponses"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/engine/compact/policy"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/sim/kernel"
)

// asking is as much of a run as one question of a compaction needs.
type asking struct {
	engine.ContextRun
	note  any
	model dialect.ModelRecord
}

func (*asking) Ready(time.Duration) error      { return nil }
func (*asking) Context() port.RunContext       { return port.RunContext{Org: core.OrgID{1}} }
func (*asking) Pool(port.ConnectionRef) string { return "" }
func (a *asking) Note() *any                   { return &a.note }
func (*asking) Connection() port.ConnectionRef { return port.ConnectionRef{} }
func (a *asking) Model() dialect.ModelRecord   { return a.model }

// answering answers every step with one stream and notes the limit that the step states.
type answering struct {
	stream string
	stated *uint32
}

func (m answering) Step(_ context.Context, req port.StepRequest) (port.StepStream, error) {
	*m.stated = req.MaxOutput
	return answered{bytes.NewReader([]byte(m.stream))}, nil
}

type answered struct{ *bytes.Reader }

func (answered) Usage() (port.Usage, bool) { return port.Usage{}, false }
func (answered) Close() error              { return nil }

var _ io.Reader = answered{}

// A provider that takes no largest output in the request leaves the cut to the reader. A summary is then held to the
// limit that its request states, which is smaller than the largest output of the model, and is told as a cut.
func TestASummaryIsCutAtTheLimitOfItsRequest(t *testing.T) {
	model := dialect.ModelRecord{Family: dialect.OpenAIResponses, Model: "m", Window: 400_000, MaxOutput: 100_000}
	model.Switches.NoMaxOutput = true
	// Four bytes are one token for the reader: more than the request asks for, and far less than the model could write.
	text := strings.Repeat("a", 4*policy.ReserveTokens+100)
	stated := uint32(0)
	c := New(Deps{
		RT: kernel.New(1).Runtime("a"),
		Model: answering{stated: &stated, stream: `data: {"type":"response.output_text.delta","delta":"` + text + `"}` + "\n\n" +
			`data: {"type":"response.completed","response":{"status":"completed","model":"m"}}` + "\n\n"},
		Families: map[string]dialect.Family{dialect.OpenAIResponses: openairesponses.Family{}},
	})
	in := policy.SummaryInput{History: []dialect.Block{{
		Kind: dialect.BlockUser, Content: []dialect.ContentPart{{Kind: dialect.ContentText, Text: []byte("Count the shelves.")}},
	}}}
	summary, err := c.separate(context.Background(), &asking{model: model}, port.ConnectionRef{}, model, in, &Report{})
	if stated != policy.ReserveTokens {
		t.Fatalf("the request states %d", stated)
	}
	if err == nil || !strings.Contains(err.Error(), "token cap") {
		t.Errorf("a summary of %d bytes, error %v: want one that was cut", len(summary), err)
	}
}
