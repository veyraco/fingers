// Package dialect holds the request families: for each provider format the pure
// functions that turn neutral blocks into the provider's request bytes, and the reader
// that turns the provider's stream back into neutral events.
//
// It is a Go module of its own without any requirement, so that every program on the
// way of a model step can import the same encoders, and content the engine wrote stays
// byte for byte the same on every hop (FG18, FG19, FP2). The families themselves are
// packages below this one; this file is the contract they implement. Package stepwire
// holds the headers of a model step.
//
// The exported names of this file are a contract and change only through a proposal
// in docs/notes/.
//
// Sources: decisions FG17 to FG20, FG26, FG31 and FG46; boards 11 and 125.
package dialect

import (
	"encoding/json"
	"net"
	"time"
)

// The names of the request families. A model's catalogue record names its family (GR76).
const (
	// OpenAIChat is the OpenAI-compatible chat completions format.
	OpenAIChat = "openai_chat"
	// AnthropicMessages is the Messages format of the Claude API.
	AnthropicMessages = "anthropic_messages"
)

// The names of the content sections (FP2). A family without a section of its own for the
// system text puts it into the messages.
const (
	// SectionTools holds the tool definitions.
	SectionTools = "tools"
	// SectionSystem holds the system text, where the family has a place for it.
	SectionSystem = "system"
	// SectionMessages holds the messages.
	SectionMessages = "messages"
)

// Section is one named part of the content of a request (FP2): the finished value of
// one key of the provider's request body. No hop parses, encodes again or reorders it.
type Section struct {
	Name string
	Data net.Buffers
}

// Content is what a request says, as finished bytes in the sections of the family, in
// the order in which the provider reads them (FP2, FG18, FG19). It holds no call option.
type Content struct {
	Sections []Section
}

// Family is one request format (FG18, FG19, FP2). Its encoders are pure functions: the
// same input gives the same bytes on every machine and in every release, because a
// changed byte in the stable part empties the provider's cache.
//
// The engine calls the first four methods and sends the Content they give. The last hop
// before the provider owns the call options and calls Frame.
type Family interface {
	// Name returns the family's name, for example OpenAIChat.
	Name() string
	// EncodePrefix turns the stable parts into fixed bytes once per manifest; marks
	// are byte offsets. It refuses a switch value it does not know, and more tools than
	// the model record allows (NR45).
	EncodePrefix(parts StableParts, tools []ToolDef, m ModelRecord) (Prefix, error)
	// EncodePiece turns one neutral block (order, answer, tool result, notice) into
	// one finished JSON piece. The caller has made the block fit the model: no reasoning
	// that another model wrote, no image for a model without image input.
	EncodePiece(b Block) ([]byte, error)
	// Assemble returns the content sections as buffers: prefix, pieces, moving mark.
	// It copies nothing and writes no call option.
	Assemble(p Prefix, pieces [][]byte) Content
	// Frame writes the provider request body: the options, then the sections. lead is an
	// optional fragment owned by the framing hop, already escaped as the inside of a JSON
	// string; it becomes the start of the first system text. Frame concatenates and never
	// parses a section; the order of the keys is fixed. It cannot refuse, so the framing hop
	// calls CheckOptions before.
	Frame(o CallOptions, lead []byte, c Content) net.Buffers
	// NewReader decodes the provider stream into neutral events. The model record
	// carries the provider's switches (where usage arrives, the name of the reasoning field)
	// and, for Switches.NoMaxOutput, the largest output that the reader holds the answer to.
	NewReader(m ModelRecord) StreamReader
}

// OptionChecker is a Family that has options which a model may lack: stop sequences and an output schema (FG19, GR76). It
// is an interface of its own because a method more in Family would break the families of other modules.
//
// Use CheckOptions, which also has an answer for a Family that is no OptionChecker.
type OptionChecker interface {
	// CheckOptions refuses options that the family or the model of o.Switches cannot carry out, or that pass a limit of
	// this package. It says nothing about the options that Frame leaves out by design, such as a temperature.
	CheckOptions(o CallOptions) error
}

