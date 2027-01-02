package journal

import (
	"encoding/hex"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/veyraco/fingers/core"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
)

// split returns the lines of a body, without position. What a line cannot say exactly (text
// that is not UTF-8, an id of another length) it leaves out or changes: packEntry finds the
// difference and adds the body. An open entry always gives its own line first.
func split(body proto.Message) []recordLine {
	switch m := body.(type) {
	case *journalv1.Open:
		return splitOpen(m)
	case *journalv1.Answer:
		return splitAnswer(m)
	case *journalv1.Results:
		return splitResults(m)
	case *journalv1.Steer:
		return each(m.GetSignals(), func(s *journalv1.AppliedSignal) recordLine {
			return recordLine{Type: lineCorrection, Correction: &correctionPart{
				Signal:  uuidText(s.GetSignalId()),
				Kind:    s.GetKind(),
				Text:    string(s.GetText()),
				Content: splitContent(s.GetContent()),
				SentBy:  s.GetSentBy(),
			}}
		})
	case *journalv1.Compacted:
		return []recordLine{{Type: lineCompaction, Compaction: &compactionPart{
			ThroughTurn: m.GetThroughTurn(),
			Summary:     string(m.GetSummary()),
			Plan:        string(m.GetPlan()),
			OpenPoints:  m.GetOpenPoints(),
			Changes: each(m.GetChanges(), func(c *journalv1.MadeChange) changePart {
				return changePart{Key: c.GetKey(), Tool: c.GetTool(), Target: c.GetTarget(), State: c.GetState()}
			}),
			Files: m.GetFiles(),
			Calls: each(m.GetCalls(), func(c *journalv1.ModelCall) modelCallPart {
				return modelCallPart{
					Call: uuidText(c.GetCallId()), Connection: uuidText(c.GetConnectionId()), Model: c.GetModel(), Usage: splitUsage(c.GetUsage()),
				}
			}),
		}}}
	case *journalv1.Withdrawn:
		part := &withdrawnPart{Turn: m.GetTurn(), Silent: m.GetSilent()}
		if c := m.GetCall(); c != nil {
			part.Call = &modelCallPart{
				Call: uuidText(c.GetCallId()), Connection: uuidText(c.GetConnectionId()), Model: c.GetModel(), Usage: splitUsage(c.GetUsage()),
			}
		}
		return []recordLine{{Type: lineMeta, Withdrawn: part}}
	case *journalv1.Move:
		return []recordLine{{Type: lineMeta, Move: &movePart{
			Number: m.GetNumber(),
			Kind:   m.GetKind(),
			Moment: m.GetMoment(),
			Calls: each(m.GetCalls(), func(c *journalv1.HostCall) hostCallPart {
				return hostCallPart{Tool: c.GetTool(), Arguments: string(c.GetArguments())}
			}),
			Opening: each(m.GetOpening(), func(p *journalv1.OpeningPart) openingPart {
				return openingPart{Kind: p.GetKind(), Role: p.GetRole(), Label: p.GetLabel(), Text: string(p.GetText())}
			}),
			OpeningCut: m.GetOpeningCut(),
			StepLimit:  m.GetStepLimit(),
			Points:     m.GetPoints(),
			Question:   string(m.GetQuestion()),
			Notices:    splitNotices(m.GetNotices()),
		}}}
	case *journalv1.Flags:
		return []recordLine{{Type: lineMeta, Flags: &flagsPart{
			PrivateRead: m.GetPrivateRead(), Hosts: m.GetHosts(), MachinesReplaced: m.GetMachinesReplaced(),
		}}}
	case *journalv1.ScriptCalls:
		return []recordLine{{Type: lineMeta, ScriptCalls: &scriptCallsPart{
			Turn:   m.GetTurn(),
			Parent: m.GetParent(),
			Calls: each(m.GetCalls(), func(c *journalv1.ScriptCall) scriptCallPart {
				part := scriptCallPart{ExternalID: c.GetExternalId(), Origin: c.GetOrigin()}
				if c.GetCall() != nil {
					part.Call = splitToolCall(0, c.GetCall())
				}
				return part
			}),
			Results:     each(m.GetResults(), func(r *journalv1.CallResult) toolResultPart { return *splitResult(0, r) }),
			PrivateRead: m.GetPrivateRead(),
			Hosts:       m.GetHosts(),
			StartNowMS:  m.GetStartNowMs(), StartSeed: m.GetStartSeed(), StartLocale: m.GetStartLocale(),
			StartTimeZone: m.GetStartTimeZone(), ElapsedMS: m.GetElapsedMs(),
		}}}
	case *journalv1.Park:
		return []recordLine{{Type: lineMeta, Park: &parkPart{
			Reason:          m.GetReason(),
			DueAt:           splitTime(m.GetDueAt()),
			Checkpoint:      m.GetCheckpointRef(),
			IntervalSegment: m.GetIntervalSegment(),
			Note:            m.GetNote(),
			Earlier:         m.GetEarlier(),
			EarlierCount:    m.GetEarlierCount(),
		}}}
	case *journalv1.Close:
		return []recordLine{{Type: lineClose, Close: splitClose(m)}}
	case *journalv1.SessionEntries:
		return []recordLine{{Type: lineMeta, Session: &sessionPart{
			Entries: each(m.GetEntries(), func(e *journalv1.SessionEntry) sessionEntryPart {
				return sessionEntryPart{
					Type:   e.GetType(),
					ID:     e.GetId(),
					Parent: e.GetParentId(),
					At:     splitTime(e.GetAt()),
					Line:   string(e.GetRaw()),
				}
			}),
			Pictures: each(m.GetPictures(), func(p *journalv1.SessionPicture) sessionPicturePart {
				part := sessionPicturePart{Entry: p.GetEntry(), Offset: p.GetOffset()}
				if p.GetImage() != nil {
					part.Image = splitImage(p.GetImage())
				}
				return part
			}),
		}}}
	}
	return nil
}

