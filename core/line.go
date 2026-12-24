package core

// PlacedRun is one step of a RunLine: a run that works, or worked, on an order (FG49, FG58).
type PlacedRun struct {
	Order OrderID
	Run   RunID
}

// MaxRunLine is how many steps a RunLine has at most: a sub-job of a sub-job places no order any more (RC77).
const MaxRunLine = 3

// RunLine says as part of which attempts a run works (FG49, FG58): the run itself, the run that placed its order, and the run
// that placed that order. The last step is a run of the root order of the job tree, so the root order stands in every line of a
// tree. A line is whole or empty. It is empty when somebody in it is not known, for example the run that placed an order which
// was placed before that was noted.
type RunLine []PlacedRun

// SameAttempt reports whether two runs of a job tree work in the same attempt: for every order that stands in both lines, the
// same run stands there (FG58). Then what one of them did is no reason to stop the other, like two calls of one run. The answer
// does not depend on which of the two came first.
//
// It is false whenever it is not certain, because a person is asked then: without a line on either side, and for lines that do
// not lead to the same root order.
func (l RunLine) SameAttempt(other RunLine) bool {
	if len(l) == 0 || len(other) == 0 || l[len(l)-1] != other[len(other)-1] {
		return false
	}
	for _, a := range l {
		if a.Order.IsZero() || a.Run.IsZero() {
			return false
		}
		for _, b := range other {
			if b.Order.IsZero() || b.Run.IsZero() || a.Order == b.Order && a.Run != b.Run {
				return false
			}
		}
	}
	return true
}
