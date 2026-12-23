package journal

import (
	"encoding/hex"
	"fmt"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/veyraco/fingers/core"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
)

// join returns the plain body that the lines of one entry stand for: the body they carry, or
// else the message that split took apart.
func join(lines []recordLine) ([]byte, error) {
	if len(lines) == 0 {
		return nil, fmt.Errorf("%w: entry without lines", ErrRecord)
	}
	if lines[0].Body != nil {
		return lines[0].Body, nil
	}
	body, err := joinBody(lines)
	if err != nil {
		return nil, err
	}
	if body == nil { // a kind this version does not know, with an empty body
		return nil, nil
	}
	return marshal(body)
}

func joinBody(lines []recordLine) (proto.Message, error) {
	switch lines[0].Kind {
	case KindOpen:
		return joinOpen(lines)
	case KindAnswer:
		return joinAnswer(lines)
	case KindResults:
		return joinResults(lines)
	case KindSteer:
		return joinSteer(lines)
	case KindSession:
		return joinSession(orEmpty(lines[0].Session)), nil
	case KindCompacted:
		p := orEmpty(lines[0].Compaction)
		return &journalv1.Compacted{
			ThroughTurn: p.ThroughTurn,
			Summary:     []byte(p.Summary),
			Plan:        []byte(p.Plan),
			OpenPoints:  p.OpenPoints,
			Changes: each(p.Changes, func(c changePart) *journalv1.MadeChange {
				return &journalv1.MadeChange{Key: c.Key, Tool: c.Tool, Target: c.Target, State: c.State}
			}),
			Files: p.Files,
		}, nil
	case KindFlags:
		p := orEmpty(lines[0].Flags)
		return &journalv1.Flags{PrivateRead: p.PrivateRead, Hosts: p.Hosts}, nil
	case KindSDK:
		p := orEmpty(lines[0].SDK)
		return &journalv1.SdkEntries{Sequence: p.Sequence, Entries: p.Entries, OpenCallIds: p.OpenCallIDs}, nil
	case KindLoopStart:
		return &journalv1.LoopStart{Notices: joinNotices(orEmpty(lines[0].LoopStart).Notices)}, nil
	case KindPark:
		p := orEmpty(lines[0].Park)
		return &journalv1.Park{
			Reason:          p.Reason,
			DueAt:           joinTime(p.DueAt),
			CheckpointRef:   p.Checkpoint,
			IntervalSegment: p.IntervalSegment,
			Note:            p.Note,
		}, nil
	case KindClose:
		return joinClose(orEmpty(lines[0].Close)), nil
	}
	return nil, nil
}

func joinOpen(lines []recordLine) (proto.Message, error) {
	p := orEmpty(lines[0].Open)
	copyID, err := idBytes(p.Copy)
	if err != nil {
		return nil, err
	}
	manifest, err := hexBytes(p.Manifest)
	if err != nil {
		return nil, err
	}
	m := &journalv1.Open{
		CopyId:          copyID,
		Reason:          journalv1.OpenReason(p.Reason),
		Attempt:         p.Attempt,
		ManifestHash:    manifest,
		IntervalSegment: p.IntervalSegment,
	}
	if p.LastAccepted != nil {
		m.LastAccepted = &journalv1.Position{Epoch: p.LastAccepted.Epoch, Number: p.LastAccepted.Number}
	}
	if p.Start == nil {
		return m, nil
	}
	m.Start = &journalv1.StartContext{MemoryLate: p.Start.MemoryLate}
	for i := range lines[1:] {
		message := orEmpty(lines[1+i].Message)
		switch message.Name {
		case nameMemory:
			m.Start.MemoryCore = []byte(textOf(message.Content))
		case nameOrder:
			m.Start.OrderMessage = []byte(textOf(message.Content))
		case nameOrderContent:
			if m.Start.OrderContent, err = joinContent(message.Content); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("%w: message %q in an open entry", ErrRecord, message.Name)
		}
	}
	return m, nil
}

// textOf returns the text of a message that consists of one text.
func textOf(content []contentPart) string {
	if len(content) == 0 {
		return ""
	}
	return content[0].Text
}

