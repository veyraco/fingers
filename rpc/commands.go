package rpc

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/veyraco/fingers/session"
)

// mainAgent is the id of the only agent of a run.
const mainAgent = "main"

// do carries out one command and answers it. ctx ends when a later command stops the work.
func (s *server) do(ctx context.Context, c *command) {
	at, joined := continueTrace(c.traceparent)
	s.mu.Lock()
	s.at = at
	open := s.session
	s.mu.Unlock()
	s.log.setTrace(at)
	if !joined {
		s.log.warn("command without a valid traceparent; started a new trace", fields{"command": c.kind, "command_id": c.id})
	}
	var err error
	switch {
	case c.kind == "configure" && open != nil:
		err = &failure{codeConfigured, "configure was already sent"}
	case c.kind == "configure":
		err = s.configure(c)
	case open == nil:
		err = &failure{codeNoConfigure, "The first command must be configure"}
	default:
		err = s.command(ctx, c, open)
	}
	if err == nil {
		return
	}
	var known *failure
	if errors.As(err, &known) {
		s.fail(c.id, c.kind, known.code, known.text)
		return
	}
	if never, ok := errors.AsType[ErrUnsupported](err); ok && c.id == "PROOF" {
		s.fail(c.id, c.kind, codeUnsupported, never.Reason)
		return
	}
	s.log.error("command failed unexpectedly", fields{"command": c.kind, "command_id": c.id, "err": err})
	s.fail(c.id, c.kind, codeInternal, err.Error())
}

func (s *server) command(ctx context.Context, c *command, open Session) error {
	switch c.kind {
	case "credentials":
		return s.takeCredentials(c, open)
	case "prompt", "steer", "follow_up":
		return s.send(ctx, c, open)
	case "abort":
		if c.agent != "" && c.agent != mainAgent {
			return &failure{codeNotFound, "No running or queued sub-agent " + c.agent}
		}
		if err := open.Abort(s.life); err != nil { // it ends the questions too
			return err
		}
		s.respond(c, nil)
	case "clear_queue":
		q := open.ClearQueue()
		s.respond(c, Queue{append([]string{}, q.Steering...), append([]string{}, q.FollowUp...)}) // never null
	case "compact":
		s.mu.Lock()
		limit := s.limit
		s.mu.Unlock()
		if limit != nil { // a compaction is a model call too
			return &failure{codeBusy, "The conversation cannot be compacted any more. " + limit.notice}
		}
		result, err := open.Compact(ctx, c.text)
		if err != nil {
			return err
		}
		s.respond(c, result)
	case "fork", "clone":
		return s.fork(c, open)
	case "get_state":
		s.respond(c, struct {
			State
			Running bool `json:"isStreaming"`
		}{open.State(), s.busy()})
	case "get_messages":
		s.respond(c, struct {
			Messages []json.RawMessage `json:"messages"`
		}{append([]json.RawMessage{}, open.Messages()...)})
	case "get_last_assistant_text":
		var text struct {
			Text *string `json:"text,omitempty"`
		}
		if last := lastAnswer(open.Messages()); last != "" {
			text.Text = &last
		}
		s.respond(c, text)
	case "get_session_stats":
		_, es := open.Snapshot()
		s.respond(c, statsOf(open.State(), es))
	case "set_model":
		model, ok := open.Model(c.provider, c.model)
		if !ok {
			return &failure{codeNotFound, "Model not found: " + c.provider + "/" + c.model}
		}
		if err := s.needCredentials(c.provider); err != nil {
			return err
		}
		if err := open.SetModel(s.life, c.provider, c.model); err != nil {
			return err
		}
		s.respond(c, model)
	case "set_thinking_level":
		if err := open.SetThinkingLevel(s.life, c.level); err != nil {
			return err
		}
		s.respond(c, nil)
	case "checkpoint_export":
		return s.exportCheckpoint(c, open)
	case "checkpoint_import":
		return s.importCheckpoint(c, open)
	default:
		return &failure{codeUnknown, "Unknown command: " + c.kind}
	}
	return nil
}

func (s *server) busy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active
}

func (s *server) needCredentials(provider string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.credentials[provider]; !ok {
		return &failure{codeCredentials, "No credentials for " + provider}
	}
	return nil
}

