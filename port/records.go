package port

import (
	"time"

	"github.com/veyraco/fingers/core"
)

// StepSink takes the records the engine writes about finished work (FG53, W42, RC94).
// Losing one is tolerable. There are two record types, because times are for the people
// who run the engine and must not reach the people a run works for (BM32).
type StepSink interface {
	// Step takes the record of a turn or a tool call. It holds no duration.
	Step(rec StepRecord)
	// Timing takes the durations of a turn.
	Timing(rec TimingRecord)
}

// StepType says what a step record describes (W42).
type StepType uint8

// The kinds of step records.
const (
	// StepTurn describes one finished turn: the model call and its token counts.
	StepTurn StepType = 1
	// StepToolCall describes one tool call of a turn.
	StepToolCall StepType = 2
)

// StepRecord is the record of one finished turn or one tool call (W42, FG53, BM32). It
// carries ids, names, sizes, a time and token counts; never a body and never a duration.
// Text stays in the journal and in objects.
type StepRecord struct {
	Org       core.OrgID
	Order     core.OrderID
	RootOrder core.OrderID
	Run       core.RunID
	Attempt   uint16
	Kind      core.RunKind
	Task      [16]byte // zero when the order has no task

	Type StepType
	Turn core.Turn
	At   time.Time // when the step finished; wall clock, for display

	// Fields of a turn record.
	Call        core.CallID // joins the call record of the provider's side (K7)
	Conn        ConnectionRef
	Input       uint64
	CachedInput uint64
	CacheWrite  uint64
	Output      uint64
	Estimated   bool   // the provider sent no usage block (NR13)
	ToolCalls   uint16 // tool calls the answer asked for
	Stop        uint8  // why the answer ended; the numbers of dialect.StopReason
	// Repeated: the model call of this record broke and the step was asked again or given up (FG31). The answer was
	// withdrawn, so the record has the tokens and no tool call. Whoever counts turns leaves such a record out, and
	// whoever counts tokens takes it in.
	Repeated bool

	// Fields of a tool call record.
	Number      uint16 // the call's number within the turn, from 1
	Tool        string
	Effect      core.EffectKind
	Scope       core.Scope
	Status      ToolStatus
	Label       TrustLabel
	ResultBytes uint32
	Truncated   bool
	Reused      bool // the result of an earlier attempt was returned instead of a new change (FG58)
}

// TimingRecord is how long the parts of one finished turn took (FG53). All durations are
// measured on the steady clock.
type TimingRecord struct {
	Org           core.OrgID
	Run           core.RunID
	Order         core.OrderID
	Turn          core.Turn
	Call          core.CallID // the model call of the turn
	StartedAt     time.Time   // wall clock, for display
	ModelMillis   uint64      // request sent to end of the answer
	ToolMillis    uint64      // all tool calls of the turn together, first start to last end
	HeldMillis    uint64      // the time the run held its place during the turn
	SandboxMillis uint64      // the time a sandbox was open during the turn
}