func joinAnswer(lines []recordLine) (proto.Message, error) {
	p := orEmpty(lines[0].Message)
	callID, err := idBytes(p.Call)
	if err != nil {
		return nil, err
	}
	connectionID, err := idBytes(p.Connection)
	if err != nil {
		return nil, err
	}
	m := &journalv1.Answer{
		Turn:          p.Turn,
		CallId:        callID,
		ConnectionId:  connectionID,
		Family:        p.Family,
		Model:         p.Model,
		ThinkingLevel: p.ThinkingLevel,
		StopReason:    p.StopReason,
		Notices:       joinNotices(p.Notices),
		SystemChanges: each(p.SystemChanges, joinSystemChange),
	}
	if u := p.Usage; u != nil {
		m.Usage = &journalv1.Usage{
			Input:          u.Input,
			CachedInput:    u.CachedInput,
			CacheWrite:     u.CacheWrite,
			CacheWriteLong: u.CacheWriteLong,
			Output:         u.Output,
			Reasoning:      u.Reasoning,
			Estimated:      u.Estimated,
		}
	}
	calls := lines[1:]
	for _, c := range p.Content {
		part := &journalv1.AnswerPart{Signature: c.Signature}
		switch c.Type {
		case contentText:
			part.Part = &journalv1.AnswerPart_Text{Text: []byte(c.Text)}
		case contentReasoning:
			part.Part = &journalv1.AnswerPart_Reasoning{Reasoning: &journalv1.Reasoning{
				Text: []byte(c.Text), Opaque: c.Opaque, Redacted: c.Redacted,
			}}
		case contentToolCall:
			if len(calls) == 0 || calls[0].ToolCall == nil {
				return nil, fmt.Errorf("%w: a tool call has no line", ErrRecord)
			}
			call, err := joinToolCall(calls[0].ToolCall)
			if err != nil {
				return nil, err
			}
			part.Part, calls = &journalv1.AnswerPart_ToolCall{ToolCall: call}, calls[1:]
		}
		m.Parts = append(m.Parts, part)
	}
	if len(calls) > 0 {
		return nil, fmt.Errorf("%w: a line that the answer does not name", ErrRecord)
	}
	return m, nil
}

func joinToolCall(p *toolCallPart) (*journalv1.ToolCall, error) {
	digest, err := hexBytes(p.Digest)
	if err != nil {
		return nil, err
	}
	return &journalv1.ToolCall{
		Number:         p.Number,
		ProviderId:     p.ProviderID,
		Tool:           p.Tool,
		Namespace:      p.Namespace,
		Arguments:      []byte(p.Arguments),
		ArgumentsError: p.ArgumentsError,
		Key:            p.Key,
		Digest:         digest,
		Effect:         p.Effect,
		Scope:          p.Scope,
		Target:         p.Target,
	}, nil
}

func joinSystemChange(p systemChangePart) *journalv1.SystemChange {
	return &journalv1.SystemChange{
		Text: []byte(p.Text),
		Sections: each(p.Sections, func(s sectionPart) *journalv1.PromptSection {
			return &journalv1.PromptSection{Name: s.Name, Text: []byte(s.Text), Removed: s.Removed}
		}),
		ToolsAdded: each(p.ToolsAdded, func(d definitionPart) *journalv1.ToolDefinition {
			return &journalv1.ToolDefinition{Name: d.Name, Description: d.Description, Schema: []byte(d.Schema), Strict: d.Strict}
		}),
		ToolsRemoved: p.ToolsRemoved,
	}
}

