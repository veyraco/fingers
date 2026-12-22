package core

import (
	"math"
	"sync"
)

// TokenCounter estimates how many tokens a text costs a model, without asking the
// provider (FG21). The estimate decides when to compact and how much to shorten; the
// provider's own count decides everything that must be exact.
type TokenCounter interface {
	// Count returns the estimated number of tokens of text for a model.
	Count(model string, text []byte) int
}

const (
	// startBytesPerToken is used until a model has reported its first count.
	startBytesPerToken = 4.0
	// A learned factor stays within these bounds, so that one odd report cannot make
	// a long text look like nothing, or a short one like a full window.
	minBytesPerToken = 1.0
	maxBytesPerToken = 8.0
	// learnWeight is the weight of a new report against what was learned before.
	learnWeight = 0.25
	// learnMinBytes is the shortest text a report is taken from: in a shorter one the
	// tokens the provider adds around a message outweigh the text.
	learnMinBytes = 1024
	// learnMaxModels bounds the memory of a counter.
	learnMaxModels = 1024
)

// LearnedCounter is the default TokenCounter: the length of the text divided by the
// bytes per token of the model, learned from the counts the provider reports (FG21).
// It knows no tokenizer and holds no text. The zero value is ready for use, by any
// number of tasks.
type LearnedCounter struct {
	mu     sync.Mutex
	factor map[string]float64 // bytes per token by model
}

// Count returns the length of text divided by the model's factor, rounded up.
func (c *LearnedCounter) Count(model string, text []byte) int {
	return int(math.Ceil(float64(len(text)) / c.bytesPerToken(model)))
}

// Learn takes one report: a request of the given length was counted as tokens by the
// provider. Reports about short texts, and reports of nothing, are ignored.
func (c *LearnedCounter) Learn(model string, bytes, tokens int) {
	if bytes < learnMinBytes || tokens <= 0 {
		return
	}
	seen := min(max(float64(bytes)/float64(tokens), minBytesPerToken), maxBytesPerToken)
	c.mu.Lock()
	defer c.mu.Unlock()
	old, known := c.factor[model]
	switch {
	case known:
		seen = old + learnWeight*(seen-old)
	case len(c.factor) >= learnMaxModels:
		return
	case c.factor == nil:
		c.factor = make(map[string]float64)
	}
	c.factor[model] = seen
}

// bytesPerToken returns the factor of a model.
func (c *LearnedCounter) bytesPerToken(model string) float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	if f, ok := c.factor[model]; ok {
		return f
	}
	return startBytesPerToken
}
