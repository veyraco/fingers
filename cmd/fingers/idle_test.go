package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/dialect"
)

// TestModelIdleFlag: -model-idle, and model_idle of the settings, say when a silent model is asked again. The flag wins.
func TestModelIdleFlag(t *testing.T) {
	for _, c := range []struct {
		name, file, flag string
		want             time.Duration
	}{
		{"neither", "", "", 120 * time.Second},
		{"the flag, shorter", "", "10s", 10 * time.Second},
		{"the flag, longer", "", "5m", 5 * time.Minute},
		{"the settings", "20s", "", 20 * time.Second},
		{"the flag before the settings", "20s", "4m", 4 * time.Minute},
	} {
		bubble(t, c.name, func(t *testing.T) {
			settings := levelled(t, dialect.AnthropicMessages, "m", "")
			if c.file != "" {
				with(t, settings, `"model_idle":"`+c.file+`"`)
			}
			var flags []string
			if c.flag != "" {
				flags = []string{"-model-idle", c.flag}
			}
			began := time.Now()
			sent, got := levelRun(t, settings, t.TempDir(), []said{{silent: true}, {text: "done"}}, flags...)
			if got.err != nil || len(sent) != 2 {
				t.Fatalf("%v, %d requests", got.err, len(sent))
			}
			if took := time.Since(began); took < c.want || took > c.want+time.Minute {
				t.Errorf("the run took %v, want the second try after %v of silence", took, c.want)
			}
		})
	}
}

// TestModelIdleOfASummary: the call that writes a summary has the same limit on silence as a step.
func TestModelIdleOfASummary(t *testing.T) {
	bubble(t, "a summary", func(t *testing.T) {
		w := newWorkshop(t.TempDir())
		p := &provider{answers: []said{{text: "I know the road.", usage: firstUse}}}
		cfg := settingsOf(w.folder)
		cfg.session = filepath.Join(t.TempDir(), "s.jsonl")
		if got := task(t, cfg, p, w, strings.Repeat("The old road leads past the mill. ", 2000)); got.err != nil {
			t.Fatal(got.err)
		}
		cfg.Models[0].CompactAt, cfg.idle = 8000, 10*time.Second
		next := &provider{answers: []said{{silent: true}, {text: "Done."}}}
		began := time.Now()
		got := task(t, cfg, next, w, "Where do I turn?")
		// The first request is the one for the summary. It is given up after the silence, and the answer goes out without one.
		if sent := next.requests(); got.err != nil || len(sent) != 2 || sent[0] == sent[1] {
			t.Fatalf("%v, %d requests", got.err, len(sent))
		}
		if took := time.Since(began); took < 10*time.Second || took > 70*time.Second {
			t.Errorf("the run took %v, want the answer after 10s of silence", took)
		}
	})
}

// TestWrongModelIdle: a time that is none, zero or less, and the setting in the managed mode, are wrong usage.
func TestWrongModelIdle(t *testing.T) {
	settings := levelled(t, dialect.AnthropicMessages, "m", "")
	for _, value := range []string{"0", "0s", "-1s", "soon", "90"} {
		_, err := readConfig("run", []string{"-config", settings, "-model-idle", value, "do it"}, &syncText{})
		if !errors.Is(err, errUsage) || !strings.Contains(err.Error(), "may say nothing") {
			t.Errorf("-model-idle %s: %v", value, err)
		}
	}
	with(t, settings, `"model_idle":"10m"`)
	_, err := readConfig("rpc", []string{"-config", settings, "-managed"}, &syncText{})
	if !errors.Is(err, errUsage) || !strings.Contains(err.Error(), "model_idle") {
		t.Errorf("model_idle in the managed mode: %v", err)
	}
}

// with puts one more member into the settings file.
func with(t *testing.T, path, member string) {
	t.Helper()
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	write(t, path, "{"+member+","+strings.TrimPrefix(string(text), "{"))
}
