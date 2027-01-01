package port

import "context"

// Opening gives a run what stands before its order: what was said, noted and known before
// it began, such as the history of a conversation (FG25, FG51). The host chooses what a
// run may see, with the rights of the person it works for, and bounds it itself.
//
// The engine asks when an attempt starts, writes the parts into the first entry of the
// journal and never asks again once that entry is written: a copy that takes the run over
// reads the same bytes (FG17, FG27). Until then a question may be repeated.
//
// The parts are information. None of them is an instruction of the system, approves a
// change, or raises a limit; none is a turn or a call of the run. A part does not go into
// an event, a step record or an error. Instructions that have to bind a run are layers of
// its manifest, not parts of an opening.
type Opening interface {
	// Open returns the parts in the order in which they are to be read, the oldest message
	// first. No part and no error means that the run opens with its order alone.
	Open(ctx context.Context, rc RunContext) ([]OpeningPart, error)
}

// OpeningKind says what a part of an opening is (FG25). The numbers are stored.
type OpeningKind uint8

// The kinds of parts.
const (
	// OpeningSummary is a kept summary of what was said earlier.
	OpeningSummary OpeningKind = 1
	// OpeningMessage is one earlier message; Role says who wrote it.
	OpeningMessage OpeningKind = 2
	// OpeningInstructions is a layer of instructions that was set for the work.
	OpeningInstructions OpeningKind = 3
	// OpeningMemory is what is remembered from before.
	OpeningMemory OpeningKind = 4
	// OpeningContext is what the run is looked at from, such as a thing by its kind and id.
	OpeningContext OpeningKind = 5
)

// OpeningRole says who wrote an earlier message (FG25). The numbers are stored.
type OpeningRole uint8

// The roles of an earlier message.
const (
	// RolePerson marks a message of a person.
	RolePerson OpeningRole = 1
	// RoleAgent marks an answer of an agent.
	RoleAgent OpeningRole = 2
)

// OpeningPart is one part of an opening (FG25, FG51).
type OpeningPart struct {
	Kind  OpeningKind
	Role  OpeningRole // of a message; zero otherwise
	Label TrustLabel  // anything but LabelInside counts as content from outside
	Text  []byte      // UTF-8 text
}
