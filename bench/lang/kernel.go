package main

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"runtime"
	"sync"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/openaichat"
	"github.com/veyraco/fingers/journal"
)

// sendBuffer is the size of the buffer through which a request leaves, as in an HTTP client.
const sendBuffer = 32 << 10

// kernel does the engine's own work of a turn. One kernel serves all runs of the process.
type kernel struct {
	in      *input
	family  openaichat.Family
	record  dialect.ModelRecord
	sealer  *journal.BodySealer
	buffers sync.Pool
}

func newKernel(in *input, rt core.Runtime) *kernel {
	return &kernel{
		in:      in,
		record:  record(),
		sealer:  journal.NewSealer(rt, dataKey{}),
		buffers: sync.Pool{New: func() any { return new([sendBuffer]byte) }},
	}
}

// answer is what a turn keeps of the stream.
type answer struct {
	reasoning, text, arguments []byte
	usage                      dialect.Usage
	stop                       dialect.StopReason
}

// read reads the recorded answer, event by event, as it would come from the provider.
func (k *kernel) read() (answer, error) {
	var a answer
	reader := k.family.NewReader(k.record)
	emit := func(e dialect.Event) {
		switch e.Kind {
		case dialect.EventReasoning:
			a.reasoning = append(a.reasoning, e.Text...)
		case dialect.EventTextDelta:
			a.text = append(a.text, e.Text...)
		case dialect.EventToolCallArgs:
			a.arguments = append(a.arguments, e.Text...)
		case dialect.EventUsage:
			a.usage = e.Usage
		case dialect.EventStop:
			a.stop = e.Stop
		}
	}
	for _, chunk := range k.in.events {
		if err := reader.Feed(chunk, emit); err != nil {
			return a, err
		}
	}
	if !reader.Complete() {
		return a, errors.New("the recorded answer is not complete")
	}
	return a, nil
}

// send copies a request out through a buffer. It stands for the write to the connection,
// which reads every byte of the request once.
func (k *kernel) send(c dialect.Content) {
	buffer := k.buffers.Get().(*[sendBuffer]byte)
	filled := 0
	for _, section := range c.Sections {
		for _, data := range section.Data {
			for len(data) > 0 {
				n := copy(buffer[filled:], data)
				data = data[n:]
				if filled += n; filled == sendBuffer {
					runtime.KeepAlive(buffer)
					filled = 0
				}
			}
		}
	}
	k.buffers.Put(buffer)
}

// seal seals the journal body for a position of a run.
func (k *kernel) seal(run core.RunID, number uint32) ([]byte, error) {
	ref := journal.Ref{Org: organization(), Run: run}
	pos := journal.Pos{Epoch: 3, Number: core.Number(number)}
	return k.sealer.Seal(ref.Org, ref, pos, journal.KindAnswer, k.in.body)
}

// run is one run of a job: its transcript as finished pieces, in memory of its own.
type run struct {
	id     core.RunID
	number uint32
	limit  int      // the bytes of transcript it keeps
	size   int      // the bytes it has
	pieces [][]byte // the order, then answer and results in turn
	random uint64   // the state of its waiting times
}

// newRun returns a run whose transcript has reached limit bytes.
func (k *kernel) newRun(n, limit int) *run {
	r := &run{limit: limit, random: uint64(n)*0x9E3779B97F4A7C15 | 1}
	binary.BigEndian.PutUint64(r.id[8:], uint64(n))
	r.keep(k.in.order)
	for r.size < limit {
		r.keep(k.in.answer)
		r.keep(k.in.results)
	}
	return r
}

// keep adds a copy of a piece to the transcript.
func (r *run) keep(piece []byte) {
	own := make([]byte, len(piece))
	copy(own, piece)
	r.pieces = append(r.pieces, own)
	r.size += len(own)
}

// turn does the work of one turn. The order is the engine's: the request goes out, the
// answer comes in, the entry is sealed. Then the transcript grows by the answer and its
// results, and loses its oldest turns when it is over its limit, so that every run stays
// at its size and memory changes hands as it does in the engine.
func (k *kernel) turn(r *run) error {
	k.send(k.family.Assemble(k.in.prefix, r.pieces))
	a, err := k.read()
	if err != nil {
		return err
	}
	r.number++
	sealed, err := k.seal(r.id, r.number)
	if err != nil {
		return err
	}
	runtime.KeepAlive(a)
	runtime.KeepAlive(sealed)

	r.keep(k.in.answer)
	r.keep(k.in.results)
	old := 1 // behind the order
	for r.size-len(r.pieces[old])-len(r.pieces[old+1]) >= r.limit {
		r.size -= len(r.pieces[old]) + len(r.pieces[old+1])
		old += 2
	}
	kept := append(r.pieces[:1], r.pieces[old:]...)
	clear(r.pieces[len(kept):])
	r.pieces = kept
	return nil
}

