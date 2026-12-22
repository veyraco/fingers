// Package scenario plays the files of conformance/loop (format fingers.scenario.v1, conformance/FORMAT.md) against an
// agent loop and compares what happened with what the file expects (GR615, GR632).
//
// A test reads a file with Parse and gives Run a function that builds its Loop around the player: the loop gets the
// player's Model and Tools as its ports and calls the player's hooks and Emit at their places. The player is the
// model, the tools, the hooks, the observers and the person of the scenario; the loop under test is the only real
// thing.
//
// The player keeps the order of the calls and never changes the arguments of one: the field args of a hook is read
// and has no effect (GR615).
//
// All times come from core.Runtime. Run plays with simulated time and runs one task at a time in the order in which
// they became ready, and that is the order the files hold. A player made with New works under any runtime, but where
// two things are due at once their order is then that runtime's.
package scenario

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
)

// Format is the format of the files that Parse reads.
const Format = "fingers.scenario.v1"

// Scenario is one file. The fields have the meaning that conformance/FORMAT.md gives them; Parse has filled in the
// defaults.
type Scenario struct {
	Format      string
	ID          string
	Title       string
	Source      string
	Note        string
	Entry       string // only the recorder of the old loop reads it
	Start       Start
	Settings    Settings
	Tools       []Tool
	Model       []Turn
	ToolResults map[string]ToolResult
	Hooks       []Hook
	Listeners   []Listener
	Inputs      []Input
	Deviation   *string
	Expect      Outcome
	Legacy      json.RawMessage // what the old code did, to be read by people
}

// Start is the state before the first input.
type Start struct {
	System     string    `json:"system"`
	Tools      []string  `json:"tools"`
	Transcript []Message `json:"transcript"`
	Thinking   string    `json:"thinking"`
	Session    string    `json:"session"`
}

// Settings says how the loop is set up. The field Steering has no effect on an engine that takes every waiting
// message (DV-04).
type Settings struct {
	ToolExecution  string            `json:"toolExecution"`
	Steering       string            `json:"steering"`
	FollowUp       string            `json:"followUp"`
	KeepLast       int               `json:"keepLast"`
	Roles          map[string]string `json:"roles"`
	RecordIdentity bool              `json:"recordIdentity"`
}

// The values of Settings.ToolExecution and Settings.FollowUp.
const (
	Parallel   = "parallel"
	Sequential = "sequential"
	OneAtATime = "one-at-a-time"
	All        = "all"
)

// Tool is a tool that exists in the scenario.
type Tool struct {
	Name    string          `json:"name"`
	Effect  string          `json:"effect"`
	Schema  json.RawMessage `json:"schema"`
	Collect *Collect        `json:"collect"`
}

// Collect is the argument shim of a tool: the loop applies it before it checks the arguments.
type Collect struct {
	Fields []string `json:"fields"`
	Into   string   `json:"into"`
}

// Turn is what the model does when it is asked for the Turn-th time.
type Turn struct {
	Turn   int     `json:"turn"`
	Events []Piece `json:"events"`
	Throw  string  `json:"throw"`
}

// The kinds of pieces.
const (
	PieceText     = "text"
	PieceThinking = "thinking"
	PieceCall     = "tool_call"
	PieceProvider = "provider"
	PieceStop     = "stop"
)

// Piece is one piece of an answer, or one block of an assistant message.
type Piece struct {
	T      string `json:"t"`
	V      any    `json:"v,omitempty"` // the text, or the raw event of the provider
	ID     string `json:"id,omitempty"`
	Name   string `json:"name,omitempty"`
	Args   any    `json:"args,omitempty"`
	Reason string `json:"reason,omitempty"`
	Error  string `json:"error,omitempty"`
}

// Text returns the text of a piece of text or of reasoning.
func (p Piece) Text() string {
	text, _ := p.V.(string)
	return text
}

// ToolResult is what a call does.
type ToolResult struct {
	Text       string   `json:"text"`
	IsError    bool     `json:"isError"`
	AfterMs    int      `json:"afterMs"`
	Details    any      `json:"details"`
	Structured any      `json:"structured"`
	Usage      any      `json:"usage"`
	Terminate  bool     `json:"terminate"`
	Updates    []Update `json:"updates"`
	Throw      *string  `json:"throw"`
	Never      bool     `json:"never"`
}

// Update is the progress a tool reports while it runs, or after it.
type Update struct {
	Text    string `json:"text"`
	AfterMs int    `json:"afterMs"`
}

