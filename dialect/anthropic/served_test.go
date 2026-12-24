package anthropic

import (
	"strings"
	"testing"

	"github.com/veyraco/fingers/dialect"
)

// opening writes the first event of an answer. model is the JSON of the model; usage is what the usage says besides the
// count, empty for a message without one.
func opening(model, usage string) string {
	if usage != "" {
		usage = `,"usage":{"input_tokens":1,` + usage + `}`
	}
	return event("message_start", `"message":{"id":"m","type":"message","role":"assistant","content":[],"model":`+model+usage+`}`)
}

// takeover writes the block of a model that takes over from the one that was asked.
func takeover(index, to string) string {
	return begin(index, `"type":"fallback","from":{"model":"asked"},"to":{"model":`+to+`}`) + closed(index)
}

// Who serves an answer is what its first message and a takeover say (FG31, NR13).
func TestReaderSaysWhoServes(t *testing.T) {
	text := begin("0", `"type":"text","text":"a"`) + closed("0")
	long := strings.Repeat("m", dialect.MaxServedModelBytes)
	first := dialect.Served{Model: "first"}
	refused := dialect.Served{ModelRefused: true}
	for name, c := range map[string]struct {
		stream string
		want   dialect.Served
	}{
		"nothing": {text, dialect.Served{}},
		"the model and the tier of the start": {
			opening(`"model-1"`, `"service_tier":"standard"`),
			dialect.Served{Model: "model-1", Tier: dialect.TierStandard},
		},
		"the priority tier": {opening(`"m"`, `"service_tier":"priority"`), dialect.Served{Model: "m", Tier: dialect.TierPriority}},
		"the batch tier":    {opening(`"m"`, `"service_tier":"batch"`), dialect.Served{Model: "m", Tier: dialect.TierBatch}},
		"a tier that is null": {
			opening(`"m"`, `"service_tier":null`), dialect.Served{Model: "m"},
		},
		"a model that is no string": {opening(`7`, `"service_tier":"batch"`), dialect.Served{Tier: dialect.TierBatch}},
		"escapes are read":          {opening(`"vendor\/model-1"`, ""), dialect.Served{Model: "vendor/model-1"}},
		"a model that took over": {
			opening(`"asked"`, `"service_tier":"standard"`) + text + takeover("1", `"second"`),
			dialect.Served{Model: "second", Tier: dialect.TierStandard},
		},
		"a takeover without a name": {opening(`"first"`, "") + begin("0", `"type":"fallback"`) + closed("0"), dialect.Served{}},
		"a later count says no tier": {
			opening(`"m"`, `"service_tier":"priority"`) + over("end_turn"),
			dialect.Served{Model: "m", Tier: dialect.TierPriority},
		},
		"a later count names another tier": {
			opening(`"m"`, `"service_tier":"priority"`) + event("message_delta", `"usage":{"output_tokens":2,"service_tier":"standard"}`),
			dialect.Served{Model: "m", Tier: dialect.TierStandard},
		},
		"an answer that broke":                        {opening(`"first"`, "") + begin("0", `"type":"text","text":"a"`), first},
		"a name at the limit":                         {opening(`"`+long+`"`, ""), dialect.Served{Model: long}},
		"a name above the limit is refused":           {opening(`"first"`, "") + takeover("0", `"`+long+`m"`), refused},
		"a name with a new line is refused":           {opening(`"first"`, "") + takeover("0", `"x\ny"`), refused},
		"a name with a control mark is refused":       {opening(`"first"`, "") + takeover("0", `"x\u0007"`), refused},
		"nothing behind the end of the answer counts": {opening(`"first"`, "") + over("end_turn") + takeover("0", `"second"`), first},
	} {
		t.Run(name, func(t *testing.T) {
			if got := feed(c.stream).served; got != c.want {
				t.Errorf("got %+v, want %+v", got, c.want)
			}
			// The same however the stream is cut.
			if got := feed(strings.Split(c.stream, "")...).served; got != c.want {
				t.Errorf("one character at a time: got %+v, want %+v", got, c.want)
			}
		})
	}
}

// Who serves is known when the first event comes out, also for an answer that broke off.
func TestReaderSaysWhoServesWithTheFirstEvent(t *testing.T) {
	reader := Family{}.NewReader(dialect.ModelRecord{})
	var seen []dialect.Served
	stream := opening(`"model-1"`, `"service_tier":"batch"`)
	if err := reader.Feed([]byte(stream), func(dialect.Event) { seen = append(seen, dialect.ServedBy(reader)) }); err != nil {
		t.Fatal(err)
	}
	want := dialect.Served{Model: "model-1", Tier: dialect.TierBatch}
	if len(seen) != 1 || seen[0] != want {
		t.Errorf("at the events the reader said %+v, want one %+v", seen, want)
	}
	if reader.Complete() {
		t.Error("the answer has no end")
	}
}

// Hearing who serves costs nothing once the name is known.
func TestHearingWhoServesAllocatesNothing(t *testing.T) {
	round := []byte(opening(`"vendor\/model-1"`, `"service_tier":"priority"`) + takeover("0", `"vendor/model-1"`))
	r := Family{}.NewReader(dialect.ModelRecord{})
	events := 0
	emit := func(dialect.Event) { events++ }
	read := func() {
		if err := r.Feed(round, emit); err != nil {
			t.Fatal(err)
		}
	}
	read()
	if got, want := dialect.ServedBy(r), (dialect.Served{Model: "vendor/model-1", Tier: dialect.TierPriority}); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if n := testing.AllocsPerRun(100, read); n != 0 {
		t.Errorf("a round allocates %v times", n)
	}
}
