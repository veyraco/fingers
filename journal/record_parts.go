package journal

import (
	"time"

	"github.com/veyraco/fingers/core"
)

// The payloads of the lines of a record. They hold the fields of the messages in
// journal.proto under names a reader understands without that file. Ids are UUIDs, hashes
// and digests are lower-case hexadecimal, texts are strings, and bytes that nobody but their
// owner reads are base64. Numbers keep the meaning they have in the journal.

type openPart struct {
	Copy            string     `json:"copy,omitempty"`
	Reason          int32      `json:"reason,omitempty"`
	LastAccepted    *posPart   `json:"last_accepted,omitempty"`
	Attempt         uint32     `json:"attempt,omitempty"`
	Manifest        string     `json:"manifest,omitempty"`
	IntervalSegment uint32     `json:"interval_segment,omitempty"`
	Start           *startPart `json:"start,omitempty"`
	LostPart        bool       `json:"lost_part,omitempty"`
}

type posPart struct {
	Epoch  uint32 `json:"epoch"`
	Number uint32 `json:"number"`
}

// startPart is what a run starts with; the memory core and the order are message lines.
type startPart struct {
	MemoryLate  bool     `json:"memory_late,omitempty"`
	GapSeconds  uint32   `json:"gap_seconds,omitempty"`
	PrivateRead bool     `json:"private_read,omitempty"`
	Hosts       []string `json:"hosts,omitempty"`
	// What stood before the order, and whether parts of it were left out.
	Opening    []openingPart `json:"opening,omitempty"`
	OpeningCut bool          `json:"opening_cut,omitempty"`
}

// withdrawnPart is what an answer that was thrown away used.
type withdrawnPart struct {
	Turn uint32         `json:"turn,omitempty"`
	Call *modelCallPart `json:"call,omitempty"`
	// The step ended in silence.
	Silent bool `json:"silent,omitempty"`
}

// movePart is one move of the host's procedure.
type movePart struct {
	Number     uint32         `json:"number,omitempty"`
	Kind       uint32         `json:"kind,omitempty"`
	Moment     uint32         `json:"moment,omitempty"`
	Calls      []hostCallPart `json:"calls,omitempty"`
	Opening    []openingPart  `json:"opening,omitempty"`
	OpeningCut bool           `json:"opening_cut,omitempty"`
	StepLimit  uint32         `json:"step_limit,omitempty"`
	Points     []string       `json:"points,omitempty"`
	Question   string         `json:"question,omitempty"`
	Notices    []noticePart   `json:"notices,omitempty"`
}

