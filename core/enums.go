package core

import "strconv"

// The numbers in this file are stored by every implementation of runstate.Store and in
// journal entries. A number never changes its meaning and is never reused. Zero is
// never a valid value: it is what a forgotten field holds.

// EffectKind is what a tool declares about repeating a call (FG32).
type EffectKind uint8

// The effect kinds of FG32.
const (
	// EffectReads marks a call that changes nothing; it may run again freely and in parallel.
	EffectReads EffectKind = 1
	// EffectRepeatable marks a change that gives the same state when it runs twice.
	EffectRepeatable EffectKind = 2
	// EffectRepeatableWithKey marks a change its owner applies once per tool key.
	EffectRepeatableWithKey EffectKind = 3
	// EffectNotRepeatable marks a change that must never run twice; when its result
	// stays unknown a person is asked (FG33).
	EffectNotRepeatable EffectKind = 4
)

// Changes reports whether a call of this kind changes something. A changing call gets
// a change row before it runs (FG33). An unknown kind counts as changing.
func (e EffectKind) Changes() bool { return e != EffectReads }

// Valid reports whether e is one of the four kinds of FG32.
func (e EffectKind) Valid() bool { return e >= EffectReads && e <= EffectNotRepeatable }

// String returns the name used in logs.
func (e EffectKind) String() string {
	return enumName(uint8(e), "reads", "repeatable", "repeatable_with_key", "not_repeatable")
}

// Scope says where a change lands (FG33, FG58).
type Scope uint8

// The scopes of a change row.
const (
	// ScopeInside is a change inside the host platform; its result can be read from the owner by key.
	ScopeInside Scope = 1
	// ScopeOutside is a change in an outside system; its result is stored with the change row (FG58).
	ScopeOutside Scope = 2
)

// String returns the name used in logs.
func (s Scope) String() string { return enumName(uint8(s), "inside", "outside") }

// Priority is the class of a job order at admission by the host (FG44).
type Priority uint8

// The three priorities of FG44.
const (
	// PriorityPersonWaiting is work a person is waiting for.
	PriorityPersonWaiting Priority = 1
	// PriorityOrdered is ordered work nobody watches.
	PriorityOrdered Priority = 2
	// PriorityBackground is background work.
	PriorityBackground Priority = 3
)

// String returns the name used in logs.
func (p Priority) String() string {
	return enumName(uint8(p), "person_waiting", "ordered", "background")
}

// ChangeState is the state of a change row (FG33).
type ChangeState uint8

// The states of a change row.
const (
	// ChangePlanned is written before the call starts.
	ChangePlanned ChangeState = 1
	// ChangeDone means the owner applied the change.
	ChangeDone ChangeState = 2
	// ChangeUnknown means nobody could say whether the change was applied.
	ChangeUnknown ChangeState = 3
	// ChangeRefused means the owner closed the key before any change (FG59).
	ChangeRefused ChangeState = 4
)

// String returns the name used in logs.
func (s ChangeState) String() string {
	return enumName(uint8(s), "planned", "done", "unknown", "refused")
}

// ParkReason says why a run is parked (FG50). A parked run holds no place, and its
// clock stands still (FG41).
type ParkReason uint8

