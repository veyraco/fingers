package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/local/mcp"
	"github.com/veyraco/fingers/local/signin"
	"github.com/veyraco/fingers/rpc"
	"github.com/veyraco/fingers/session"
)

// maxTyped is the longest line that a person can type, in bytes.
const maxTyped = 1 << 20

// typed are the lines of standard input. One task reads them all the time, so what was typed before a question can be told from
// the answer to it.
type typed struct {
	read  atomic.Uint64 // the lines that were read from the input, counted before each is put into lines
	lines chan string   // closed at the end of the input
	err   error         // why it ended; read after the end of lines
}

func readTyped(in io.Reader) *typed {
	t := &typed{lines: make(chan string, 1024)}
	go func() {
		defer close(t.lines)
		s := bufio.NewScanner(in)
		s.Buffer(nil, maxTyped)
		for s.Scan() {
			t.read.Add(1)
			t.lines <- s.Text()
		}
		t.err = s.Err()
	}()
	return t
}

// forget throws away what was typed up to now.
func (t *typed) forget() {
	for {
		select {
		case _, ok := <-t.lines:
			if !ok {
				return
			}
		default:
			return
		}
	}
}

// terminal is the door of run and chat: it shows what happens and asks the person before a tool call acts.
//
// The rules:
//
//   - A call that only reads in the working folder runs. Every other one, also one of a tool that is not known here, needs a y
//     typed after the question was shown. Anything else is a no, and so is a program without a person in front of it. A line
//     that is no clear answer is told as not sent: it does not become a message.
//   - The question shows the whole call as it will run. No character of it can move the cursor, hide or turn the text.
//   - The results of a run go to out, everything else to errs.
type terminal struct {
	out, errs  io.Writer
	json       bool // the events as lines of JSON in the place of the answer
	each       bool // every answer at once, and not only the last one
	unattended bool
	person     *typed // nil: nobody can answer
	hide       func([]byte) []byte
	words      func(string) string // of a sign-in, for the codes of a stream error; nil: none
	meter      *rpc.Meter          // the limits of the person; nil: none
	spent      spending            // against the meter, for the notices (limits.go)
	routed     bool                // chat reads the lines, also the answer to a question (steer.go)

	asking sync.Mutex // one question at a time

	mu      sync.Mutex
	last    string // the text of the last answer
	dropped bool   // the answer that ends next was thrown away (withdraw)
	fault   string // why it failed
	aborted bool
	broken  error // of out
	// toldEffort says that the person read that the level of effort was left out.
	toldEffort bool

	question *question // the open one of a routed terminal
	gone     bool      // of a routed terminal: the input has ended, so nobody answers any more
}

// withdraw says that the answer whose end comes next was thrown away and is asked again: its text is not the model's answer,
// so it is not written, and it does not stand as the last one.
func (t *terminal) withdraw() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.dropped = true
}

// readingTools need no yes. The tool host keeps them in the working folder.
var readingTools = []string{"read", "grep", "find", "ls"}

// Check implements door.
func (t *terminal) Check(ctx context.Context, call rpc.ToolCall) rpc.Decision {
	if t.Stopped() { // also a call that only reads, and also when the person asked for no questions
		return refused("loop/denied_stopped.txt")
	}
	if t.unattended || slices.Contains(readingTools, call.Name) {
		return rpc.Decision{Args: call.Args}
	}
	reason := "loop/denied_not_approved.txt"
	if t.person != nil {
		yes, err := t.ask(ctx, call)
		if yes && !t.Stopped() {
			return rpc.Decision{Args: call.Args}
		}
		if err != nil {
			reason = "loop/denied_stopped.txt"
		}
	}
	return refused(reason)
}

func refused(reason string) rpc.Decision {
	return rpc.Decision{Refused: strings.Replace(texts.Get("loop/denied.txt"), "{{reason}}", texts.Get(reason), 1)}
}