type hostCallPart struct {
	Tool      string `json:"tool,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

type openingPart struct {
	Kind  uint32 `json:"kind,omitempty"`
	Role  uint32 `json:"role,omitempty"`
	Label uint32 `json:"label,omitempty"`
	Text  string `json:"text,omitempty"`
}

// answeredPark names the park entry that a person's answer ended. It is made from the
// journal while packing and is not needed to read the entry back.
type answeredPark struct {
	Epoch  core.Epoch  `json:"epoch"`
	Number core.Number `json:"number"`
	Reason uint32      `json:"reason"`
}

// The roles of a message line.
const (
	roleSystem    = "system"
	roleUser      = "user"
	roleAssistant = "assistant"
)

// The names of the message lines that belong to an open entry.
const (
	nameMemory       = "memory_core"
	nameOrder        = "order"         // the order as one text
	nameOrderContent = "order_content" // the order in parts
)

type messagePart struct {
	Role          string             `json:"role"`
	Name          string             `json:"name,omitempty"`
	Turn          uint32             `json:"turn,omitempty"`
	Call          string             `json:"call,omitempty"`
	Connection    string             `json:"connection,omitempty"`
	Family        string             `json:"family,omitempty"`
	Model         string             `json:"model,omitempty"`
	ThinkingLevel string             `json:"thinking_level,omitempty"`
	SystemChanges []systemChangePart `json:"system_changes,omitempty"`
	Pool          string             `json:"pool,omitempty"`
	Content       []contentPart      `json:"content,omitempty"`
	StopReason    uint32             `json:"stop_reason,omitempty"`
	Usage         *usagePart         `json:"usage,omitempty"`
	Notices       []noticePart       `json:"notices,omitempty"`
	HostMove      uint32             `json:"host_move,omitempty"`
}

// The types of a content part.
const (
	contentText      = "text"
	contentImage     = "image"
	contentReasoning = "reasoning"
	contentToolCall  = "tool_call" // the call itself is the next tool_call line
)

type contentPart struct {
	Type      string     `json:"type,omitempty"`
	Text      string     `json:"text,omitempty"`
	Image     *imagePart `json:"image,omitempty"`
	Opaque    []byte     `json:"opaque,omitempty"`
	Redacted  bool       `json:"redacted,omitempty"`
	Signature []byte     `json:"signature,omitempty"`
}

type imagePart struct {
	MediaType string `json:"media_type,omitempty"`
	Size      uint64 `json:"size,omitempty"`
	Hash      string `json:"hash,omitempty"`
	Locator   string `json:"locator,omitempty"`
}

type usagePart struct {
	Input          uint64 `json:"input,omitempty"`
	CachedInput    uint64 `json:"cached_input,omitempty"`
	CacheWrite     uint64 `json:"cache_write,omitempty"`
	CacheWriteLong uint64 `json:"cache_write_long,omitempty"`
	Output         uint64 `json:"output,omitempty"`
	Reasoning      uint64 `json:"reasoning,omitempty"`
	Estimated      bool   `json:"estimated,omitempty"`
	// AICreditsMilli is left out when nobody said a number; 0 is a number.
	AICreditsMilli *uint64 `json:"ai_credits_milli,omitempty"`
}

type noticePart struct {
	Kind int32  `json:"kind,omitempty"`
	Text string `json:"text,omitempty"`
}

type systemChangePart struct {
	Text         string           `json:"text,omitempty"`
	Sections     []sectionPart    `json:"sections,omitempty"`
	ToolsAdded   []definitionPart `json:"tools_added,omitempty"`
	ToolsRemoved []string         `json:"tools_removed,omitempty"`
}

type sectionPart struct {
	Name    string `json:"name,omitempty"`
	Text    string `json:"text,omitempty"`
	Removed bool   `json:"removed,omitempty"`
}

type definitionPart struct {
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	Schema      string `json:"schema,omitempty"`
	Strict      bool   `json:"strict,omitempty"`
}

type toolCallPart struct {
	Turn           uint32 `json:"turn,omitempty"`
	Number         uint32 `json:"number,omitempty"`
	ProviderID     string `json:"provider_id,omitempty"`
	Tool           string `json:"tool,omitempty"`
	Namespace      string `json:"namespace,omitempty"`
	Arguments      string `json:"arguments,omitempty"`
	ArgumentsError string `json:"arguments_error,omitempty"`
	Key            string `json:"key,omitempty"`
	Digest         string `json:"digest,omitempty"`
	Effect         uint32 `json:"effect,omitempty"`
	Scope          uint32 `json:"scope,omitempty"`
	Target         string `json:"target,omitempty"`
	PlannedTool    string `json:"planned_tool,omitempty"`
	Counted        uint32 `json:"counted,omitempty"`
}

type toolResultPart struct {
	Turn      uint32        `json:"turn,omitempty"`
	Number    uint32        `json:"number,omitempty"`
	Status    uint32        `json:"status,omitempty"`
	Text      *string       `json:"text,omitempty"`
	Object    string        `json:"object,omitempty"`
	Content   []contentPart `json:"content,omitempty"`
	Label     uint32        `json:"label,omitempty"`
	Truncated bool          `json:"truncated,omitempty"`
	Reused    bool          `json:"reused,omitempty"`
	Details   string        `json:"details,omitempty"`
	WaitFor   string        `json:"wait_for,omitempty"`
	Aborted   bool          `json:"aborted,omitempty"`
	Replaces  string        `json:"replaces,omitempty"`
}

// resultsPart is what a results entry says about the whole turn.
type resultsPart struct {
	Turn        uint32       `json:"turn,omitempty"`
	PrivateRead bool         `json:"private_read,omitempty"`
	Hosts       []string     `json:"hosts,omitempty"`
	Notices     []noticePart `json:"notices,omitempty"`
}

type correctionPart struct {
	Signal  string        `json:"signal,omitempty"`
	Kind    uint32        `json:"kind,omitempty"`
	Text    string        `json:"text,omitempty"`
	Content []contentPart `json:"content,omitempty"`
	SentBy  string        `json:"sent_by,omitempty"`
}

type compactionPart struct {
	ThroughTurn uint32       `json:"through_turn,omitempty"`
	Summary     string       `json:"summary,omitempty"`
	Plan        string       `json:"plan,omitempty"`
	OpenPoints  []string     `json:"open_points,omitempty"`
	Changes     []changePart `json:"changes,omitempty"`
	Files       []string     `json:"files,omitempty"`
	// Calls are the model calls that were made for the summary.
	Calls []modelCallPart `json:"calls,omitempty"`
}

type modelCallPart struct {
	Call       string     `json:"call,omitempty"`
	Connection string     `json:"connection,omitempty"`
	Model      string     `json:"model,omitempty"`
	Usage      *usagePart `json:"usage,omitempty"`
}

type changePart struct {
	Key    string `json:"key,omitempty"`
	Tool   string `json:"tool,omitempty"`
	Target string `json:"target,omitempty"`
	State  uint32 `json:"state,omitempty"`
}

type flagsPart struct {
	PrivateRead      bool     `json:"private_read,omitempty"`
	Hosts            []string `json:"hosts,omitempty"`
	MachinesReplaced uint32   `json:"machines_replaced,omitempty"`
}

// scriptCallsPart holds the calls that code in the sandbox made, and their results. They are no lines of the conversation,
// because the model saw neither. Turn stands here only, not in the calls and the results.
type scriptCallsPart struct {
	Turn        uint32           `json:"turn,omitempty"`
	Parent      uint32           `json:"parent,omitempty"`
	Calls       []scriptCallPart `json:"calls,omitempty"`
	Results     []toolResultPart `json:"results,omitempty"`
	PrivateRead bool             `json:"private_read,omitempty"`
	Hosts       []string         `json:"hosts,omitempty"`
	// The start values of the script and the wall time that it had used (journal.proto).
	StartNowMS    int64  `json:"start_now_ms,omitempty"`
	StartSeed     uint64 `json:"start_seed,omitempty"`
	StartLocale   string `json:"start_locale,omitempty"`
	StartTimeZone string `json:"start_time_zone,omitempty"`
	ElapsedMS     uint64 `json:"elapsed_ms,omitempty"`
}

type scriptCallPart struct {
	ExternalID string        `json:"external_id,omitempty"`
	Call       *toolCallPart `json:"call,omitempty"`
	Origin     uint32        `json:"origin,omitempty"`
}

type parkPart struct {
	Reason          uint32     `json:"reason,omitempty"`
	DueAt           *time.Time `json:"due_at,omitempty"`
	Checkpoint      string     `json:"checkpoint,omitempty"`
	IntervalSegment uint32     `json:"interval_segment,omitempty"`
	Note            string     `json:"note,omitempty"`
	Earlier         []string   `json:"earlier,omitempty"`
	EarlierCount    uint32     `json:"earlier_count,omitempty"`
}

type sessionPart struct {
	Entries  []sessionEntryPart   `json:"entries,omitempty"`
	Pictures []sessionPicturePart `json:"pictures,omitempty"`
}

// sessionPicturePart is a picture that was taken out of the line of an entry.
type sessionPicturePart struct {
	Entry  uint32     `json:"entry,omitempty"`
	Offset uint64     `json:"offset,omitempty"`
	Image  *imagePart `json:"image,omitempty"`
}

// sessionEntryPart holds the entry of a session file as the text of its line, because a
// session file is written back byte for byte.
type sessionEntryPart struct {
	Type   string     `json:"type,omitempty"`
	ID     string     `json:"id,omitempty"`
	Parent string     `json:"parent,omitempty"`
	At     *time.Time `json:"at,omitempty"`
	Line   string     `json:"line,omitempty"`
}

type closePart struct {
	Outcome  uint32      `json:"outcome,omitempty"`
	Evidence string      `json:"evidence,omitempty"`
	Totals   *totalsPart `json:"totals,omitempty"`

	OrderState         uint32     `json:"order_state,omitempty"`
	EvidenceDigest     string     `json:"evidence_digest,omitempty"`
	DueAt              *time.Time `json:"due_at,omitempty"`
	DueKind            uint32     `json:"due_kind,omitempty"`
	Checkpoint         string     `json:"checkpoint,omitempty"`
	FailureFingerprint string     `json:"failure_fingerprint,omitempty"`

	Report  *reportPart  `json:"report,omitempty"`
	Limit   uint32       `json:"limit,omitempty"`
	Failure *failurePart `json:"failure,omitempty"`
}

type reportPart struct {
	Turns     uint32          `json:"turns,omitempty"`
	ToolCalls uint32          `json:"tool_calls,omitempty"`
	ModelUse  []modelLinePart `json:"model_use,omitempty"`
	ToolUse   []toolLinePart  `json:"tool_use,omitempty"`
}

type modelLinePart struct {
	Connection     string  `json:"connection,omitempty"`
	Model          string  `json:"model,omitempty"`
	Calls          uint32  `json:"calls,omitempty"`
	Input          uint64  `json:"input,omitempty"`
	CachedInput    uint64  `json:"cached_input,omitempty"`
	CacheWrite     uint64  `json:"cache_write,omitempty"`
	CacheWriteLong uint64  `json:"cache_write_long,omitempty"`
	Output         uint64  `json:"output,omitempty"`
	Reasoning      *uint64 `json:"reasoning,omitempty"`
	AICreditsMilli *uint64 `json:"ai_credits_milli,omitempty"`
	Estimated      bool    `json:"estimated,omitempty"`
}

type toolLinePart struct {
	Name  string `json:"name,omitempty"`
	Calls uint32 `json:"calls,omitempty"`
}

type failurePart struct {
	Class      uint32 `json:"class,omitempty"`
	Code       uint32 `json:"code,omitempty"`
	Tool       string `json:"tool,omitempty"`
	ObjectKind uint32 `json:"object_kind,omitempty"`
}

type totalsPart struct {
	Turns       uint32 `json:"turns,omitempty"`
	ToolCalls   uint32 `json:"tool_calls,omitempty"`
	Changes     uint32 `json:"changes,omitempty"`
	Input       uint64 `json:"input,omitempty"`
	CachedInput uint64 `json:"cached_input,omitempty"`
	CacheWrite  uint64 `json:"cache_write,omitempty"`
	Output      uint64 `json:"output,omitempty"`
}
