package engine

import (
	"testing"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
)

// After a compaction the order stands word for word in front of the summary, which never holds it, also after a second one. The
// model calls of a compaction count in the totals, and are no turns (points 16 and 17).
func TestHistoryAfterCompactions(t *testing.T) {
	said := func(turn core.Turn) *journalv1.Answer {
		return answerBody(turn, &answer{
			author: dialect.Author{Family: dialect.OpenAIChat, Model: "small-1"}, stop: dialect.StopEnd,
			usage: port.Usage{Input: 7}, parts: []dialect.AnswerPart{{Kind: dialect.AnswerText, Text: []byte("Yes.")}},
		}, core.CallID{byte(turn)}, port.ConnectionRef{Model: "small"}, nil, nil)
	}
	compacted := func(through uint32, summary string) *journalv1.Compacted {
		return &journalv1.Compacted{ThroughTurn: through, Summary: []byte(summary), Calls: []*journalv1.ModelCall{
			{Usage: &journalv1.Usage{Input: 11, CachedInput: 1, CacheWrite: 2, Output: 3}},
		}}
	}
	bodies := []plainEntry{
		{journal.KindOpen, &journalv1.Open{Start: &journalv1.StartContext{OrderMessage: []byte("Do it.")}}},
		{journal.KindAnswer, said(1)},
		{journal.KindCompacted, compacted(1, "One.")},
		{journal.KindAnswer, said(2)},
		{journal.KindCompacted, compacted(2, "Two.")},
		{journal.KindAnswer, said(3)},
	}
	var entries []journal.Entry
	for i, b := range bodies {
		entries = append(entries, journal.Entry{Pos: journal.Pos{Epoch: 1, Number: core.Number(i + 1)}, Kind: b.kind, Body: must(journal.EncodeBody(b.kind, b.message))})
	}
	p := must(history(entries, nil))
	if len(p.blocks) != 3 || p.blocks[0].Kind != dialect.BlockOrder || string(p.blocks[0].Text) != "Do it." ||
		p.blocks[1].Kind != dialect.BlockSummary || p.blocks[2].Kind != dialect.BlockAnswer {
		t.Fatalf("the blocks are %+v", p.blocks)
	}
	if p.turns[0] != 2 || p.turns[1] != 2 || p.turns[2] != 3 {
		t.Errorf("the turns of the blocks are %v", p.turns)
	}
	want := &journalv1.Totals{Turns: 3, Input: 3*7 + 2*11, CachedInput: 2, CacheWrite: 4, Output: 6}
	if got := p.totals; got.GetTurns() != want.Turns || got.GetInput() != want.Input || got.GetCachedInput() != want.CachedInput ||
		got.GetCacheWrite() != want.CacheWrite || got.GetOutput() != want.Output {
		t.Errorf("the run used %v, want %v", got, want)
	}
}