// The reasons a run parks for (FG50).
const (
	// ParkApproval waits for a person's approval.
	ParkApproval ParkReason = 1
	// ParkAnswer waits for an answer or for missing information.
	ParkAnswer ParkReason = 2
	// ParkSubJob waits for a sub-job (FG49).
	ParkSubJob ParkReason = 3
	// ParkBudgetLease means the budget lease was not renewed (B19).
	ParkBudgetLease ParkReason = 4
	// ParkConnectionRemoved means the model connection was removed.
	ParkConnectionRemoved ParkReason = 5
	// ParkProviderDown means the provider is down and no backup connection exists (U81).
	ParkProviderDown ParkReason = 6
	// ParkUsageQuotaDown means the limits of the run could not be asked for the time RC113 allows.
	ParkUsageQuotaDown ParkReason = 7
	// ParkNeedsApprovalAgain means a right was taken away or the person left (RC93, S-041).
	ParkNeedsApprovalAgain ParkReason = 8
	// ParkChangeUnknown means the result of a not repeatable change is unknown (FG33).
	ParkChangeUnknown ParkReason = 9
	// ParkIdle means the held place was given back while idle (S-101).
	ParkIdle ParkReason = 10
	// ParkJournalUnavailable means the journal cannot be written.
	ParkJournalUnavailable ParkReason = 11
	// ParkEmergencyStop means an emergency stop names the run's agent, job definition or provider (AD21).
	ParkEmergencyStop ParkReason = 12
	// ParkOrganizationMove means the organization is being moved as planned (S-081).
	ParkOrganizationMove ParkReason = 13
	// ParkServiceDown means a service that the run needs does not answer (FG50).
	ParkServiceDown ParkReason = 14
	// ParkModelConnection means a person must look after the model connection: its account is used up, its credential is
	// refused, or the provider does not know the model of that name (RC74, WD44). A park without a due time is ended by a
	// person only, so whatever gives parked runs a place again by itself leaves such a run alone. A park with a due time (a
	// used-up plan, or an account with a reset time) is looked at again at that time, and a person may wake it before.
	ParkModelConnection ParkReason = 15
	// ParkHostHolds means the host holds a planned call for a reason of its own, such as a connection that is away or a
	// limit that is closed (S-101). Nobody was asked to approve it. The host gives the call its yes when the reason is
	// over, and the host sets when the wait ends.
	ParkHostHolds ParkReason = 16
	// ParkEarlierPayment means a planned call that moves money waits for a person, because a run of another attempt, of the
	// order or of another order of its job tree, made a payment that this attempt has not repeated. That attempt can run at the
	// same time. Only the yes of a person ends the wait: no rule answers it, and no agent. Without an answer the call is never
	// made.
	ParkEarlierPayment ParkReason = 17
	// ParkNoProgress means the run was taken over again and again without getting further (runstate.MaxTries). Its journal is
	// not read, so the park has no entry. Only the answer of a person ends the wait: go on, or stop.
	ParkNoProgress ParkReason = 18
	// ParkQuote means the work grew above the size that was approved, and the run waits for its new quote (RC80). It parked at
	// journal.SignalSizeGrew, and its order is not released until somebody answered.
	ParkQuote ParkReason = 19
	// ParkHandleUnavailable means the store of runs cannot open the job handle of the run (runstate.ErrHandle). The park is
	// made by the row alone: the journal is neither read nor written, because it may be closed by the same cause. It names
	// no due time; the host decides when the run goes on, with a new handle.
	ParkHandleUnavailable ParkReason = 20
	// ParkDefinitionUnreadable means a definition of the run cannot be had as the run needs it (port.ErrUnreadable). It
	// names no due time, because time does not mend it: whatever gives parked runs a place again by itself leaves a run
	// with this reason alone, and the host lets it go on after the source was repaired.
	ParkDefinitionUnreadable ParkReason = 21
	// ParkConversationTooLong means the provider found the conversation too long and no model of the run made a summary of
	// it. The step itself is answered, so this is not an outage of the step (ParkProviderDown); the summary requests may
	// have failed because their provider was busy or down, and the run still waits for a person. It names no due time,
	// because waiting alone does not make a conversation shorter: whatever gives parked runs a place again by itself leaves
	// a run with this reason alone. A person steers it, ends it or has the work done with another model, and a run that
	// goes on asks for the summary anew.
	ParkConversationTooLong ParkReason = 22
)

// Valid reports whether r is one of the reasons above.
func (r ParkReason) Valid() bool { return r >= ParkApproval && r <= ParkConversationTooLong }

// String returns the name used in logs.
func (r ParkReason) String() string {
	return enumName(uint8(r), "approval", "answer", "sub_job", "budget_lease", "connection_removed",
		"provider_down", "usage_quota_down", "needs_approval_again", "change_unknown", "idle",
		"journal_unavailable", "emergency_stop", "organization_move", "service_down", "model_connection",
		"host_holds", "earlier_payment", "no_progress",
		"quote", "handle_unavailable", "definition_unreadable", "conversation_too_long")
}

// Money says whether a change moves money. A tool without the mark, a row that is older than the mark and a gateway that
// forgot it all read as not known, and not known counts as yes (FG58).
type Money uint8

// The values of Money. Zero, and every number that is not named here, is not known too.
const (
	MoneyNo       Money = 1 // it moves none
	MoneyYes      Money = 2
	MoneyNotKnown Money = 3
)