// Hook is what a hook does. The loop acts on Messages, Context, Model, Thinking, Decision, Block and Patch; the
// player has done the rest when the loop gets the value.
type Hook struct {
	At       string          `json:"at"`
	DelayMs  int             `json:"delayMs"`
	Throw    *string         `json:"throw"`
	Never    bool            `json:"never"`
	Messages []Message       `json:"messages"`
	Context  []Message       `json:"context"`
	Model    string          `json:"model"`
	Thinking string          `json:"thinking"`
	Decision string          `json:"decision"`
	Args     json.RawMessage `json:"args"` // has no effect (GR615)
	Block    *Block          `json:"block"`
	Patch    *Patch          `json:"patch"`
}

// The values of Hook.Decision.
const (
	DecisionEnd      = "end"
	DecisionContinue = "continue"
)

// Block refuses a call.
type Block struct {
	Reason    string `json:"reason"`
	Terminate bool   `json:"terminate"`
}

// Patch replaces parts of a result.
type Patch struct {
	Text       *string `json:"text"`
	Structured any     `json:"structured"`
	Details    any     `json:"details"`
	Usage      any     `json:"usage"`
	IsError    *bool   `json:"isError"`
	Terminate  *bool   `json:"terminate"`
}

// Listener is an observer of the events.
type Listener struct {
	On      string  `json:"on"`
	Message string  `json:"message"`
	Call    string  `json:"call"`
	DelayMs int     `json:"delayMs"`
	Fail    *string `json:"fail"`
}

// Action is what a person does.
type Action string

// The actions of an input.
const (
	ActPrompt   Action = "prompt"
	ActContinue Action = "continue"
	ActSteer    Action = "steer"
	ActFollowUp Action = "followUp"
	ActCancel   Action = "cancel"
	ActReset    Action = "reset"
	ActSet      Action = "set"
)

// Input is one action at one position.
type Input struct {
	At       string
	Action   Action
	Messages []Message // of a prompt, steer or followUp; a text has become a user message with its id
	Set      Change
}

// Change is what the action set replaces. A nil field stays as it is.
type Change struct {
	Tools      *[]string  `json:"tools"`
	Transcript *[]Message `json:"transcript"`
	Model      *string    `json:"model"`
	Thinking   *string    `json:"thinking"`
	Session    *string    `json:"session"`
	Identity   any        `json:"identity"`
}

// The roles of messages the loop knows.
const (
	RoleSystem     = "system"
	RoleUser       = "user"
	RoleAssistant  = "assistant"
	RoleToolResult = "toolResult"
)

// Message is one message of a transcript.
type Message struct {
	ID           string            `json:"id"`
	Role         string            `json:"role"`
	Text         string            `json:"text,omitempty"`
	Sections     map[string]string `json:"sections,omitempty"`
	ToolsAdded   []string          `json:"toolsAdded,omitempty"`
	ToolsRemoved []string          `json:"toolsRemoved,omitempty"`
	Blocks       []Piece           `json:"blocks,omitempty"`
	Stop         string            `json:"stop,omitempty"`
	Error        string            `json:"error,omitempty"`
	Call         string            `json:"call,omitempty"`
	Tool         string            `json:"tool,omitempty"`
	IsError      bool              `json:"isError,omitempty"`
	Details      any               `json:"details,omitempty"`
	Usage        any               `json:"usage,omitempty"`
	Ms           *int64            `json:"ms,omitempty"`
}

// The reasons an answer stops for.
const (
	StopEnd     = "end"
	StopToolUse = "tool_use"
	StopLength  = "length"
	StopError   = "error"
	StopAborted = "aborted"
)

// The types of the events a loop sends.
const (
	AgentStart     = "agent_start"
	TurnStart      = "turn_start"
	MessageStart   = "message_start"
	MessageUpdate  = "message_update"
	MessageEnd     = "message_end"
	ToolStart      = "tool_execution_start"
	ToolUpdate     = "tool_execution_update"
	ToolEnd        = "tool_execution_end"
	TurnEnd        = "turn_end"
	AgentEnd       = "agent_end"
	ProviderEvent  = "provider_event"
	entryStep      = "step"
	entrySettled   = "listener_settled"
	entryRunIsIdle = "run_idle"
)

