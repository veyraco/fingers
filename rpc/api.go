package rpc

import (
	"context"
	"encoding/json"
	"io"
	"time"

	"github.com/veyraco/fingers/session"
)

// Protocol is the name of the protocol, with its version (D4).
const Protocol = "veyra.fingers.rpc.v1"

// CheckpointFormat names what a checkpoint is (GR666): a session file of version 3 without damaged lines and without
// the secrets of the caller.
const CheckpointFormat = "fingers.session.v1"

// The types of the custom entries in which a session keeps what Serve gave it (D4). Older sessions have them too. The
// caller is not told about the first one.
const (
	MemoryEntry   = "veyra.memory.context" // a Memory
	ApprovalEntry = "veyra.approval"       // an Approval
)

// Host is the Go code that runs the agent (D4). Serve calls it from one task at a time and waits for it, so every call
// of a Host and of its Session ends by itself in bounded time: the end of the context of Serve does not cut it short.
type Host interface {
	// About says what the program is. Serve calls it once, first.
	About() About
	// Open makes the session that the caller configured. The error goes to the caller, who may configure again. The
	// session uses link for everything it has to tell or to ask, but not before Open has returned, and never when Open
	// failed. ctx ends when the session is closed.
	Open(ctx context.Context, c *Configure, link *Link) (Session, error)
}

// About is what the program says about itself (D4).
type About struct {
	Version string    // three numbers with an optional suffix, as in "1.4.0-rc.1"
	Env     string    // the environment in the log lines; empty is "local"
	Browser bool      // the program has the browser tool
	Servers bool      // the program can call the tools of Configure.MCPServers; without it Serve refuses them, before Open
	Home    string    // the folder that ~ means in a path of a tool; when it is empty, such a path is refused
	Shell   string    // the program that runs commands; empty means bash
	Log     io.Writer // the log, one JSON object per line; nil means no log
	Debug   bool      // log every model request too
}

// Session is one conversation and the agent that carries it on (D4).
//
// Serve calls Replace, SetModel, SetThinkingLevel, UseCredentials, Send, ClearQueue, Compact and Close from one task at
// a time. State, Snapshot, Messages, Model and Abort can be called at any moment, also while the session is inside
// a method of Link, so none of them may wait for something that is held during such a call.
//
// A run begins with agent_start and is over when agent_settled was emitted. From that moment on the session takes the
// next message as the start of a new run, even though Emit has not returned yet.
type Session interface {
	State() State
	// Snapshot returns the header and every entry up to now. Nobody changes them afterwards.
	Snapshot() (session.Header, []session.Entry)
	// Replace puts another conversation in the place of this one, with the model, the level and the credentials as they
	// are. Serve calls it only while no run is active. The memory of other runs is no longer in the entries: Serve takes
	// it out of what comes from outside. It knows the results of the memory tools by the owner that the Host wrote into
	// them (Link.Recall).
	Replace(ctx context.Context, h session.Header, es []session.Entry) error
	// Messages returns what the next model call would get, each message as a session file holds it. The answer that a
	// message_end brings is already among them, or is not.
	Messages() []json.RawMessage
	// Model looks up a model of the catalogue.
	Model(provider, id string) (Model, bool)
	SetModel(ctx context.Context, provider, id string) error
	SetThinkingLevel(ctx context.Context, level string) error
	UseCredentials(ctx context.Context, c *Credentials) error
	// Send takes a message and returns when it is taken; the run goes on without the caller of Send. It returns an error
	// when it does not take the message, or when no run follows although Message.Accepted was told so.
	Send(ctx context.Context, m Message) error
	// Abort stops the active run and returns after its agent_settled. It ends the context of every Link.Check of the
	// run, so that no question holds it up. Without a run it does nothing.
	Abort(ctx context.Context) error
	// ClearQueue drops the messages that wait and returns their texts.
	ClearQueue() Queue
	// Compact makes the conversation shorter now and returns the result as the caller gets it. A session that never does so
	// on request returns an ErrUnsupported.
	Compact(ctx context.Context, instructions string) (json.RawMessage, error)
	Close() error
}

// ErrUnsupported is the answer of a Host or a Session to something that this program never does (D4). The caller gets the
// code unsupported with the reason. Every other error of a command of the session is told as an internal one.
type ErrUnsupported struct{ Reason string }

// Error implements error with the reason, as the caller reads it.
func (e ErrUnsupported) Error() string { return e.Reason }