// Moves reports whether the change has to be handled as one that moves money: always, unless its tool says that it does not.
func (m Money) Moves() bool { return m != MoneyNo }

// String returns the name used in logs.
func (m Money) String() string {
	switch m {
	case MoneyNo:
		return "no"
	case MoneyYes:
		return "yes"
	}
	return "not_known"
}

// OrderState is the state of a job order (FG11). Only OrderDone counts as delivered work.
type OrderState uint8

// The order states of FG11.
const (
	// OrderNotReleased is not released for work: not yet, or not any more because its run waits for a new quote (ParkQuote,
	// RC80). The engine meets such an order only in the second case.
	OrderNotReleased OrderState = 1
	// OrderQueued waits for admission by the host (FG43).
	OrderQueued OrderState = 2
	// OrderRunning has a run that holds a place.
	OrderRunning OrderState = 3
	// OrderParked has a parked run.
	OrderParked OrderState = 4
	// OrderWaitingForProof delivered and waits for its proof (FG14).
	OrderWaitingForProof OrderState = 5
	// OrderDone is proved.
	OrderDone OrderState = 6
	// OrderNotFinished ended without proof.
	OrderNotFinished OrderState = 7
	// OrderCancelled was cancelled.
	OrderCancelled OrderState = 8
)

// Closed reports whether the order has reached a final state.
func (s OrderState) Closed() bool {
	return s == OrderDone || s == OrderNotFinished || s == OrderCancelled
}

// String returns the name used in logs.
func (s OrderState) String() string {
	return enumName(uint8(s), "not_released", "queued", "running", "parked",
		"waiting_for_proof", "done", "not_finished", "cancelled")
}

// OrderKind is the kind of a job order (FG9).
type OrderKind uint8

// The order kinds of FG9.
const (
	// OrderKindJob is a job somebody ordered.
	OrderKindJob OrderKind = 1
	// OrderKindSetup is set-up work.
	OrderKindSetup OrderKind = 2
	// OrderKindTrial is a trial; its changing tools are answered by stand-ins (RC73).
	OrderKindTrial OrderKind = 3
	// OrderKindAnswer is the run that answers one message of a person in a chat or at a mention (FG9). It reads, and
	// ends with a text or with a card: it changes nothing, has no deliverable and no proof, and never waits.
	OrderKindAnswer OrderKind = 4
)

// String returns the name used in logs.
func (k OrderKind) String() string { return enumName(uint8(k), "job", "setup", "trial", "answer") }

// RunKind is the run kind claim of W62. Only production runs write for real.
type RunKind uint8

// The run kinds of W62.
const (
	// RunKindProduction is a real run.
	RunKindProduction RunKind = 1
	// RunKindEval is an evaluation run.
	RunKindEval RunKind = 2
	// RunKindPlayground is a playground run.
	RunKindPlayground RunKind = 3
)

// String returns the name used in logs.
func (k RunKind) String() string { return enumName(uint8(k), "production", "eval", "playground") }

// StartedBy says what created a job order (GR64).
type StartedBy uint8

// The starters of GR64.
const (
	// StartedByAgents is work given to an agent: by a person, by a schedule or over an API.
	StartedByAgents StartedBy = 1
	// StartedByWorkflows is a workflow step (FG35).
	StartedByWorkflows StartedBy = 2
	// StartedByAppRuntime is an installed app.
	StartedByAppRuntime StartedBy = 3
)

// String returns the name used in logs.
func (s StartedBy) String() string { return enumName(uint8(s), "agents", "workflows", "app_runtime") }

// ProofKind is the kind of proof a job order needs before it is done (FG13, S-006). The kinds are wait classes: they
// say what an order may wait for, not which check decides. The check and its rules belong to the host.
type ProofKind uint8

// The proof kinds of FG13.
const (
	// ProofOutsideEvent is an outside event, for example a reply that arrived.
	ProofOutsideEvent ProofKind = 1
	// ProofDeliveryOnTime is a delivery on time that code can see.
	ProofDeliveryOnTime ProofKind = 2
	// ProofDraftAcceptance is the acceptance of a draft by a person, or silently (FG14).
	ProofDraftAcceptance ProofKind = 3
)

