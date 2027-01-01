// Package journal is the append-only record of a run (FG27, FG36). The journal, not
// the memory of a process, is the truth a run is resumed from: two writes per turn,
// one after the model's answer and before any tool that changes something, one after
// the tool results.
//
// This file is the contract of the package: its types and the interfaces a store, a
// signal table and a sealer implement. It changes only through a proposal in
// docs/notes/. The rest of the package lives in files of its own, with exactly these
// signatures:
//
//	// Fold applies the epoch rule.
//	func Fold(yield func(func(Entry) error) error) (accepted []Entry, last Pos, err error)
//	// Pack writes the accepted entries of a run as one record, runrecord.v1.
//	func Pack(ctx context.Context, st Store, s Sealer, ref Ref, w io.Writer) error
//	// Unpack is the reverse of Pack: it gives back every accepted entry (FP6).
//	func Unpack(ctx context.Context, s Sealer, ref Ref, r io.Reader, yield func(Entry) error) error
//
// The in-memory store is journal/mem. A platform brings its own durable store.
//
// Sources: decisions FG27, FG29, FG34, FG36 and FG52; FP5 and FP6; boards 125 and 126.
package journal

import (
	"context"
	"time"

	"github.com/veyraco/fingers/core"
)

// Ref names the journal of one run: one partition of the store (FG27, FG36).
type Ref struct {
	Org core.OrgID
	Run core.RunID
}

// Pos is the position of an entry: the epoch of the shard when the entry was written,
// and the entry's number within the run (FG27, FG29). The number rises by one per
// entry across epochs.
//
// The epoch rule: the first entry of a new holder is an open entry that names the last
// position it accepted. A reader ignores the entries of older epochs beyond that
// position: they come from a copy that had lost the shard and did not know it yet.
type Pos struct {
	Epoch  core.Epoch
	Number core.Number
}

// Kind is the kind of a journal entry (FG27).
type Kind uint8

// The kinds of journal entries. The body of each is the Protobuf message of the same
// name in proto/veyra/fingers/journal/v1/journal.proto.
const (
	// KindOpen starts a holder's part of the journal: copy, reason, last accepted
	// position, attempt, manifest hash; on a start also the start context.
	KindOpen Kind = 1
	// KindAnswer is the model's answer of one turn in neutral blocks, with the keys
	// and digests of its tool calls. It is written before any changing tool runs.
	KindAnswer Kind = 2
	// KindResults is the tool results of one turn.
	KindResults Kind = 3
	// KindSteer records stop and steer messages the holder applied (S-072).
	KindSteer Kind = 4
	// KindCompacted records a compaction: the summary and the facts added by code (FG26).
	KindCompacted Kind = 5
	// KindFlags records "private data was read" and the host list (FG51, W10).
	KindFlags Kind = 6
	// KindPark records that the run parked: reason, due time, checkpoint, interval segment.
	KindPark Kind = 8
	// KindClose ends the journal: outcome, evidence reference, totals, and what the rows of the run and its order get.
	KindClose Kind = 9
	// KindSession is one batch of session entries kept byte for byte: what a session file
	// holds that no other kind says, such as a label, a name, a change of model or an edit
	// of an earlier entry. A run started from a job order has none.
	KindSession Kind = 10
	// KindScriptCalls has the tool calls that code in the sandbox made while a call of the model ran, and their results
	// (TL18). The model saw none of them, so they are no part of the conversation.
	KindScriptCalls Kind = 11
	// KindMove is one move of the host's procedure, written before it is carried out.
	KindMove Kind = 13
	// KindWithdrawn is what an answer that had begun and was thrown away used. It is also written for a step that ended
	// in silence before any answer had begun, then with no tokens; its silent field tells a silence from a break. It
	// holds no text and no call: the model never sees it, and it is no turn. Only the totals, the report of the run and
	// the count of silences read it.
	KindWithdrawn Kind = 14
	// The numbers 7 and 12 are reserved for ever and no kind takes them: they were the session entries and the start of
	// the loop of a vendor's SDK. A journal that holds an entry of either is refused when it is read (FG8, FG27).
)

