package dialect

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"testing"
)

var (
	fitTexts = FitTexts{NoResult: "no result", ImageOmittedUser: "no image", ImageOmittedTool: "no tool image"}
	reader   = ModelRecord{Family: AnthropicMessages, Model: "reader"} // takes no images
	viewer   = ModelRecord{Family: AnthropicMessages, Model: "reader", Images: true}
	own      = Author{Family: AnthropicMessages, Model: "reader", Reasoning: "high"}
	foreign  = Author{Family: AnthropicMessages, Model: "another"}
)

func say(kind BlockKind, text string) Block { return Block{Kind: kind, Text: []byte(text)} }

func answer(by Author, parts ...AnswerPart) Block {
	return Block{Kind: BlockAnswer, Author: by, Parts: parts}
}

func call(id string) AnswerPart {
	return AnswerPart{Kind: AnswerToolCall, CallID: id, Tool: "bash", Arguments: []byte(`{"command":"ls"}`)}
}

func results(r ...CallResult) Block { return Block{Kind: BlockResults, Results: r} }

func result(id string) CallResult {
	return CallResult{CallID: id, Tool: "bash", Body: []byte("out " + id)}
}

func noResult(id string) CallResult {
	return CallResult{CallID: id, Tool: "bash", Body: []byte("no result"), Failed: true}
}

func text(s string) ContentPart { return ContentPart{Kind: ContentText, Text: []byte(s)} }

func image(locator string) ContentPart {
	return ContentPart{Kind: ContentImage, Image: ImageRef{MediaType: "image/png", Locator: locator}}
}

func content(kind BlockKind, parts ...ContentPart) Block { return Block{Kind: kind, Content: parts} }

type fitCase struct {
	model ModelRecord
	in    func() []Block
	want  []Block // nil: the input slice itself
}

func (c fitCase) check(t *testing.T, name string) {
	t.Helper()
	in := c.in()
	got := Fit(in, c.model, fitTexts)
	if !reflect.DeepEqual(in, c.in()) {
		t.Errorf("%s: the input was changed", name)
	}
	if c.want == nil {
		if !same(got, in) {
			t.Errorf("%s: got a new slice, want the input itself", name)
		}
		return
	}
	if !reflect.DeepEqual(got, c.want) {
		t.Errorf("%s:\n got %+v\nwant %+v", name, got, c.want)
	}
	if again := Fit(got, c.model, fitTexts); !same(again, got) {
		t.Errorf("%s: a second Fit changes the blocks again", name)
	}
}

// same reports whether two slices are one.
func same(a, b []Block) bool {
	return len(a) == len(b) && (len(a) == 0 || &a[0] == &b[0])
}

func TestFitDropsTheReasoningOfAnotherModel(t *testing.T) {
	thought := AnswerPart{Kind: AnswerReasoning, Text: []byte("hm"), Opaque: []byte("signature")}
	hidden := AnswerPart{Kind: AnswerReasoning, Opaque: []byte("sealed"), Redacted: true}
	words := AnswerPart{Kind: AnswerText, Text: []byte("Listing.")}
	signed := AnswerPart{Kind: AnswerText, Text: []byte("Listing."), Opaque: []byte("signature")}
	signedCall := call("1")
	signedCall.Opaque = []byte("signature")

	for name, c := range map[string]fitCase{
		"of its own": {reader, func() []Block {
			return []Block{say(BlockOrder, "go"), answer(own, thought, hidden, signed, signedCall), results(result("1"))}
		}, nil},
		"of another model": {
			reader,
			func() []Block {
				return []Block{say(BlockOrder, "go"), answer(foreign, thought, hidden, words, call("1")), results(result("1"))}
			},
			[]Block{say(BlockOrder, "go"), answer(foreign, words, call("1")), results(result("1"))},
		},
		"of the same alias in another family": {
			ModelRecord{Family: OpenAIChat, Model: "reader"},
			func() []Block { return []Block{answer(own, thought, words)} },
			[]Block{answer(own, words)},
		},
		"of an unknown author": {
			reader,
			func() []Block { return []Block{answer(Author{}, thought, words)} },
			[]Block{answer(Author{}, words)},
		},
		"with its signatures on text and calls": {
			reader,
			func() []Block { return []Block{answer(foreign, signed, signedCall), results(result("1"))} },
			[]Block{answer(foreign, words, call("1")), results(result("1"))},
		},
		"and an answer that held nothing else": {
			reader,
			func() []Block {
				return []Block{say(BlockUser, "a"), answer(foreign, thought, hidden), say(BlockUser, "b")}
			},
			[]Block{say(BlockUser, "a"), say(BlockUser, "b")},
		},
		"when there is none": {reader, func() []Block {
			return []Block{answer(foreign, words, call("1")), results(result("1"))}
		}, nil},
	} {
		c.check(t, name)
	}
}