func splitOpen(m *journalv1.Open) []recordLine {
	open := &openPart{
		Copy:            uuidText(m.GetCopyId()),
		Reason:          int32(m.GetReason()),
		Attempt:         m.GetAttempt(),
		Manifest:        hex.EncodeToString(m.GetManifestHash()),
		IntervalSegment: m.GetIntervalSegment(),
		LostPart:        m.GetLostPart(),
	}
	if p := m.GetLastAccepted(); p != nil {
		open.LastAccepted = &posPart{Epoch: p.GetEpoch(), Number: p.GetNumber()}
	}
	lines := []recordLine{{Type: lineMeta, Open: open}}
	start := m.GetStart()
	if start == nil {
		return lines
	}
	open.Start = &startPart{
		MemoryLate: start.GetMemoryLate(), GapSeconds: start.GetGapSeconds(), PrivateRead: start.GetPrivateRead(), Hosts: start.GetHosts(),
		OpeningCut: start.GetOpeningCut(),
	}
	for _, p := range start.GetOpening() {
		open.Start.Opening = append(open.Start.Opening,
			openingPart{Kind: p.GetKind(), Role: p.GetRole(), Label: p.GetLabel(), Text: string(p.GetText())})
	}
	add := func(role, name string, content []contentPart) {
		lines = append(lines, recordLine{Type: lineMessage, Message: &messagePart{Role: role, Name: name, Content: content}})
	}
	if text := start.GetMemoryCore(); len(text) > 0 {
		add(roleSystem, nameMemory, []contentPart{{Type: contentText, Text: string(text)}})
	}
	if text := start.GetOrderMessage(); len(text) > 0 {
		add(roleUser, nameOrder, []contentPart{{Type: contentText, Text: string(text)}})
	}
	if parts := start.GetOrderContent(); len(parts) > 0 {
		add(roleUser, nameOrderContent, splitContent(parts))
	}
	return lines
}