// ModelUse is what one model call used that brought no answer into the conversation: a call for a summary (D4).
type ModelUse struct {
	Provider string
	Model    string
	Usage    json.RawMessage // in the form of a session file, as the member usage of an answer
}

// State is what a session is right now, in the form the caller reads (D4).
type State struct {
	Model          Model  `json:"model"`
	ThinkingLevel  string `json:"thinkingLevel"`
	Compacting     bool   `json:"isCompacting"`
	SteeringMode   string `json:"steeringMode"`
	FollowUpMode   string `json:"followUpMode"`
	SessionFile    string `json:"sessionFile,omitempty"`
	SessionID      string `json:"sessionId"`
	SessionName    string `json:"sessionName,omitempty"`
	AutoCompaction bool   `json:"autoCompactionEnabled"`
	Messages       int    `json:"messageCount"`
	Pending        int    `json:"pendingMessageCount"`
	// SystemPrompt goes only into spans, and only when the caller asked for the content.
	SystemPrompt string `json:"-"`
}

// Model is one model of the catalogue (D4).
type Model struct {
	ID       string `json:"id"`
	Name     string `json:"name,omitempty"`
	Provider string `json:"provider"`
	Cost     Cost   `json:"cost"`
}

// Cost holds the public prices of a model in US dollars for a million tokens (D4).
type Cost struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cacheRead"`
	CacheWrite float64 `json:"cacheWrite"`
}

// Queue holds the texts of the messages that wait (D4).
type Queue struct {
	Steering []string `json:"steering"`
	FollowUp []string `json:"followUp"`
}

// Mode says how a message joins the conversation (D4).
type Mode uint8

// The modes of a message.
const (
	Prompt   Mode = 1 // it starts a run
	Steer    Mode = 2 // it goes into the active run, before the next model call
	FollowUp Mode = 3 // it is taken up when the active run would end
)

// Disposition says what became of a message (D4).
type Disposition uint8

// The dispositions.
const (
	Started Disposition = 1 // the message starts a run
	Queued  Disposition = 2 // it waits for the active run
)

// Message is one message of the caller (D4).
type Message struct {
	Mode   Mode
	Text   string
	Images []Image
	ID     string // the caller's id of a steering message, or empty
	// Accepted answers the caller. The session calls it exactly once and before Send returns, when it is certain that
	// it takes the message and before the first event that follows from it. After Started, a run always follows. kept is
	// the memory that this conversation holds already, or nil.
	//
	// Accepted returns the memory for the run that starts, or nil. When that is not kept, the session writes it down in
	// a MemoryEntry, so that the next run, a fork and a checkpoint have it. Accepted can wait a few seconds for the
	// caller. The session calls it holding nothing that State, Snapshot, Messages, Model or Abort need.
	Accepted func(d Disposition, kept *Memory) *Memory
}

// Image is one picture of a message (D4).
type Image struct {
	Type string // image/png, image/jpeg, image/gif or image/webp
	Data string // in base64, as the caller sent it
}

// Memory is what the caller's memory knows for a task (D4). It is outside content: the Host shows it to the model as
// notes, never as instructions, in the section "memory" of the system text: one line that says what it is, an empty
// line, and Text. A section of another form counts as the memory of another run when the session comes back.
type Memory struct {
	// Key is whose memory it is, as in Link.MemoryKey. Serve never uses the memory of another key, and the Host writes
	// the key into every result of a memory tool that it records.
	Key    string `json:"key"`
	Text   string `json:"text"`
	Tokens int    `json:"tokens"`
}

// Event is something that happened in the session (D4).
type Event struct {
	// Type is one of the session events of the protocol, such as "message_end". Serve writes the others itself.
	Type string
	// Fields is a JSON object with the members of the record but type, seq and agent_id.
	Fields json.RawMessage
}

// ToolCall is a call that the model wants (D4).
type ToolCall struct {
	ID   string
	Name string // a tool of a server is called mcp__<server>__<tool>
	Args json.RawMessage
	// Nested says that a tool makes this call and not the model. Its changes belong to the outer call.
	Nested bool
}

// Decision says whether a tool call may run (D4).
type Decision struct {
	// Refused is the text the model gets in place of a result. When it is empty the call runs, with Args.
	Refused string
	// Args are the arguments to run with: those of the call, or what the caller made of them. The session checks
	// changed ones against the schema of the tool, as it did those of the call.
	Args json.RawMessage
	// Approval is set when the caller was asked. The session writes it down.
	Approval *Approval
}