func TestFitReplacesImages(t *testing.T) {
	withContent := func(id string, parts ...ContentPart) CallResult {
		return CallResult{CallID: id, Tool: "bash", Content: parts}
	}
	for name, c := range map[string]fitCase{
		"for a model that takes them": {viewer, func() []Block {
			return []Block{
				content(BlockUser, text("a"), image("1")),
				answer(own, call("1")), results(withContent("1", image("2"))),
			}
		}, nil},
		"in messages of people": {
			reader,
			func() []Block {
				return []Block{
					content(BlockOrder, text("a"), image("1")),
					content(BlockSteer, image("2"), text("b")),
					content(BlockUser, image("3")),
				}
			},
			[]Block{
				content(BlockOrder, text("a"), text("no image")),
				content(BlockSteer, text("no image"), text("b")),
				content(BlockUser, text("no image")),
			},
		},
		"one text for each run": {
			reader,
			func() []Block {
				return []Block{content(BlockUser, image("1"), image("2"), text("a"), image("3"), image("4"))}
			},
			[]Block{content(BlockUser, text("no image"), text("a"), text("no image"))},
		},
		"none behind the same text": {
			reader,
			func() []Block { return []Block{content(BlockUser, text("no image"), image("1"))} },
			[]Block{content(BlockUser, text("no image"))},
		},
		"in results": {
			reader,
			func() []Block {
				return []Block{
					answer(own, call("1"), call("2")),
					results(result("1"), withContent("2", text("a"), image("1"), image("2"))),
				}
			},
			[]Block{
				answer(own, call("1"), call("2")),
				results(result("1"), withContent("2", text("a"), text("no tool image"))),
			},
		},
		"text parts stay": {reader, func() []Block { return []Block{content(BlockUser, text("a"), text("b"))} }, nil},
	} {
		c.check(t, name)
	}
}

func TestFitAnswersEveryCall(t *testing.T) {
	for name, c := range map[string]fitCase{
		"all answered": {reader, func() []Block {
			return []Block{answer(own, call("1"), call("2")), results(result("1"), result("2")), answer(own)}
		}, nil},
		"answered in another order": {reader, func() []Block {
			return []Block{answer(own, call("1"), call("2")), results(result("2"), result("1"))}
		}, nil},
		"answered in two blocks": {reader, func() []Block {
			return []Block{answer(own, call("1"), call("2")), results(result("1")), results(result("2"))}
		}, nil},
		"before a message": {
			reader,
			func() []Block { return []Block{answer(own, call("1")), say(BlockUser, "never mind")} },
			[]Block{answer(own, call("1")), results(noResult("1")), say(BlockUser, "never mind")},
		},
		"before the next answer": {
			reader,
			func() []Block {
				return []Block{answer(own, call("1")), answer(own, call("2")), results(result("2"))}
			},
			[]Block{answer(own, call("1")), results(noResult("1")), answer(own, call("2")), results(result("2"))},
		},
		"at the end": {
			reader,
			func() []Block { return []Block{say(BlockUser, "go"), answer(own, call("1"), call("2"))} },
			[]Block{say(BlockUser, "go"), answer(own, call("1"), call("2")), results(noResult("1"), noResult("2"))},
		},
		"among parallel calls": {
			reader,
			func() []Block {
				some := make([]CallResult, 0, 8) // room behind the results: writing there would change the input
				some = append(some, result("1"), result("3"))
				return []Block{answer(own, call("1"), call("2"), call("3")), results(some...), say(BlockUser, "go on")}
			},
			[]Block{
				answer(own, call("1"), call("2"), call("3")),
				results(result("1"), result("3"), noResult("2")),
				say(BlockUser, "go on"),
			},
		},
		"with the results of an earlier answer": {
			reader,
			func() []Block {
				return []Block{answer(own, call("1")), results(result("1")), answer(own, call("1"))}
			},
			[]Block{answer(own, call("1")), results(result("1")), answer(own, call("1")), results(noResult("1"))},
		},
	} {
		c.check(t, name)
	}
}

func TestFitDoesNotWriteBehindTheInput(t *testing.T) {
	room := make([]CallResult, 1, 4)
	room[0] = result("1")
	in := make([]Block, 2, 8)
	in[0], in[1] = answer(own, call("1"), call("2")), results(room...)
	Fit(in, reader, fitTexts)
	if !reflect.DeepEqual(room[:2][1], CallResult{}) || !reflect.DeepEqual(in[:3][2], Block{}) {
		t.Error("Fit wrote into the room behind a slice of the input")
	}
}