// Event is one event of the loop, or an entry of the player between them.
type Event struct {
	Type        string   `json:"type"`
	Turn        int      `json:"turn,omitempty"`
	Message     string   `json:"message,omitempty"`
	Block       int      `json:"block,omitempty"`
	Kind        string   `json:"kind,omitempty"` // of the block: PieceText, PieceThinking or PieceCall
	Text        string   `json:"text,omitempty"` // of an update: only what is new
	Call        string   `json:"call,omitempty"`
	Tool        string   `json:"tool,omitempty"`
	Args        any      `json:"args,omitempty"`
	IsError     bool     `json:"isError,omitempty"`
	Structured  any      `json:"structured,omitempty"`
	Terminate   bool     `json:"terminate,omitempty"`
	ToolResults []string `json:"toolResults,omitempty"`
	Messages    []string `json:"messages,omitempty"`
	Data        any      `json:"data,omitempty"`
	At          string   `json:"at,omitempty"`
	On          string   `json:"on,omitempty"`
	Run         int      `json:"run,omitempty"`
}

// Request is what one model request held.
type Request struct {
	Turn     int      `json:"turn"`
	Messages []string `json:"messages"`
	Tools    []string `json:"tools"`
	Model    string   `json:"model,omitempty"`
	Thinking string   `json:"thinking,omitempty"`
	Session  string   `json:"session,omitempty"`
	Identity any      `json:"identity,omitempty"`
}

// Execution is one call that ran.
type Execution struct {
	Call string `json:"call"`
	Args any    `json:"args"`
}

// Queued is the messages that still wait.
type Queued struct {
	Steer    []string `json:"steer,omitempty"`
	FollowUp []string `json:"followUp,omitempty"`
	Next     []string `json:"next,omitempty"`
}

// Refusal is an input that the loop refused.
type Refusal struct {
	Input int    `json:"input"` // its number in the list, from 1
	Code  string `json:"code"`
}

// Outcome is everything that happened, or that must happen.
type Outcome struct {
	Events       []Event     `json:"events"`
	Transcript   []Message   `json:"transcript"`
	RequestCount int         `json:"requestCount"`
	Requests     []Request   `json:"requests,omitempty"`
	Executions   []Execution `json:"executions,omitempty"`
	Queued       Queued      `json:"queued,omitzero"`
	Errors       []Refusal   `json:"errors,omitempty"`
}

// Diff says in what way an outcome is not the wanted one: one line for each part that differs, and none when both
// are equal.
func (o Outcome) Diff(want Outcome) []string {
	var out []string
	out = append(out, diffList("event", o.Events, want.Events)...)
	out = append(out, diffList("message", o.Transcript, want.Transcript)...)
	if o.RequestCount != want.RequestCount {
		out = append(out, fmt.Sprintf("%d requests, want %d", o.RequestCount, want.RequestCount))
	}
	out = append(out, diffList("request", o.Requests, want.Requests)...)
	out = append(out, diffList("execution", o.Executions, want.Executions)...)
	out = append(out, diffList("queue", []Queued{o.Queued}, []Queued{want.Queued})...)
	return append(out, diffList("refused input", o.Errors, want.Errors)...)
}

// diffList compares two lists entry by entry and stops at the first difference: what follows it only repeats it.
func diffList[T any](what string, got, want []T) []string {
	for i := range max(len(got), len(want)) {
		g, w := entry(got, i), entry(want, i)
		if g != w {
			return []string{fmt.Sprintf("%s %d is %s, want %s", what, i+1, g, w)}
		}
	}
	return nil
}

func entry[T any](list []T, i int) string {
	if i >= len(list) {
		return "missing"
	}
	text, err := json.Marshal(list[i])
	if err != nil {
		return err.Error()
	}
	return string(text)
}

// file is a scenario as it is written.
type file struct {
	Format string `json:"format"`
	ID     string `json:"id"`
	Title  string `json:"title"`
	Source string `json:"source"`
	Note   string `json:"note"`
	Entry  string `json:"entry"`
	Start  struct {
		Start
		Tools *[]string `json:"tools"`
	} `json:"start"`
	Settings    Settings              `json:"settings"`
	Tools       []Tool                `json:"tools"`
	Model       []Turn                `json:"model"`
	ToolResults map[string]ToolResult `json:"toolResults"`
	Hooks       []Hook                `json:"hooks"`
	Listeners   []Listener            `json:"listeners"`
	Inputs      []struct {
		At       string          `json:"at"`
		Prompt   json.RawMessage `json:"prompt"`
		Continue bool            `json:"continue"`
		Steer    json.RawMessage `json:"steer"`
		FollowUp json.RawMessage `json:"followUp"`
		Cancel   bool            `json:"cancel"`
		Reset    bool            `json:"reset"`
		Set      *Change         `json:"set"`
	} `json:"inputs"`
	Deviation *string         `json:"deviation"`
	Expect    *Outcome        `json:"expect"`
	Legacy    json.RawMessage `json:"legacy"`
}

