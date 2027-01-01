package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/veyraco/fingers/session"
)

// tokens are the tokens of the calls of one model.
type tokens struct {
	Model       string `json:"model"` // as the price table names it
	Input       uint64 `json:"input"` // not read from the cache, not written to it
	CachedInput uint64 `json:"cached_input"`
	CacheWrite  uint64 `json:"cache_write"`
	Output      uint64 `json:"output"` // reasoning included
}

// report is what a harness tells of a job: the file $TASK_REPORT, or what is read from a session file.
type report struct {
	Steps  *int     `json:"steps"` // model calls; absent: not known
	Answer *string  `json:"answer,omitempty"`
	Usage  []tokens `json:"usage"` // absent or empty: not known
}

// readReport reads the report of a harness. A file that is not there is a report that knows nothing.
func readReport(file string) (report, error) {
	var r report
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return r, err
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&r); err != nil {
		return report{}, fmt.Errorf("the report: %w", err)
	}
	return r, nil
}

// sessionEntry is what an entry of a session file of Fingers says about tokens.
type sessionEntry struct {
	Provider string        `json:"provider"`
	Model    string        `json:"model"`
	Usage    *sessionUsage `json:"usage"`
	Message  *struct {
		Role     string        `json:"role"`
		Provider string        `json:"provider"`
		Model    string        `json:"model"`
		Usage    *sessionUsage `json:"usage"`
	} `json:"message"`
	Kind string `json:"kind"`
}

type sessionUsage struct {
	Input      uint64 `json:"input"`
	Output     uint64 `json:"output"`
	CacheRead  uint64 `json:"cacheRead"`
	CacheWrite uint64 `json:"cacheWrite"`
}

// readSession reads steps and tokens from a session file of Fingers. A step is a call that answered, or was to
// answer; a call for a summary costs tokens and is no step. The entry of a summary names no model: it is counted
// for the one model of the session, and for no model, and so for no price, when there are several.
func readSession(file string) (report, error) {
	f, err := os.Open(file)
	if errors.Is(err, fs.ErrNotExist) {
		return report{}, nil
	}
	if err != nil {
		return report{}, err
	}
	defer f.Close() //nolint:errcheck // read only
	_, entries, err := session.Read(f)
	if err != nil {
		return report{}, fmt.Errorf("the session file: %w", err)
	}
	var order []string
	sums := map[string]*tokens{}
	add := func(model string, u *sessionUsage) {
		t := sums[model]
		if t == nil {
			t = &tokens{Model: model}
			sums[model], order = t, append(order, model)
		}
		t.Input += u.Input
		t.Output += u.Output
		t.CachedInput += u.CacheRead
		t.CacheWrite += u.CacheWrite
	}
	steps := 0
	var unnamed []*sessionUsage
	for _, e := range entries {
		var line sessionEntry
		if err := json.Unmarshal(e.Raw, &line); err != nil {
			return report{}, fmt.Errorf("the session file: %w", err)
		}
		switch m := line.Message; {
		case e.Type == "message" && m != nil && m.Role == "assistant" && m.Usage != nil:
			steps++
			add(m.Provider+"/"+m.Model, m.Usage)
		case e.Type == "usage" && line.Usage != nil:
			if line.Kind == "answer" {
				steps++
			}
			add(line.Provider+"/"+line.Model, line.Usage)
		case e.Type == "compaction" && line.Usage != nil:
			unnamed = append(unnamed, line.Usage)
		}
	}
	name := ""
	if len(order) == 1 {
		name = order[0]
	}
	for _, u := range unnamed {
		add(name, u)
	}
	r := report{Steps: &steps}
	for _, model := range order {
		r.Usage = append(r.Usage, *sums[model])
	}
	return r, nil
}

// rates are the prices of one model in US dollars for a million tokens. A rate that is absent is not known.
type rates struct {
	Input       *float64 `json:"input"`
	CachedInput *float64 `json:"cached_input"`
	CacheWrite  *float64 `json:"cache_write"`
	Output      *float64 `json:"output"`
}

// prices is the price table that is given: {"models": {"<name>": {"input": 0.0, ...}}}.
type prices struct {
	Models map[string]rates `json:"models"`
}

func readPrices(file string) (prices, error) {
	var p prices
	data, err := os.ReadFile(file)
	if err != nil {
		return p, err
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&p); err != nil {
		return p, fmt.Errorf("the price table: %w", err)
	}
	for name, r := range p.Models {
		for _, v := range []*float64{r.Input, r.CachedInput, r.CacheWrite, r.Output} {
			if v != nil && *v < 0 {
				return p, fmt.Errorf("the price table: %s has a price below zero", name)
			}
		}
	}
	return p, nil
}

// cost returns what the tokens cost, or nil when that is not known: no tokens are told, a model is not in the
// table, or a rate is missing for tokens that were used. Not known is never zero.
func (p prices) cost(usage []tokens) *float64 {
	if len(usage) == 0 {
		return nil
	}
	total := 0.0
	for _, t := range usage {
		r, ok := p.Models[t.Model]
		if !ok {
			return nil
		}
		for _, part := range []struct {
			n    uint64
			rate *float64
		}{{t.Input, r.Input}, {t.CachedInput, r.CachedInput}, {t.CacheWrite, r.CacheWrite}, {t.Output, r.Output}} {
			if part.n == 0 {
				continue
			}
			if part.rate == nil {
				return nil
			}
			total += float64(part.n) * *part.rate / 1e6
		}
	}
	return &total
}

// cachedShare returns the share of the input tokens that were read from the cache, or nil when no input is told.
func cachedShare(usage []tokens) *float64 {
	var cached, all uint64
	for _, t := range usage {
		cached += t.CachedInput
		all += t.Input + t.CachedInput + t.CacheWrite
	}
	if all == 0 {
		return nil
	}
	share := float64(cached) / float64(all)
	return &share
}
