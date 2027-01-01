package recovery

import (
	"testing"

	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
)

// An opening that a move of the host put in front of the model may be private: the flags rebuilt from the journal say so.
func TestFlagsOfAMoveWithAnOpening(t *testing.T) {
	move := &journalv1.Move{Kind: uint32(port.MoveLoop), Opening: []*journalv1.OpeningPart{{Text: []byte("the shop")}}}
	body, err := journal.EncodeBody(journal.KindMove, move)
	if err != nil {
		t.Fatal(err)
	}
	if flags := (&held{entries: []journal.Entry{{Kind: journal.KindMove, Body: body}}}).Flags(); !flags.PrivateRead {
		t.Errorf("the flags are %+v", flags)
	}
}