// checkCase is the name of the case that measures nothing and prints facts.
const checkCase = "check"

// facts are what both programs must agree on. The hashes are SHA-256.
type facts struct {
	Input        string `json:"input_sha256"`
	StreamEvents int    `json:"stream_events"`
	Events       int    `json:"events"` // neutral events, of both readings
	EventsHash   string `json:"events_sha256"`
	RequestBytes int    `json:"request_bytes"`
	RequestHash  string `json:"request_sha256"`
	SealedBytes  int    `json:"sealed_bytes"`
	SealedHash   string `json:"sealed_sha256"`
	// The transcript of a run after three turns.
	TranscriptBytes  int `json:"transcript_bytes"`
	TranscriptPieces int `json:"transcript_pieces"`
}

// checkCut is the size of the chunks in which the check feeds the stream a second time.
// It cuts events and escapes in the middle.
const checkCut = 61

// check works on the input once and returns the facts:
//
//   - every neutral event of the stream, read event by event and again in chunks of
//     checkCut bytes;
//   - every byte of the request of a run with 200 KB;
//   - every byte of the sealed body. The nonce is fixed here, so the seal is equal too;
//   - the size of a transcript after three turns.
func check(in *input) (facts, error) {
	f := facts{Input: in.hash, StreamEvents: len(in.events)}
	k := newKernel(in, fixedRuntime{core.NewRuntime()})

	events := sha256.New()
	emit := func(e dialect.Event) {
		f.Events++
		hashEvent(events, e)
	}
	var stream []byte
	reader := k.family.NewReader(k.record)
	for _, chunk := range in.events {
		stream = append(stream, chunk...)
		if err := reader.Feed(chunk, emit); err != nil {
			return f, err
		}
	}
	if !reader.Complete() {
		return f, errors.New("the recorded answer is not complete")
	}
	reader = k.family.NewReader(k.record)
	for len(stream) > 0 {
		n := min(checkCut, len(stream))
		if err := reader.Feed(stream[:n], emit); err != nil {
			return f, err
		}
		stream = stream[n:]
	}
	f.EventsHash = hex.EncodeToString(events.Sum(nil))

	r := k.newRun(1, operationsHistoryKB<<10)
	request := sha256.New()
	for _, section := range k.family.Assemble(in.prefix, r.pieces).Sections {
		fmt.Fprintf(request, "%s\n", section.Name)
		for _, data := range section.Data {
			f.RequestBytes += len(data)
			request.Write(data)
		}
		request.Write([]byte("\n"))
	}
	f.RequestHash = hex.EncodeToString(request.Sum(nil))

	sealed, err := k.seal(r.id, 7)
	if err != nil {
		return f, err
	}
	sum := sha256.Sum256(sealed)
	f.SealedBytes, f.SealedHash = len(sealed), hex.EncodeToString(sum[:])

	for range 3 {
		if err := k.turn(r); err != nil {
			return f, err
		}
	}
	f.TranscriptBytes, f.TranscriptPieces = r.size, len(r.pieces)
	return f, nil
}

// hashEvent writes one event into h: its kind, the number of the call, the four texts
// with their lengths, the six counts, the reason to stop. Numbers are little-endian. The
// twin writes the same.
func hashEvent(h hash.Hash, e dialect.Event) {
	b := []byte{byte(e.Kind)}
	b = binary.LittleEndian.AppendUint32(b, uint32(e.Index))
	for _, text := range [...][]byte{e.Text, e.Opaque, e.CallID, e.Tool} {
		b = binary.LittleEndian.AppendUint32(b, uint32(len(text)))
		b = append(b, text...)
	}
	u := e.Usage
	for _, n := range [...]uint64{u.Input, u.CachedInput, u.CacheWrite, u.Output, u.CacheWriteLong, u.Reasoning} {
		b = binary.LittleEndian.AppendUint64(b, n)
	}
	h.Write(append(b, byte(e.Stop)))
}

// organization returns the one organization of the benchmark.
func organization() core.OrgID { return core.OrgID{1, 2, 3, 4, 5, 6, 7, 8} }

// dataKey is a key ring with one invented key.
type dataKey struct{}

const keyVersion = 1

func (dataKey) DataKey(ctx context.Context, org core.OrgID) (uint32, []byte, error) {
	key, err := dataKey{}.DataKeyVersion(ctx, org, keyVersion)
	return keyVersion, key, err
}

func (dataKey) DataKeyVersion(context.Context, core.OrgID, uint32) ([]byte, error) {
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	return key, nil
}

// fixedRuntime gives random bytes that are not random: the byte 7, for ever. Only the
// check uses it, which seals one body.
type fixedRuntime struct{ core.Runtime }

func (fixedRuntime) Entropy() io.Reader { return sevens{} }

type sevens struct{}

func (sevens) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 7
	}
	return len(p), nil
}