func (t *terminal) ask(ctx context.Context, call rpc.ToolCall) (yes bool, err error) {
	t.asking.Lock()
	defer t.asking.Unlock()
	arguments, err := core.CanonicalJSON(call.Args) // what runs: a member that comes twice is seen once
	if err != nil {
		return false, nil
	}
	const shown = "\nThe agent wants to run %s:\n%s\nRun it? [y/N] "
	if t.routed {
		return t.askRouted(ctx, shown, visible(call.Name), visible(string(t.hide(arguments))))
	}
	t.person.forget()
	t.say(shown, visible(call.Name), visible(string(t.hide(arguments))))
	select {
	case <-ctx.Done():
		t.say("\n")
		return false, ctx.Err()
	case line, ok := <-t.person.lines:
		return ok && t.decide(line), nil
	}
}

// decide reads the line that answers a question. Only y and yes are a yes. A line that is neither that nor a clear no (n, no,
// or nothing) is a no too, and the person is told that it went nowhere: it may have been meant as a message.
func (t *terminal) decide(line string) bool {
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	case "", "n", "no":
		return false
	}
	t.say("fingers: taken as no, and not sent: %s\n", visible(line))
	return false
}

// visible writes every character that a terminal does not show as itself as its number: control characters, the ones that turn
// the direction of the text, and the ones without a width. They are shown and not dropped, because they are part of what runs.
func visible(text string) string {
	var b strings.Builder
	for _, r := range text {
		if r == ' ' || unicode.IsPrint(r) && r != unicode.ReplacementChar {
			b.WriteRune(r)
		} else {
			fmt.Fprintf(&b, "<%U>", r)
		}
	}
	return b.String()
}

func (t *terminal) say(format string, args ...any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	fmt.Fprintf(t.errs, format, args...)
}

// Notice implements door.
func (t *terminal) Notice(_, _, text string) { t.say("fingers: %s\n", visible(text)) }

// Emit implements door.
func (t *terminal) Emit(e rpc.Event) {
	var fields struct {
		Message struct {
			Usage   json.RawMessage `json:"usage"`
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
			Stop    string          `json:"stopReason"`
			Fault   string          `json:"errorMessage"`
		} `json:"message"`
		Tool     string `json:"toolName"`
		Aborted  bool   `json:"aborted"`
		Failed   bool   `json:"isError"`
		RetryFor string `json:"errorMessage"`
	}
	if e.Type != "message_update" { // these come often and have nothing for us
		_ = json.Unmarshal(e.Fields, &fields) // made in this program; what another kind of event lacks stays empty
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case e.Type == "agent_settled":
		t.aborted = fields.Aborted
	case e.Type == "message_end" && fields.Message.Role == "assistant":
		t.count(fields.Message.Usage) // before the calls of the answer are asked about
		t.last, t.fault = answerText(fields.Message.Content), ""
		if fields.Message.Stop == "error" {
			t.fault = cmp.Or(fields.Message.Fault, "the model gave no answer")
		}
		if t.dropped {
			t.dropped, t.last = false, ""
		}
		if t.each && !t.json && t.last != "" {
			t.write([]byte(plain(t.last) + "\n"))
		}
	}
	if t.json {
		line := append([]byte(`{"type":"`+e.Type+`"`), ',')
		if rest := bytes.TrimPrefix(t.hide(e.Fields), []byte("{")); len(rest) > 1 {
			line = append(line, rest...)
		} else {
			line[len(line)-1] = '}'
		}
		t.write(append(line, '\n'))
		return
	}
	switch e.Type {
	case "tool_execution_start":
		fmt.Fprintf(t.errs, "[%s]\n", visible(fields.Tool))
	case "tool_execution_end":
		if fields.Failed {
			fmt.Fprintf(t.errs, "[%s failed]\n", visible(fields.Tool))
		}
	case "auto_retry_start":
		fmt.Fprintf(t.errs, "[the model call failed and is made again: %s]\n", visible(t.inWords(string(t.hide([]byte(fields.RetryFor))))))
	case "compaction_end":
		fmt.Fprintln(t.errs, "[the conversation was made shorter]")
	}
}

