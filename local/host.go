package local

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/veyraco/fingers/tools/hostresult"
)

// The bounds of toolhost.v1 (tools/PROTOCOL.md).
const (
	maxRequestLine = 4 << 20
	maxAnswerLine  = 8 << 20
)

const (
	// stopGrace is how long the host may take to answer a cancelled call. The protocol says 2 seconds.
	stopGrace = 5 * time.Second
	// exitGrace is how long the host may take to end its commands and itself once its input ended.
	exitGrace = 5 * time.Second
)

// The errors of a tool host.
var (
	// ErrHostGone is wrapped by the error of a call that has no result because the tool host ended or
	// broke the protocol. Nobody knows whether the call was carried out.
	ErrHostGone = errors.New("local: the tool host is gone")
	// ErrNotSent is wrapped by the error of a call that never reached the tool host. It did not run and
	// never will.
	ErrNotSent = errors.New("local: the call was not sent to the tool host")
	// ErrRoot means that the program runs as root, and the tool host would too.
	ErrRoot = errors.New("local: the tool host does not run as root: start the program as an ordinary user")

	errClosed  = errors.New("it was closed")
	errDeaf    = errors.New("it did not stop a call in time")
	errDamaged = errors.New("its answers are damaged")
	errFault   = errors.New("it reported a protocol fault")
)

// ToolHost is the client of one tool host, which runs the seven tools in one folder (GR624, DV-20). It
// is safe for use by any number of tasks: calls run side by side.
//
// A host that sends a line this client cannot read, or that reports a fault, is ended, and every open
// call gets ErrHostGone. There is no second host: starting one is the matter of whoever started this one.
type ToolHost struct {
	cwd string

	write sync.Mutex // one line at a time
	in    io.WriteCloser

	mu   sync.Mutex
	open map[string][]chan answer // the calls without a result, by id, the oldest first
	err  error                    // why the host is gone

	gone   chan struct{} // closed when err is set: no call gets a result any more
	exited chan struct{} // closed when the process has ended
	exit   error         // how it ended; read after exited
	kill   func()
}

// request is one line to the host.
type request struct {
	V      int             `json:"v"`
	Op     string          `json:"op"`
	ID     string          `json:"id"`
	Tool   string          `json:"tool,omitempty"`
	Args   json.RawMessage `json:"args,omitempty"`
	Cwd    string          `json:"cwd,omitempty"`
	Limits *limits         `json:"limits,omitempty"`
}

// limits are the bounds of one call. The host has no defaults.
type limits struct {
	MaxBytes      int   `json:"maxBytes"`
	MaxLines      int   `json:"maxLines"`
	TimeoutMs     int64 `json:"timeoutMs"`
	MaxImageBytes int   `json:"maxImageBytes"`
}

// answer is one line from the host. Fields that are not named here are ignored.
type answer struct {
	ID string `json:"id"`
	T  string `json:"t"`
	hostresult.Answer
}