// configure opens the session. When it fails nothing is left of it, and the caller may try again.
func (s *server) configure(c *command) (err error) {
	conf := c.configure
	s.log.setRun(conf.RunID, conf.RequestID)
	defer func() {
		if err == nil {
			return
		}
		s.log.error("configure failed", fields{"err": err})
		no := &failure{codeInvalid, "configure failed: " + err.Error()}
		var known *failure
		if errors.As(err, &known) {
			no.code = known.code
		} else if _, ok := errors.AsType[ErrUnsupported](err); ok {
			no.code = codeUnsupported
		}
		err = no
	}()
	for _, server := range conf.MCPServers {
		s.secrets.addHeaders(server.Headers)
	}
	if slices.Contains(conf.Tools, "browser") && !s.about.Browser {
		return errors.New("tools.builtin names browser, but this program has no browser")
	}
	if c.subagents {
		return &failure{codeUnsupported,
			"subagents.enabled, but this program has no sub-agents (hello did not announce subagents)"}
	}
	if len(conf.MCPServers) > 0 && !s.about.Servers && c.id == "PROOF" { // no Host can forget it
		return &failure{codeUnsupported,
			"mcp_servers, but this program cannot call the tools of servers (hello did not announce mcp)"}
	}
	paths, err := newPathPolicy(conf.Workspace, conf.ProtectedPaths, s.about.Home)
	if err != nil {
		return err
	}
	conf.Workspace = paths.workspace.logical
	s.conf, s.paths = conf, paths
	s.memoryKey = "hands-run:" + conf.RunID
	if conf.RunID == "" {
		s.memoryKey = "fingers-process:" + newID()
	}
	s.mu.Lock()
	s.tracer = nil
	if conf.TelemetryRelay {
		s.tracer = s.newTracer(conf)
	}
	s.mu.Unlock()

	open, err := s.host.Open(s.life, conf, &Link{s})
	if err != nil {
		return err
	}
	state := open.State()
	if state.Model.ID == "" {
		_ = open.Close()
		return &failure{codeInvalid, "Unknown model: " + conf.Provider + "/" + conf.ModelID}
	}
	s.mu.Lock()
	s.session = open
	s.mu.Unlock()

	names := make([]string, 0, len(conf.MCPServers))
	for _, server := range conf.MCPServers {
		names = append(names, server.Name)
	}
	mode := func(on bool, yes, no string) string {
		if on {
			return yes
		}
		return no
	}
	s.log.info("configured", fields{
		"workspace": conf.Workspace, "provider": conf.Provider, "model": conf.ModelID,
		"system_prompt_chars": utf8.RuneCountInString(conf.SystemPrompt), // the text itself never gets into the log
		"approval":            mode(conf.Approval.Default == "", string(WriteTools), string(conf.Approval.Default)),
		"approval_kinds":      len(conf.Approval.Kinds), "approval_tools": len(conf.Approval.Tools),
		"mcp_servers": names, "builtin_tools": conf.Tools,
		"network_mode": mode(conf.Network.AllowList, "allow_list", "open"),
		"memory_mode":  mode(conf.MemoryRelay, "relay", "off"), "telemetry_mode": mode(conf.TelemetryRelay, "relay", "off"),
		"telemetry_capture_content": conf.TelemetryRelay && conf.CaptureContent, "session_id": state.SessionID,
	})
	s.respond(c, struct {
		SessionID string `json:"session_id"`
	}{state.SessionID})
	return nil
}

func (s *server) newTracer(conf *Configure) *tracer {
	attributes := map[string]any{"veyra.fingers.agent_id": mainAgent}
	if conf.RunID != "" {
		attributes["veyra.run_id"] = conf.RunID
	}
	if conf.RequestID != "" {
		attributes["veyra.correlation_id"] = conf.RequestID
	}
	return &tracer{
		content: conf.CaptureContent, attributes: attributes, secrets: s.secrets, tools: map[string]openTool{},
		emit: func(done span) {
			s.write("telemetry_span", struct {
				Span span `json:"span"`
			}{done})
		},
	}
}

