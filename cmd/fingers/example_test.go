package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// exampleSettings is the settings file for a run of the measured set (docs/built/FX-165.md).
const exampleSettings = "../../bench/tasks/example/settings.json"

// TestExampleSettings: the reader of the settings takes the example file, so a field that it does not know is found here,
// and the file holds the name of the key's variable and nothing in its place.
func TestExampleSettings(t *testing.T) {
	path, err := filepath.Abs(exampleSettings)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := readConfig("run", []string{"-config", path, "do it"}, &syncText{})
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Models) != 1 || cfg.Models[0].KeyEnv != "ANTHROPIC_API_KEY" || !cfg.Models[0].AdaptiveThinking || cfg.Models[0].Effort != "medium" {
		t.Errorf("the example has the models %+v", cfg.Models)
	}
}

// effortSettings is a model with adaptive thinking and an effort, with the key of the tests.
const effortSettings = `{"tool_host":"unused","models":[{"provider":"anthropic","id":"m","family":"anthropic_messages",` +
	`"base_url":"https://models.example.com","key_env":"FINGERS_TEST_KEY","window":200000,"max_output":8192,` +
	`"adaptive_thinking":true,"effort":"medium"}]}`

// TestEffortReachesTheProvider: a run asks for the adaptive thinking and the effort of the settings, with cache marks.
func TestEffortReachesTheProvider(t *testing.T) {
	bubble(t, "a run", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "settings.json")
		write(t, path, effortSettings)
		cfg, err := readConfig("run", []string{"-config", path, "-work-dir", t.TempDir(), "do it"}, &syncText{})
		if err != nil {
			t.Fatal(err)
		}
		cfg.Env = "test"
		p := &provider{answers: []said{{text: "done"}}}
		got := task(t, &cfg, p, newWorkshop(cfg.WorkDir), "do it")
		sent := p.requests()
		if got.err != nil || len(sent) == 0 {
			t.Fatalf("the run: %v, %d requests", got.err, len(sent))
		}
		for _, want := range []string{`"thinking":{"type":"adaptive"`, `"output_config":{"effort":"medium"}`, `"cache_control"`} {
			if !strings.Contains(sent[0], want) {
				t.Errorf("the request lacks %s", want)
			}
		}
	})
}

// TestEffortNames: a level that the program does not know is refused and not read as another one.
func TestEffortNames(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	write(t, path, strings.Replace(goodSettings, `"window"`, `"effort":"hihg","window"`, 1))
	if _, err := readConfig("run", []string{"-config", path, "x"}, &syncText{}); err == nil || !strings.Contains(err.Error(), "effort of a/m/1") {
		t.Errorf("the error is %v", err)
	}
}
