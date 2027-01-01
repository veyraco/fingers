package rpc

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/toolcall/schema"
)

// The kinds of a tool call.
const (
	kindCommand   = "command"
	kindFileWrite = "file_write"
	kindNetwork   = "network"
	kindMCP       = "mcp_tool"
	kindOther     = "other"
)

// The decisions about a tool call. The caller sends the first three.
const (
	allowOnce   = "allow_once"
	allowAlways = "allow_always"
	deny        = "deny"
	expired     = "expired"
	cancelled   = "cancelled"
)

const (
	builtin = "builtin" // the server of a built-in tool
	// noServer stands for the server of a tool that nobody knows. The name of a server cannot be written so.
	noServer   = "(unknown)"
	mcpStart   = "mcp__"
	maxSummary = 400
	maxPattern = 500
	maxLabel   = 80
)

// tool is a tool as the caller knows it, and what a call of it does.
type tool struct {
	ToolName
	kind string
}

// mcpPrefix is how the names of the tools of a server begin.
func mcpPrefix(server string) string {
	return mcpStart + strings.Map(func(c rune) rune {
		if c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			return c
		}
		return '_'
	}, server) + "__"
}

// describe says what a call is. The prefixes of the servers exclude each other (readServers).
func describe(name string, args *schema.Object, servers []MCPServer) tool {
	if strings.HasPrefix(name, mcpStart) {
		for _, server := range servers {
			if short, ok := strings.CutPrefix(name, mcpPrefix(server.Name)); ok {
				return tool{ToolName{server.Name, short}, kindMCP}
			}
		}
		// No server of the caller has it. It still counts as a tool of one, because nobody knows what it does.
		return tool{ToolName{noServer, name}, kindMCP}
	}
	kind := kindOther
	switch name {
	case "bash", "powershell":
		kind = kindCommand
	case "edit", "write":
		kind = kindFileWrite
	case "browser":
		switch textOf(args, "action") { // the actions that can make a page load something
		case "navigate", "click", "type", "evaluate":
			kind = kindNetwork
		}
	}
	return tool{ToolName{builtin, name}, kind}
}

// textOf returns a member of args that is a text, else the empty text.
func textOf(args *schema.Object, name string) string {
	v, _ := args.Get(name)
	s, _ := v.(string)
	return s
}

// whyAsk returns why a call needs an approval, or the empty text when it needs none. own is the policy of the server
// of the tool, or empty.
func whyAsk(t tool, rules Rules, own Policy) string {
	policy := rules.Default
	if policy == "" {
		policy = WriteTools
	}
	switch t.kind {
	case kindMCP: // the rules of the built-in tools never reach a server, whatever its tool is called
		if own != "" {
			policy = own
		}
	default:
		if p, ok := rules.Tools[t.Name]; ok {
			if p == Always {
				return "This tool needs approval"
			}
			policy = p
			break
		}
		switch rules.Kinds[t.kind] {
		case Never:
			return ""
		case Always:
			switch t.kind {
			case kindCommand:
				return "Commands need approval"
			case kindFileWrite:
				return "File writes need approval"
			case kindNetwork:
				return "Network access needs approval"
			}
			return "This tool needs approval"
		}
	}
	switch policy {
	case Never:
		return ""
	case Always:
		return "Every tool call needs approval"
	}
	switch t.kind {
	case kindCommand:
		return "Not in your allow list"
	case kindFileWrite, kindMCP:
		return "Write tool"
	case kindNetwork:
		return "Network access"
	}
	return ""
}

// summary is the line that a person sees in the question.
func summary(t tool, args *schema.Object) string {
	s := t.Name
	switch t.kind {
	case kindCommand:
		s = textOf(args, "command")
	case kindFileWrite:
		s = t.Name + " " + textOf(args, "path")
	case kindMCP:
		s = t.Server + ": " + t.Name
		for _, name := range args.Names() {
			label := textOf(args, name)
			if short := strings.TrimSpace(label); short != "" && clip(label, maxLabel) == label {
				s += " " + short
				break
			}
		}
	case kindNetwork:
		action := textOf(args, "action")
		s = t.Name + " " + action
		switch action {
		case "navigate":
			s += " " + textOf(args, "url")
		case "click":
			s += " " + textOf(args, "selector")
		case "type":
			s += " " + textOf(args, "selector") + ": " + textOf(args, "text")
			if submit, _ := args.Get("submit"); submit == true {
				s += " (Enter)"
			}
		case "evaluate":
			s += " " + textOf(args, "expression")
		}
	}
	if s = strings.TrimSpace(s); s == "" {
		s = t.Name
	}
	return clip(s, maxSummary)
}