func TestFitMovesASystemChangeBehindTheResults(t *testing.T) {
	change, second := say(BlockSystem, "search is ready"), say(BlockSystem, "and more")
	for name, c := range map[string]fitCase{
		"between a call and its results": {
			reader,
			func() []Block {
				return []Block{answer(own, call("1")), change, second, results(result("1")), say(BlockUser, "go on")}
			},
			[]Block{answer(own, call("1")), results(result("1")), change, second, say(BlockUser, "go on")},
		},
		"between two blocks of results": {
			reader,
			func() []Block {
				return []Block{answer(own, call("1"), call("2")), results(result("1")), change, results(result("2"))}
			},
			[]Block{answer(own, call("1"), call("2")), results(result("1")), results(result("2")), change},
		},
		"behind a result that is missing": {
			reader,
			func() []Block { return []Block{answer(own, call("1")), change, say(BlockUser, "never mind")} },
			[]Block{answer(own, call("1")), results(noResult("1")), change, say(BlockUser, "never mind")},
		},
		"with a second call that has none": {
			reader,
			func() []Block { return []Block{answer(own, call("1"), call("2")), change, results(result("2"))} },
			[]Block{answer(own, call("1"), call("2")), results(result("2"), noResult("1")), change},
		},
		"elsewhere it stays": {reader, func() []Block {
			return []Block{
				change, say(BlockUser, "go"), answer(own, call("1")), results(result("1")), change,
				answer(own), change,
			}
		}, nil},
	} {
		c.check(t, name)
	}
}

func TestFitReturnsTheInputWithoutACopy(t *testing.T) {
	blocks := []Block{say(BlockMemory, "m"), say(BlockOrder, "go")}
	for i := range 50 {
		id := fmt.Sprint(i)
		blocks = append(blocks, answer(own, call(id), call(id+"b")), results(result(id), result(id+"b")))
	}
	if got := Fit(blocks, reader, fitTexts); !same(got, blocks) {
		t.Fatal("got a new slice, want the input itself")
	}
	if n := testing.AllocsPerRun(10, func() { Fit(blocks, reader, fitTexts) }); n != 0 {
		t.Errorf("%v allocations, want none", n)
	}
	if got := Fit(nil, reader, fitTexts); got != nil {
		t.Errorf("Fit(nil) = %v", got)
	}
}

// For any transcript: every call has one result before the next answer, no system change stands between them, nothing
// else is lost or moved, and a second Fit finds nothing to do.
func TestFitOnRandomTranscripts(t *testing.T) {
	random := rand.New(rand.NewPCG(39, 3))
	for range 5000 {
		var in []Block
		next := 0
		for range random.IntN(6) {
			var parts []AnswerPart
			var given []CallResult
			for range random.IntN(4) {
				id := fmt.Sprint(next)
				next++
				parts = append(parts, call(id))
				if random.IntN(3) > 0 {
					given = append(given, result(id))
				}
			}
			random.Shuffle(len(given), func(i, j int) { given[i], given[j] = given[j], given[i] })
			in = append(in, answer(own, parts...))
			for range random.IntN(2) {
				in = append(in, say(BlockSystem, fmt.Sprint("system ", len(in))))
			}
			if len(given) > 0 {
				in = append(in, results(given...))
			}
			for range random.IntN(3) {
				kind := []BlockKind{BlockSystem, BlockSteer, BlockNotice}[random.IntN(3)]
				in = append(in, say(kind, fmt.Sprint("message ", len(in))))
			}
		}

		out := Fit(in, reader, fitTexts)
		if !same(Fit(out, reader, fitTexts), out) {
			t.Fatalf("a second Fit changes %+v", out)
		}
		open := map[string]bool{}
		for _, b := range out {
			switch b.Kind {
			case BlockResults:
				for _, r := range b.Results {
					if !open[r.CallID] {
						t.Fatalf("call %s has a result twice, or without a call, in %+v", r.CallID, out)
					}
					delete(open, r.CallID)
				}
			default:
				if len(open) > 0 {
					t.Fatalf("a block of kind %d stands before the results of %v in %+v", b.Kind, open, out)
				}
				for _, p := range b.Parts {
					open[p.CallID] = true
				}
			}
		}
		if len(open) > 0 {
			t.Fatalf("the calls %v have no result in %+v", open, out)
		}
		if got, want := messages(out), messages(in); !reflect.DeepEqual(got, want) {
			t.Fatalf("messages %q, want %q", got, want)
		}
	}
}

// messages returns the texts of all blocks that are no answers and no results, in order.
func messages(blocks []Block) []string {
	var out []string
	for _, b := range blocks {
		if b.Text != nil {
			out = append(out, string(b.Text))
		}
	}
	return out
}