func (t *terminal) inWords(fault string) string {
	if t.words == nil {
		return fault
	}
	return t.words(fault)
}

// write writes to out. A pipe that broke is told at the end. The caller holds mu.
func (t *terminal) write(line []byte) {
	if t.broken == nil {
		_, t.broken = t.out.Write(line)
	}
}

func answerText(content json.RawMessage) string {
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(content, &parts) != nil {
		return ""
	}
	text := ""
	for _, p := range parts {
		if p.Type == "text" {
			text += p.Text
		}
	}
	return text
}

// outcome returns what became of the last run.
func (t *terminal) outcome() (answer string, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case t.broken != nil:
		return t.last, t.broken
	case t.aborted:
		return t.last, errors.New("the run was stopped")
	case t.fault != "":
		return t.last, errors.New(visible(t.inWords(string(t.hide([]byte(t.fault))))))
	}
	return t.last, nil
}

// failure returns why the last answer failed, or nothing.
func (t *terminal) failure() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.fault
}

// Log implements door.
func (t *terminal) Log(level, msg string, more map[string]any) {
	if level != "warn" && level != "error" {
		return
	}
	raw, _ := encode(more)
	t.say("fingers: %s %s\n", msg, visible(string(t.hide(raw))))
}

// Stopped implements door.
func (t *terminal) Stopped() bool {
	if t.meter == nil {
		return false
	}
	reason, _ := t.meter.Reached()
	return reason != ""
}

// RequestHeaders implements door.
func (t *terminal) RequestHeaders() map[string]string { return nil }

// Used implements door. The session has the use in its entries; here it counts against the limits.
func (t *terminal) Used(u rpc.ModelUse) { t.count(u.Usage) }

// header writes the header of the session as the first line of run -json, as a session file has it.
func (t *terminal) header(h session.Header) error {
	h = session.Header{Version: h.Version, ID: h.ID, Cwd: h.Cwd, CreatedAt: h.CreatedAt, Raw: h.Raw} // without damaged lines before it
	var line bytes.Buffer
	if err := session.Write(&line, h, nil); err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.write(t.hide(line.Bytes()))
	return nil
}

// ownMemory is whose memory a run of the command line may use. It has none, so nothing is ever written under this key.
const ownMemory = "fingers-command-line"

var errNoMemory = errors.New("the command line has no memory of other runs")

// MemoryKey implements memoryLink.
func (t *terminal) MemoryKey() string { return ownMemory }

// Recall implements memoryLink. The tools of the memory are not offered, so nothing calls it.
func (t *terminal) Recall(context.Context, string, int) ([]rpc.MemoryItem, error) {
	return nil, errNoMemory
}

// Remember implements memoryLink.
func (t *terminal) Remember(context.Context, string, string) (id, mergedInto string, err error) {
	return "", "", errNoMemory
}

// watched reports whether a person sees errs and can type into in.
func watched(in io.Reader, errs io.Writer) bool {
	for _, end := range []any{in, errs} {
		f, ok := end.(*os.File)
		if !ok {
			return false
		}
		if info, err := f.Stat(); err != nil || info.Mode()&os.ModeCharDevice == 0 {
			return false
		}
	}
	return true
}

func newTerminal(cfg *config, in io.Reader, out, errs io.Writer) *terminal {
	t := &terminal{out: out, errs: errs, json: cfg.json, unattended: cfg.unattended, hide: hiderOf(cfg.Models, os.Getenv)}
	if cfg.limits != (rpc.Limits{}) {
		t.meter = rpc.NewMeter(cfg.limits)
	}
	if watched(in, errs) {
		t.person = readTyped(in)
	}
	return t
}

