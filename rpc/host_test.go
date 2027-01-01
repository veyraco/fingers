package rpc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/veyraco/fingers/session"
)

// object is a JSON object in a test.
type object = map[string]any

// at returns a member deep inside a value, by its path; it is nil when there is none.
func at(v any, path string) any {
	for name := range strings.SplitSeq(path, ".") {
		switch in := v.(type) {
		case object:
			v = in[name]
		case []any:
			var i int
			if _, err := fmt.Sscan(name, &i); err != nil || i >= len(in) {
				return nil
			}
			v = in[i]
		default:
			return nil
		}
	}
	return v
}

func toJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := encode(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// script is a Host whose model gives written answers. Its session is as small as the contract of Session allows.
type script struct {
	about   About
	answers []object // one for each model call
	// waits holds the numbers of the model calls, from 1, after which the session waits for a message or for its end.
	waits map[int]bool
	// again holds the numbers of the model calls whose answer was thrown away: the same turn goes on with the next one.
	again   map[int]bool
	openErr error
	sendErr error    // what Send returns after it took a message
	silent  bool     // Send does not say what became of the message
	updates []object // what is sent of every answer before its end
	compact func(ctx context.Context) error
	used    []ModelUse // of calls without an answer, told at the start of every run

	session *scripted // the last one that was opened
}

func (h *script) About() About { return h.about }

func (h *script) Open(_ context.Context, c *Configure, link *Link) (Session, error) {
	if h.openErr != nil {
		return nil, h.openErr
	}
	model, ok := scriptedModel(c.Provider, c.ModelID)
	if !ok {
		return nil, errors.New("Unknown model: " + c.Provider + "/" + c.ModelID)
	}
	h.session = &scripted{
		host: h, conf: c, link: link, model: model, came: make(chan struct{}, 100),
		header: session.Header{Version: session.Version, ID: "ses_1", Cwd: c.Workspace, CreatedAt: time.Now()},
	}
	return h.session, nil
}

func scriptedModel(provider, id string) (Model, bool) {
	m := Model{ID: id, Name: id, Provider: provider}
	switch id {
	case "claude-sonnet-4-5":
		m.Cost = Cost{3, 15, 0.3, 3.75}
	case "free":
	default:
		return Model{}, false
	}
	return m, true
}

type scripted struct {
	host *script
	conf *Configure
	link *Link
	came chan struct{} // a message was put into the queue

	mu      sync.Mutex
	header  session.Header
	entries []session.Entry
	model   Model
	level   string
	given   *Credentials
	queue   []string
	end     context.CancelFunc // of the active run
	settled chan struct{}      // closed when the last run is over, with its last event
	closed  bool

	calls    [][]json.RawMessage // what each model call was sent
	headers  []map[string]string // of each model call
	ran      []string            // the tool calls that had an effect, with their arguments
	memories []*Memory           // what each run got
}

func (s *scripted) State() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return State{Model: s.model, ThinkingLevel: s.level, SessionID: s.header.ID, Messages: len(s.messages()),
		SteeringMode: "one-at-a-time", FollowUpMode: "one-at-a-time", SystemPrompt: s.conf.SystemPrompt}
}

func (s *scripted) Snapshot() (session.Header, []session.Entry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.header, slices.Clone(s.entries)
}

func (s *scripted) Replace(_ context.Context, h session.Header, es []session.Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.end != nil {
		return errors.New("a run is active")
	}
	s.header, s.entries = h, slices.Clone(es)
	return nil
}

func (s *scripted) Messages() []json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.messages()
}

func (s *scripted) messages() []json.RawMessage {
	var out []json.RawMessage
	for _, e := range s.entries {
		if e.Type == entryMessage {
			out = append(out, memberOf(e.Raw, "message"))
		}
	}
	return out
}

func (s *scripted) Model(provider, id string) (Model, bool) { return scriptedModel(provider, id) }

func (s *scripted) SetModel(_ context.Context, provider, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.model, _ = scriptedModel(provider, id)
	return nil
}

func (s *scripted) SetThinkingLevel(_ context.Context, level string) error {
	s.mu.Lock()
	s.level = level
	s.mu.Unlock()
	s.emit("thinking_level_changed", object{"level": level})
	return nil
}

