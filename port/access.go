package port

// Access answers, from memory, whether a run may still act (RC93, GR70). The
// host feeds it with rights that were taken away and people who left. The engine asks
// before each step and parks the run with core.ParkNeedsApprovalAgain when the answer is
// no.
type Access interface {
	// StillAllowed reports whether the run's principal still has the rights the run
	// started with, and the reason when it does not.
	StillAllowed(rc RunContext) (ok bool, reason string)
}
