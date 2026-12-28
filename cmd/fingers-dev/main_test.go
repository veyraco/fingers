package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/ee/saving"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/engine/compact"
	"github.com/veyraco/fingers/engine/compact/control"
	"github.com/veyraco/fingers/engine/lifecycle"
	"github.com/veyraco/fingers/server"
)

// TestTrial: the program with fake ports and stores in memory brings its scripted job to its end.
func TestTrial(t *testing.T) {
	var out, errs strings.Builder
	if code := run(t.Context(), []string{"-trial"}, &out, &errs); code != exitOK {
		t.Fatalf("exit code %d\n%s\n%s", code, out.String(), errs.String())
	}
	if !strings.Contains(out.String(), "ended: finished, 4 turns") || strings.Contains(errs.String(), "ALARM") {
		t.Errorf("the trial says %s\n%s", out.String(), errs.String())
	}
}

func fakeCopy(t *testing.T, args ...string) *devCopy {
	t.Helper()
	cfg, err := readConfig(args, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	c, err := newCopy(t.Context(), cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestCopy: every start has a copy id of its own, the journals are swept by a sweeper that asks first, and after the planned
// end no shard is left and no run starts.
func TestCopy(t *testing.T) {
	c := fakeCopy(t)
	if c.id == fakeCopy(t).id {
		t.Error("two starts have one copy id")
	}
	if c.sweeper.Ready == nil || c.sweeper.Store == nil {
		t.Fatal("nobody sweeps the journals")
	}
	if c.sweeper.Relist == nil {
		t.Error("nobody finds a journal that was not listed")
	}
	if ready, err := c.sweeper.Ready(t.Context(), c.ref); ready {
		t.Errorf("the journal of a run that is not over may go: %v", err)
	}
	if err := c.server.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := c.wait(t.Context(), io.Discard); err != nil {
		t.Fatal(err)
	}
	// The record is packed beside the run, and only the holder of the shard says that the journal may go.
	for try := 0; ; try++ {
		ready, err := c.sweeper.Ready(t.Context(), c.ref)
		if ready {
			break
		}
		if try == 200 {
			t.Fatalf("the journal of the ended run stays: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if days := c.objects.daysOf(lifecycle.RecordKey(c.ref)); days != runHistory {
		t.Errorf("the record of the run stays %d days", days)
	}
	if err := c.server.Drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := c.engine.Stats().Shards; n != 0 {
		t.Errorf("%d shards are left", n)
	}
	if status := c.engine.Wake(c.ref.Org, c.ref.Run, 0, engine.WakePlaced); status == engine.WakeAccepted {
		t.Error("a run was accepted after the end")
	}
}

// TestSaver: the copy has the saver of ee/saving unless the flag switches it off.
func TestSaver(t *testing.T) {
	for _, c := range []struct {
		args []string
		on   bool
	}{{nil, true}, {[]string{"-saver=false"}, false}} {
		wired := fakeCopy(t, c.args...).saver
		if wired == nil {
			t.Errorf("%v: the copy has no saver", c.args)
			continue
		}
		saver := wired(control.Setup{})
		if _, on := saver.(*saving.Saver); on != c.on {
			t.Errorf("%v: the saver is %T", c.args, saver)
		}
		if _, off := saver.(compact.SaveNothing); off == c.on {
			t.Errorf("%v: the saver is %T", c.args, saver)
		}
	}
}

// TestRefusals: the program takes no store but the one in memory, no address that others reach, and no key in its settings.
func TestRefusals(t *testing.T) {
	file := func(text string) string {
		path := filepath.Join(t.TempDir(), "dev.json")
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	local := func(key string) string {
		return `{"ports":"local","order":"tidy","tool_host":"toolhost","work_dir":".","connection":{"family":"openai_chat",
			"base_url":"https://models.example/v1","model":"m","window":1000,"max_output":100,"key_env":"` + key + `"}}`
	}
	for name, c := range map[string]struct {
		args []string
		want string // empty: it is taken
	}{
		"nothing":                   {nil, ""},
		"a store of other copies":   {[]string{"-store", "postgres://db.example/cell"}, "store in memory"},
		"the same in the file":      {[]string{"-config", file(`{"store":"postgres"}`)}, "store in memory"},
		"no store":                  {[]string{"-store", ""}, "store in memory"},
		"a flag wins over the file": {[]string{"-config", file(`{"store":"postgres"}`), "-store", "memory"}, ""},
		"every address":             {[]string{"-listen", ":7420"}, "this machine only"},
		"an outside address":        {[]string{"-health", "192.0.2.1:7421"}, "this machine only"},
		"an unknown setting":        {[]string{"-config", file(`{"stores":"memory"}`)}, "unknown field"},
		"unknown ports":             {[]string{"-ports", "real"}, "fake or local"},
		"local without a model":     {[]string{"-ports", "local", "-order", "tidy", "-unattended"}, "tool_host"},
		"local":                     {[]string{"-config", file(local("MODEL_KEY")), "-unattended"}, ""},
		"local and nobody said so":  {[]string{"-config", file(local("MODEL_KEY"))}, "nobody is asked"},
		"a file cannot say so":      {[]string{"-config", file(`{"unattended":true}`)}, "unknown field"},
		"a key as a name":           {[]string{"-config", file(local("sk-very-secret")), "-unattended"}, "never the key"},
	} {
		_, err := readConfig(c.args, io.Discard)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: got %v, want %q", name, err, c.want)
		case err != nil && strings.Contains(err.Error(), "sk-very-secret"):
			t.Errorf("%s: the error quotes the key", name)
		}
	}
}

// TestOnlyThisMachine: a page that reaches the port under a name of its own gets nothing.
func TestOnlyThisMachine(t *testing.T) {
	handler := onlyThisMachine(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	for host, want := range map[string]int{
		"127.0.0.1:7420": 200, "localhost:7420": 200, "[::1]:7420": 200, "localhost": 200,
		"evil.example:7420": 403, "127.0.0.1.evil.example": 403, "": 403,
	} {
		r, w := httptest.NewRequest(http.MethodPost, "/", nil), httptest.NewRecorder()
		r.Host = host
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("host %q: %d", host, w.Code)
		}
	}
	if role, _ := byOperation(httptest.NewRequest(http.MethodPost, "/other", nil)); role != server.RoleNone {
		t.Errorf("an unknown operation has role %d", role)
	}
}

// writes calls itself with everything that the program prints.
type writes func(text []byte)

func (w writes) Write(text []byte) (int, error) {
	w(text)
	return len(text), nil
}

// TestToolHostOutlivesTheHandOver: the end of the program (SIGTERM ends ctx) does not end the tool host, because the last turn
// needs it. It ends after the shards are gone. The host is a real process, a script that notes the end of its input. The model
// has no key here, so the run stops before it reaches one, and nothing goes over a network.
func TestToolHostOutlivesTheHandOver(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("local.StartToolHost refuses root")
	}
	dir := t.TempDir()
	host, over := filepath.Join(dir, "toolhost"), filepath.Join(dir, "over")
	if err := os.WriteFile(host, []byte("#!/bin/sh\ncat >/dev/null\n: >over\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	ended := func() bool {
		_, err := os.Stat(over)
		return err == nil
	}
	t.Setenv("FINGERS_TEST_NO_KEY", "")
	cfg := config{
		Ports: portsLocal, Store: storeMemory, Order: "tidy", ToolHost: host, WorkDir: dir,
		Connection: connection{
			Family: "openai_chat", BaseURL: "https://models.example/v1", Model: "m", Window: 100000, MaxOutput: 1000,
			KeyEnv: "FINGERS_TEST_NO_KEY",
		},
		trial: true, // without the two listeners
	}
	ctx, sigterm := context.WithCancel(t.Context())
	defer sigterm()
	log := slog.New(slog.DiscardHandler)
	c, err := newCopy(ctx, cfg, log)
	if err != nil {
		t.Fatal(err)
	}
	closed, end := false, c.close
	c.close = func() error {
		closed = true
		if n := c.engine.Stats().Shards; n != 0 {
			t.Errorf("the tool host is ended while the copy has %d shards", n)
		}
		time.Sleep(200 * time.Millisecond) // a host that ctx has ended needs a moment to say so
		if ended() {
			t.Error("the tool host ended with ctx, before the hand-over was over")
		}
		return end()
	}
	_ = c.play(ctx, cfg, writes(func([]byte) { // the run has come to its stop, and the copy still has its shard
		if n := c.engine.Stats().Shards; n != 1 {
			t.Errorf("the copy has %d shards before its end", n)
		}
		sigterm()
	}), log)
	if ctx.Err() == nil || !closed || !ended() {
		t.Errorf("the run stopped: %t, the ports were closed: %t, the tool host has ended: %t", ctx.Err() != nil, closed, ended())
	}
}

// TestWaitEnds: a run that nobody works on does not hold the program for ever.
func TestWaitEnds(t *testing.T) {
	c := fakeCopy(t) // it is not started
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := c.wait(ctx, io.Discard); err == nil {
		t.Error("the run ended by itself")
	}
}

// TestHistoryDays: all that a run stores stays for the same days, also the entries that could not be read, and no object is stored
// at a place without a rule.
func TestHistoryDays(t *testing.T) {
	c := fakeCopy(t)
	place := strings.TrimSuffix(lifecycle.RecordKey(c.ref), "record.jsonl.zst")
	for _, key := range []string{
		lifecycle.RecordKey(c.ref), lifecycle.UnreadableKey(c.ref), place + "results/1-1", place + "images/ab",
	} {
		if err := c.objects.Put(t.Context(), c.ref.Org, key, strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
		if days := c.objects.daysOf(key); days != runHistory {
			t.Errorf("%s stays %d days, want %d", key, days, runHistory)
		}
	}
	other := c.ref
	other.Org[0]++
	for _, key := range []string{"record.jsonl.zst", place, lifecycle.RecordKey(other)} {
		if err := c.objects.Put(t.Context(), c.ref.Org, key, strings.NewReader("x")); err == nil {
			t.Errorf("%q was stored", key)
		}
	}
}