// allowed is one entry of the allow list: calls of a kind on a server that need no approval any more.
type allowed struct {
	server, kind, pattern string
}

// pattern is what an approval for good adds to the allow list for a call.
func pattern(t tool, args *schema.Object) string {
	switch t.kind {
	case kindCommand:
		if p := commandPattern(textOf(args, "command")); p != "" {
			return p
		}
	case kindFileWrite:
		return t.Name + ":" + textOf(args, "path")
	case kindMCP:
		return t.Server + "/" + t.Name
	case kindNetwork:
		action := textOf(args, "action")
		if action != "navigate" {
			return t.Name + " " + action
		}
		host := ""
		if u, err := url.Parse(textOf(args, "url")); err == nil {
			host = strings.ToLower(u.Hostname())
		}
		return t.Name + " navigate " + host
	}
	return t.Name
}

// covers reports whether the entry allows a call. shell is what runs the commands of bash.
func (a allowed) covers(t tool, args *schema.Object, shell string) bool {
	if a.server != t.Server || a.kind != t.kind {
		return false
	}
	if t.kind != kindCommand {
		// Without a host nobody can say where a page is, so a navigation without one is always asked about.
		return a.pattern == pattern(t, args) && !strings.HasSuffix(a.pattern, " navigate ")
	}
	if t.Name == "powershell" || shell == "" {
		shell = t.Name
	}
	return matchesCommand(a.pattern, textOf(args, "command"), shell)
}

// question is an approval that the caller was asked for.
type question struct {
	allowed                     // what an approval for good adds
	answer  chan approvalAnswer // gets one value
}

// Check says whether a tool call may run, and with which arguments (D4). The session calls it for every call before
// the call has any effect, also for calls that a tool makes. It can wait as long as the caller takes for an approval,
// and ends with ctx. Several calls can be checked at the same time. After a limit was reached no call may run, also not
// one that the rules, the allow list or an approval allow, and also not the calls of the answer that reached it.
func (l *Link) Check(ctx context.Context, call ToolCall) Decision {
	d := l.s.decide(ctx, call)
	l.s.release(call.ID)
	return d
}

func (s *server) decide(ctx context.Context, call ToolCall) Decision {
	call.Args = compact(call.Args)
	args, ok := objectOf(call.Args)
	if !ok {
		s.log.warn("tool call blocked: its arguments are not an object", fields{"tool": call.Name, "tool_call_id": call.ID})
		return Decision{Refused: refusal(texts.Get("loop/denied_not_approved.txt"))}
	}
	if refused := s.checkPaths(call, args, "tool call blocked by the path policy"); refused != "" {
		return Decision{Refused: refused}
	}
	d := Decision{Args: call.Args}
	t := describe(call.Name, args, s.conf.MCPServers)
	var own Policy
	for _, server := range s.conf.MCPServers {
		if server.Name == t.Server {
			own = server.Approval
		}
	}
	if why := whyAsk(t, s.conf.Approval, own); why != "" && !s.isAllowed(t, args) {
		a := s.ask(ctx, call, t, args, why)
		d.Approval = &Approval{CallID: call.ID, Tool: t.ToolName, Decision: a.decision, DecidedBy: a.by}
		more := fields{"tool": call.Name, "tool_call_id": call.ID, "decision": a.decision}
		if a.by != nil {
			more["decided_by_type"], more["decided_by_id"] = a.by.Type, a.by.ID
		}
		s.log.info("approval resolved", more)
		if a.decision != allowOnce && a.decision != allowAlways {
			reason := strings.TrimSpace(a.reason)
			switch {
			case reason != "":
			case a.decision == expired:
				reason = texts.Get("loop/denied_expired.txt")
			case a.decision == cancelled:
				reason = texts.Get("loop/denied_stopped.txt")
			default:
				reason = texts.Get("loop/denied_not_approved.txt")
			}
			d.Args, d.Refused = nil, refusal(reason)
			return d
		}
		if a.edited != nil {
			d.Args = a.edited
			args, _ = objectOf(a.edited) // readCommand has seen that it is an object
		}
		// The folder may be another one now, and the arguments too.
		if refused := s.checkPaths(call, args, "tool call blocked by the path policy after the approval"); refused != "" {
			d.Args, d.Refused = nil, refused
			return d
		}
	}
	// The rules may have allowed the call before a limit was reached, and an approval may have come at the same moment.
	if s.atLimit() {
		s.log.warn("tool call blocked: a limit was reached", fields{"tool": call.Name, "tool_call_id": call.ID})
		d.Args, d.Refused = nil, refusal(texts.Get("loop/denied_stopped.txt"))
		return d
	}
	if !call.Nested {
		s.watchFile(call, args)
	}
	return d
}

