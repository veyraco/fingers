package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/openairesponses"
	"github.com/veyraco/fingers/port"
)

// This file is the level of effort of run and chat. The levels are those of the engine (port.Efforts). The flag -effort
// comes first, then the level that the session keeps, then that of the model in the settings. Without all three nothing
// about effort is sent.

// entryThinking is the entry of a session file that holds the level of effort from there on.
const entryThinking = "thinking_level_change"

// effortNames lists the levels for a person.
func effortNames() string {
	last := len(port.Efforts) - 1
	return strings.Join(port.Efforts[:last], ", ") + " or " + port.Efforts[last]
}

// effortless are the models of which their provider says that they do not reason, so a request with a level of effort
// for one of them is one that it does not take. A model that is not listed takes the level as it is.
//
//   - https://developers.openai.com/api/docs/models/compare?model=gpt-4o and ?model=gpt-4o-mini: "Reasoning tokens: Not
//     supported"
//   - https://developers.openai.com/api/docs/models/gpt-4.1, gpt-4.1-mini and gpt-4.1-nano: a model without a reasoning
//     step
//   - https://developers.openai.com/api/docs/guides/graders: "reasoning_effort is not supported for non-reasoning models"
var effortless = []string{"gpt-4o", "gpt-4o-mini", "gpt-4.1", "gpt-4.1-mini", "gpt-4.1-nano"}

// snapshot is the date behind the id of one release of a model.
var snapshot = regexp.MustCompile(`-\d{4}-\d{2}-\d{2}$`)

// takesNoEffort reports whether a model of the catalogue is one of effortless, under its name or that of a release. The
// names are those of the OpenAI families.
func takesNoEffort(family, id string) bool {
	if family != dialect.OpenAIChat && family != openairesponses.Name {
		return false
	}
	return slices.Contains(effortless, snapshot.ReplaceAllString(id, ""))
}

// effort returns the level that the conversation keeps: that of its last entry about it. It is empty when there is none,
// and when that entry holds a word that is no level of the engine, as a session from elsewhere can.
func (c *conversation) effort() string {
	for _, e := range slices.Backward(c.branch()) {
		if e.Type != entryThinking {
			continue
		}
		var entry struct {
			ThinkingLevel string `json:"thinkingLevel"`
		}
		if json.Unmarshal(e.Raw, &entry) != nil || !slices.Contains(port.Efforts, entry.ThinkingLevel) {
			return ""
		}
		return entry.ThinkingLevel
	}
	return ""
}

// startEffort takes the level of a conversation that was opened: that of the flag, else the one that the session keeps,
// else that of the model. A session file keeps it from now on. The entry is written without an event: run -json has not
// written the header of the session yet.
func (t *talk) startEffort(flag, ofModel string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	kept := t.conv.effort()
	t.level = cmp.Or(flag, kept, ofModel)
	if t.save == nil || t.level == kept {
		return nil
	}
	e, err := t.conv.add(entryThinking, time.Now(), object{"thinkingLevel": t.level})
	if err != nil {
		return err
	}
	return t.save(e)
}

// leftOutText is the sentence about a level that does not reach the model.
func leftOutText(alias, level string) string {
	return "The model " + alias + " takes no effort: the level " + level + " was left out."
}

// effortLeftOut says once that the level of effort does not reach the model, which takes none: a line for the person,
// and with -json a record "notice", as the managed mode has it.
func (t *terminal) effortLeftOut(alias, level string) {
	text := leftOutText(alias, level)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.toldEffort {
		return
	}
	t.toldEffort = true
	fmt.Fprintf(t.errs, "fingers: %s\n", visible(text))
	if !t.json {
		return
	}
	line, err := encode(object{"type": "notice", "level": "warn", "code": "effort_left_out", "message": text})
	if err == nil {
		t.write(append(t.hide(line), '\n'))
	}
}
