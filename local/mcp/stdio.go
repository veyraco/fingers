package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/veyraco/fingers/local"
)

// stopGrace is how long a program has to end after its input was closed, before it is killed.
const stopGrace = 2 * time.Second

// stdio speaks with a program over its standard input and output, one message a line.
type stdio struct {
	in      io.WriteCloser
	out     io.ReadCloser
	send    chan []byte // one task writes, so that a program that does not read blocks no caller
	replies chan []byte // the one reply to a request of the program that waits to be written
	changed func()
	kill    func()

	mu      sync.Mutex
	last    int
	waiting map[string]chan message

	gone   chan struct{} // closed when no answer comes any more
	exited chan struct{} // closed when the program was waited for
}

// newStdio speaks over two streams. reap is called once, after the end of out: it ends what is left of the program and
// waits for it. kill ends a program that does not end by itself.
func newStdio(in io.WriteCloser, out io.ReadCloser, reap, kill, changed func()) *stdio {
	s := &stdio{
		in: in, out: out, send: make(chan []byte), replies: make(chan []byte, 1), changed: changed, kill: kill,
		waiting: map[string]chan message{}, gone: make(chan struct{}), exited: make(chan struct{}),
	}
	go func() {
		s.read()
		close(s.gone)
		reap()
		close(s.exited)
	}()
	go func() {
		for {
			var line []byte
			select {
			case line = <-s.send:
			case line = <-s.replies:
			case <-s.gone:
				return
			}
			if _, err := s.in.Write(line); err != nil {
				return // the read side tells the end
			}
		}
	}()
	return s
}

// startProgram starts the program of an entry with a closed environment, in a session of its own, in the folder dir. The
// entry was checked, and path is what its first word named.
func startProgram(path string, args, env []string, dir string, changed func()) (*stdio, error) {
	cmd := exec.Command(path, args...)
	cmd.Dir, cmd.Env = dir, append(env, "PWD="+dir)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	// Standard error stays nil, which is /dev/null: a program can print its keys there.
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("the program did not start: %w", errors.Unwrap(err))
	}
	var mu sync.Mutex
	reaped := false // after Wait the number can be that of another process
	end := func(last bool) {
		mu.Lock()
		defer mu.Unlock()
		if reaped {
			return
		}
		local.EndCommands(cmd.Process.Pid)
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // it may have ended already
		reaped = last
	}
	reap := func() {
		end(true)
		_ = cmd.Wait()
	}
	return newStdio(in, out, reap, func() { end(false) }, changed), nil
}

func (s *stdio) read() {
	lines := bufio.NewScanner(s.out)
	lines.Buffer(make([]byte, 64<<10), maxMessage)
	for lines.Scan() {
		var m message
		if json.Unmarshal(lines.Bytes(), &m) != nil {
			continue // a program that prints beside the protocol
		}
		switch {
		case m.Method == listChanged:
			s.changed()
		case m.Method != "" && m.ID != nil:
			// Not waited for: the program may not read, and the answers of the others have to be read. One reply waits, and
			// the ones that find it there are dropped, so that a program that only asks takes no memory.
			if line, err := json.Marshal(reply(m)); err == nil {
				select {
				case s.replies <- append(line, '\n'):
				default:
				}
			}
		case m.Method == "":
			s.mu.Lock()
			to := s.waiting[string(m.ID)]
			delete(s.waiting, string(m.ID))
			s.mu.Unlock()
			if to != nil {
				to <- m
			}
		}
	}
	// A line that is too long ends the program too: what follows it cannot be told apart.
}

// write gives one message to the writer.
func (s *stdio) write(ctx context.Context, m message) error {
	line, err := json.Marshal(m)
	if err != nil {
		return errNotSent
	}
	select { // a program that is gone got nothing, also while the writer has not seen it yet
	case <-s.gone:
		return errNotSent
	default:
	}
	select {
	case s.send <- append(line, '\n'):
		return nil
	case <-s.gone:
		return errNotSent
	case <-ctx.Done():
		return errNotSent
	}
}

func (s *stdio) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	answer := make(chan message, 1)
	s.mu.Lock()
	s.last++
	id := strconv.Itoa(s.last)
	s.waiting[id] = answer
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.waiting, id)
		s.mu.Unlock()
	}()
	if err := s.write(ctx, message{Version: "2.0", ID: json.RawMessage(id), Method: method, Params: params}); err != nil {
		return nil, err
	}
	select {
	case m := <-answer:
		return m.outcome()
	case <-s.gone:
		select { // the last line counts
		case m := <-answer:
			return m.outcome()
		default:
			return nil, errEnded
		}
	case <-ctx.Done():
		told, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = s.notify(told, "notifications/cancelled", map[string]any{"requestId": json.RawMessage(id)})
		return nil, ended(ctx)
	}
}

func (s *stdio) notify(ctx context.Context, method string, params any) error {
	return s.write(ctx, message{Version: "2.0", Method: method, Params: params})
}

// close ends the program: its input is closed, and what is left after stopGrace is killed, its children too.
func (s *stdio) close() {
	_ = s.in.Close()
	timer := time.NewTimer(stopGrace)
	defer timer.Stop()
	select {
	case <-s.exited:
		return
	case <-timer.C:
	}
	s.kill()
	// A child that began a session of its own can hold the pipe open, and no end of it would come.
	if err := s.out.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
		return
	}
	<-s.exited
}