func joinResults(lines []recordLine) (proto.Message, error) {
	m := &journalv1.Results{}
	for i := range lines {
		if p := lines[i].Results; p != nil {
			m.Turn, m.PrivateRead, m.Hosts, m.Notices = p.Turn, p.PrivateRead, p.Hosts, joinNotices(p.Notices)
			continue
		}
		p := orEmpty(lines[i].ToolResult)
		r := &journalv1.CallResult{
			Number:    p.Number,
			Status:    p.Status,
			Label:     p.Label,
			Truncated: p.Truncated,
			Reused:    p.Reused,
			Details:   []byte(p.Details),
		}
		switch {
		case p.Text != nil:
			r.Content = &journalv1.CallResult_Body{Body: []byte(*p.Text)}
		case p.Object != "":
			r.Content = &journalv1.CallResult_ObjectKey{ObjectKey: p.Object}
		case len(p.Content) > 0:
			parts, err := joinContent(p.Content)
			if err != nil {
				return nil, err
			}
			r.Content = &journalv1.CallResult_Parts{Parts: &journalv1.ContentParts{Parts: parts}}
		}
		m.Turn = p.Turn
		m.Results = append(m.Results, r)
	}
	return m, nil
}

func joinSteer(lines []recordLine) (proto.Message, error) {
	m := &journalv1.Steer{}
	for i := range lines {
		p := lines[i].Correction
		if p == nil { // the only line of an entry without signals
			continue
		}
		id, err := idBytes(p.Signal)
		if err != nil {
			return nil, err
		}
		content, err := joinContent(p.Content)
		if err != nil {
			return nil, err
		}
		m.Signals = append(m.Signals, &journalv1.AppliedSignal{
			SignalId: id, Kind: p.Kind, Text: []byte(p.Text), Content: content, SentBy: p.SentBy,
		})
	}
	return m, nil
}

func joinSession(p *sessionPart) proto.Message {
	return &journalv1.SessionEntries{
		Entries: each(p.Entries, func(e sessionEntryPart) *journalv1.SessionEntry {
			return &journalv1.SessionEntry{Type: e.Type, Id: e.ID, ParentId: e.Parent, At: joinTime(e.At), Raw: []byte(e.Line)}
		}),
	}
}

func joinClose(p *closePart) proto.Message {
	m := &journalv1.Close{Outcome: p.Outcome, EvidenceRef: p.Evidence}
	if t := p.Totals; t != nil {
		m.Totals = &journalv1.Totals{
			Turns:       t.Turns,
			ToolCalls:   t.ToolCalls,
			Changes:     t.Changes,
			Input:       t.Input,
			CachedInput: t.CachedInput,
			CacheWrite:  t.CacheWrite,
			Output:      t.Output,
		}
	}
	return m
}

func joinContent(content []contentPart) ([]*journalv1.ContentPart, error) {
	var parts []*journalv1.ContentPart
	for _, c := range content {
		part := &journalv1.ContentPart{}
		switch c.Type {
		case contentText:
			part.Part = &journalv1.ContentPart_Text{Text: []byte(c.Text)}
		case contentImage:
			image := orEmpty(c.Image)
			hash, err := hexBytes(image.Hash)
			if err != nil {
				return nil, err
			}
			part.Part = &journalv1.ContentPart_Image{Image: &journalv1.ImageRef{
				MediaType: image.MediaType, Size: image.Size, Hash: hash, Locator: image.Locator,
			}}
		}
		parts = append(parts, part)
	}
	return parts, nil
}

func joinNotices(notices []noticePart) []*journalv1.Notice {
	return each(notices, func(n noticePart) *journalv1.Notice {
		return &journalv1.Notice{Kind: journalv1.NoticeKind(n.Kind), Text: []byte(n.Text)}
	})
}

func joinTime(t *time.Time) *timestamppb.Timestamp {
	if t == nil {
		return nil
	}
	return timestamppb.New(*t)
}

// idBytes reads the text form of an id; no text gives no bytes.
func idBytes(text string) ([]byte, error) {
	if text == "" {
		return nil, nil
	}
	id, err := core.ParseID[[16]byte](text)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrRecord, err)
	}
	return id[:], nil
}

func hexBytes(text string) ([]byte, error) {
	b, err := hex.DecodeString(text)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrRecord, err)
	}
	return b, nil
}

// orEmpty spares the callers a check: a payload that is missing reads as an empty one.
func orEmpty[T any](p *T) *T {
	if p == nil {
		return new(T)
	}
	return p
}