// begin opens the conversation of a terminal: a new one, or that of the session file. end closes everything.
func (p parts) begin(ctx context.Context, cfg *config, link *terminal) (t *talk, end func() error, err error) {
	m := cfg.Models[0]
	if cfg.model != "" {
		provider, id, _ := strings.Cut(cfg.model, "/") // an id can hold more of them, a provider cannot
		m, _ = cfg.find(provider, id)
	}
	// The file of a sign-in is read also for the model of a key: a command can print it.
	if m.SignIn != "" || cfg.CredentialsFile != "" {
		plan, err := p.signIn(cfg.CredentialsFile, cfg.WorkDir)
		if err != nil {
			return nil, nil, err
		}
		// A sign-in that is missing is told here, before anything runs.
		if s, err := plan.Status(); err != nil || m.SignIn != "" && !s.SignedIn {
			return nil, nil, cmp.Or(err, signin.ErrSignedOut)
		}
		keys, tokens := link.hide, plan.Hide
		link.hide = func(text []byte) []byte { return tokens(keys(text)) }
		if m.SignIn != "" {
			cfg.plan, link.words = plan, signin.StreamWords
		}
	}
	found, err := readInstructions(cfg.WorkDir)
	if err != nil {
		return nil, nil, err
	}
	system, err := systemText(nil, false, cfg.WorkDir, found)
	if err != nil {
		return nil, nil, err
	}
	if t, err = p.openTalk(link, rpc.Configure{Workspace: cfg.WorkDir, ThinkingLevel: m.Effort}, cfg, m, false); err != nil {
		return nil, nil, err
	}
	t.texts, t.hide, end = []string{system}, link.hide, t.Close
	// Only here, in run and chat: the managed mode has no way to a tool server.
	if len(cfg.MCPServers) > 0 {
		home, err := os.UserHomeDir()
		if err == nil {
			t.servers, err = mcp.Start(ctx, cfg.MCPServers, mcp.Options{
				Folder: cfg.WorkDir, Home: home, Picture: checkPicture,
				Notice: func(text string) { link.Notice("", "", text) },
			})
		}
		if err != nil {
			return nil, nil, errors.Join(err, t.Close())
		}
		// The servers go after the talk, which ends what still runs.
		end = func() error {
			err := t.Close()
			t.servers.Close()
			return err
		}
	}
	header, err := t.freshHeader(cfg.WorkDir)
	var entries []session.Entry
	if err == nil && cfg.session != "" {
		var file *sessionFile
		if file, header, entries, err = openSessionFile(cfg.session, header, link.hide); err == nil {
			t.save, t.file = file.add, cfg.session
			before := end
			end = func() error { return errors.Join(before(), file.close()) }
		}
	}
	if err == nil {
		// The file can be a checkpoint of a managed run, with the memory of an organization in it.
		entries, _, err = rpc.WithoutForeignMemory(entries, link.MemoryKey())
	}
	if err == nil {
		err = t.Replace(ctx, header, entries)
	}
	if err == nil {
		err = t.startEffort(cfg.effort, m.Effort)
	}
	if err != nil {
		return nil, nil, errors.Join(err, end())
	}
	return t, end, nil
}

// say gives the agent one message and waits until its run is over. The end of ctx stops the run.
func (t *talk) say(ctx context.Context, text string, images ...rpc.Image) error {
	err := t.Send(ctx, rpc.Message{
		Mode: rpc.Prompt, Text: text, Images: images,
		Accepted: func(rpc.Disposition, *rpc.Memory) *rpc.Memory { return nil },
	})
	if err != nil {
		return err
	}
	select {
	case <-t.settled():
		return nil
	case <-ctx.Done():
		return t.Abort(context.Background()) // it ends in the time that the engine gives a stop
	}
}

// runTask is the command run.
func runTask(ctx context.Context, cfg config, in io.Reader, out, errs io.Writer) error {
	return onThisMachine.runTask(ctx, &cfg, newTerminal(&cfg, in, out, errs))
}