// String returns the name used in logs.
func (k ProofKind) String() string {
	return enumName(uint8(k), "outside_event", "delivery_on_time", "draft_acceptance")
}

// DueKind says what happens when the due time of a job order arrives (FG50). The engine sets the due time and the due
// kind of a waiting order and never acts on them: the host does, when the time comes.
type DueKind uint8

// The due kinds of a job order.
const (
	// DueReminder sends a reminder (S-044).
	DueReminder DueKind = 1
	// DueCloseUnanswered closes the order of an unanswered question (S-044).
	DueCloseUnanswered DueKind = 2
	// DueSilentAcceptance is the next proof action of an order that waits for a person (FG14). The host decides what it
	// does: ask again, close the order, or accept a delivered draft silently.
	DueSilentAcceptance DueKind = 3
	// DueProofDeadline closes an order whose outside event did not come (FG14).
	DueProofDeadline DueKind = 4
	// DueApprovalDeadline closes an approval nobody gave.
	DueApprovalDeadline DueKind = 5
	// DueNeuralWait ends the wait of a queued order for a place at Veyra Neural (GR239). Only the admission of a host sets it;
	// the engine never acts on it.
	DueNeuralWait DueKind = 6
)

// String returns the name used in logs.
func (k DueKind) String() string {
	return enumName(uint8(k), "reminder", "close_unanswered", "silent_acceptance",
		"proof_deadline", "approval_deadline", "neural_wait")
}

// RunState is the state of a run row (FG28).
type RunState uint8

// The states of a run row.
const (
	// RunPlaced has a place and waits for the engine copy that holds its shard.
	RunPlaced RunState = 1
	// RunRunning is held by an engine copy.
	RunRunning RunState = 2
	// RunParked holds no place and no clock (FG50).
	RunParked RunState = 3
	// RunEnded is over; its outcome says how.
	RunEnded RunState = 4
)

// String returns the name used in logs.
func (s RunState) String() string { return enumName(uint8(s), "placed", "running", "parked", "ended") }

// Outcome says how a run ended (FG11, FG16).
type Outcome uint8

// The outcomes of a run.
const (
	// OutcomeFinished means the proof check passed.
	OutcomeFinished Outcome = 1
	// OutcomeWaitingForProof means the work is delivered and the proof comes later (FG14).
	OutcomeWaitingForProof Outcome = 2
	// OutcomeLimit means a limit ended the run (FG45).
	OutcomeLimit Outcome = 3
	// OutcomeStopped means a person or an emergency stop ended the run.
	OutcomeStopped Outcome = 4
	// OutcomeFailed means an error ended the run.
	OutcomeFailed Outcome = 5
	// OutcomeSuperseded means a later attempt replaced the run.
	OutcomeSuperseded Outcome = 6
)

// String returns the name used in logs.
func (o Outcome) String() string {
	return enumName(uint8(o), "finished", "waiting_for_proof", "limit", "stopped", "failed", "superseded")
}

// LoopKind says who runs the loop of a run (FG1, FG8).
type LoopKind uint8

// The loop kinds of a run.
const (
	// LoopEngine is the engine's own loop.
	LoopEngine LoopKind = 1
	// LoopSDK is reserved for ever: it was the loop of a vendor's SDK. The engine runs no job of it (FG8).
	LoopSDK LoopKind = 2
)

// String returns the name used in logs.
func (k LoopKind) String() string { return enumName(uint8(k), "engine", "sdk") }

// IntervalEnd says why an interval of held time was closed (FG41, FG42).
type IntervalEnd uint8

// The causes an interval is closed for.
const (
	// IntervalParked is closed because the run parked.
	IntervalParked IntervalEnd = 1
	// IntervalEnded is closed because the run ended.
	IntervalEnded IntervalEnd = 2
	// IntervalCrash is closed by the next holder after the engine copy died or gave the
	// shard away (FG42).
	IntervalCrash IntervalEnd = 3
)

// String returns the name used in logs.
func (e IntervalEnd) String() string { return enumName(uint8(e), "parked", "ended", "crash") }

// enumName returns names[v-1], or "unknown(v)" when v has no name.
func enumName(v uint8, names ...string) string {
	if v >= 1 && int(v) <= len(names) {
		return names[v-1]
	}
	return "unknown(" + strconv.Itoa(int(v)) + ")"
}