// StreamReader decodes one provider stream (FG31). A reader serves one answer and is
// not safe for use by more than one task.
type StreamReader interface {
	// Feed takes the next bytes of the stream, in any split, and calls emit for every
	// event they complete. The byte slices of an Event are valid only until emit
	// returns. An error the provider put into the stream is a *StreamError.
	Feed(chunk []byte, emit func(Event)) error
	// Complete reports whether the stream ended the way the format ends an answer.
	// False means the answer broke; it is thrown away and asked again (FG31).
	Complete() bool
}

// StableKind names one stable part of a request (FG17).
type StableKind uint8

// The stable parts in the order of FG17. The tool definitions stand before all of
// them; the memory core, the order and the messages follow as pieces.
const (
	// StableRules is the rules every run of the installation has.
	StableRules StableKind = 1
	// StablePersona is the agent's persona.
	StablePersona StableKind = 2
	// StableJob is the instructions of the job definition.
	StableJob StableKind = 3
	// StableSkillIndex is the index of the built-in skills. The first cache mark stands after it.
	StableSkillIndex StableKind = 4
	// StableSkills is the organization's own skills.
	StableSkills StableKind = 5
	// StableApps is the organization's apps.
	StableApps StableKind = 6
	// StableOrganization is the organization's instructions.
	StableOrganization StableKind = 7
	// StableWorkspace is the workspace's instructions.
	StableWorkspace StableKind = 8
	// StableAgent is the agent's instructions.
	StableAgent StableKind = 9
)

// StablePart is one stable part of a request: text that does not change while a
// manifest is in use (FG17, FG18).
type StablePart struct {
	Kind StableKind
	Text []byte   // UTF-8 text, never changed after it was handed out
	Hash [32]byte // SHA-256 of Text
}

// StableParts is the stable part of a request for one manifest, in the order of FG17
// (FG18; AD15, AD16). The definition reader builds it; a family turns it into the
// fixed prefix.
type StableParts struct {
	Parts []StablePart
	// Shared is the number of leading parts that are the same for every organization.
	// The first cache mark stands after them, and only they may be shared.
	Shared int
	// MarkLife is the lifetime asked for the cache marks of the fixed part; 0 keeps the
	// provider's default. FG18 says when the long lifetime is asked for (WI36).
	MarkLife time.Duration
	// Hash is the SHA-256 over the hashes of all parts in order.
	Hash [32]byte
}

// ToolDef is one tool definition as the model sees it (FG20, RC91, AD25).
type ToolDef struct {
	Name        string // for example "read", or "mcp__<server>__<tool>" for a tool of another server
	Description string
	Schema      []byte // the JSON Schema of the arguments, as JSON
	Strict      bool   // the provider shall hold the model to the schema, where it can
	// Deferred marks a definition that travels in every request but stays out of the
	// context until the model finds it. Only providers with deferred definitions get
	// such a definition (RC91).
	Deferred bool
}

// ModelRecord is the catalogue record of one (connection, model) pair as far as the
// engine and the families need it (GR76, S-099, NR45). No model name,
// window or threshold is written in engine code; they come from here.
type ModelRecord struct {
	Family    string // the request family, for example OpenAIChat
	Model     string // the model alias within the connection; the provider's own name is a call option
	Window    uint32 // context window in tokens
	CompactAt uint32 // compaction threshold in tokens; 0 = none recorded, then 75% of the window (FG26)
	MaxOutput uint32 // largest output in tokens

	Images bool // the model takes images

	DeferredTools    bool   // the provider keeps deferred definitions out of the context (FG20)
	DeferredMaxTools uint16 // most deferred definitions per request (RC91)
	DeferredMaxBytes uint32 // most bytes of deferred definitions per request (RC91)
	ToolsPerRequest  uint16 // most tool definitions in the context per request; 0 = no cap (NR45)

	CacheMarks   bool          // the provider takes cache marks (FG18)
	CacheDefault time.Duration // the lifetime of a mark without a stated lifetime
	CacheLong    time.Duration // the long lifetime the provider offers; 0 = none (WI36)
	// Lead says that the framing hop puts a fragment before the first system text. The
	// family then sets no cache mark before that text.
	Lead bool

	Switches Switches
}