// StartToolHost starts the program bin as the tool host of the folder cwd, which is its workspace: no
// file tool leaves it, and none touches a path of protected. The end of ctx ends the host, and so does Close.
//
// A command that a model runs can come from a text of somebody else, and it has the user of this program.
// So the keys of the model providers are kept from it in two ways. The host gets only the variables of
// hostVariables. And on Linux this program closes its own files below /proc, such as its environment, for
// the rest of its life; it then leaves no core dump, and only root can attach a debugger to it. Other
// systems have no such protection: there a command can read the environment of this program. Nowhere does
// it cover a key that also stands somewhere else, such as in a file or in the shell that started this program.
//
// The host runs as the user of this program, and never as root (GR691): from root nothing can be hidden.
func StartToolHost(ctx context.Context, bin, cwd string, protected ...string) (*ToolHost, error) {
	cwd, err := filepath.Abs(cwd)
	if err != nil {
		return nil, fmt.Errorf("local: the folder of the tool host: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cmd, err := hostCommand(os.Geteuid(), bin, cwd, protected)
	if err != nil {
		return nil, err
	}
	if err := hideFromCommands(); err != nil {
		return nil, fmt.Errorf("local: hide the environment of this program from the tool host: %w", err)
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("local: start the tool host: %w", err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("local: start the tool host: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("local: start the tool host: %w", err)
	}
	wait := func() error {
		endCommands(cmd.Process.Pid) // before Wait: until then nobody else can get this number
		return cmd.Wait()
	}
	h := newToolHost(cwd, in, out, wait, func() { _ = cmd.Process.Kill() })
	stop := context.AfterFunc(ctx, func() { h.end(ctx.Err()) })
	go func() {
		<-h.exited
		stop()
	}()
	return h, nil
}

// hostCommand returns the command that starts the program bin as the tool host of the absolute folder cwd,
// for a program that runs as the user with the id user. The host gets --protect for every path of protected. It starts
// nothing.
func hostCommand(user int, bin, cwd string, protected []string) (*exec.Cmd, error) {
	if err := checkUser(user); err != nil {
		return nil, err
	}
	cmd := exec.Command(bin)
	for _, path := range protected {
		cmd.Args = append(cmd.Args, "--protect", path)
	}
	cmd.Dir = cwd
	cmd.Env = append(hostEnvironment(os.Environ()), "PWD="+cwd)
	cmd.Stderr = os.Stderr // remarks for a person
	// An interrupt from the keyboard goes to the group of the terminal. The host must live on to stop
	// its commands, which have groups of their own. The session is how endCommands finds them; with it they also have no
	// terminal, so none can read what a person types or type an answer for them.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd, nil
}

// checkUser refuses the user id of root.
func checkUser(id int) error {
	if id == 0 {
		return ErrRoot
	}
	return nil
}

// newToolHost returns the client of a host behind two streams. wait returns when the host has ended and
// is called once, after the end of out; kill ends a host that does not end by itself.
func newToolHost(cwd string, in io.WriteCloser, out io.Reader, wait func() error, kill func()) *ToolHost {
	h := &ToolHost{
		cwd: cwd, in: in, open: map[string][]chan answer{},
		gone: make(chan struct{}), exited: make(chan struct{}), kill: kill,
	}
	go func() {
		h.end(h.read(out))
		// The host stops its calls now and may still want to tell their results.
		_, _ = io.Copy(io.Discard, out)
		h.exit = wait()
		close(h.exited)
	}()
	return h
}

// hostVariables are the variables a command may see, as the host itself passes them on. LC_ and what
// follows it belong to them.
var hostVariables = map[string]bool{
	"HOME": true, "LANG": true, "LANGUAGE": true, "LOGNAME": true, "PATH": true, "SHELL": true, "TERM": true,
	"TMPDIR": true, "TZ": true, "USER": true,
}

// hostEnvironment returns the variables of env that the host gets.
func hostEnvironment(env []string) []string {
	var out []string
	for _, v := range env {
		if name, _, _ := strings.Cut(v, "="); hostVariables[name] || strings.HasPrefix(name, "LC_") {
			out = append(out, v)
		}
	}
	return out
}

// Close ends the host and waits for it. Calls that run are stopped by the host; whoever waits for one
// gets ErrHostGone. Closing it again changes nothing.
func (h *ToolHost) Close() error {
	h.end(errClosed)
	<-h.exited
	if h.exit != nil {
		return fmt.Errorf("local: the tool host: %w", h.exit)
	}
	return nil
}

// Err says why the host is gone, for a log, and nil while it serves.
func (h *ToolHost) Err() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.err
}

// end gives the host up. The first reason counts. The end of its input tells the host to stop its calls
// and to end; when it does not, it is killed.
func (h *ToolHost) end(why error) {
	h.mu.Lock()
	if h.err != nil {
		h.mu.Unlock()
		return
	}
	h.err = fmt.Errorf("%w: %w", ErrHostGone, why)
	close(h.gone)
	h.mu.Unlock()
	_ = h.in.Close()
	go func() {
		late := time.NewTimer(exitGrace)
		defer late.Stop()
		select {
		case <-h.exited:
		case <-late.C:
			h.kill()
		}
	}()
}

// read hands the answers to their calls until the stream ends, and returns why it ended.
func (h *ToolHost) read(out io.Reader) error {
	lines := bufio.NewScanner(out)
	lines.Buffer(nil, maxAnswerLine+2) // the line feed, and one byte that shows that a line is too long
	for lines.Scan() {
		var a answer
		if len(lines.Bytes()) > maxAnswerLine || json.Unmarshal(lines.Bytes(), &a) != nil {
			return errDamaged
		}
		switch {
		case a.T != "result":
			// Updates are for a person who watches; the result says all of it.
		case a.ID == "":
			return errFault // the text is for whoever wrote this client; the host has it in its log
		case a.Status != "ok" && a.Status != "error":
			return errDamaged
		default:
			h.deliver(a)
		}
	}
	if err := lines.Err(); errors.Is(err, bufio.ErrTooLong) {
		return errDamaged
	} else if err != nil {
		return err
	}
	return io.EOF
}

// deliver gives a result to the oldest call of its id. A result nobody waits for is dropped.
func (h *ToolHost) deliver(a answer) {
	h.mu.Lock()
	defer h.mu.Unlock()
	waiting := h.open[a.ID]
	if len(waiting) == 0 {
		return
	}
	waiting[0] <- a // it has room for one
	if len(waiting) == 1 {
		delete(h.open, a.ID)
	} else {
		h.open[a.ID] = waiting[1:]
	}
}

// send writes one line.
func (h *ToolHost) send(r request) error {
	var line bytes.Buffer
	enc := json.NewEncoder(&line)
	enc.SetEscapeHTML(false) // the arguments go out as the engine digested them
	if err := enc.Encode(r); err != nil {
		return err
	}
	if line.Len()-1 > maxRequestLine {
		return errors.New("local: the call is longer than the tool host takes")
	}
	h.write.Lock()
	defer h.write.Unlock()
	select {
	case <-h.gone:
		return h.Err()
	default:
	}
	if _, err := h.in.Write(line.Bytes()); err != nil {
		// A part of a line may be out, so no other line can follow. The host never runs a line without its end.
		h.end(err)
		return h.Err()
	}
	return nil
}

// call runs one tool and returns its result.
//
// When ctx ends, the host is told to stop the call, and its result, which says that it was stopped or that
// it had just finished, is still the answer: only the host knows which. A host that does not answer in
// time is ended.
//
// The error wraps ErrNotSent when the call never ran, and ErrHostGone when nobody knows.
func (h *ToolHost) call(ctx context.Context, id, tool string, args []byte, l limits) (answer, error) {
	if err := ctx.Err(); err != nil {
		return answer{}, fmt.Errorf("%w: %w", ErrNotSent, err)
	}
	result := make(chan answer, 1)
	h.mu.Lock()
	h.open[id] = append(h.open[id], result)
	h.mu.Unlock()

	sent, done := make(chan struct{}), make(chan struct{})
	defer close(done)
	stop := context.AfterFunc(ctx, func() {
		deaf := time.AfterFunc(stopGrace, func() { h.end(errDeaf) })
		defer deaf.Stop()
		select { // a cancel that comes before its call does nothing
		case <-sent:
			_ = h.send(request{V: 1, Op: "cancel", ID: id}) // an error means that the host is gone
		case <-done:
		}
		select {
		case <-done:
		case <-h.gone:
		}
	})
	defer stop()

	if err := h.send(request{V: 1, Op: "exec", ID: id, Tool: tool, Args: args, Cwd: h.cwd, Limits: &l}); err != nil {
		h.forget(id, result)
		return answer{}, fmt.Errorf("%w: %w", ErrNotSent, err)
	}
	close(sent)
	select {
	case a := <-result:
		return a, nil
	case <-h.gone:
	}
	select { // the last line of a host counts
	case a := <-result:
		return a, nil
	default:
		return answer{}, h.Err()
	}
}

// forget takes a call out that has no result to wait for.
func (h *ToolHost) forget(id string, result chan answer) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var rest []chan answer
	for _, c := range h.open[id] {
		if c != result {
			rest = append(rest, c)
		}
	}
	if h.open[id] = rest; len(rest) == 0 {
		delete(h.open, id)
	}
}

// CommandEnvironment returns the variables of this program that another program started for the person may see: those of
// hostVariables and no other one, so no key.
func CommandEnvironment() []string { return hostEnvironment(os.Environ()) }

// EndCommands kills the process groups that the session of leader holds beside that of the leader. It is called for a
// program that was started with a session of its own, before it is waited for. Linux only; elsewhere it does nothing.
func EndCommands(leader int) { endCommands(leader) }

// HideFromCommands closes the files of this program below /proc to the other programs of the same user. Linux only.
func HideFromCommands() error { return hideFromCommands() }