func splitAnswer(m *journalv1.Answer) []recordLine {
	message := &messagePart{
		Role:          roleAssistant,
		Turn:          m.GetTurn(),
		Call:          uuidText(m.GetCallId()),
		Connection:    uuidText(m.GetConnectionId()),
		Family:        m.GetFamily(),
		Model:         m.GetModel(),
		Pool:          m.GetPool(),
		ThinkingLevel: m.GetThinkingLevel(),
		StopReason:    m.GetStopReason(),
		Notices:       splitNotices(m.GetNotices()),
		HostMove:      m.GetHostMove(),
		SystemChanges: each(m.GetSystemChanges(), splitSystemChange),
		Usage:         splitUsage(m.GetUsage()),
	}
	lines := []recordLine{{Type: lineMessage, Message: message}}
	for _, p := range m.GetParts() {
		part := contentPart{Signature: p.GetSignature()}
		switch v := p.GetPart().(type) {
		case *journalv1.AnswerPart_Text:
			part.Type, part.Text = contentText, string(v.Text)
		case *journalv1.AnswerPart_Reasoning:
			part.Type, part.Text = contentReasoning, string(v.Reasoning.GetText())
			part.Opaque, part.Redacted = v.Reasoning.GetOpaque(), v.Reasoning.GetRedacted()
		case *journalv1.AnswerPart_ToolCall:
			part.Type = contentToolCall
			lines = append(lines, recordLine{Type: lineToolCall, ToolCall: splitToolCall(m.GetTurn(), v.ToolCall)})
		}
		message.Content = append(message.Content, part)
	}
	return lines
}

func splitUsage(u *journalv1.Usage) *usagePart {
	if u == nil {
		return nil
	}
	return &usagePart{
		Input:          u.GetInput(),
		CachedInput:    u.GetCachedInput(),
		CacheWrite:     u.GetCacheWrite(),
		CacheWriteLong: u.GetCacheWriteLong(),
		Output:         u.GetOutput(),
		Reasoning:      u.GetReasoning(),
		Estimated:      u.GetEstimated(),
		AICreditsMilli: u.AiCreditsMilli,
	}
}

func splitToolCall(turn uint32, c *journalv1.ToolCall) *toolCallPart {
	return &toolCallPart{
		Turn:           turn,
		Number:         c.GetNumber(),
		ProviderID:     c.GetProviderId(),
		Tool:           c.GetTool(),
		Namespace:      c.GetNamespace(),
		Arguments:      string(c.GetArguments()),
		ArgumentsError: c.GetArgumentsError(),
		Key:            c.GetKey(),
		Digest:         hex.EncodeToString(c.GetDigest()),
		Effect:         c.GetEffect(),
		Scope:          c.GetScope(),
		Target:         c.GetTarget(),
		PlannedTool:    c.GetPlannedTool(),
		Counted:        c.GetCounted(),
	}
}

func splitSystemChange(c *journalv1.SystemChange) systemChangePart {
	return systemChangePart{
		Text: string(c.GetText()),
		Sections: each(c.GetSections(), func(s *journalv1.PromptSection) sectionPart {
			return sectionPart{Name: s.GetName(), Text: string(s.GetText()), Removed: s.GetRemoved()}
		}),
		ToolsAdded: each(c.GetToolsAdded(), func(d *journalv1.ToolDefinition) definitionPart {
			return definitionPart{Name: d.GetName(), Description: d.GetDescription(), Schema: string(d.GetSchema()), Strict: d.GetStrict()}
		}),
		ToolsRemoved: c.GetToolsRemoved(),
	}
}

// splitResults gives one line per result, and one for the turn when the entry says more
// than its results.
func splitResults(m *journalv1.Results) []recordLine {
	lines := each(m.GetResults(), func(r *journalv1.CallResult) recordLine {
		return recordLine{Type: lineToolResult, ToolResult: splitResult(m.GetTurn(), r)}
	})
	turn := &resultsPart{
		Turn:        m.GetTurn(),
		PrivateRead: m.GetPrivateRead(),
		Hosts:       m.GetHosts(),
		Notices:     splitNotices(m.GetNotices()),
	}
	if len(lines) == 0 || turn.PrivateRead || len(turn.Hosts) > 0 || len(turn.Notices) > 0 {
		lines = append(lines, recordLine{Type: lineMeta, Results: turn})
	}
	return lines
}

func splitResult(turn uint32, r *journalv1.CallResult) *toolResultPart {
	part := &toolResultPart{
		Turn:      turn,
		Number:    r.GetNumber(),
		Status:    r.GetStatus(),
		Label:     r.GetLabel(),
		Truncated: r.GetTruncated(),
		Reused:    r.GetReused(),
		Details:   string(r.GetDetails()),
		WaitFor:   uuidText(r.GetWaitFor()),
		Aborted:   r.GetAborted(),
		Replaces:  r.GetReplaces(),
	}
	switch c := r.GetContent().(type) {
	case *journalv1.CallResult_Body:
		text := string(c.Body)
		part.Text = &text
	case *journalv1.CallResult_ObjectKey:
		part.Object = c.ObjectKey
	case *journalv1.CallResult_Parts:
		part.Content = splitContent(c.Parts.GetParts())
	}
	return part
}