// The places where a provider reports its token counts (Switches.UsageInStream).
const (
	// UsageEveryChunk is a provider that repeats the counts in every chunk.
	UsageEveryChunk = "every_chunk"
	// UsageLastChunk is a provider that sends them once, in the last chunk.
	UsageLastChunk = "last_chunk"
	// UsageOnRequest is a provider that sends them in the last chunk when asked to.
	UsageOnRequest = "stream_options"
)

// Switches are the differences between providers of one family (GR76, FP2). They are
// data of the catalogue, never a branch on a provider's name. An empty string and false
// mean the plain form of the family. A family ignores the switches of another.
type Switches struct {
	// UsageInStream says where usage arrives: one of the Usage constants above.
	UsageInStream string
	// ReasoningField is the name of the field that carries reasoning text in the stream
	// and takes it back, for example "reasoning_content".
	ReasoningField string
	// ThinkingFormat says how a request sets the thinking level, for example "openai",
	// "openrouter", "qwen" or "qwen-chat-template".
	ThinkingFormat string
	// AdaptiveThinking says that the model takes an effort instead of a token budget.
	AdaptiveThinking bool
	// MaxTokensField is the name of the field with the largest output, for example
	// "max_completion_tokens".
	MaxTokensField string
	// SessionHeaders names the form in which the provider takes the session of a request as headers: "openai",
	// "openai-nosession" or "openrouter". It is the name of a form and says nothing about who the provider is.
	// Empty means the plain form of the family: openai_chat sends no such header, and anthropic_messages sends
	// "x-session-affinity" when CacheKey is set.
	SessionHeaders string

	NoDeveloperRole  bool // the system text goes under the role "system", not "developer"
	NoStore          bool // the provider refuses the field "store"
	NoTemperature    bool // the model refuses a temperature
	StrictTools      bool // the provider can hold the model to a tool's schema
	CacheKey         bool // the provider takes a key that routes related requests to one cache
	NoMarksOnTools   bool // the provider refuses cache marks on tool definitions
	SystemInMessages bool // the provider takes system messages in the middle of a conversation
	ToolsInMessages  bool // the provider takes tool changes in the middle of a conversation
	EffortInMessages bool // the provider takes the thinking level of each earlier answer
	EagerToolInput   bool // the provider can stream tool arguments before it has checked them
	NoStop           bool // the model refuses stop sequences
	OutputSchema     bool // the provider can hold the answer to a schema; without it a request for one is refused

	// ModelInPath and VersionInBody are the form of a host that serves anthropic_messages under an address that
	// names the model. ModelInPath says that Frame leaves "model" out of the body: the hop that sends the
	// request puts the name into the path, after it has checked and escaped it. VersionInBody is the text of the
	// body field "anthropic_version"; empty writes no such field.
	ModelInPath   bool
	VersionInBody string
	// CostInUsage says that the provider puts what the request cost, in US dollars, into the field "cost" of its
	// usage (MT10). Only openai_chat reads it.
	CostInUsage bool

	// The three switches below are read by openai_responses only. With all of them off a request of that family is what
	// it is without them, byte for byte, and so is the reading of its answer (FG31, FP2).

	// NoMaxOutput says that the provider refuses a largest output in the request. Frame writes none, and the reader holds
	// the answer to ModelRecord.MaxOutput itself: what is past it is dropped, and the answer ends as one that reached the
	// largest output, once the provider has said that the answer is whole.
	NoMaxOutput bool
	// NoCacheRetention says that the provider refuses a stated lifetime of its cache: Frame writes none, whatever
	// StepOptions.LongCache asks.
	NoCacheRetention bool
	// ToolsAsNamespaces says that the provider takes functions only inside a namespace: the tools of a request are
	// written as one namespace, and a call of it keeps that namespace (AnswerPart.Namespace). The name of the tool stays
	// the caller's own.
	ToolsAsNamespaces bool

	// NoEffort says that the route takes no effort: a request for it carries nothing that follows from
	// StepOptions.Reasoning, neither a level nor a budget nor a thinking switch, so that the provider decides. Every
	// family holds to it, and for anthropic_messages it also switches EffortInMessages off. A caller that has to tell
	// somebody that a level was left out reads this switch (FG31, FP2).
	NoEffort bool
}