// MaxEntryBytes is the largest sealed body of one entry (FG34). A larger tool result becomes an object and the entry carries its reference (FG34).
const MaxEntryBytes = 1 << 20

// Entry is one journal entry (FG27, FG52). Body is sealed: compressed, then encrypted
// under the organization's data key with the position and kind as additional data.
type Entry struct {
	Pos  Pos
	Kind Kind
	At   time.Time // wall clock of the writer, for display only
	Body []byte    // sealed
}

// Signal is a message for a run: a stop, a steer message or one about its size (S-072, FP5). Whoever serves the people
// who watch the run writes it; the holder of the run reads it and writes the steer entry
// that names its id when it applies the message.
type Signal struct {
	ID   [16]byte // ids of one run sort by time
	Kind uint8    // one of the Signal constants
	Body []byte   // sealed like an entry body; empty for a stop and for SignalSizeGrew
}

// The kinds of signals.
const (
	// SignalStop asks the run to stop; FG54 says how fast it acts.
	SignalStop uint8 = 1
	// SignalSteer carries a message a person sent while the job runs.
	SignalSteer uint8 = 2
	// SignalSizeGrew says that the work counts larger than the size that was approved (RC80). The call that runs ends
	// first, then the run parks with core.ParkQuote. One per run has an effect: a second one is nothing.
	SignalSizeGrew uint8 = 3
	// SignalFinishSmaller answers it: the run keeps the approved size. Its body is the bound as the model reads it
	// (for example "5 files"). The sender stores it before it gives the parked run its place again.
	SignalFinishSmaller uint8 = 4
)

// Store is the journal store: the four operations of FG36. The engine is the only
// writer. A store with copies waits for a majority of them on every read and write
// (FG27), so that a new holder sees everything an old one was told is written.
type Store interface {
	// Append writes one entry. Writing the same (Pos, Body) twice is not
	// an error, so a writer may repeat an append whose answer it did not get.
	Append(ctx context.Context, ref Ref, e Entry) error
	// Read yields the entries from position from on, ascending by epoch
	// and number, unfolded: the caller applies the epoch rule (Fold). It stops with
	// the error yield returns.
	Read(ctx context.Context, ref Ref, from Pos, yield func(Entry) error) error
	// Close notes that the journal is complete, for whoever drops packed journals later. The
	// later time of two counts, so a writer may repeat it, and nobody loses anything when the
	// run of a closed journal goes on: whoever drops it looks first (Sweeper.Ready).
	Close(ctx context.Context, ref Ref, closedAt time.Time) error
	// Drop removes the journal and the signals of the run.
	Drop(ctx context.Context, ref Ref) error
}

// Signals is the table of stop and steer messages (S-072, FP5). It needs no agreement
// between writers: the reader lists the few messages of a run and skips the ids its
// journal already names.
//
// The holder lists the messages of a run when it is woken for a signal, when
// runstate.Store names the run as one with signals not yet applied, and once at a
// takeover or resume. It does not poll.
type Signals interface {
	// Put stores one message for a run.
	Put(ctx context.Context, ref Ref, s Signal) error
	// List returns the messages of a run in the order of their ids.
	List(ctx context.Context, ref Ref) ([]Signal, error)
}

// Sealer turns a plain entry body into a sealed one and back: compress then seal;
// open then expand (FG52, RC94). The position and the kind are bound into the seal,
// so a body cannot be moved to another place in any journal.
type Sealer interface {
	// Seal compresses plain and encrypts it under the organization's current data key.
	Seal(org core.OrgID, ref Ref, pos Pos, kind Kind, plain []byte) ([]byte, error)
	// Open decrypts a sealed body under the key version it names and expands it.
	Open(org core.OrgID, ref Ref, pos Pos, kind Kind, sealed []byte) ([]byte, error)
}
