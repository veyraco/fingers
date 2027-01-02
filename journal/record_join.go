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
	if reserved(lines[0].Kind) {
		return nil, errReserved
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
		return joinSession(orEmpty(lines[0].Session))
	case KindCompacted:
		p := orEmpty(lines[0].Compaction)
		calls, err := tryEach(p.Calls, joinModelCall)
		if err != nil {
			return nil, err
		}
		return &journalv1.Compacted{
			ThroughTurn: p.ThroughTurn,
			Summary:     []byte(p.Summary),
			Plan:        []byte(p.Plan),
			OpenPoints:  p.OpenPoints,
			Changes: each(p.Changes, func(c changePart) *journalv1.MadeChange {
				return &journalv1.MadeChange{Key: c.Key, Tool: c.Tool, Target: c.Target, State: c.State}
			}),
			Files: p.Files,
			Calls: calls,
		}, nil
	case KindWithdrawn:
		p := orEmpty(lines[0].Withdrawn)
		out := &journalv1.Withdrawn{Turn: p.Turn, Silent: p.Silent}
		if p.Call != nil {
			call, err := joinModelCall(*p.Call)
			if err != nil {
				return nil, err
			}
			out.Call = call
		}
		return out, nil
	case KindMove:
		p := orEmpty(lines[0].Move)
		return &journalv1.Move{
			Number: p.Number,
			Kind:   p.Kind,
			Moment: p.Moment,
			Calls: each(p.Calls, func(c hostCallPart) *journalv1.HostCall {
				return &journalv1.HostCall{Tool: c.Tool, Arguments: []byte(c.Arguments)}
			}),
			Opening: each(p.Opening, func(o openingPart) *journalv1.OpeningPart {
				return &journalv1.OpeningPart{Kind: o.Kind, Role: o.Role, Label: o.Label, Text: []byte(o.Text)}
			}),
			OpeningCut: p.OpeningCut,
			StepLimit:  p.StepLimit,
			Points:     p.Points,
			Question:   []byte(p.Question),
			Notices:    joinNotices(p.Notices),
		}, nil
	case KindFlags:
		p := orEmpty(lines[0].Flags)
		return &journalv1.Flags{PrivateRead: p.PrivateRead, Hosts: p.Hosts, MachinesReplaced: p.MachinesReplaced}, nil
	case KindScriptCalls:
		return joinScriptCalls(orEmpty(lines[0].ScriptCalls))
	case KindPark:
		p := orEmpty(lines[0].Park)
		return &journalv1.Park{
			Reason:          p.Reason,
			DueAt:           joinTime(p.DueAt),
			CheckpointRef:   p.Checkpoint,
			IntervalSegment: p.IntervalSegment,
			Note:            p.Note,
			Earlier:         p.Earlier,
			EarlierCount:    p.EarlierCount,
		}, nil
	case KindClose:
		return joinClose(orEmpty(lines[0].Close))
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
		LostPart:        p.LostPart,
	}
	if p.LastAccepted != nil {
		m.LastAccepted = &journalv1.Position{Epoch: p.LastAccepted.Epoch, Number: p.LastAccepted.Number}
	}
	if p.Start == nil {
		return m, nil
	}
	m.Start = &journalv1.StartContext{
		MemoryLate: p.Start.MemoryLate, GapSeconds: p.Start.GapSeconds, PrivateRead: p.Start.PrivateRead, Hosts: p.Start.Hosts,
		OpeningCut: p.Start.OpeningCut,
	}
	for _, o := range p.Start.Opening {
		m.Start.Opening = append(m.Start.Opening,
			&journalv1.OpeningPart{Kind: o.Kind, Role: o.Role, Label: o.Label, Text: []byte(o.Text)})
	}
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
		Pool:          p.Pool,
		ThinkingLevel: p.ThinkingLevel,
		StopReason:    p.StopReason,
		HostMove:      p.HostMove,
		Notices:       joinNotices(p.Notices),
		SystemChanges: each(p.SystemChanges, joinSystemChange),
		Usage:         joinUsage(p.Usage),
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

func joinUsage(u *usagePart) *journalv1.Usage {
	if u == nil {
		return nil
	}
	return &journalv1.Usage{
		Input:          u.Input,
		CachedInput:    u.CachedInput,
		CacheWrite:     u.CacheWrite,
		CacheWriteLong: u.CacheWriteLong,
		Output:         u.Output,
		Reasoning:      u.Reasoning,
		Estimated:      u.Estimated,
		AiCreditsMilli: u.AICreditsMilli,
	}
}

func joinModelCall(p modelCallPart) (*journalv1.ModelCall, error) {
	callID, err := idBytes(p.Call)
	if err != nil {
		return nil, err
	}
	connectionID, err := idBytes(p.Connection)
	if err != nil {
		return nil, err
	}
	return &journalv1.ModelCall{CallId: callID, ConnectionId: connectionID, Model: p.Model, Usage: joinUsage(p.Usage)}, nil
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
		PlannedTool:    p.PlannedTool,
		Counted:        p.Counted,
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
		r, err := joinResult(*p)
		if err != nil {
			return nil, err
		}
		m.Turn = p.Turn
		m.Results = append(m.Results, r)
	}
	return m, nil
}