// Prefix is the fixed start of every request of the runs that share a manifest and a
// family (FG18). It is built once and never edited.
type Prefix struct {
	// Family is the name of the family that encoded the prefix.
	Family string
	// Bytes holds the content sections from their first byte up to the place where the
	// first piece goes. Only the family that wrote it knows where a section begins.
	Bytes []byte
	// Mark is the offset in Bytes just after the first cache mark of FG17, which is
	// also where the shared text ends; -1 when the family wrote no mark.
	Mark int
	// Offsets are the places in Bytes where the sections begin, in their order.
	Offsets []int
	// MovingMark says that Assemble puts a cache mark at the end of the messages (FG17).
	MovingMark bool
	// Hash is the SHA-256 of Bytes.
	Hash [32]byte
}

// BlockKind names one kind of neutral block (FG19, FG46).
type BlockKind uint8

// The kinds of blocks a transcript is made of.
const (
	// BlockMemory is the memory core, read once at the start of a run (FG25). The
	// second cache mark of FG17 stands after it.
	BlockMemory BlockKind = 1
	// BlockOrder is the order message that starts the job.
	BlockOrder BlockKind = 2
	// BlockAnswer is one answer of the model: text, reasoning and tool calls.
	BlockAnswer BlockKind = 3
	// BlockResults is the results of the tool calls of one answer.
	BlockResults BlockKind = 4
	// BlockSteer is a message a person sent while the job runs (S-072).
	BlockSteer BlockKind = 5
	// BlockNotice is a message added by code: a limit is near, the sandbox was
	// replaced, memory was late, a tool definition was found (FG20, FG25, FG45).
	BlockNotice BlockKind = 6
	// BlockSummary replaces older turns after a compaction (FG26).
	BlockSummary BlockKind = 7
	// BlockSystem changes the system text or the tools from this point on.
	BlockSystem BlockKind = 8
	// BlockUser is a message of a person in a session that has no job order.
	BlockUser BlockKind = 9
)

// Block is one provider-neutral piece of a transcript (FG19, FG46). The journal keeps
// the transcript as blocks; a family encodes each block once into a finished piece,
// and the pieces are rebuilt from the blocks after a takeover or a change of family.
type Block struct {
	Kind BlockKind
	// Text is the text of a memory, order, steer, notice, summary, system or user block.
	Text []byte
	// Content is text and images in their order, for an order, steer or user block that
	// holds an image. Text is empty then.
	Content []ContentPart
	// Parts is the content of an answer block, in the model's order.
	Parts []AnswerPart
	// Author says which model wrote an answer block.
	Author Author
	// Results is the content of a results block, in the order of the calls.
	Results []CallResult
	// System is the change of a system block.
	System SystemChange
	// Mark asks for a cache mark after this block where the provider takes marks
	// (FG17: after the memory core).
	Mark bool
	// MarkLife is the lifetime asked for that mark; 0 keeps the provider's default.
	MarkLife time.Duration
}

// Author names the model that wrote an answer (FG46). Reasoning goes back only to the
// model that wrote it: another one cannot read the signature.
type Author struct {
	Family    string
	Model     string // the model alias, as in ModelRecord
	Reasoning string // the thinking level the answer was written with; empty when it is not known
}

// SystemChange is what a system block changes (FG46): named sections of the system text
// and the tools of the model. Everything not named stays as it was.
type SystemChange struct {
	Sections     []PromptSection
	ToolsAdded   []ToolDef
	ToolsRemoved []string
}

// PromptSection is one named section of the system text (FG46).
type PromptSection struct {
	Name    string
	Text    []byte
	Removed bool // the section is gone from this point on; Text is empty
}

