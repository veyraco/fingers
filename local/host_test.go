package local

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// fakeHost is a tool host in this process, at the other end of two pipes. It gives each line to serve,
// one after another.
type fakeHost struct {
	mu   sync.Mutex
	seen []request
	out  io.WriteCloser
	ends func() // ends the host, as its death would
}

func (f *fakeHost) say(line string) { _, _ = io.WriteString(f.out, line+"\n") }

// requests returns the calls and cancels that came so far.
func (f *fakeHost) requests(op string) []request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(f.seen), func(r request) bool { return r.Op != op })
}

// connect returns a client and its fake host, which works in the folder /work.
func connect(t *testing.T, serve func(f *fakeHost, r request)) (*ToolHost, *fakeHost) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	f := &fakeHost{out: outW}
	f.ends = sync.OnceFunc(func() { _ = inR.Close(); _ = outW.Close() })
	go func() {
		defer f.ends()
		lines := bufio.NewScanner(inR)
		lines.Buffer(nil, maxRequestLine+2)
		for lines.Scan() {
			var r request
			if err := json.Unmarshal(lines.Bytes(), &r); err != nil {
				t.Errorf("the host got the line %.100q: %v", lines.Bytes(), err)
				return
			}
			f.mu.Lock()
			f.seen = append(f.seen, r)
			f.mu.Unlock()
			serve(f, r)
		}
	}()
	h := newToolHost("/work", inW, outR, func() error { return nil }, f.ends)
	t.Cleanup(func() { _ = h.Close() })
	return h, f
}

// result is the line of a finished call.
func result(id, status, text string) string {
	line, err := json.Marshal(map[string]any{"id": id, "t": "result", "status": status, "text": text})
	if err != nil {
		panic(err)
	}
	return string(line)
}

// TestCallsSideBySide: results find their calls by the id, in any order, and what is no result does not
// disturb them.
func TestCallsSideBySide(t *testing.T) {
	first := make(chan string, 1)
	h, f := connect(t, func(f *fakeHost, r request) {
		if r.ID == "a" {
			first <- r.ID
			return
		}
		f.say(`{"id":"b","t":"update","text":"half","new":1}`)
		f.say(result("nobody", "ok", "lost"))
		f.say(result("b", "ok", "of b"))
		f.say(result("a", "error", "of a"))
	})
	var wg sync.WaitGroup
	wg.Go(func() {
		if a, err := h.call(t.Context(), "a", "read", []byte(`{"path":"<x>"}`), tools[0].limits()); err != nil || a.Status != "error" || a.Text != "of a" {
			t.Errorf("call a: %+v, %v", a, err)
		}
	})
	<-first
	if a, err := h.call(t.Context(), "b", "bash", []byte(`{}`), tools[1].limits()); err != nil || a.Text != "of b" {
		t.Errorf("call b: %+v, %v", a, err)
	}
	wg.Wait()
	r := f.requests("exec")[0]
	want := limits{MaxBytes: 51200, MaxLines: 2000, TimeoutMs: 120000, MaxImageBytes: 3750000}
	if r.V != 1 || r.Tool != "read" || r.Cwd != "/work" || string(r.Args) != `{"path":"<x>"}` || *r.Limits != want {
		t.Errorf("the request is %+v with the limits %+v", r, r.Limits)
	}
}

// TestHostThatBreaksTheProtocol: such a host is ended and every open call is unknown. The text of a fault
// reaches nobody who could show it to a model.
func TestHostThatBreaksTheProtocol(t *testing.T) {
	for name, line := range map[string]string{
		"a fault":          `{"id":"","t":"result","status":"error","text":"secret remark"}`,
		"no JSON":          `{"id":"a",`,
		"no such status":   `{"id":"a","t":"result","status":"fine","text":""}`,
		"damaged picture":  `{"id":"a","t":"result","status":"ok","text":"","images":[{"mediaType":"image/png","data":"!"}]}`,
		"a line too large": result("a", "ok", strings.Repeat("x", maxAnswerLine)),
	} {
		h, _ := connect(t, func(f *fakeHost, _ request) { f.say(line) })
		_, err := h.call(t.Context(), "a", "ls", []byte(`{}`), tools[6].limits())
		if !errors.Is(err, ErrHostGone) || errors.Is(err, ErrNotSent) || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: got %v", name, err)
		}
		_, err = h.call(t.Context(), "b", "ls", []byte(`{}`), tools[6].limits())
		if !errors.Is(err, ErrNotSent) || !errors.Is(err, ErrHostGone) || h.Err() == nil {
			t.Errorf("%s: a later call got %v", name, err)
		}
	}
}