func splitClose(m *journalv1.Close) *closePart {
	part := &closePart{
		Outcome: m.GetOutcome(), Evidence: m.GetEvidenceRef(), OrderState: m.GetOrderState(),
		EvidenceDigest: hex.EncodeToString(m.GetEvidenceDigest()), DueAt: splitTime(m.GetDueAt()), DueKind: m.GetDueKind(),
		Checkpoint: m.GetCheckpointRef(), FailureFingerprint: m.GetFailureFingerprint(),
	}
	if t := m.GetTotals(); t != nil {
		part.Totals = &totalsPart{
			Turns:       t.GetTurns(),
			ToolCalls:   t.GetToolCalls(),
			Changes:     t.GetChanges(),
			Input:       t.GetInput(),
			CachedInput: t.GetCachedInput(),
			CacheWrite:  t.GetCacheWrite(),
			Output:      t.GetOutput(),
		}
	}
	part.Limit = m.GetLimit()
	if r := m.GetReport(); r != nil {
		part.Report = &reportPart{
			Turns: r.GetTurns(), ToolCalls: r.GetToolCalls(),
			ModelUse: each(r.GetModelUse(), func(l *journalv1.ModelLine) modelLinePart {
				return modelLinePart{
					Connection: uuidText(l.GetConnectionId()), Model: l.GetModel(), Calls: l.GetCalls(), Input: l.GetInput(),
					CachedInput: l.GetCachedInput(), CacheWrite: l.GetCacheWrite(), CacheWriteLong: l.GetCacheWriteLong(),
					Output: l.GetOutput(), Reasoning: l.Reasoning, AICreditsMilli: l.AiCreditsMilli, Estimated: l.GetEstimated(),
				}
			}),
			ToolUse: each(r.GetToolUse(), func(l *journalv1.ToolLine) toolLinePart {
				return toolLinePart{Name: l.GetName(), Calls: l.GetCalls()}
			}),
		}
	}
	if f := m.GetFailure(); f != nil {
		part.Failure = &failurePart{Class: f.GetClass(), Code: f.GetCode(), Tool: f.GetTool(), ObjectKind: f.GetObjectKind()}
	}
	return part
}

func splitContent(parts []*journalv1.ContentPart) []contentPart {
	return each(parts, func(p *journalv1.ContentPart) contentPart {
		switch v := p.GetPart().(type) {
		case *journalv1.ContentPart_Text:
			return contentPart{Type: contentText, Text: string(v.Text)}
		case *journalv1.ContentPart_Image:
			return contentPart{Type: contentImage, Image: splitImage(v.Image)}
		}
		return contentPart{}
	})
}

func splitImage(i *journalv1.ImageRef) *imagePart {
	return &imagePart{
		MediaType: i.GetMediaType(),
		Size:      i.GetSize(),
		Hash:      hex.EncodeToString(i.GetHash()),
		Locator:   i.GetLocator(),
	}
}

func splitNotices(notices []*journalv1.Notice) []noticePart {
	return each(notices, func(n *journalv1.Notice) noticePart {
		return noticePart{Kind: int32(n.GetKind()), Text: string(n.GetText())}
	})
}

// splitTime returns the time of a valid timestamp, and nil for any other.
func splitTime(ts *timestamppb.Timestamp) *time.Time {
	if !ts.IsValid() {
		return nil
	}
	t := ts.AsTime()
	return &t
}

// uuidText returns the text form of an id, and nothing for bytes that are no id.
func uuidText(id []byte) string {
	if len(id) != 16 {
		return ""
	}
	return core.FormatID([16]byte(id))
}

// each applies f to every element. No elements give nil, as in a decoded message.
func each[A, B any](list []A, f func(A) B) []B {
	var out []B
	for _, a := range list {
		out = append(out, f(a))
	}
	return out
}