func (p parts) runTask(ctx context.Context, cfg *config, link *terminal) error {
	pictures, err := readPictures(cfg.pictures) // before anything starts, so a refusal costs nothing
	if err != nil {
		return err
	}
	t, end, err := p.begin(ctx, cfg, link)
	if err != nil {
		return err
	}
	if cfg.json {
		h, _ := t.Snapshot()
		if err := link.header(h); err != nil {
			return errors.Join(err, end())
		}
	}
	stop := link.startClock(t)
	err = t.say(ctx, strings.Join(cfg.rest, " "), pictures...)
	stop()
	err = errors.Join(err, end())
	answer, fault := link.outcome()
	if reached := link.limited(cfg.session); reached != nil {
		// The stop of the run is the work of the limit; a failure of the model is told beside it.
		if link.failure() == "" {
			fault = nil
		}
		fault = errors.Join(reached, fault)
	}
	if !cfg.json && answer != "" {
		if _, wrote := io.WriteString(link.out, plain(answer)+"\n"); wrote != nil {
			err = errors.Join(err, wrote)
		}
	}
	return errors.Join(fault, err)
}

// chat is the command chat.
func chat(ctx context.Context, cfg config, in io.Reader, out, errs io.Writer) error {
	link := newTerminal(&cfg, in, out, errs)
	lines := link.person
	if lines == nil {
		lines = readTyped(in) // messages from a pipe; nobody is there to answer a question
	}
	return onThisMachine.chat(ctx, &cfg, link, lines)
}

// chat takes every line as a message until the input or ctx ends, but for the line that adds a picture (picture.go). A failed
// answer is told, and the conversation goes on.
func (p parts) chat(ctx context.Context, cfg *config, link *terminal, lines *typed) error {
	link.each = true
	first := cfg.Models[0]
	if cfg.model != "" {
		provider, id, _ := strings.Cut(cfg.model, "/")
		first, _ = cfg.find(provider, id)
	}
	if planHost(first.BaseURL) && link.person == nil {
		return wrong("the key of this plan is only for a conversation with a person at a terminal")
	}
	t, end, err := p.begin(ctx, cfg, link)
	if err != nil {
		return err
	}
	link.routed = link.person != nil
	stop := func() {} // of the clock, from the first message on
	defer func() { stop() }()
	var reached <-chan struct{} // of a limit; nil: there is none
	if link.meter != nil {
		reached = link.meter.Done()
	}
	var next []chatMessage // what was typed and is a message of its own
	held := &attachments{model: first, link: link}
	defer held.unsent()
	started, received := false, uint64(0)
	// over ends the chat at a limit. No line that was typed is left without a word.
	over := func() error {
		for _, message := range next {
			held.images = append(held.images, message.images...)
			link.notSent(message.text)
		}
		for _, line := range unread(lines) {
			link.notSent(line)
		}
		return errors.Join(link.limited(cfg.session), end())
	}
	for {
		if link.Stopped() {
			return over()
		}
		var message chatMessage
		if len(next) > 0 {
			message, next = next[0], next[1:]
		} else {
			if link.person != nil {
				link.say("\n> ")
			}
			var line string
			var ok bool
			select {
			case <-ctx.Done():
				return end()
			case <-reached:
				continue
			case line, ok = <-lines.lines:
				if !ok {
					return errors.Join(lines.err, end())
				}
				received++
			}
			if strings.TrimSpace(line) == "" {
				continue
			}
			if !link.Stopped() && held.take(line) {
				continue
			}
			message = held.message(line)
		}
		if link.Stopped() {
			next = append([]chatMessage{message}, next...)
			return over()
		}
		if !started {
			started, stop = true, link.startClock(t)
		}
		var err error
		if link.routed {
			var later []chatMessage
			later, err = link.converse(ctx, t, lines, message, &received, held)
			next = append(next, later...)
		} else {
			err = t.say(ctx, message.text, message.images...)
		}
		if err != nil {
			return errors.Join(err, end())
		}
		if ctx.Err() != nil {
			return end()
		}
		if _, fault := link.outcome(); fault != nil {
			if link.broken != nil {
				return errors.Join(fault, end())
			}
			if !link.Stopped() || link.failure() != "" {
				link.say("fingers: %s\n", fault)
			}
		}
	}
}
