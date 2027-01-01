package prompt

import (
	"bytes"
	"testing"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/openairesponses"
)

// A call keeps its namespace only in the requests of a model that takes its tools in namespaces. For any other model
// of the same family, as after a change of connection, the call is written as one that never had a namespace. The
// answer itself is not changed.
func TestANamespaceGoesOnlyToAModelThatTakesOne(t *testing.T) {
	encoded := func(on bool, namespace string) (piece []byte, answer dialect.Block) {
		model := dialect.ModelRecord{Family: dialect.OpenAIResponses, Model: "m"}
		model.Switches.ToolsAsNamespaces = on
		ps := NewPieces(&Prefix{Family: openairesponses.Family{}, model: model}, nil)
		answer = dialect.Block{
			Kind:   dialect.BlockAnswer,
			Author: dialect.Author{Family: dialect.OpenAIResponses, Model: "another"},
			Parts: []dialect.AnswerPart{{
				Kind: dialect.AnswerToolCall, CallID: "c1", Tool: "read", Namespace: namespace, Arguments: []byte(`{}`),
			}},
		}
		add(t, ps, answer, results("c1"))
		return bytes.Join(ps.log.pieces, []byte{'\n'}), answer
	}
	named := []byte(`"namespace":"fingers"`)
	if piece, _ := encoded(true, "fingers"); !bytes.Contains(piece, named) {
		t.Errorf("the switch is on and the call has lost its namespace: %s", piece)
	}
	never, _ := encoded(false, "")
	piece, answer := encoded(false, "fingers")
	if !bytes.Equal(piece, never) {
		t.Errorf("the switch is off: %s, want %s", piece, never)
	}
	if answer.Parts[0].Namespace != "fingers" {
		t.Errorf("the answer was changed: namespace %q", answer.Parts[0].Namespace)
	}
}
