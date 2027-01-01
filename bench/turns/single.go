package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"runtime"
	"time"

	"github.com/veyraco/fingers/bench/internal/kit"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/prompt"
)

// long plays one run of many turns, with results that differ from each other, and measures how it is packed and what its
// request holds in memory.
func (o options) long(text *kit.Text) (any, error) {
	turns := o.longTurns
	streams, err := kit.Streams(o.family, text, o.answerBytes, calls(turns-1))
	if err != nil {
		return nil, err
	}
	ended := make(chan journal.Ref, 1)
	c, err := kit.NewCopy(kit.Setup{
		Family: o.family, Tools: kit.Tools(text), Turns: turns + 1, Keep: true, Server: o.server, Record: kit.NeverCompact,
		Answer: func(run *kit.Run, _ port.StepRequest) kit.Answer {
			return kit.Answer{Data: streams[min(run.Steps, turns-1)], Usage: port.Usage{Input: 1000, Output: 100}}
		},
		Result: func(run *kit.Run, _ port.ToolPlan) port.ToolResult {
			return port.ToolResult{Body: text.Cut(run.Steps, o.resultBytes)}
		},
		OnEnd: func(run *kit.Run) { ended <- run.Ref },
	})
	if err != nil {
		return nil, err
	}
	began := time.Now()
	if err := c.Place(0, nil); err != nil {
		return nil, err
	}
	if err := c.Settle(time.Minute); err != nil {
		return nil, err
	}
	took, ref, ctx := time.Since(began), <-ended, context.Background()

	entries, sealed, largest := 0, 0, 0
	err = c.Journal.Read(ctx, ref, journal.Pos{}, func(e journal.Entry) error {
		entries, sealed, largest = entries+1, sealed+len(e.Body), max(largest, len(e.Body))
		return nil
	})
	if err != nil {
		return nil, err
	}
	const packs = 20
	var record bytes.Buffer
	var times []time.Duration
	for range packs {
		record.Reset()
		at := time.Now()
		if err := journal.Pack(ctx, c.Journal, c.Sealer, ref, &record); err != nil {
			return nil, err
		}
		times = append(times, time.Since(at))
	}
	request, err := o.pieces200(c, text)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"turns": c.Engine.Stats().Turns, "run_ms": kit.Millis(took),
		"journal": map[string]any{"entries": entries, "sealed_bytes": sealed, "largest_entry_bytes": largest},
		"pack":    map[string]any{"record_bytes": record.Len(), "time": kit.Times(times)}, "request": request,
	}, errors.Join(problems(c), c.Close())
}

// blocks returns what one turn adds to a conversation, in fresh memory as the engine has it.
func (o options) blocks(text *kit.Text, call kit.Call, turn int) (answer, results dialect.Block) {
	id := fmt.Sprintf("call_%d", turn+1)
	answer = dialect.Block{Kind: dialect.BlockAnswer, Parts: []dialect.AnswerPart{
		{Kind: dialect.AnswerText, Text: text.Cut(turn*100, o.answerBytes)},
		{Kind: dialect.AnswerToolCall, CallID: id, Tool: call.Tool, Arguments: []byte(call.Arguments)},
	}}
	results = dialect.Block{Kind: dialect.BlockResults, Results: []dialect.CallResult{
		{CallID: id, Tool: call.Tool, Body: text.Cut(turn+1, o.resultBytes)},
	}}
	return answer, results
}

// pieces200 builds the request of a long run again and again, and measures what one of them keeps in memory and how long the
// last turn takes to be added.
func (o options) pieces200(c *kit.Copy, text *kit.Text) (any, error) {
	prefix, err := o.prefix(c)
	if err != nil {
		return nil, err
	}
	const copies = 20
	list := calls(o.longTurns)
	kept := make([]*prompt.Pieces, copies)
	var last []time.Duration
	before := kit.MemoryNow()
	for i := range kept {
		kept[i] = prompt.NewPieces(prefix, nil)
		if err := kept[i].Add(dialect.Block{Kind: dialect.BlockOrder, Text: text.Cut(i, 200)}); err != nil {
			return nil, err
		}
		for turn, call := range list {
			answer, results := o.blocks(text, call, turn)
			at := time.Now()
			if err := errors.Join(kept[i].Add(answer), kept[i].Add(results)); err != nil {
				return nil, err
			}
			if turn == len(list)-1 {
				last = append(last, time.Since(at))
			}
		}
	}
	live := kit.MemoryNow().Live - before.Live
	encoded := kept[0].Bytes()
	runtime.KeepAlive(kept)
	return map[string]any{
		"turns": len(list), "encoded_bytes": encoded, "memory_bytes": live / copies,
		"memory_per_encoded_byte": kit.Round(float64(live)/copies/float64(encoded), 2), "add_the_last_turn": kit.Times(last),
	}, nil
}

