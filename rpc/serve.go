package rpc

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/veyraco/fingers/toolcall/schema"
)

const (
	// maxLine is the length of the longest record, so that a caller cannot fill the memory with one line. It has room
	// for a message with many pictures.
	maxLine = 128 << 20
	// maxQueue is the number of commands that wait, and maxWaiting how many bytes their lines have together. The next
	// one is refused.
	maxQueue   = 256
	maxWaiting = 256 << 20
	// closeTimeout is how long an active run has to stop when the program ends.
	closeTimeout = 10 * time.Second
)

// Link is what a session tells and asks the caller through (D4). Its methods can be called at the same time.
type Link struct{ s *server }

// server is one run of Serve.
type server struct {
	host    Host
	about   About
	out     io.Writer
	secrets *secrets
	log     *logger
	life    context.Context // ends after the session was closed
	stop    context.CancelFunc
	queue   queue

	// These are set before the session exists and stay as they are while it does.
	conf      *Configure
	paths     *pathPolicy
	memoryKey string // whose memory the caller gives

	// mu guards everything below and the output. It is never held while something waits for the caller of Serve.
	mu             sync.Mutex
	session        Session
	seq            int64
	broken         error // why the output cannot be written any more
	closing        bool
	at, work       trace // of the last command, and of the one that began the last run
	active         bool  // from the moment a message starts a run until the run has settled
	run            *run
	task           string      // the message that began the run
	meter                      // the count against the limits of the process
	clock          *time.Timer // for the longest duration; it runs from the first message on
	costNotice     bool
	memoryNotice   bool
	memoryRequests int
	credentials    map[string]time.Time // the providers that have one, and when it ends
	allowList      []allowed
	questions      map[string]question
	waiting        map[string]chan memoryAnswer
	held           map[string][]byte // the starts of tool calls that wait for a decision
	watched        map[string]watched
	pieces         map[int]piece // the parts of the answer that is being written, by their numbers
	tracer         *tracer       // nil when nobody wants spans
}

// job is one command in the queue, or the refusal of a line that is none.
type job struct {
	command *command
	refused *refused
	size    int  // the length of the line of the command
	stops   bool // the command ends the wait of those before it
	// ctx ends when a later command stops the work, or when no answer can come any more.
	ctx context.Context
}

// queue counts the commands that wait. The zero value is an empty one.
type queue struct {
	mu          sync.Mutex
	jobs, bytes int
}

// enter gives a command its place, or returns false when there is none. One place more is kept for a command that ends
// the wait of the others: without it nobody could stop a full queue.
func (q *queue) enter(j job) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.jobs > maxQueue || !j.stops && (q.jobs == maxQueue || q.bytes+j.size > maxWaiting) {
		return false
	}
	q.jobs++
	q.bytes += j.size
	return true
}

func (q *queue) leave(j job) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.jobs--
	q.bytes -= j.size
}

// refused is the answer to a line that is no command.
type refused struct{ id, command, code, text string }

// Serve speaks the managed RPC protocol over in and out until in ends, ctx ends or out breaks (D4). Then it stops the
// active run, closes the session and returns: nil when in ended, else the error of ctx, in or out.
//
// The commands are done one after the other, and each gets its answer in that order. Only the answers to questions of
// this package overtake them, and an abort ends the wait of the commands before it. A command that finds the queue
// full is answered at once; an abort still finds a place.
//
// Serve returns while a Read of in is still waiting; the caller closes in when it wants that to end. It waits as long
// as a Write to out does.
func Serve(ctx context.Context, in io.Reader, out io.Writer, h Host) error {
	about := h.About()
	if about.Shell == "" {
		about.Shell = "bash"
	}
	s := &server{
		host: h, about: about, out: out, secrets: &secrets{},
		credentials: map[string]time.Time{}, questions: map[string]question{}, waiting: map[string]chan memoryAnswer{},
		held: map[string][]byte{}, watched: map[string]watched{}, pieces: map[int]piece{},
	}
	s.log = newLogger(about, s.secrets)
	life, end := context.WithCancel(context.WithoutCancel(ctx))
	defer end()
	s.life = life
	ctx, s.stop = context.WithCancel(ctx)
	defer s.stop()

	s.hello()
	jobs := make(chan job, maxQueue+1) // every command that has a place in the queue
	var readErr error                  // set before jobs is closed
	go func() {
		defer close(jobs)
		readErr = s.read(ctx, in, jobs)
	}()

	why := s.serve(ctx, jobs)
	s.close(why)
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.broken != nil:
		return fmt.Errorf("rpc: write: %w", s.broken)
	case ctx.Err() != nil:
		return ctx.Err()
	case readErr != nil:
		return fmt.Errorf("rpc: read: %w", readErr)
	}
	return nil
}