// ContentKind names one kind of part in a message or a tool result (FG46).
type ContentKind uint8

// The parts of a message or a tool result.
const (
	// ContentText is text.
	ContentText ContentKind = 1
	// ContentImage is an image, by reference.
	ContentImage ContentKind = 2
)

// ContentPart is one part of a message or a tool result (FG46).
type ContentPart struct {
	Kind  ContentKind
	Text  []byte   // set when Kind is ContentText
	Image ImageRef // set when Kind is ContentImage
}

// ImageRef points at an image (FG34, FG46). A transcript holds the reference; the bytes
// are stored once per run under their hash.
type ImageRef struct {
	MediaType string // for example "image/png"
	Size      uint64 // bytes of the image
	Hash      [32]byte
	Locator   string // where the host keeps the bytes; empty means under the hash itself
	// Data is the image itself. The caller sets it for the call of EncodePiece only;
	// no journal entry holds it.
	Data []byte
}

// AnswerKind names one kind of part in a model answer (FG46).
type AnswerKind uint8

// The parts of an answer block.
const (
	// AnswerText is text for the reader.
	AnswerText AnswerKind = 1
	// AnswerReasoning is the model's reasoning: its text where the provider shows it,
	// and the opaque reference the provider wants back unchanged.
	AnswerReasoning AnswerKind = 2
	// AnswerToolCall is one tool call.
	AnswerToolCall AnswerKind = 3
)

// AnswerPart is one part of a model answer (FG46).
type AnswerPart struct {
	Kind AnswerKind
	// Text is the text of a text part or the visible reasoning of a reasoning part.
	Text []byte
	// Opaque goes back to the provider unchanged: the signature or sealed content of a
	// reasoning part, or the signature a provider put on a text part or a tool call. It
	// means something to the Author's family and model only.
	Opaque []byte
	// Redacted says that the provider hid the reasoning; Opaque holds its sealed form.
	Redacted bool
	// CallID is the provider's id of a tool call; the result names it again.
	CallID string
	// Tool is the name of the called tool, as the model wrote it.
	Tool string
	// Namespace is the provider's namespace of the called tool, where it has one.
	Namespace string
	// Arguments is the arguments of a tool call, as the JSON the model wrote.
	Arguments []byte
	// ArgumentsError says why Arguments is not a JSON object. The call is not run; the
	// model gets this text as its result.
	ArgumentsError string
}

// CallResult is the result of one tool call as the model sees it (FG51).
type CallResult struct {
	CallID string // the provider's id of the call this result answers
	Tool   string
	Body   []byte // the result text, already cut to the tool's limit
	// Content is text and images in their order, for a result that holds an image. Body
	// is empty then.
	Content []ContentPart
	Failed  bool // the call failed; the result says why
}

// StepOptions are the call options the engine chooses for one step (FP2). They travel
// beside the content, never in it.
type StepOptions struct {
	// Reasoning is the reasoning effort the model setting maps to; empty leaves it
	// to the provider (GR76).
	Reasoning string `json:"reasoning,omitempty"`
	// Temperature is the sampling temperature; nil leaves it to the provider.
	Temperature *float32 `json:"temperature,omitempty"`
	// ForceTool names the one tool the model must call; empty lets the model choose.
	ForceTool string `json:"force_tool,omitempty"`
	// NoTools forbids tool calls in this answer, for example for a compaction summary.
	NoTools bool `json:"no_tools,omitempty"`
	// CacheKey routes related requests to one cache, where the provider takes such a key.
	CacheKey string `json:"cache_key,omitempty"`
	// LongCache asks for the long lifetime from a provider that keeps a cache without
	// marks (WI36). Where there are marks, their own lifetime counts.
	LongCache bool `json:"long_cache,omitempty"`
	// Stop holds the texts at which the answer ends; nil and an empty list mean none.
	Stop *StopSequences `json:"stop,omitempty"`
	// OutputSchema is the form of the answer; nil means free text. It is no part of the JSON of the options:
	// stepwire.HeaderOutputSchema carries it.
	OutputSchema *OutputSchema `json:"-"`
}