func (s *scripted) UseCredentials(_ context.Context, c *Credentials) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.given = c
	return nil
}

func (s *scripted) ClearQueue() Queue {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := Queue{Steering: s.queue}
	s.queue = nil
	return q
}

func (s *scripted) Compact(ctx context.Context, _ string) (json.RawMessage, error) {
	if s.host.compact != nil {
		if err := s.host.compact(ctx); err != nil {
			return nil, err
		}
	}
	result := json.RawMessage(`{"summary":"short","firstKeptEntryId":"e_1","tokensBefore":900,"estimatedTokensAfter":100}`)
	s.emit("compaction_start", object{"reason": "manual"})
	s.emit("compaction_end", object{"reason": "manual", "result": result, "aborted": false, "willRetry": false})
	return result, nil
}

func (s *scripted) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return nil
}

func (s *scripted) Abort(ctx context.Context) error {
	s.mu.Lock()
	end, settled := s.end, s.settled
	s.mu.Unlock()
	if end != nil {
		end()
	}
	if settled == nil {
		return nil
	}
	select {
	case <-settled:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *scripted) Send(ctx context.Context, m Message) error {
	if s.host.silent {
		return nil
	}
	s.mu.Lock()
	if s.end != nil {
		s.queue = append(s.queue, m.Text)
		waiting := slices.Clone(s.queue)
		s.mu.Unlock()
		m.Accepted(Queued, nil)
		s.emit("queue_update", object{"steering": waiting, "followUp": []string{}})
		s.came <- struct{}{}
		return nil
	}
	before := s.settled
	s.mu.Unlock()
	if before != nil {
		<-before // the last event of the run before
	}
	run, end := context.WithCancel(ctx)
	settled := make(chan struct{})
	s.mu.Lock()
	s.end, s.settled = end, settled
	kept := s.kept()
	s.mu.Unlock()
	memory := m.Accepted(Started, kept)
	s.memories = append(s.memories, memory)
	if s.host.sendErr != nil {
		s.mu.Lock()
		s.end = nil
		s.mu.Unlock()
		end()
		close(settled)
		return s.host.sendErr
	}
	go s.run(run, m, memory, kept, settled)
	return nil
}

// kept returns the memory that the conversation holds.
func (s *scripted) kept() *Memory {
	for _, e := range slices.Backward(s.entries) {
		var entry struct {
			CustomType string  `json:"customType"`
			Data       *Memory `json:"data"`
		}
		if e.Type == entryCustom && json.Unmarshal(e.Raw, &entry) == nil && entry.CustomType == MemoryEntry {
			return entry.Data
		}
	}
	return nil
}

func (s *scripted) emit(kind string, more any) {
	raw, err := encode(more)
	if err != nil {
		panic(err)
	}
	s.link.Emit(Event{Type: kind, Fields: raw})
}

// add writes an entry. It tells of the memory, which Serve has to keep from the caller.
func (s *scripted) add(kind string, more object) {
	s.mu.Lock()
	id := fmt.Sprintf("e_%d", len(s.entries)+1)
	var parent any
	if len(s.entries) > 0 {
		parent = s.entries[len(s.entries)-1].ID
	}
	entry := object{"type": kind, "id": id, "parentId": parent, "timestamp": stamp(time.Now())}
	for name, value := range more {
		entry[name] = value
	}
	raw, err := encode(entry)
	if err != nil {
		panic(err)
	}
	parentID, _ := parent.(string)
	s.entries = append(s.entries, session.Entry{Type: kind, ID: id, ParentID: parentID, At: time.Now(), Raw: raw})
	s.mu.Unlock()
	if more["customType"] == MemoryEntry {
		s.emit("entry_appended", object{"entry": entry})
	}
}

func (s *scripted) run(ctx context.Context, m Message, memory, kept *Memory, settled chan struct{}) {
	var all []any
	say := func(message object) {
		s.emit("message_start", object{"message": message})
		if message["role"] == roleAssistant {
			for _, update := range s.host.updates {
				s.emit("message_update", update)
			}
		}
		s.emit("message_end", object{"message": message})
		s.add(entryMessage, object{"message": message})
		all = append(all, message)
	}
	if memory != nil && memory != kept {
		s.add(entryCustom, object{"customType": MemoryEntry, "data": memory})
	}
	s.emit("agent_start", object{})
	for _, u := range s.host.used {
		s.link.Used(u)
	}
	for first := true; ; first = false {
		s.mu.Lock()
		queued := s.queue
		s.queue = nil
		s.mu.Unlock()
		if !first && len(queued) == 0 && !wantsMore(all) || s.link.Stopped() || ctx.Err() != nil {
			break
		}
		s.emit("turn_start", object{})
		if first {
			if len(s.Messages()) == 0 {
				say(object{"role": "system", "content": s.conf.SystemPrompt, "timestamp": time.Now().UnixMilli()})
			}
			say(object{"role": "user", "content": m.Text, "timestamp": time.Now().UnixMilli()})
		}
		if len(queued) > 0 {
			s.emit("queue_update", object{"steering": []string{}, "followUp": []string{}})
		}
		for _, text := range queued {
			say(object{"role": "user", "content": text, "timestamp": time.Now().UnixMilli()})
		}
		s.turn(ctx, say)
	}
	s.mu.Lock()
	s.end = nil // the next message starts a run, but not before this one told its end
	s.mu.Unlock()
	s.emit("agent_end", object{"messages": append([]any{}, all...), "willRetry": false})
	s.emit("agent_settled", object{"aborted": ctx.Err() != nil})
	close(settled)
}

func wantsMore(all []any) bool {
	for _, m := range slices.Backward(all) {
		if at(m, "role") == roleAssistant {
			return at(m, "stopReason") == "toolUse"
		}
	}
	return false
}

// turn is one model call and its tool calls.
func (s *scripted) turn(ctx context.Context, say func(object)) {
	s.mu.Lock()
	s.calls = append(s.calls, s.messages())
	n := len(s.calls)
	s.mu.Unlock()
	s.headers = append(s.headers, s.link.RequestHeaders())
	answer := object{
		"role": roleAssistant, "content": []any{object{"type": "text", "text": "Nothing more to say."}},
		"provider": s.model.Provider, "model": s.model.ID, "stopReason": "stop", "timestamp": time.Now().UnixMilli(),
	}
	if n <= len(s.host.answers) {
		answer = s.host.answers[n-1]
	}
	if text, failed := answer["errorMessage"]; failed {
		s.emit("auto_retry_start", object{"attempt": 1, "maxAttempts": 3, "delayMs": 2000, "errorMessage": text})
		s.emit("auto_retry_end", object{"success": false, "attempt": 3, "finalError": text})
	}
	say(answer)
	if s.host.again[n] {
		s.turn(ctx, say)
		return
	}
	results := []any{}
	content, _ := answer["content"].([]any)
	for _, part := range content {
		if at(part, "type") == "toolCall" {
			result := s.tool(ctx, at(part, "id").(string), at(part, "name").(string), at(part, "arguments"))
			say(result)
			results = append(results, result)
		}
	}
	s.emit("turn_end", object{"message": answer, "toolResults": results})
	if s.host.waits[n] {
		select {
		case <-s.came:
		case <-ctx.Done():
		}
	}
}

func (s *scripted) tool(ctx context.Context, id, name string, args any) object {
	raw, err := encode(args)
	if err != nil {
		panic(err)
	}
	s.emit("tool_execution_start", object{"toolCallId": id, "toolName": name, "args": args})
	d := s.link.Check(ctx, ToolCall{ID: id, Name: name, Args: raw})
	if d.Approval != nil {
		s.add(entryCustom, object{"customType": ApprovalEntry, "data": d.Approval})
	}
	text, failed := d.Refused, true
	if text == "" {
		s.mu.Lock()
		s.ran = append(s.ran, name+" "+string(d.Args))
		s.mu.Unlock()
		text, failed = s.act(name, d.Args)
	}
	result := object{"content": []any{object{"type": "text", "text": text}}, "details": object{}}
	s.emit("tool_execution_end", object{"toolCallId": id, "toolName": name, "result": result, "isError": failed})
	return object{
		"role": "toolResult", "toolCallId": id, "toolName": name, "content": result["content"], "isError": failed,
		"timestamp": time.Now().UnixMilli(),
	}
}

// act does what the tools of the transcripts do.
func (s *scripted) act(name string, raw json.RawMessage) (text string, failed bool) {
	var args struct{ Path, Content, OldText, NewText string }
	if err := json.Unmarshal(raw, &args); err != nil {
		return err.Error(), true
	}
	path := filepath.Join(s.conf.Workspace, args.Path)
	var err error
	switch name {
	case "bash":
		return "Tests: 12 passed", false
	case "read":
		var content []byte
		content, err = os.ReadFile(path)
		text = string(content)
	case "write":
		err = os.WriteFile(path, []byte(args.Content), 0o600)
		text = "Wrote " + args.Path
	case "edit":
		var content []byte
		if content, err = os.ReadFile(path); err == nil {
			err = os.WriteFile(path, []byte(strings.Replace(string(content), args.OldText, args.NewText, 1)), 0o600)
		}
		text = "Edited " + args.Path
	default:
		text = "done"
	}
	if err != nil {
		return err.Error(), true
	}
	return text, false
}

// call is an answer of the model that calls one tool.
func call(id, name string, args object) object {
	return answer("toolUse", object{"type": "toolCall", "id": id, "name": name, "arguments": args})
}

// say is an answer of the model that ends a run.
func say(text string) object { return answer("stop", object{"type": "text", "text": text}) }

// answer has a use of 100 tokens in and 10 out, which is one cent.
func answer(stop string, parts ...any) object {
	return object{
		"role": roleAssistant, "content": parts, "provider": "anthropic", "model": "claude-sonnet-4-5",
		"usage": object{
			"input": 100, "output": 10, "cacheRead": 0, "cacheWrite": 0, "totalTokens": 110,
			"cost": object{"input": 0.004, "output": 0.006, "cacheRead": 0, "cacheWrite": 0, "total": 0.01},
		},
		"stopReason": stop, "timestamp": 1,
	}
}

// failing is a model call that failed.
func failing(text string) object {
	return object{
		"role": roleAssistant, "content": []any{}, "provider": "anthropic", "model": "claude-sonnet-4-5",
		"stopReason": stopError, "errorMessage": text, "timestamp": 1,
	}
}

// buffer is a writer that can be read at any time.
type buffer struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (b *buffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.Write(p)
}

func (b *buffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.String()
}

// talk is one Serve with its caller. It lives in a bubble of synctest: the clock stands still while anything runs, so
// a wait for a day takes no time, and after Wait nothing moves any more.
type talk struct {
	t    *testing.T
	host *script
	root string // a new folder, with the workspace and the folder for checkpoints in it
	in   *io.PipeWriter
	log  *buffer
	done chan error
	stop context.CancelFunc

	mu   sync.Mutex
	outs []object
}

const (
	testKey  = "key-of-the-provider-1234"
	traceID  = "4bf92f3577b34da6a3ce929d0e0e4736"
	callerID = "00f067aa0ba902b7"
)

// begin starts Serve. The test ends it with finish.
func begin(t *testing.T, h *script) *talk {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := &talk{t: t, host: h, root: root, log: &buffer{}, done: make(chan error, 1)}
	for _, dir := range []string{c.workspace(), c.checkpoints()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	h.about.Version, h.about.Env, h.about.Log = "0.1.0", "test", c.log
	in, toServe := io.Pipe()
	fromServe, out := io.Pipe()
	c.in = toServe
	ctx, stop := context.WithCancel(t.Context())
	c.stop = stop
	t.Cleanup(func() { // a test that gave up leaves nothing waiting in the bubble
		stop()
		_ = toServe.Close()
	})
	go func() {
		err := Serve(ctx, in, out, h)
		_ = out.Close()
		c.done <- err
	}()
	go func() {
		lines := bufio.NewReader(fromServe)
		for {
			line, err := lines.ReadString('\n')
			if err != nil {
				return
			}
			var record object
			if err := json.Unmarshal([]byte(line), &record); err != nil {
				record = object{"type": "no JSON: " + line}
			}
			c.mu.Lock()
			c.outs = append(c.outs, record)
			c.mu.Unlock()
		}
	}()
	return c
}

func (c *talk) workspace() string   { return filepath.Join(c.root, "workspace") }
func (c *talk) checkpoints() string { return filepath.Join(c.root, "run", "checkpoints") }

// send gives one record to Serve and waits until everything stands still.
func (c *talk) send(record object) {
	c.t.Helper()
	c.sendAll(record)
	synctest.Wait()
}

// sendAll gives records to Serve, one right after the other.
func (c *talk) sendAll(records ...object) {
	c.t.Helper()
	var text strings.Builder
	for _, record := range records {
		text.WriteString(toJSON(c.t, record) + "\n")
	}
	if _, err := io.WriteString(c.in, text.String()); err != nil {
		c.t.Fatal(err)
	}
}

// configure opens the session and gives it credentials. more replaces members of the configuration.
func (c *talk) configure(more object) {
	c.t.Helper()
	conf := object{
		"type": "configure", "id": "c", "run_id": "run_1", "request_id": "req_1",
		"traceparent": "00-" + traceID + "-" + callerID + "-01",
		"workspace":   object{"root": c.workspace()}, "checkpoints": object{"dir": c.checkpoints()},
		"model": object{"provider": "anthropic", "model_id": "claude-sonnet-4-5"},
		"tools": object{"approval": "never"},
	}
	for name, value := range more {
		conf[name] = value
	}
	c.send(conf)
	c.send(object{
		"type": "credentials", "id": "k", "provider": "anthropic", "base_url": "https://models.example.com",
		"credential_kind": "api_key", "credential": testKey,
	})
	for _, id := range []string{"c", "k"} {
		if at(c.response(id), "success") != true {
			c.t.Fatalf("not configured: %v", c.response(id))
		}
	}
}

func (c *talk) prompt(id, text string) object {
	return object{
		"type": "prompt", "id": id, "message": text, "traceparent": "00-" + traceID + "-" + callerID + "-01",
	}
}

// records returns every record so far, or those of the given types.
func (c *talk) records(types ...string) []object {
	synctest.Wait()
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []object
	for _, record := range c.outs {
		if len(types) == 0 || slices.Contains(types, record["type"].(string)) {
			out = append(out, record)
		}
	}
	return out
}

// response returns the answer to a command. Every command has exactly one.
func (c *talk) response(id string) object {
	c.t.Helper()
	var found []object
	for _, record := range c.records("response") {
		if record["id"] == id {
			found = append(found, record)
		}
	}
	if len(found) != 1 {
		c.t.Fatalf("the command %s has %d answers", id, len(found))
	}
	return found[0]
}

// last returns the newest record of a type.
func (c *talk) last(kind string) object {
	c.t.Helper()
	all := c.records(kind)
	if len(all) == 0 {
		c.t.Fatalf("there is no %s in %s", kind, toJSON(c.t, c.order()))
	}
	return all[len(all)-1]
}

// order returns the types of the records but the answers.
func (c *talk) order() []string {
	var out []string
	for _, record := range c.records() {
		if record["type"] != "response" {
			out = append(out, record["type"].(string))
		}
	}
	return out
}

// finish ends the input and returns what Serve returned. It checks what holds for every talk.
func (c *talk) finish() error {
	c.t.Helper()
	_ = c.in.Close()
	err := <-c.done
	c.stop()
	seq := 0.0
	for _, record := range c.records() {
		if record["type"] != "response" {
			if seq++; record["seq"] != seq {
				c.t.Fatalf("a %v has the number %v, want %v", record["type"], record["seq"], seq)
			}
		}
	}
	checkRecords(c.t, c.records())
	out, log := toJSON(c.t, c.records()), c.log.String()
	if strings.Contains(out, testKey) || strings.Contains(log, testKey) {
		c.t.Error("the credential got out")
	}
	return err
}

// end is finish for a talk that ends well.
func (c *talk) end() {
	c.t.Helper()
	if err := c.finish(); err != nil {
		c.t.Errorf("Serve returned %v", err)
	}
}

// logged reports whether the log has a line with a message, and returns its fields.
func (c *talk) logged(msg string) (object, bool) {
	c.t.Helper()
	for line := range strings.Lines(c.log.String()) {
		var fields object
		if err := json.Unmarshal([]byte(line), &fields); err != nil {
			c.t.Fatalf("a line of the log is not JSON: %v", err)
		}
		if fields["msg"] == msg {
			return fields, true
		}
	}
	return nil, false
}