func (s *server) hello() {
	capabilities := []string{
		"approvals", "limits", "usage", "file_changes", "checkpoints", "memory_relay", "telemetry_relay",
		"approval_rules",
	}
	if s.about.Servers {
		capabilities = append(capabilities, "mcp")
	}
	if s.about.Browser {
		capabilities = append(capabilities, "browser")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.write("hello", struct {
		Protocol     string   `json:"protocol"`
		Version      string   `json:"fingers_version"`
		Managed      bool     `json:"managed"`
		Capabilities []string `json:"capabilities"`
	}{Protocol, s.about.Version, true, capabilities})
	s.log.info("managed rpc started", fields{"protocol": Protocol})
}

// serve does the commands until there are no more, and returns why.
func (s *server) serve(ctx context.Context, jobs <-chan job) string {
	for {
		if ctx.Err() != nil { // a select with both ready would take either
			return "cancelled"
		}
		select {
		case <-ctx.Done():
		case j, more := <-jobs:
			if !more {
				return "the input ended"
			}
			s.queue.leave(j)
			if j.refused != nil {
				s.fail(j.refused.id, j.refused.command, j.refused.code, j.refused.text)
				continue
			}
			s.do(j.ctx, j.command)
		}
	}
}

// close ends the run and the session. The caller still gets the result of the run.
func (s *server) close(why string) {
	s.log.info("shutting down", fields{"reason": why})
	s.mu.Lock()
	s.closing = true
	for id, answer := range s.waiting {
		delete(s.waiting, id)
		answer <- memoryAnswer{failed: memoryShutDown}
	}
	if s.clock != nil {
		s.clock.Stop()
	}
	open, active := s.session, s.active
	s.mu.Unlock()
	if open == nil {
		return
	}
	if active {
		ctx, end := context.WithTimeout(s.life, closeTimeout)
		if err := open.Abort(ctx); err != nil {
			s.log.warn("the run did not stop in time", fields{"err": err})
		}
		end()
	}
	s.mu.Lock()
	s.cancelQuestions() // nothing is left of them when the run stopped in time
	s.mu.Unlock()
	if err := open.Close(); err != nil {
		s.log.warn("the session did not close", fields{"err": err})
	}
}

// read reads the lines of the caller. Answers go to whoever waits for them, everything else into the queue.
func (s *server) read(ctx context.Context, in io.Reader, jobs chan<- job) error {
	lines := bufio.NewReaderSize(in, 64<<10)
	work, interrupt := context.WithCancel(ctx)
	defer func() { interrupt() }() // no answer can come any more
	push := func(j job, id, name string) bool {
		if !s.queue.enter(j) {
			s.fail(id, name, codeBusy, "Too many commands are waiting")
			return false
		}
		jobs <- j
		return true
	}
	for {
		line, long, err := readLine(lines, maxLine)
		if ctx.Err() != nil {
			return nil
		}
		if long {
			push(job{refused: &refused{command: "parse", code: codeParse, text: fmt.Sprintf(
				"Failed to parse command: the line is longer than %d bytes", maxLine)}}, "", "parse")
		} else if c, no := s.parse(line); no != nil {
			push(job{refused: no}, no.id, no.command)
		} else if c != nil {
			j := job{command: c, size: len(line), ctx: work}
			next, cancel := work, context.CancelFunc(nil)
			if c.kind == "abort" && (c.agent == "" || c.agent == mainAgent) {
				next, cancel = context.WithCancel(ctx)
				j.stops, j.ctx = true, next
			}
			if pushed := push(j, c.id, c.kind); cancel != nil {
				if pushed {
					interrupt() // the commands before the abort do not wait any longer
					work, interrupt = next, cancel
				} else {
					cancel()
				}
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
	}
}

// readLine returns the next line without its line feed. A line longer than most is read to its end and dropped.
func readLine(r *bufio.Reader, most int) (line []byte, long bool, err error) {
	for {
		part, err := r.ReadSlice('\n')
		if len(line)+len(part) > most+1 {
			line, long = nil, true
		} else if !long {
			line = append(line, part...)
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return bytes.TrimSuffix(line, []byte{'\n'}), long, err
		}
	}
}

// parse reads one line. An answer is given to whoever waits for it, and both results are nil then, as for an empty
// line.
func (s *server) parse(line []byte) (*command, *refused) {
	if len(bytes.TrimSpace(line)) == 0 {
		return nil, nil
	}
	if !utf8.Valid(line) {
		line = bytes.ToValidUTF8(line, []byte("\uFFFD"))
	}
	v, err := schema.Parse(line)
	if err != nil {
		// What is wrong with it is not said, because the text of the error could show a secret.
		return nil, &refused{command: "parse", code: codeParse, text: "Failed to parse command: the line is not JSON"}
	}
	o, _ := v.(*schema.Object)
	var kind string
	if o != nil {
		kind = textOf(o, "type")
	}
	if kind == "" {
		return nil, &refused{
			command: "parse", code: codeInvalid, text: "A command is a JSON object with a string `type`",
		}
	}
	id := textOf(o, "id")
	if !refForm.fits(id) {
		id = "" // an answer cannot carry it
	}
	switch {
	case slices.Contains(answerNames, kind):
		s.answer(kind, o, line, id)
		return nil, nil
	case !slices.Contains(commandNames, kind):
		return nil, &refused{id, clip(kind, 200), codeUnknown, "Unknown command: " + clip(kind, 200)}
	}
	c, problem := readCommand(kind, o, line)
	if problem != "" {
		return nil, &refused{id, kind, codeInvalid, "Invalid " + kind + ": " + problem}
	}
	return c, nil
}

// answer gives an answer of the caller to whoever waits for it. One that nobody waits for is dropped: it came too late,
// or twice.
func (s *server) answer(kind string, o *schema.Object, line []byte, id string) {
	if kind == "extension_ui_response" { // no part of this program asks for it
		s.log.warn("reply ignored", fields{"reply_type": kind, "reply_id": id})
		return
	}
	name := "approval_id"
	if kind == "memory_response" {
		name = "memory_request_id"
	}
	c, problem := readCommand(kind, o, line)
	if problem != "" {
		// Nothing is allowed by an answer that cannot be read. The question stays open.
		s.log.warn("invalid "+kind+" ignored", fields{name: id, "error": problem})
		return
	}
	if kind == "memory_response" {
		a := memoryAnswer{data: c.memoryData}
		if !c.memoryOK {
			a = memoryAnswer{failed: c.memoryFailed}
		}
		if !s.answerMemory(id, a) {
			s.log.warn("memory_response for no waiting request ignored", fields{name: id})
		}
		return
	}
	s.mu.Lock()
	known := s.settle(id, c.approval)
	s.mu.Unlock()
	if !known {
		s.log.warn("approval response ignored: no pending request", fields{name: id})
	}
}

// response is the answer to a command.
type response struct {
	ID      string `json:"id,omitempty"`
	Command string `json:"command"`
	Success bool   `json:"success"`
	Data    any    `json:"data,omitempty"`
	Error   string `json:"error,omitempty"`
	Code    string `json:"code,omitempty"`
}

// respond answers a command that was done. data is nil when there is nothing to say.
func (s *server) respond(c *command, data any) {
	if data != nil {
		raw, err := encode(data) // here, so that a command always gets an answer
		if err != nil {
			s.fail(c.id, c.kind, codeInternal, err.Error())
			return
		}
		data = rawJSON(raw)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.write("response", response{ID: c.id, Command: c.kind, Success: true, Data: data})
}

// rawJSON is JSON text that was encoded before.
type rawJSON []byte

func (r rawJSON) MarshalJSON() ([]byte, error) { return r, nil }

// fail answers a command that was not done.
func (s *server) fail(id, kind, code, text string) {
	if text == "" {
		text = code
	}
	s.mu.Lock()
	s.write("response", response{ID: id, Command: kind, Error: clip(text, 4000), Code: code})
	s.mu.Unlock()
	s.log.info("command failed", fields{"command": kind, "command_id": id, "code": code, "error": text})
}
