package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/rpc"
	"github.com/veyraco/fingers/session"
)

// The types of the entries that this program writes.
const (
	entryMessage    = "message"
	entryCustom     = "custom"
	entryCompaction = "compaction"
	entryUsage      = "usage"
)

// object is a JSON object that is written in this program.
type object = map[string]any

// encode writes a value as JSON on one line. Unlike json.Marshal it keeps <, > and & as they are, so a text of the
// conversation has the same bytes in the events, in the session file and in the next model call.
func encode(v any) (json.RawMessage, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// conversation is the session as its file holds it. An entry never changes after it was added, and every new one follows the
// last one, so the entries are one branch from the place where this program took over. Its owner holds the lock.
type conversation struct {
	header  session.Header
	entries []session.Entry
	leaf    string
	prefix  string // of the ids made here; new for every conversation that is opened, so that no id comes twice
	made    int
}

// add makes an entry with these members and returns it. at is its time.
func (c *conversation) add(kind string, at time.Time, members object) (session.Entry, error) {
	id := c.nextID()
	c.made++
	e := session.Entry{Type: kind, ID: id, ParentID: c.leaf, At: at}
	all := object{"type": kind, "id": e.ID, "parentId": nil, "timestamp": at.UTC().Format("2006-01-02T15:04:05.000Z")}
	if c.leaf != "" {
		all["parentId"] = c.leaf
	}
	for name, value := range members {
		all[name] = value
	}
	raw, err := encode(all)
	if err != nil {
		return e, err
	}
	e.Raw = raw
	c.entries, c.leaf = append(c.entries, e), e.ID
	return e, nil
}

// nextID returns the id of the entry that add makes next.
func (c *conversation) nextID() string { return fmt.Sprintf("%s-%d", c.prefix, c.made+1) }

// branch returns the entries from the first one to the leaf. An imported session can have other branches beside it.
func (c *conversation) branch() (out []*session.Entry) {
	at := make(map[string]int, len(c.entries))
	for i := range c.entries {
		if c.entries[i].ID != "" {
			at[c.entries[i].ID] = i
		}
	}
	for id := c.leaf; id != ""; {
		i, ok := at[id]
		if !ok {
			break
		}
		delete(at, id) // an entry of a ring comes once
		out = append(out, &c.entries[i])
		id = c.entries[i].ParentID
	}
	slices.Reverse(out)
	return out
}

// messages returns the messages that the next model call gets, each as the file holds it: those of the branch, and from the
// last compaction on its summary in the place of what it replaced.
func (c *conversation) messages() []json.RawMessage {
	branch, out := c.branch(), []json.RawMessage{}
	first := 0
	for i, e := range slices.Backward(branch) {
		if e.Type != entryCompaction {
			continue
		}
		var made struct {
			Summary string `json:"summary"`
			Kept    string `json:"firstKeptEntryId"`
		}
		if json.Unmarshal(e.Raw, &made) != nil {
			break
		}
		summary, err := encode(object{
			"role": "compactionSummary", "summary": made.Summary, "tokensBefore": 0, "timestamp": e.At.UnixMilli(),
		})
		if err == nil {
			out = append(out, summary)
		}
		first = i + 1
		if kept := slices.IndexFunc(branch, func(e *session.Entry) bool { return e.ID == made.Kept }); kept >= 0 {
			first = kept
		}
		break
	}
	for _, e := range branch[first:] {
		var entry struct {
			Message json.RawMessage `json:"message"`
		}
		if e.Type == entryMessage && json.Unmarshal(e.Raw, &entry) == nil && len(entry.Message) > 0 {
			out = append(out, entry.Message)
		}
	}
	return out
}

// memory returns the memory that the conversation holds: that of the last entry of it.
func (c *conversation) memory() *rpc.Memory {
	for _, e := range slices.Backward(c.branch()) {
		var entry struct {
			CustomType string      `json:"customType"`
			Data       *rpc.Memory `json:"data"`
		}
		if e.Type == entryCustom && json.Unmarshal(e.Raw, &entry) == nil && entry.CustomType == rpc.MemoryEntry {
			return entry.Data
		}
	}
	return nil
}

// carried returns the conversation as blocks for the next job. The system texts stay out: a session from elsewhere has its own
// in it, and the job gets the one of this program.
//
// A summary goes on as a message with the same words. As a summary it would be taken for one that the journal of the job has,
// and the next compaction would drop it without reading it.
func (c *conversation) carried() ([]dialect.Block, error) {
	blocks, err := session.Project(c.entries, c.leaf)
	blocks = slices.DeleteFunc(blocks, func(b dialect.Block) bool { return b.Kind == dialect.BlockSystem })
	for i := range blocks {
		if blocks[i].Kind == dialect.BlockSummary {
			blocks[i].Kind = dialect.BlockUser
		}
	}
	return blocks, err
}

// price returns what a model call cost, in the form of a session file.
func price(u dialect.Usage, c rpc.Cost) object {
	in, out := float64(u.Input)*c.Input/1e6, float64(u.Output)*c.Output/1e6
	read, write := float64(u.CachedInput)*c.CacheRead/1e6, float64(u.CacheWrite)*c.CacheWrite/1e6
	return object{
		"input": u.Input, "output": u.Output, "cacheRead": u.CachedInput, "cacheWrite": u.CacheWrite,
		"totalTokens": u.Input + u.Output + u.CachedInput + u.CacheWrite,
		"cost":        object{"input": in, "output": out, "cacheRead": read, "cacheWrite": write, "total": in + out + read + write},
	}
}

// use is what one call for a summary used.
type use struct {
	model model
	usage dialect.Usage
}

// byWriter parts the calls for a summary into those of the model that wrote it, which is that of the last call, and
// those of other models. So no use is named after a model that did not make it.
func byWriter(uses []use) (writer, others []use) {
	if len(uses) == 0 {
		return nil, nil
	}
	last := uses[len(uses)-1].model.alias()
	for _, u := range uses {
		if u.model.alias() == last {
			writer = append(writer, u)
		} else {
			others = append(others, u)
		}
	}
	return writer, others
}

// sumOf returns the use of several calls in the form of a session file. Each has the price of its own model.
func sumOf(uses []use) object {
	total := price(dialect.Usage{}, rpc.Cost{})
	costs := total["cost"].(object)
	for _, u := range uses {
		one := price(u.usage, u.model.Cost)
		for name, n := range one {
			if n, ok := n.(uint64); ok {
				total[name] = total[name].(uint64) + n
			}
		}
		for name, n := range one["cost"].(object) {
			costs[name] = costs[name].(float64) + n.(float64)
		}
	}
	return total
}

// apis are the names of the request families in a session file.
var apis = map[string]string{dialect.OpenAIChat: "openai-completions", dialect.AnthropicMessages: "anthropic-messages"}

// answerMessage is an answer of the model as a session file holds it. fault is why it failed, or empty.
func answerMessage(m model, level string, b *dialect.Block, u dialect.Usage, stop dialect.StopReason, fault string, at time.Time) object {
	parts := []any{}
	for _, p := range b.Parts {
		part := object{}
		switch p.Kind {
		case dialect.AnswerText:
			if len(p.Text) == 0 && len(p.Opaque) == 0 {
				continue // a failed answer has one empty text
			}
			part = object{"type": "text", "text": string(p.Text)}
			if len(p.Opaque) > 0 {
				part["textSignature"] = string(p.Opaque)
			}
		case dialect.AnswerReasoning:
			part = object{"type": "thinking", "thinking": string(p.Text)}
			if len(p.Opaque) > 0 {
				part["thinkingSignature"] = string(p.Opaque)
			}
			if p.Redacted {
				part["redacted"] = true
			}
		case dialect.AnswerToolCall:
			part = object{"type": "toolCall", "id": p.CallID, "name": p.Tool, "arguments": argumentsOf(p.Arguments)}
			if len(p.Opaque) > 0 {
				part["thoughtSignature"] = string(p.Opaque)
			}
			if p.Namespace != "" {
				part["namespace"] = p.Namespace
			}
			if p.ArgumentsError != "" {
				part["argumentsError"] = p.ArgumentsError
			}
		}
		parts = append(parts, part)
	}
	out := object{
		"role": "assistant", "content": parts, "api": apis[m.Family], "provider": m.Provider, "model": m.ID,
		"usage": price(u, m.Cost), "stopReason": stopWord(stop), "timestamp": at.UnixMilli(),
	}
	if level != "" {
		out["thinkingLevel"] = level
	}
	if fault != "" {
		out["errorMessage"] = fault
	}
	return out
}

// argumentsOf returns the arguments of a call as an object, which the format wants also for a call that has none.
func argumentsOf(raw []byte) json.RawMessage {
	var members map[string]json.RawMessage
	if json.Unmarshal(raw, &members) != nil || members == nil {
		return json.RawMessage("{}")
	}
	return raw
}

func stopWord(stop dialect.StopReason) string {
	switch stop {
	case dialect.StopToolCalls:
		return "toolUse"
	case dialect.StopMaxOutput, dialect.StopTimeLimit, dialect.StopWindow:
		return "length"
	case dialect.StopFailed:
		return "error"
	case dialect.StopCancelled:
		return "aborted"
	}
	return "stop"
}

// pictures gives the bytes of a picture that a block only refers to.
type pictures func(dialect.ImageRef) ([]byte, error)

// contentOf writes a content as a session file holds it. A message without a picture is a plain text.
func contentOf(text []byte, content []dialect.ContentPart, get pictures) ([]any, error) {
	if len(content) == 0 {
		return []any{object{"type": "text", "text": string(text)}}, nil
	}
	out := make([]any, 0, len(content))
	for _, p := range content {
		if p.Kind != dialect.ContentImage {
			out = append(out, object{"type": "text", "text": string(p.Text)})
			continue
		}
		if get == nil {
			return nil, errors.New("a picture whose bytes are not here")
		}
		data, err := get(p.Image)
		if err != nil {
			return nil, err
		}
		out = append(out, object{"type": "image", "data": base64.StdEncoding.EncodeToString(data), "mimeType": p.Image.MediaType})
	}
	return out, nil
}

// userMessage is a message of a person.
func userMessage(b *dialect.Block, get pictures, at time.Time) (object, error) {
	message := object{"role": "user", "content": string(b.Text), "timestamp": at.UnixMilli()}
	if len(b.Content) > 0 {
		content, err := contentOf(nil, b.Content, get)
		if err != nil {
			return nil, err
		}
		message["content"] = content
	}
	return message, nil
}

// resultMessage is the result of a tool call. details is a JSON object, or empty.
func resultMessage(r dialect.CallResult, details []byte, get pictures, at time.Time) (object, error) {
	content, err := contentOf(r.Body, r.Content, get)
	return object{
		"role": "toolResult", "toolCallId": r.CallID, "toolName": r.Tool, "content": content, "details": argumentsOf(details),
		"isError": r.Failed, "timestamp": at.UnixMilli(),
	}, err
}
