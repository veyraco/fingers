package policy

import (
	"testing"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/engine/compact"
	"github.com/veyraco/fingers/port"
)

func TestEstimatesOfTheCorpus(t *testing.T) {
	type vector struct {
		ID       string
		Messages []corpusMessage
		Expect   struct {
			Messages []int
			Context  struct{ Tokens int }
		}
	}
	for _, v := range loadVectors[vector](t, "estimates.json") {
		t.Run(v.ID, func(t *testing.T) {
			var pieces []compact.PieceInfo
			var reports []Report
			for i := range v.Messages {
				p := v.Messages[i].piece(t).info
				if p.Tokens != v.Expect.Messages[i] {
					t.Errorf("message %d: %d tokens, want %d", i, p.Tokens, v.Expect.Messages[i])
				}
				if u, ok := v.Messages[i].usage(); ok {
					reports = append(reports, Report{Piece: i, Usage: u})
				}
				pieces = append(pieces, p)
			}
			if got := ContextTokens(pieces, reports); got != v.Expect.Context.Tokens {
				t.Errorf("context: %d tokens, want %d", got, v.Expect.Context.Tokens)
			}
		})
	}
}

// The production counter counts bytes (GR608); an image is a fixed number.
func TestEstimateWithTheLearnedCounter(t *testing.T) {
	var c core.LearnedCounter
	if got := Estimate(&c, "m", []byte("12345678é")); got != 3 {
		t.Errorf("10 bytes: %d tokens, want 3", got)
	}
	b := dialect.Block{Kind: dialect.BlockResults, Results: []dialect.CallResult{
		{Body: []byte("1234")},
		{Content: []dialect.ContentPart{
			{Kind: dialect.ContentText, Text: []byte("5678")},
			{Kind: dialect.ContentImage, Image: dialect.ImageRef{Data: make([]byte, 100_000)}},
		}},
	}}
	if got := EstimateBlock(&c, "m", &b, ImageTokens); got != 2+ImageTokens {
		t.Errorf("two results and an image: %d tokens, want %d", got, 2+ImageTokens)
	}
	if string(b.Results[0].Body) != "1234" {
		t.Error("the estimate changed the block")
	}
}

// A text that has room behind it is not written over.
func TestEstimateLeavesTheBlockAlone(t *testing.T) {
	buffer := []byte("firstNEXT")
	b := dialect.Block{Kind: dialect.BlockAnswer, Parts: []dialect.AnswerPart{
		{Kind: dialect.AnswerText, Text: buffer[:5]},
		{Kind: dialect.AnswerText, Text: []byte("second")},
	}}
	if got := EstimateBlock(utf16Counter{}, "", &b, 0); got != 3 {
		t.Errorf("11 characters: %d tokens, want 3", got)
	}
	if string(buffer) != "firstNEXT" {
		t.Errorf("the buffer of the block became %q", buffer)
	}
}

func TestContextTokensPassesOverReportsThatSayNothing(t *testing.T) {
	pieces := []compact.PieceInfo{{Tokens: 10}, {Tokens: 20}, {Tokens: 30}}
	good := port.Usage{Input: 100, CachedInput: 200, CacheWrite: 50, Output: 5}
	for _, c := range []struct {
		name    string
		reports []Report
		want    int
	}{
		{"none", nil, 60},
		{"the newest", []Report{{0, port.Usage{Input: 9}}, {1, good}}, 355 + 30},
		{"empty", []Report{{0, good}, {1, port.Usage{}}}, 355 + 50},
		{"estimated by the last hop", []Report{{0, good}, {1, port.Usage{Input: 9, Estimated: true}}}, 355 + 50},
		{"of a piece that is gone", []Report{{0, good}, {3, good}, {-1, good}}, 355 + 50},
	} {
		if got := ContextTokens(pieces, c.reports); got != c.want {
			t.Errorf("%s: %d tokens, want %d", c.name, got, c.want)
		}
	}
}

func TestCalibrate(t *testing.T) {
	for _, c := range []struct {
		name      string
		reported  port.Usage
		estimated int
		want      float64
	}{
		{"cached input is input", port.Usage{Input: 100, CachedInput: 900, CacheWrite: 500, Output: 7000}, 1000, 1.5},
		{"too high", port.Usage{Input: 800}, 1000, 0.8},
		{"nothing reported", port.Usage{}, 1000, 1},
		{"only output", port.Usage{Output: 50}, 1000, 1},
		{"estimated by the last hop", port.Usage{Input: 3000, Estimated: true}, 1000, 1},
		{"nothing estimated", port.Usage{Input: 3000}, 0, 1},
		{"an odd report", port.Usage{Input: 1}, 1000, 0.5},
		{"another", port.Usage{Input: 1 << 63, CachedInput: 1 << 63}, 1, 4},
	} {
		if got := Calibrate(c.reported, c.estimated); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
