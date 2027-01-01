package journal

import (
	"errors"
	"fmt"
)

// ErrSealed is wrapped when a sealed body does not open: another organization, run,
// position or kind, another key, a key version that does not exist, or a changed byte (FG52).
var ErrSealed = errors.New("journal: sealed body does not open")

// ErrTooLarge is wrapped when a body is larger than one entry may be (FG34). Nothing is
// split: the caller stores the content as an object and writes its reference.
var ErrTooLarge = errors.New("journal: body is too large for one entry")

// ErrBody is wrapped when a plain body is not the message of its entry kind.
var ErrBody = errors.New("journal: body is not the message of its kind")

// errReserved refuses an entry of a reserved kind. It wraps ErrBody, which every reader takes as a journal that does not get better
// by reading it again.
var errReserved = fmt.Errorf("%w: entry kinds 7 and 12 are reserved, they belonged to the loop of a vendor's SDK: "+
	"a journal that holds one is not read", ErrBody)

// ErrChain is wrapped when the entries of a journal do not form one chain: they come out of
// order, one is missing, or a holder's part does not begin with an open entry (FG27).
var ErrChain = errors.New("journal: entries do not form one chain")

// ErrTaken is wrapped when a position or a signal id already holds something else. Each is
// written once.
var ErrTaken = errors.New("journal: already written with another content")

// ErrEmpty is returned when there is no accepted entry to pack.
var ErrEmpty = errors.New("journal: no accepted entry")

// ErrRecord is wrapped when the input of Unpack is not a complete runrecord.v1 of the run
// (FP6).
var ErrRecord = errors.New("journal: not a complete run record")