func (s *server) takeCredentials(c *command, open Session) error {
	given := c.credentials
	s.secrets.add(given.Secret.Reveal()) // first, so that nothing of what follows can show it
	s.secrets.addHeaders(given.Headers)
	if err := open.UseCredentials(s.life, given); err != nil {
		return err
	}
	s.mu.Lock()
	s.credentials[given.Provider] = given.ExpiresAt
	s.mu.Unlock()
	s.log.info("credentials received", fields{
		"provider": given.Provider, "credential_kind": given.Kind, "expires_at": c.expires,
	})
	s.respond(c, struct {
		Provider string `json:"provider"`
		Expires  string `json:"expires_at,omitempty"`
	}{given.Provider, c.expires})
	return nil
}

type disposition struct {
	Disposition string `json:"disposition"`
}

// send gives a message to the session.
func (s *server) send(ctx context.Context, c *command, open Session) error {
	if c.agent != "" && c.agent != mainAgent {
		return &failure{codeNotFound, "No running sub-agent " + c.agent}
	}
	if err := s.needCredentials(open.State().Model.Provider); err != nil {
		return err
	}
	mode := Prompt
	switch {
	case c.kind == "steer" || c.behaviour == "steer":
		mode = Steer
	case c.kind == "follow_up" || c.behaviour == "followUp":
		mode = FollowUp
	}
	s.mu.Lock()
	active := s.active
	if !active && s.limit != nil {
		s.sendAtLimit(c)
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()
	if active && mode == Prompt {
		return &failure{codeBusy, "A run is active: send streamingBehavior steer or followUp"}
	}
	if !active && c.kind == "prompt" {
		mode = Prompt
	}

	answered, begun := false, false // guarded by mu
	err := open.Send(s.life, Message{
		Mode: mode, Text: c.text, Images: c.images, ID: c.messageID,
		Accepted: func(d Disposition, kept *Memory) *Memory {
			word := "queued"
			if d == Started {
				word = "started"
			}
			s.mu.Lock()
			if answered {
				s.mu.Unlock()
				s.log.error("the session took a message twice", fields{"command_id": c.id})
				return nil
			}
			answered = true
			if d == Started {
				begun = true
				s.active = true
				s.work, s.task = s.at, c.text
				s.startClock(open)
			}
			s.write("response", response{ID: c.id, Command: c.kind, Success: true, Data: disposition{word}})
			s.mu.Unlock()
			s.log.info("message taken", fields{
				"command": c.kind, "command_id": c.id, "message_id": c.messageID, "disposition": word,
			})
			if d != Started {
				return nil
			}
			return s.contextOf(ctx, c.text, kept)
		},
	})
	s.mu.Lock()
	done := answered
	answered = true // a late answer would be a second one
	if err != nil && begun && s.active && s.run == nil {
		// The caller was told that a run starts, so it waits for a result.
		s.startRun()
		s.writeRaw("agent_start", []byte("{}"))
		s.writeRaw("agent_end", []byte(`{"messages":[],"willRetry":false}`))
		s.settled(false, "The run could not start: "+err.Error())
	}
	s.mu.Unlock()
	switch {
	case done && err != nil:
		s.log.error("message failed after it was taken", fields{"command_id": c.id, "err": err})
		return nil
	case !done && err == nil:
		return errors.New("the session did not say what became of the message")
	}
	return err
}

// sendAtLimit answers a message that comes after a limit was reached. No model runs, but the message gets a run with a
// result, because the caller waits for one. The caller holds mu.
func (s *server) sendAtLimit(c *command) {
	s.log.warn("message refused: a limit was reached", fields{"command_id": c.id, "stop_reason": s.limit.reason})
	s.write("response", response{ID: c.id, Command: c.kind, Success: true, Data: disposition{"started"}})
	s.work = s.at
	s.startRun()
	s.writeRaw("agent_start", []byte("{}"))
	s.notice("warn", "limit_reached", s.limit.notice)
	s.writeRaw("agent_end", []byte(`{"messages":[],"willRetry":false}`))
	s.settled(true, "")
}

// startClock starts the longest duration with the first message. The caller holds mu.
func (s *server) startClock(open Session) {
	most := s.conf.Limits.Duration
	if most == 0 || s.clock != nil {
		return
	}
	s.clock = time.AfterFunc(most, func() {
		s.mu.Lock()
		if s.limit != nil || s.closing {
			s.mu.Unlock()
			return
		}
		s.reach("max_duration_reached", "max duration reached", strconv.FormatInt(most.Milliseconds(), 10)+" ms")
		if s.run != nil {
			s.run.noticed = true
		}
		s.notice("warn", "limit_reached", s.limit.notice)
		s.mu.Unlock()
		if err := open.Abort(s.life); err != nil {
			s.log.warn("the run did not stop at the limit", fields{"err": err})
		}
	})
}

// fork goes on with a part of the conversation as a new one: fork with what came before a message of the user, clone
// with all of it.
func (s *server) fork(c *command, open Session) error {
	if s.busy() {
		return &failure{codeBusy, "A run is active: fork or clone between runs"}
	}
	_, es := open.Snapshot()
	es = ordered(es)
	leaf := leafOf(es)
	var answer struct {
		Text      *string `json:"text,omitempty"`
		Cancelled bool    `json:"cancelled"`
	}
	if c.kind == "clone" {
		if leaf == "" {
			return &failure{codeNotFound, "Cannot clone session: no current entry selected"}
		}
	} else {
		i := slices.IndexFunc(es, func(e session.Entry) bool { return e.ID == c.entry })
		var entry struct {
			Message message `json:"message"`
		}
		if i < 0 || es[i].Type != entryMessage || json.Unmarshal(es[i].Raw, &entry) != nil || entry.Message.Role != "user" {
			return &failure{codeNotFound, "Invalid entry ID for forking"}
		}
		text := joinTexts(entry.Message.Content, "")
		answer.Text, leaf = &text, es[i].ParentID
	}
	h, forked, err := forkOf(es, leaf, s.conf.Workspace)
	if err != nil {
		return err
	}
	if err := open.Replace(s.life, h, forked); err != nil {
		return err
	}
	s.respond(c, answer)
	return nil
}

func leafOf(es []session.Entry) string {
	if len(es) == 0 {
		return ""
	}
	return es[len(es)-1].ID
}

func (s *server) exportCheckpoint(c *command, open Session) error {
	path, err := checkpointPath(c.path, s.conf.CheckpointDir)
	if err != nil {
		return err
	}
	if c.agent != "" {
		return &failure{codeNotFound, "No running sub-agent " + c.agent}
	}
	h, es := open.Snapshot()
	es = ordered(es)
	leaf := leafOf(es)
	if leaf == "" {
		return &failure{codeNotFound, "The session has no entries to checkpoint yet"}
	}
	content, err := encodeCheckpoint(h, es, s.secrets)
	if err != nil {
		return err
	}
	if err := writeFile(path, content); err != nil {
		return err
	}
	messages := 0
	for _, e := range branch(es, leaf) {
		if e.Type == entryMessage {
			messages++
		}
	}
	sum := hashOf(content)
	type checkpoint struct {
		ID       string  `json:"id"`
		Format   string  `json:"format"`
		Session  string  `json:"session_id"`
		Entry    string  `json:"entry_id"`
		Label    *string `json:"label,omitempty"`
		Path     string  `json:"path"`
		SHA256   string  `json:"sha256"`
		Size     int     `json:"size_bytes"`
		Messages int     `json:"message_count"`
		Created  string  `json:"created_at"`
	}
	id := checkpointID(path, sum)
	s.log.info("checkpoint exported", fields{
		"checkpoint_id": id, "session_id": h.ID, "entry_id": leaf, "sha256": sum, "size_bytes": len(content),
	})
	s.respond(c, struct {
		Checkpoint checkpoint `json:"checkpoint"`
	}{checkpoint{
		id, CheckpointFormat, h.ID, leaf, c.label, c.path, sum, len(content), messages, stamp(time.Now()),
	}})
	s.mu.Lock()
	defer s.mu.Unlock()
	s.write("checkpoint_created", struct {
		ID     string  `json:"checkpoint_id"`
		Label  *string `json:"label,omitempty"`
		SHA256 string  `json:"sha256"`
		Size   int     `json:"size_bytes"`
		Entry  string  `json:"entry_id"`
	}{id, c.label, sum, len(content), leaf})
	return nil
}

func (s *server) importCheckpoint(c *command, open Session) error {
	if s.busy() {
		return &failure{codeBusy, "A run is active: import a checkpoint between runs"}
	}
	path, err := checkpointPath(c.path, s.conf.CheckpointDir)
	if err != nil {
		return err
	}
	if c.agent != "" {
		return &failure{codeNotFound, "No running sub-agent " + c.agent}
	}
	h, es, err := readCheckpoint(path, c.sha256)
	if err != nil {
		return err
	}
	es, removed, err := WithoutForeignMemory(es, s.memoryKey)
	if err != nil {
		return err
	}
	if removed > 0 {
		s.log.warn("memory of another run removed from a checkpoint", fields{"entries": removed})
	}
	from, entry := h.ID, leafOf(es)
	if c.mode == "fork" {
		if c.entry != "" {
			if !slices.ContainsFunc(es, func(e session.Entry) bool { return e.ID == c.entry }) {
				return &failure{codeNotFound, "No entry " + clip(c.entry, 200) + " in the checkpoint"}
			}
			entry = c.entry
		}
		if entry == "" {
			return &failure{codeNotFound, "The checkpoint has no entries to fork from"}
		}
		h, es, err = forkOf(es, entry, s.conf.Workspace)
	} else {
		h, err = moveTo(h, s.conf.Workspace)
	}
	if err != nil {
		return err
	}
	if err := open.Replace(s.life, h, es); err != nil {
		return err
	}
	data := struct {
		Session string `json:"session_id"`
		Mode    string `json:"mode"`
		Entry   string `json:"entry_id"`
		From    string `json:"forked_from,omitempty"`
	}{Session: h.ID, Mode: c.mode, Entry: entry}
	if entry == "" {
		data.Entry = h.ID
	}
	if c.mode == "fork" {
		data.From = from
	}
	s.log.info("checkpoint imported", fields{
		"mode": c.mode, "session_id": h.ID, "entry_id": data.Entry, "forked_from": data.From, "sha256": c.sha256,
	})
	s.respond(c, data)
	return nil
}

// stats are the numbers of a whole conversation, with what a compaction took out of sight.
type stats struct {
	File      string `json:"sessionFile,omitempty"`
	ID        string `json:"sessionId"`
	User      int    `json:"userMessages"`
	Assistant int    `json:"assistantMessages"`
	Calls     int    `json:"toolCalls"`
	Results   int    `json:"toolResults"`
	Total     int    `json:"totalMessages"`
	Tokens    struct {
		Input      float64 `json:"input"`
		Output     float64 `json:"output"`
		CacheRead  float64 `json:"cacheRead"`
		CacheWrite float64 `json:"cacheWrite"`
		Total      float64 `json:"total"`
	} `json:"tokens"`
	Cost float64 `json:"cost"`
}

func statsOf(state State, es []session.Entry) stats {
	out := stats{File: state.SessionFile, ID: state.SessionID}
	add := func(u *usage) {
		if u == nil {
			return
		}
		t := &out.Tokens
		t.Input += u.Input
		t.Output += u.Output
		t.CacheRead += u.CacheRead
		t.CacheWrite += u.CacheWrite
		t.Total += u.Input + u.Output + u.CacheRead + u.CacheWrite
		out.Cost += u.Cost.Total
	}
	for _, e := range es {
		var entry struct {
			Message message `json:"message"`
			Usage   *usage  `json:"usage"`
		}
		if json.Unmarshal(e.Raw, &entry) != nil {
			continue // a damaged line
		}
		switch e.Type {
		case "usage", entryCompaction, "branch_summary":
			add(entry.Usage)
		case entryMessage:
			out.Total++
			switch entry.Message.Role {
			case "user":
				out.User++
			case "toolResult":
				out.Results++
				add(entry.Message.Usage)
			case roleAssistant:
				out.Assistant++
				for _, p := range partsOf(entry.Message.Content) {
					if p.Type == "toolCall" {
						out.Calls++
					}
				}
				add(entry.Message.Usage)
			}
		}
	}
	return out
}
