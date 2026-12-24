package openaichat

import (
	"strings"
	"testing"

	"github.com/veyraco/fingers/dialect"
)

// Who serves an answer is what the chunks say in "model" and "service_tier" (FG31, NR13).
func TestReaderSaysWhoServes(t *testing.T) {
	says := func(rest string) string { return chunkOf(`"content":"a"`, "", rest) }
	tier := func(word string) string { return says(`,"service_tier":` + word) }
	model := func(name string) string { return says(`,"model":"` + name + `"`) }
	long := strings.Repeat("m", dialect.MaxServedModelBytes)
	first := dialect.Served{Model: "first"}
	refused := dialect.Served{ModelRefused: true}
	for name, c := range map[string]struct {
		stream string
		want   dialect.Served
	}{
		"nothing": {says(""), dialect.Served{}},
		"a model and a tier": {
			says(`,"model":"vendor/model-1","service_tier":"default"`),
			dialect.Served{Model: "vendor/model-1", Tier: dialect.TierStandard},
		},
		"the ordinary tier by its other name": {tier(`"standard"`), dialect.Served{Tier: dialect.TierStandard}},
		"the batch tier":                      {tier(`"batch"`), dialect.Served{Tier: dialect.TierBatch}},
		"the priority tier":                   {tier(`"priority"`), dialect.Served{Tier: dialect.TierPriority}},
		"the priority tier by its other name": {tier(`"fast"`), dialect.Served{Tier: dialect.TierPriority}},
		"the flex tier":                       {tier(`"flex"`), dialect.Served{Tier: dialect.TierFlex}},
		"a tier that nobody knows":            {tier(`"scale"`), dialect.Served{Tier: dialect.TierOther}},
		"a word that names no tier":           {tier(`"auto"`), dialect.Served{}},
		"a tier that is null":                 {tier(`null`), dialect.Served{}},
		"a tier that is no string":            {tier(`7`), dialect.Served{}},
		"a model that is no string":           {says(`,"model":{"id":"x"}`), dialect.Served{}},
		"escapes are read": {
			says(`,"model":"vendor\/model-1","service_tier":"pri\u006frity"`),
			dialect.Served{Model: "vendor/model-1", Tier: dialect.TierPriority},
		},
		"a later statement replaces an earlier one": {
			says(`,"model":"first","service_tier":"flex"`) + says(`,"model":"second","service_tier":"priority"`),
			dialect.Served{Model: "second", Tier: dialect.TierPriority},
		},
		"a chunk without them changes nothing": {
			says(`,"model":"first","service_tier":"flex"`) + says("") + says(`,"model":"","service_tier":""`),
			dialect.Served{Model: "first", Tier: dialect.TierFlex},
		},
		"a name at the limit":                          {model(long), dialect.Served{Model: long}},
		"a name above the limit is refused":            {model("first") + model(long+"m"), refused},
		"a name with a new line is refused":            {model("first") + model(`x\ny`), refused},
		"a name that turns its order is refused":       {model("first") + model(`x\u202ey`), refused},
		"a name with half a pair is refused":           {model("first") + model(`x\ud800`), refused},
		"a name that is not UTF-8 is refused":          {model("first") + model("x\xff"), refused},
		"a name in the chunk with the counts and last": {model("first") + `data: {"choices":[],"model":"second","usage":{"prompt_tokens":1}}` + "\n\n", dialect.Served{Model: "second"}},
		"behind the stop": {
			chunkOf("", "stop", "") + `data: {"choices":[],"model":"first","service_tier":"default"}` + "\n\n",
			dialect.Served{Model: "first", Tier: dialect.TierStandard},
		},
		"a chunk with an error": {
			`data: {"model":"first","service_tier":"flex","error":{"code":500}}` + "\n\n",
			dialect.Served{Model: "first", Tier: dialect.TierFlex},
		},
		"a chunk that is no JSON says nothing": {`data: {"model":"first","choices":[` + "\n\n", dialect.Served{}},
		"nothing behind the end of the stream": {model("first") + "data: [DONE]\n\n" + model("second"), first},
	} {
		t.Run(name, func(t *testing.T) {
			if got := read(dialect.ModelRecord{}, []byte(c.stream)).served; got != c.want {
				t.Errorf("got %+v, want %+v", got, c.want)
			}
			// The same however the stream is cut.
			var single [][]byte
			for i := range len(c.stream) {
				single = append(single, []byte{c.stream[i]})
			}
			if got := read(dialect.ModelRecord{}, single...).served; got != c.want {
				t.Errorf("byte by byte: got %+v, want %+v", got, c.want)
			}
		})
	}
}

// What a chunk says about who serves is known when its events come out, and also for an answer that broke off.
func TestReaderSaysWhoServesWithTheFirstEvent(t *testing.T) {
	reader := Family{}.NewReader(dialect.ModelRecord{})
	var seen []dialect.Served
	stream := chunkOf(`"content":"a"`, "", `,"model":"model-1","service_tier":"default"`)
	if err := reader.Feed([]byte(stream), func(dialect.Event) { seen = append(seen, dialect.ServedBy(reader)) }); err != nil {
		t.Fatal(err)
	}
	want := dialect.Served{Model: "model-1", Tier: dialect.TierStandard}
	if len(seen) != 1 || seen[0] != want {
		t.Errorf("at the events the reader said %+v, want one %+v", seen, want)
	}
	if reader.Complete() {
		t.Error("the answer has no end")
	}
}
