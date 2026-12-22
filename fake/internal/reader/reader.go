// Package reader reads the streams that package fake writes, for its tests. It is no request family: it knows only
// the plain form of the two formats and trusts what it reads.
package reader

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/veyraco/fingers/dialect"
)

// The kinds of blocks and events.
const (
	Text     = "text"
	Thinking = "thinking"
	Call     = "tool_call"
	Raw      = "provider" // an event that is no part of the answer; its Text is the JSON object
)

// Event is one piece of an answer. Neighbours of one kind belong to one block; every call is a block.
type Event struct {
	Kind     string
	Block    int
	Text     string // a piece of text, or of the arguments of a call
	ID, Tool string // set in the first event of a call
}

// Reader reads one answer.
type Reader struct {
	Stop     string // the provider's word for why the answer ended
	Failure  string // the text of an error inside the stream
	Complete bool   // the stream ended as its format says
	Input    uint64
	Cached   uint64
	Output   uint64

	family string
	rest   []byte
	kinds  []string    // of the blocks so far
	calls  map[int]int // the block of each call, by the provider's index
}

// New returns a reader for one family.
func New(family string) *Reader { return &Reader{family: family, calls: map[int]int{}} }

// Feed reads the next bytes and returns the events they complete.
func (r *Reader) Feed(chunk []byte) ([]Event, error) {
	r.rest = append(r.rest, chunk...)
	var out []Event
	for {
		message, rest, found := bytes.Cut(r.rest, []byte("\n\n"))
		if !found {
			return out, nil
		}
		r.rest = rest
		for line := range bytes.Lines(message) {
			data, ok := bytes.CutPrefix(bytes.TrimSpace(line), []byte("data: "))
			if !ok {
				continue
			}
			if string(data) == "[DONE]" {
				r.Complete = true
				continue
			}
			read := r.openAI
			if r.family == dialect.AnthropicMessages {
				read = r.anthropic
			}
			events, err := read(data)
			if err != nil {
				return out, fmt.Errorf("%w in %s", err, data)
			}
			out = append(out, events...)
		}
	}
}

// piece returns the event of a piece of text or reasoning.
func (r *Reader) piece(kind, text string) []Event {
	if text == "" {
		return nil
	}
	if len(r.kinds) == 0 || r.kinds[len(r.kinds)-1] != kind {
		r.kinds = append(r.kinds, kind)
	}
	return []Event{{Kind: kind, Block: len(r.kinds) - 1, Text: text}}
}

// call returns the event of a piece of a call.
func (r *Reader) call(index int, id, tool, arguments string) []Event {
	block, known := r.calls[index]
	if !known {
		block = len(r.kinds)
		r.kinds = append(r.kinds, Call)
		r.calls[index] = block
	}
	return []Event{{Kind: Call, Block: block, Text: arguments, ID: id, Tool: tool}}
}

func (r *Reader) openAI(data []byte) ([]Event, error) {
	var in struct {
		Choices []struct {
			Delta struct {
				Content   string `json:"content"`
				Reasoning string `json:"reasoning"`
				ToolCalls []struct {
					Index    int    `json:"index"`
					ID       string `json:"id"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"delta"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage *struct {
			Prompt  uint64 `json:"prompt_tokens"`
			Output  uint64 `json:"completion_tokens"`
			Details struct {
				Cached uint64 `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		} `json:"usage"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(data, &in); err != nil {
		return nil, err
	}
	if in.Error != nil {
		r.Failure = in.Error.Message
		return nil, nil
	}
	if in.Choices == nil {
		return []Event{{Kind: Raw, Text: string(data)}}, nil
	}
	if in.Usage != nil {
		r.Input, r.Cached, r.Output = in.Usage.Prompt-in.Usage.Details.Cached, in.Usage.Details.Cached, in.Usage.Output
	}
	var out []Event
	for _, choice := range in.Choices {
		out = append(out, r.piece(Thinking, choice.Delta.Reasoning)...)
		out = append(out, r.piece(Text, choice.Delta.Content)...)
		for _, c := range choice.Delta.ToolCalls {
			out = append(out, r.call(c.Index, c.ID, c.Function.Name, c.Function.Arguments)...)
		}
		if choice.FinishReason != "" {
			r.Stop = choice.FinishReason
		}
	}
	return out, nil
}

func (r *Reader) anthropic(data []byte) ([]Event, error) {
	var in struct {
		Type    string `json:"type"`
		Index   int    `json:"index"`
		Message struct {
			Usage struct {
				Input  uint64 `json:"input_tokens"`
				Cached uint64 `json:"cache_read_input_tokens"`
			} `json:"usage"`
		} `json:"message"`
		ContentBlock struct {
			Type string `json:"type"`
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"content_block"`
		Delta struct {
			Type        string `json:"type"`
			Text        string `json:"text"`
			Thinking    string `json:"thinking"`
			PartialJSON string `json:"partial_json"`
			StopReason  string `json:"stop_reason"`
		} `json:"delta"`
		Usage struct {
			Output uint64 `json:"output_tokens"`
		} `json:"usage"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(data, &in); err != nil {
		return nil, err
	}
	switch in.Type {
	case "message_start":
		r.Input, r.Cached = in.Message.Usage.Input, in.Message.Usage.Cached
	case "content_block_start":
		if in.ContentBlock.Type == "tool_use" {
			return r.call(in.Index, in.ContentBlock.ID, in.ContentBlock.Name, ""), nil
		}
	case "content_block_delta":
		switch in.Delta.Type {
		case "text_delta":
			return r.piece(Text, in.Delta.Text), nil
		case "thinking_delta":
			return r.piece(Thinking, in.Delta.Thinking), nil
		case "input_json_delta":
			return r.call(in.Index, "", "", in.Delta.PartialJSON), nil
		}
	case "message_delta":
		r.Stop, r.Output = in.Delta.StopReason, in.Usage.Output
	case "message_stop":
		r.Complete = true
	case "error":
		r.Failure = in.Error.Message
	case "content_block_stop", "ping":
	default:
		return []Event{{Kind: Raw, Text: string(data)}}, nil
	}
	return nil, nil
}
