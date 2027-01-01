package journal

import (
	"fmt"
	"strconv"

	"google.golang.org/protobuf/proto"

	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
)

// reserved reports whether the number is one that no kind takes (api.go). Such an entry has no body: none is written and
// none is read.
func reserved(kind Kind) bool { return kind == 7 || kind == 12 }

// String returns the name of the kind, as journal.md lists it.
func (k Kind) String() string {
	switch k {
	case KindOpen:
		return "open"
	case KindAnswer:
		return "answer"
	case KindResults:
		return "results"
	case KindSteer:
		return "steer"
	case KindCompacted:
		return "compacted"
	case KindMove:
		return "move"
	case KindWithdrawn:
		return "withdrawn"
	case KindFlags:
		return "flags"
	case KindPark:
		return "park"
	case KindClose:
		return "close"
	case KindSession:
		return "session"
	case KindScriptCalls:
		return "script_calls"
	}
	return "kind " + strconv.Itoa(int(k))
}

// newBody returns an empty message of the kind, or nil for a kind this version does not know.
func newBody(kind Kind) proto.Message {
	switch kind {
	case KindOpen:
		return new(journalv1.Open)
	case KindAnswer:
		return new(journalv1.Answer)
	case KindResults:
		return new(journalv1.Results)
	case KindSteer:
		return new(journalv1.Steer)
	case KindCompacted:
		return new(journalv1.Compacted)
	case KindMove:
		return new(journalv1.Move)
	case KindWithdrawn:
		return new(journalv1.Withdrawn)
	case KindFlags:
		return new(journalv1.Flags)
	case KindPark:
		return new(journalv1.Park)
	case KindClose:
		return new(journalv1.Close)
	case KindSession:
		return new(journalv1.SessionEntries)
	case KindScriptCalls:
		return new(journalv1.ScriptCalls)
	}
	return nil
}

// EncodeBody returns the plain body of an entry: body as Protobuf, the same bytes for the
// same message. It refuses a message that does not belong to the kind.
func EncodeBody(kind Kind, body proto.Message) ([]byte, error) {
	if reserved(kind) {
		return nil, errReserved
	}
	want := newBody(kind)
	if want == nil {
		return nil, fmt.Errorf("%w: %s", ErrBody, kind)
	}
	if body == nil || body.ProtoReflect().Descriptor() != want.ProtoReflect().Descriptor() {
		return nil, fmt.Errorf("%w: %s does not hold a %T", ErrBody, kind, body)
	}
	return marshal(body)
}

// DecodeBody reads a plain body as the message of its kind. Fields that a newer version
// added are kept as unknown fields.
func DecodeBody(kind Kind, plain []byte) (proto.Message, error) {
	if reserved(kind) {
		return nil, errReserved
	}
	body := newBody(kind)
	if body == nil {
		return nil, fmt.Errorf("%w: %s", ErrBody, kind)
	}
	if err := proto.Unmarshal(plain, body); err != nil {
		// The error of the parser names no content, only what is malformed.
		return nil, fmt.Errorf("%w: %s: %w", ErrBody, kind, err)
	}
	return body, nil
}

func marshal(body proto.Message) ([]byte, error) {
	return proto.MarshalOptions{Deterministic: true}.Marshal(body)
}