var (
	inputPosition = regexp.MustCompile(`^(?:start|run:\d+:idle|turn:\d+:(?:prepare|request|event:[1-9]\d*|after_answer|tools|finish)|call:[^:]+:(?:before|running|after|end))$`)
	hookPosition  = regexp.MustCompile(`^(?:turn:\d+:(?:prepare|request|finish)|call:[^:]+:(?:before|after))$`)
)

// Parse reads a scenario. An unknown field or position is an error, because the player would pass over it in silence.
func Parse(data []byte) (*Scenario, error) {
	var in file
	if err := decode(data, &in); err != nil {
		return nil, fmt.Errorf("scenario: %w", err)
	}
	if in.Format != Format {
		return nil, fmt.Errorf("scenario: the format is %q and not %s", in.Format, Format)
	}
	if in.Expect == nil {
		return nil, fmt.Errorf("scenario %s: there is no expect", in.ID)
	}
	s := &Scenario{
		Format: in.Format, ID: in.ID, Title: in.Title, Source: in.Source, Note: in.Note, Entry: in.Entry,
		Start: in.Start.Start, Settings: in.Settings, Tools: in.Tools, Model: in.Model, ToolResults: in.ToolResults,
		Hooks: in.Hooks, Listeners: in.Listeners, Deviation: in.Deviation, Expect: *in.Expect, Legacy: in.Legacy,
	}
	if in.Start.Tools != nil {
		s.Start.Tools = *in.Start.Tools
	} else {
		for _, t := range s.Tools {
			s.Start.Tools = append(s.Start.Tools, t.Name)
		}
	}
	if s.Settings.ToolExecution == "" {
		s.Settings.ToolExecution = Parallel
	}
	if s.Settings.FollowUp == "" {
		s.Settings.FollowUp = OneAtATime
	}
	for _, h := range s.Hooks {
		if !hookPosition.MatchString(h.At) {
			return nil, fmt.Errorf("scenario %s: %q is no position of a hook", in.ID, h.At)
		}
	}

	texts := 0
	for i, raw := range in.Inputs {
		one := Input{At: raw.At}
		actions := 0
		is := func(a Action, there bool) {
			if there {
				one.Action = a
				actions++
			}
		}
		is(ActPrompt, raw.Prompt != nil)
		is(ActContinue, raw.Continue)
		is(ActSteer, raw.Steer != nil)
		is(ActFollowUp, raw.FollowUp != nil)
		is(ActCancel, raw.Cancel)
		is(ActReset, raw.Reset)
		is(ActSet, raw.Set != nil)
		if actions != 1 || !inputPosition.MatchString(raw.At) {
			return nil, fmt.Errorf("scenario %s: input %d needs one action and a position", in.ID, i+1)
		}
		if raw.Set != nil {
			one.Set = *raw.Set
		}
		for _, value := range []json.RawMessage{raw.Prompt, raw.Steer, raw.FollowUp} {
			if value == nil {
				continue
			}
			var text string
			if json.Unmarshal(value, &text) == nil {
				texts++
				one.Messages = []Message{{ID: fmt.Sprintf("u%d", texts), Role: RoleUser, Text: text}}
			} else if err := decode(value, &one.Messages); err != nil {
				return nil, fmt.Errorf("scenario %s: input %d: %w", in.ID, i+1, err)
			}
		}
		s.Inputs = append(s.Inputs, one)
	}
	return s, nil
}

func decode(data []byte, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("there is text after the end of the value")
	}
	return nil
}

// Opening returns the transcript with which the loop begins: that of the start, with the system message s0 at its
// head when there is a system prompt or a tool and the transcript has no system message of its own there.
func (s *Scenario) Opening() []Message {
	transcript := slices.Clone(s.Start.Transcript)
	if s.Start.System == "" && len(s.Start.Tools) == 0 || len(transcript) > 0 && transcript[0].Role == RoleSystem {
		return transcript
	}
	head := Message{ID: "s0", Role: RoleSystem, Text: s.Start.System, ToolsAdded: slices.Clone(s.Start.Tools)}
	return append([]Message{head}, transcript...)
}

// Tool returns a tool of the scenario by its name.
func (s *Scenario) Tool(name string) (Tool, bool) {
	i := slices.IndexFunc(s.Tools, func(t Tool) bool { return t.Name == name })
	if i < 0 {
		return Tool{}, false
	}
	return s.Tools[i], true
}