func (o options) prefix(c *kit.Copy) (*prompt.Prefix, error) {
	manifest, err := c.Manifest(0)
	if err != nil {
		return nil, err
	}
	return c.Prompt.Prefix(context.Background(), manifest, kit.Connection(o.family))
}

// parts measures alone the two pieces of work that could move out of Go: reading the stream of an answer, and encoding the
// pieces of a turn (ME-1). perTurn is the processor time of a whole turn, or zero when nobody measured it.
func (o options) parts(text *kit.Text, perTurn time.Duration) (any, error) {
	list := calls(o.turns)
	streams, err := kit.Streams(o.family, text, o.answerBytes, list)
	if err != nil {
		return nil, err
	}
	c, err := kit.NewCopy(kit.Setup{
		Family: o.family, Tools: kit.Tools(text), Answer: func(*kit.Run, port.StepRequest) kit.Answer { return kit.Answer{} },
		Result: func(*kit.Run, port.ToolPlan) port.ToolResult { return port.ToolResult{} },
	})
	if err != nil {
		return nil, err
	}
	prefix, err := o.prefix(c)
	if err != nil {
		return nil, err
	}
	manifest, err := c.Manifest(0)
	if err != nil {
		return nil, err
	}
	model, err := c.Defs.Model(context.Background(), manifest, kit.Connection(o.family))
	if err != nil {
		return nil, err
	}

	reading, err := each(len(list), func(turn int) error {
		reader, stream := prefix.Family.NewReader(model), streams[turn]
		for n := range o.pieces {
			part := stream[len(stream)*n/o.pieces : len(stream)*(n+1)/o.pieces]
			if err := reader.Feed(part, func(dialect.Event) {}); err != nil {
				return err
			}
		}
		if !reader.Complete() {
			return errors.New("the stream is not complete")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// The blocks are made before the clock runs, and used by every round.
	answers, results := make([]dialect.Block, len(list)), make([]dialect.Block, len(list))
	for turn, call := range list {
		answers[turn], results[turn] = o.blocks(text, call, turn)
	}
	encoding, err := each(len(list), func(turn int) error {
		_, first := prefix.Family.EncodePiece(answers[turn])
		_, second := prefix.Family.EncodePiece(results[turn])
		return errors.Join(first, second)
	})
	if err != nil {
		return nil, err
	}
	var pieces *prompt.Pieces
	adding, err := each(len(list), func(turn int) error {
		if turn == 0 {
			pieces = prompt.NewPieces(prefix, nil)
		}
		return errors.Join(pieces.Add(answers[turn]), pieces.Add(results[turn]))
	})
	if err != nil {
		return nil, err
	}
	plain, number := text.Cut(3, 6<<10), core.Number(0)
	ref := journal.Ref{Org: kit.Org(0), Run: core.RunID{1}}
	sealing, err := each(1, func(int) error {
		number++
		_, err := c.Sealer.Seal(ref.Org, ref, journal.Pos{Epoch: 1, Number: number}, journal.KindResults, plain)
		return err
	})
	if err != nil {
		return nil, err
	}
	micros := func(d time.Duration) float64 { return kit.Round(float64(d)/float64(time.Microsecond), 1) }
	out := map[string]any{
		"read_stream_us_per_turn": micros(reading), "encode_pieces_us_per_turn": micros(encoding),
		"add_to_request_us_per_turn": micros(adding), "seal_6_kib_us": micros(sealing),
	}
	if perTurn > 0 { // the whole turn has the work of the load generator in it, so the share is a little low
		out["share_of_the_turn"] = kit.Share(reading+encoding, perTurn)
	}
	return out, c.Close()
}

// each calls do for the turns of a run, one round after the other, for a second. It returns the processor time of one call.
func each(turns int, do func(turn int) error) (time.Duration, error) {
	for turn := range turns { // the first round warms up
		if err := do(turn); err != nil {
			return 0, err
		}
	}
	n, before := 0, kit.UsedNow()
	for time.Since(before.At) < time.Second {
		for turn := range turns {
			if err := do(turn); err != nil {
				return 0, err
			}
		}
		n += turns
	}
	return (kit.UsedNow().CPU - before.CPU) / time.Duration(n), nil
}