// TestCancelledCall: the end of the context stops the call at the host, and the host's word is the result.
func TestCancelledCall(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	h, f := connect(t, func(f *fakeHost, r request) {
		if r.Op == "exec" {
			cancel()
			return
		}
		f.say(result(r.ID, "error", "stopped"))
	})
	if a, err := h.call(ctx, "a", "bash", []byte(`{}`), tools[1].limits()); err != nil || a.Text != "stopped" {
		t.Errorf("got %+v, %v", a, err)
	}
	if n := len(f.requests("cancel")); n != 1 {
		t.Errorf("%d cancels were sent", n)
	}
	if _, err := h.call(ctx, "b", "bash", []byte(`{}`), tools[1].limits()); !errors.Is(err, ErrNotSent) || !errors.Is(err, context.Canceled) {
		t.Errorf("a call after the end of the context: %v", err)
	}
	if n := len(f.requests("exec")); n != 1 {
		t.Errorf("%d calls were sent", n)
	}
}

// TestDeafHost: a host that does not stop a call in time is ended, and one that does not end is killed.
func TestDeafHost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		killed := false
		h := newToolHost("/work", inW, outR, func() error { return nil }, func() { killed = true; _ = outW.Close() })
		go func() { _, _ = io.Copy(io.Discard, inR) }()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		start := time.Now()
		if _, err := h.call(ctx, "a", "bash", []byte(`{}`), tools[1].limits()); !errors.Is(err, ErrHostGone) || errors.Is(err, ErrNotSent) {
			t.Errorf("got %v", err)
		}
		if waited := time.Since(start); waited != time.Second+stopGrace {
			t.Errorf("the call ended after %v", waited)
		}
		_ = h.Close()
		if waited := time.Since(start); !killed || waited != time.Second+stopGrace+exitGrace {
			t.Errorf("killed is %v after %v", killed, waited)
		}
	})
}

// TestTooLongRequest: a call that does not fit in a line is not sent, and the host goes on.
func TestTooLongRequest(t *testing.T) {
	h, _ := connect(t, func(f *fakeHost, r request) { f.say(result(r.ID, "ok", "")) })
	long := []byte(`{"content":"` + strings.Repeat("x", maxRequestLine) + `"}`)
	if _, err := h.call(t.Context(), "a", "write", long, tools[3].limits()); !errors.Is(err, ErrNotSent) {
		t.Errorf("got %v", err)
	}
	if _, err := h.call(t.Context(), "b", "ls", []byte(`{}`), tools[6].limits()); err != nil {
		t.Errorf("the next call: %v", err)
	}
}

// TestHostCommand: the host is never started as root (GR691), and its environment holds no key of a provider.
func TestHostCommand(t *testing.T) {
	t.Setenv("FINGERS_TEST_API_KEY", "the key")
	t.Setenv("LC_ALL", "C")
	if cmd, err := hostCommand(0, "/bin/host", "/work", nil); !errors.Is(err, ErrRoot) || cmd != nil {
		t.Errorf("root: %v, %v", cmd, err)
	}
	cmd, err := hostCommand(501, "/bin/host", "/work", []string{"/keys", "/keys.lock"})
	if err != nil {
		t.Fatalf("an ordinary user: %v", err)
	}
	for _, v := range cmd.Env { // nil would mean the whole environment of this program
		if strings.Contains(v, "the key") {
			t.Error("the host gets the key")
		}
	}
	if want := []string{"/bin/host", "--protect", "/keys", "--protect", "/keys.lock"}; !slices.Equal(cmd.Args, want) {
		t.Errorf("the arguments are %q, want %q", cmd.Args, want)
	}
	if !slices.Contains(cmd.Env, "LC_ALL=C") || !slices.Contains(cmd.Env, "PWD=/work") {
		t.Errorf("the host gets %q", cmd.Env)
	}
	if cmd.Path != "/bin/host" || cmd.Dir != "/work" || cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setsid {
		t.Errorf("the command is %+v", cmd)
	}
}

// TestHostEnvironment: no key of a provider reaches the place where a model runs commands.
func TestHostEnvironment(t *testing.T) {
	got := hostEnvironment([]string{"PATH=/bin", "OPENAI_API_KEY=k", "LC_ALL=C", "HOME=/h=1", "HOMER=x", "PWD=/", "BASH_ENV=/x", "broken"})
	if want := []string{"PATH=/bin", "LC_ALL=C", "HOME=/h=1"}; !slices.Equal(got, want) {
		t.Errorf("the host gets %q, want %q", got, want)
	}
}