func joinResult(p toolResultPart) (*journalv1.CallResult, error) {
	order, err := idBytes(p.WaitFor)
	if err != nil {
		return nil, err
	}
	r := &journalv1.CallResult{
		Number:    p.Number,
		Status:    p.Status,
		Label:     p.Label,
		Truncated: p.Truncated,
		Reused:    p.Reused,
		Details:   []byte(p.Details),
		WaitFor:   order,
		Aborted:   p.Aborted,
		Replaces:  p.Replaces,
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
	return r, nil
}

func joinScriptCalls(p *scriptCallsPart) (proto.Message, error) {
	calls, err := tryEach(p.Calls, func(c scriptCallPart) (*journalv1.ScriptCall, error) {
		out := &journalv1.ScriptCall{ExternalId: c.ExternalID, Origin: c.Origin}
		if c.Call == nil {
			return out, nil
		}
		call, err := joinToolCall(c.Call)
		out.Call = call
		return out, err
	})
	if err != nil {
		return nil, err
	}
	results, err := tryEach(p.Results, joinResult)
	if err != nil {
		return nil, err
	}
	return &journalv1.ScriptCalls{
		Turn: p.Turn, Parent: p.Parent, Calls: calls, Results: results, PrivateRead: p.PrivateRead, Hosts: p.Hosts,
		StartNowMs: p.StartNowMS, StartSeed: p.StartSeed, StartLocale: p.StartLocale, StartTimeZone: p.StartTimeZone,
		ElapsedMs: p.ElapsedMS,
	}, nil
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

func joinSession(p *sessionPart) (proto.Message, error) {
	pictures, err := tryEach(p.Pictures, func(c sessionPicturePart) (*journalv1.SessionPicture, error) {
		out := &journalv1.SessionPicture{Entry: c.Entry, Offset: c.Offset}
		if c.Image == nil {
			return out, nil
		}
		image, err := joinImage(c.Image)
		out.Image = image
		return out, err
	})
	if err != nil {
		return nil, err
	}
	return &journalv1.SessionEntries{
		Entries: each(p.Entries, func(e sessionEntryPart) *journalv1.SessionEntry {
			return &journalv1.SessionEntry{Type: e.Type, Id: e.ID, ParentId: e.Parent, At: joinTime(e.At), Raw: []byte(e.Line)}
		}),
		Pictures: pictures,
	}, nil
}

func joinClose(p *closePart) (proto.Message, error) {
	digest, err := hexBytes(p.EvidenceDigest)
	if err != nil {
		return nil, err
	}
	m := &journalv1.Close{
		Outcome: p.Outcome, EvidenceRef: p.Evidence, OrderState: p.OrderState, EvidenceDigest: digest, DueAt: joinTime(p.DueAt),
		DueKind: p.DueKind, CheckpointRef: p.Checkpoint, FailureFingerprint: p.FailureFingerprint,
	}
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
	m.Limit = p.Limit
	if r := p.Report; r != nil {
		m.Report = &journalv1.RunReport{Turns: r.Turns, ToolCalls: r.ToolCalls}
		for _, l := range r.ModelUse {
			connection, err := idBytes(l.Connection)
			if err != nil {
				return nil, err
			}
			m.Report.ModelUse = append(m.Report.ModelUse, &journalv1.ModelLine{
				ConnectionId: connection, Model: l.Model, Calls: l.Calls, Input: l.Input, CachedInput: l.CachedInput,
				CacheWrite: l.CacheWrite, CacheWriteLong: l.CacheWriteLong, Output: l.Output, Reasoning: l.Reasoning,
				AiCreditsMilli: l.AICreditsMilli, Estimated: l.Estimated,
			})
		}
		for _, l := range r.ToolUse {
			m.Report.ToolUse = append(m.Report.ToolUse, &journalv1.ToolLine{Name: l.Name, Calls: l.Calls})
		}
	}
	if f := p.Failure; f != nil {
		m.Failure = &journalv1.Failure{Class: f.Class, Code: f.Code, Tool: f.Tool, ObjectKind: f.ObjectKind}
	}
	return m, nil
}

func joinContent(content []contentPart) ([]*journalv1.ContentPart, error) {
	var parts []*journalv1.ContentPart
	for _, c := range content {
		part := &journalv1.ContentPart{}
		switch c.Type {
		case contentText:
			part.Part = &journalv1.ContentPart_Text{Text: []byte(c.Text)}
		case contentImage:
			image, err := joinImage(orEmpty(c.Image))
			if err != nil {
				return nil, err
			}
			part.Part = &journalv1.ContentPart_Image{Image: image}
		}
		parts = append(parts, part)
	}
	return parts, nil
}

func joinImage(p *imagePart) (*journalv1.ImageRef, error) {
	hash, err := hexBytes(p.Hash)
	if err != nil {
		return nil, err
	}
	return &journalv1.ImageRef{MediaType: p.MediaType, Size: p.Size, Hash: hash, Locator: p.Locator}, nil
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

// tryEach is each for a function that can fail.
func tryEach[A, B any](list []A, f func(A) (B, error)) ([]B, error) {
	var out []B
	for _, a := range list {
		b, err := f(a)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, nil
}

// orEmpty spares the callers a check: a payload that is missing reads as an empty one.
func orEmpty[T any](p *T) *T {
	if p == nil {
		return new(T)
	}
	return p
}