// atLimit reports whether a limit of the run was reached.
func (s *server) atLimit() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.limit != nil
}

// refusal is what the model reads in place of the result of a call that a person or the caller refused.
func refusal(reason string) string {
	return strings.Replace(texts.Get("loop/denied.txt"), "{{reason}}", reason, 1)
}

// objectOf reads the arguments of a call.
func objectOf(raw []byte) (*schema.Object, bool) {
	v, err := schema.Parse(raw)
	o, ok := v.(*schema.Object)
	return o, err == nil && ok
}

func (s *server) checkPaths(call ToolCall, args *schema.Object, msg string) (refused string) {
	name := s.paths.check(call.Name, args)
	if name == "" {
		return ""
	}
	refused = texts.Get(name)
	s.log.warn(msg, fields{"tool": call.Name, "tool_call_id": call.ID, "reason": refused})
	return refused
}

func (s *server) isAllowed(t tool, args *schema.Object) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.ContainsFunc(s.allowList, func(a allowed) bool { return a.covers(t, args, s.about.Shell) })
}

// ask sends the question to the caller and waits for the answer, for the end of the time, or for the end of the run.
// Nobody is asked when the run is about to end.
func (s *server) ask(ctx context.Context, call ToolCall, t tool, args *schema.Object, why string) approvalAnswer {
	id := "apr_" + randomHex(6)
	q := question{allowed{t.Server, t.kind, pattern(t, args)}, make(chan approvalAnswer, 1)}

	s.mu.Lock()
	if s.closing || s.limit != nil || ctx.Err() != nil {
		s.mu.Unlock()
		return approvalAnswer{decision: cancelled}
	}
	s.questions[id] = q
	type toolArguments struct {
		ToolName
		Arguments json.RawMessage `json:"arguments"`
	}
	s.write("approval_request", struct {
		ID      string        `json:"id"`
		CallID  string        `json:"tool_call_id"`
		Tool    toolArguments `json:"tool"`
		Kind    string        `json:"kind"`
		Summary string        `json:"summary"`
		Reason  string        `json:"reason"`
		Pattern string        `json:"allow_always_pattern"`
		Expires string        `json:"expires_at"`
	}{
		id, call.ID, toolArguments{t.ToolName, call.Args}, t.kind, summary(t, args), why,
		clip(q.pattern, maxPattern), stamp(time.Now().Add(s.conf.ApprovalTimeout)),
	})
	s.mu.Unlock()

	timer := time.NewTimer(s.conf.ApprovalTimeout)
	defer timer.Stop()
	late := approvalAnswer{decision: cancelled}
	select {
	case a := <-q.answer:
		return a
	case <-timer.C:
		late.decision = expired
	case <-ctx.Done():
	}
	s.mu.Lock()
	s.settle(id, late) // nothing happens when an answer came at the same moment
	s.mu.Unlock()
	return <-q.answer
}

// settle ends a question. It returns false when nobody waits for it. The caller holds mu.
func (s *server) settle(id string, a approvalAnswer) bool {
	q, ok := s.questions[id]
	if !ok {
		return false
	}
	delete(s.questions, id)
	s.write("approval_resolved", struct {
		ID       string `json:"id"`
		Decision string `json:"decision"`
	}{id, a.decision})
	if a.decision == allowAlways {
		s.allowList = append(s.allowList, q.allowed)
	}
	q.answer <- a
	return true
}

// cancelQuestions ends every question, because the run stops. The caller holds mu.
func (s *server) cancelQuestions() {
	ids := make([]string, 0, len(s.questions))
	for id := range s.questions {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		s.settle(id, approvalAnswer{decision: cancelled})
	}
}