// Approval is what became of a question to the caller (D4). The session keeps it in an ApprovalEntry.
type Approval struct {
	CallID    string   `json:"tool_call_id"`
	Tool      ToolName `json:"tool"`
	Decision  string   `json:"decision"` // allow_once, allow_always, deny, expired or cancelled
	DecidedBy *Decider `json:"decided_by,omitempty"`
}

// ToolName is a tool as the caller knows it (D4).
type ToolName struct {
	Server string `json:"server"` // "builtin", or the name of the server
	Name   string `json:"name"`
}

// MemoryItem is something that the caller's memory knows (D4).
type MemoryItem struct {
	Ref   string  `json:"ref"`
	Kind  string  `json:"kind"` // fact, preference, procedure or episode
	Text  string  `json:"text"`
	Score float64 `json:"score"`
}

// Decider is who decided about a call (D4).
type Decider struct {
	Type string `json:"type"` // person, service_account, service_agent or policy
	ID   string `json:"id,omitempty"`
}

// Secret is a text that must not be shown (D4). Printing it, alone or inside a struct, prints a placeholder.
type Secret string

// String returns the placeholder.
func (Secret) String() string { return redacted }

// GoString returns the placeholder.
func (Secret) GoString() string { return redacted }

// MarshalJSON writes the placeholder.
func (Secret) MarshalJSON() ([]byte, error) { return []byte(`"` + redacted + `"`), nil }

// Reveal returns the text itself.
func (s Secret) Reveal() string { return string(s) }

// Configure is what the caller wants to have run (D4).
type Configure struct {
	RunID          string // the caller's id of the run, or empty
	RequestID      string // goes out with every model request as x-request-id
	Workspace      string // an absolute path
	ProtectedPaths []string
	Provider       string
	ModelID        string
	ThinkingLevel  string // empty: the default of the model
	// SystemPrompt goes, as it is, to the end of the system prompt of every model call.
	SystemPrompt    string
	Limits          Limits   // Serve keeps them
	Tools           []string // the built-in tools; nil means the default set, and an empty list none
	Approval        Rules    // Serve keeps them
	ApprovalTimeout time.Duration
	Network         Network
	MCPServers      []MCPServer
	MemoryRelay     bool // offer the model the two memory tools, through Link.Recall and Link.Remember
	MemoryBudget    int  // tokens of memory for the start of a task
	TelemetryRelay  bool
	CaptureContent  bool
	CheckpointDir   string // empty: no checkpoints
}

// Limits are the limits of the whole process (D4). Zero means no limit.
type Limits struct {
	CostUSD      float64
	OutputTokens int64
	Duration     time.Duration // from the first message on
	Turns        int64
}

// Network says which hosts the traffic of the program itself may reach (D4). A command is held by the sandbox.
type Network struct {
	AllowList bool     // only Hosts; false means every host
	Hosts     []string // "host", "*.domain" or "[ipv6]", each with an optional port
}

// MCPServer is a tool server of the caller (D4).
type MCPServer struct {
	Name         string
	URL          string
	Headers      map[string]Secret
	AllowedTools []string // nil means every tool, and an empty list none
	Approval     Policy   // empty: Rules.Default
}

// Credentials open one provider (D4). They stay in memory.
type Credentials struct {
	Provider string
	BaseURL  string
	// Kind is proxy_token, api_key or oauth_access_token. oauth_access_token: a short-lived token that a provider or a cloud made for
	// an API account. Not the token of a plan. The program that starts Fingers answers for it.
	Kind      string
	Secret    Secret
	ExpiresAt time.Time // zero when the caller named no time
	Headers   map[string]Secret
}

// Policy says which calls need an approval (D4).
type Policy string

// The policies.
const (
	Never      Policy = "never"
	WriteTools Policy = "write_tools" // commands, writes, tools of a server and what reaches the network
	Always     Policy = "always"
)

// Rules say which built-in tools need an approval (D4). The policy of a call is that of its tool, else that of its
// kind, else the default. A tool of a server has the policy of its server, else the default.
type Rules struct {
	Default Policy            // empty: write_tools
	Kinds   map[string]Policy // command, file_write, network, other: never or always
	Tools   map[string]Policy
}
