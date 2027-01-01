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
	if len(cfg.Models) != 1 || cfg.Models[0].KeyEnv != "ANTHROPIC_API_KEY" {
		t.Errorf("the example has the models %+v", cfg.Models)
	}
}

// TestEffortReachesTheProvider: a run asks for the adaptive thinking and the effort of the settings, with cache marks.
func TestEffortReachesTheProvider(t *testing.T) {
	bubble(t, "a run with the example model", func(t *testing.T) {
		path, err := filepath.Abs(exampleSettings)
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := readConfig("run", []string{"-config", path, "-work-dir", t.TempDir(), "do it"}, &syncText{})
		if err != nil {
			t.Fatal(err)
		}
		cfg.Env, cfg.Models[0].KeyEnv = "test", "FINGERS_TEST_KEY"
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