// StopSequences are texts at which an answer ends (FG31). The answer does not hold the text at which it ended, and its
// reason is StopEnd, as at the end of a turn. MaxStopSequences and MaxStopBytes bound them.
//
// StepOptions holds a pointer to them, so that two values of it can still be compared with ==. Nobody changes them after
// they were handed over.
type StopSequences []string

// OutputSchema asks for an answer that is one JSON value of a fixed form (FG19). It rules the text of the answer only: not
// its reasoning, and not the arguments of a tool call.
//
//   - The answer is whole only after StopEnd, and with stop sequences not even then: one of them can end it inside a
//     string. The caller checks the value; no hop does.
//   - The families send the schema as it is. Providers take a part of JSON Schema only and refuse the rest; most want
//     every object closed ("additionalProperties": false) and some want every property required.
//   - Another schema empties the provider's cache of the conversation, so it stays the same within one.
type OutputSchema struct {
	// Schema is a JSON Schema, as JSON in UTF-8: one object of at most MaxOutputSchemaBytes without the spaces between
	// its parts.
	Schema json.RawMessage
}

// CallOptions is everything the framing hop writes around the content (FP2, MT19, NR8).
type CallOptions struct {
	StepOptions
	// Model is the provider's own name of the model.
	Model string
	// MaxOutput is the largest answer in tokens, after every hop lowered it.
	MaxOutput uint32
	// Stream asks for the answer as a stream; every run does.
	Stream bool
	// Switches are the provider's, from the catalogue record of the framing hop.
	Switches Switches
}

// EventKind names one kind of stream event (FG24, FG31).
type EventKind uint8

// The events a StreamReader emits.
const (
	// EventTextDelta carries the next piece of answer text.
	EventTextDelta EventKind = 1
	// EventToolCallStart opens a tool call: its index, id and tool name.
	EventToolCallStart EventKind = 2
	// EventToolCallArgs carries the next piece of the arguments of an open tool call.
	EventToolCallArgs EventKind = 3
	// EventToolCallEnd closes a tool call; only a closed call may ever run (FG31).
	EventToolCallEnd EventKind = 4
	// EventUsage carries the token counts the provider reported in the stream.
	EventUsage EventKind = 5
	// EventStop ends the answer and says why.
	EventStop EventKind = 6
	// EventReasoning carries the next piece of reasoning text or its opaque reference.
	EventReasoning EventKind = 7
)

// Event is one decoded step of a provider stream (FG24, FG31). Its byte slices point
// into the reader's buffer and are valid only until emit returns.
type Event struct {
	Kind EventKind
	// Index is the number of the tool call within the answer, from 0, for the three
	// tool call events.
	Index int
	// Text is answer text, reasoning text or a piece of arguments, by Kind.
	Text []byte
	// Opaque is the next piece of a signature to keep for the next request (EventReasoning,
	// and the text and tool call events of providers that sign those).
	Opaque []byte
	// Redacted says that the provider hid this reasoning (EventReasoning).
	Redacted bool
	// CallID is the provider's id of the call (EventToolCallStart).
	CallID []byte
	// Tool is the name of the called tool (EventToolCallStart).
	Tool []byte
	// Namespace is the provider's namespace of the called tool, where it names one (EventToolCallStart). It goes into
	// AnswerPart.Namespace.
	Namespace []byte
	// Usage is the provider's count (EventUsage).
	Usage Usage
	// Stop is why the answer ended (EventStop).
	Stop StopReason
}

// Usage is the token count a provider reports inside its stream (FG21, MT8). The
// engine uses it to judge the size of the context; the count of record is made by the
// hop that talks to the provider (K7).
type Usage struct {
	Input       uint64 // new input tokens
	CachedInput uint64 // input tokens read from the provider's cache
	CacheWrite  uint64 // input tokens written to the provider's cache
	Output      uint64 // output tokens, reasoning included
	// CacheWriteLong is the part of CacheWrite with the long lifetime, where it is reported.
	CacheWriteLong uint64
	// Reasoning is the part of Output spent on reasoning, where it is reported.
	Reasoning uint64
	// CostUSDMicro is what the provider says the request cost, in millionths of a US dollar (MT10). It means
	// something only with CostReported: a cost of 0 and no cost at all are not the same.
	CostUSDMicro uint64
	CostReported bool
}

