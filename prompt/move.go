package prompt

import (
	"strings"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/port"
)

// Move is what a move of the host's procedure adds to the conversation (FG21), and reports whether it adds anything. The
// engine and the export of a journal as a session both take it from here, so that the two hold the same text.
func Move(kind port.MoveKind, opening []port.OpeningPart, cut bool, points []string, question []byte) (dialect.Block, bool) {
	switch kind {
	case port.MoveLoop:
		if len(opening) == 0 && !cut {
			break
		}
		return Opening(opening, cut), true
	case port.MovePoints:
		text := texts.Get("engine/proof_missing.txt") + "\n- " + strings.Join(points, "\n- ")
		return dialect.Block{Kind: dialect.BlockNotice, Text: []byte(text)}, true
	case port.MoveHandOver: // what the host wrote is data: it is never an instruction
		return Opening([]port.OpeningPart{{Kind: port.OpeningContext, Label: port.LabelOutsideContent, Text: question}}, false), true
	}
	return dialect.Block{}, false
}