// StopReason says why a model answer ended (FG31, FG46).
type StopReason uint8

// The stop reasons a family maps the provider's reasons to.
const (
	// StopEnd means the model finished its answer.
	StopEnd StopReason = 1
	// StopToolCalls means the model asked for tool calls.
	StopToolCalls StopReason = 2
	// StopMaxOutput means the answer reached the largest output.
	StopMaxOutput StopReason = 3
	// StopRefused means the provider or the model refused to answer.
	StopRefused StopReason = 4
	// StopWindow means the request did not fit the context window.
	StopWindow StopReason = 5
	// StopOther is a reason the family does not know.
	StopOther StopReason = 6
	// StopTimeLimit means the provider cut the answer at its own time limit. Like
	// StopMaxOutput it leaves a text that is complete as far as it goes.
	StopTimeLimit StopReason = 7
	// StopFailed means the provider reported an error inside the answer.
	StopFailed StopReason = 8
	// StopCancelled means the answer was cancelled on this side.
	StopCancelled StopReason = 9
)

// ServiceTier is the tier in which a provider says it served a request (FG31, NR13). The readers map the words of the
// providers to these values; zero means that no tier was named.
type ServiceTier uint8

// The service tiers.
const (
	// TierStandard is the ordinary tier; some providers call it "default".
	TierStandard ServiceTier = 1
	// TierBatch is the tier of requests that are answered later, in a batch.
	TierBatch ServiceTier = 2
	// TierPriority is a tier that is served before the ordinary one.
	TierPriority ServiceTier = 3
	// TierFlex is a tier that may answer later than the ordinary one, or refuse.
	TierFlex ServiceTier = 4
	// TierOther is a tier that the readers do not know.
	TierOther ServiceTier = 5
)

// Served is what a provider says about who served an answer (FG31, NR13). What was asked for is CallOptions.Model; the
// provider may name something else, such as a dated version of an alias or a model that took over after a refusal. The
// zero value means that the provider has said nothing.
type Served struct {
	// Model is the name of the model that served the answer, as the provider wrote it; empty when it has not said, when
	// the name was not acceptable (ModelRefused), and after another model took over without a usable name.
	Model string
	// Tier is the service tier that the provider names; 0 when it has not said.
	Tier ServiceTier
	// ModelRefused reports that the provider named a model and the name was not acceptable: of more than
	// MaxServedModelBytes, not UTF-8 or with a character that does not print. Model is then empty, never cut and never
	// the name before, so that a caller can count it. A later name that is acceptable clears it.
	ModelRefused bool
}

// ServedReader is a StreamReader that also says who served its answer (FG31, NR13). The readers of the families of this
// module are ones. It is an interface of its own because a method more in StreamReader would break the readers of other
// modules.
type ServedReader interface {
	StreamReader
	// Served returns what the stream has said so far; a later statement replaces an earlier one. Most streams name the
	// model in their first event, so it is there for an answer that broke too. Call it from the task that calls Feed,
	// also from inside emit.
	Served() Served
}

// Fault says what an error text of a provider means for the next step (FG26, RC74).
type Fault uint8

// The faults a family tells apart.
const (
	// FaultFinal means asking again cannot help.
	FaultFinal Fault = 1
	// FaultRetry means the provider is busy or broken: ask again later.
	FaultRetry Fault = 2
	// FaultTooLong means the conversation does not fit: compact, then ask once more.
	FaultTooLong Fault = 3
)

// StreamError is an error that a provider sent inside its stream (FG31, RC74).
type StreamError struct {
	Fault Fault
	// Detail is for logs. It names no model and holds no text of the conversation.
	Detail string
}

// Error implements error.
func (e *StreamError) Error() string { return "dialect: error inside the stream: " + e.Detail }
