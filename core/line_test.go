package core

import "testing"

// Which runs of a job tree work in the same attempt. The root order is 1. Its first run is 1 and its second one 2; other runs
// have the number of their order and the number of the attempt.
func TestSameAttempt(t *testing.T) {
	at := func(order, run byte) PlacedRun { return PlacedRun{OrderID{order}, RunID{run}} }
	first, second := at(1, 1), at(1, 2)
	for _, c := range []struct {
		name string
		a, b RunLine
		same bool
	}{
		// another attempt
		{"an earlier run of the same order", RunLine{at(2, 22), first}, RunLine{at(2, 21), first}, false},
		{"a sub-job that an earlier attempt of the order above placed", RunLine{at(3, 31), second}, RunLine{at(2, 21), first}, false},
		{"the same, two orders above", RunLine{at(5, 51), at(3, 31), second}, RunLine{at(4, 41), at(2, 21), first}, false},
		{"a payment that the order above made in an earlier attempt", RunLine{at(3, 31), second}, RunLine{first}, false},
		{"from above, a sub-job that an earlier attempt placed", RunLine{second}, RunLine{at(2, 21), first}, false},
		// the same attempt
		{"a sub-job beside this one that the same run placed", RunLine{at(3, 31), first}, RunLine{at(2, 21), first}, true},
		{"the run that placed this order", RunLine{at(2, 21), first}, RunLine{first}, true},
		{"a sub-job that this run placed", RunLine{at(2, 21), first}, RunLine{at(4, 41), at(2, 21), first}, true},

		{"the run itself", RunLine{at(2, 21), first}, RunLine{at(2, 21), first}, true},
		{"a sub-job of an earlier run of the order between", RunLine{at(5, 51), at(2, 22), first}, RunLine{at(4, 41), at(2, 21), first}, false},
		{"a sub-job of the sub-job beside", RunLine{at(5, 51), at(3, 31), first}, RunLine{at(4, 41), at(2, 21), first}, true},
		// not certain
		{"no line", RunLine{first}, nil, false},
		{"no line on either side", nil, nil, false},
		{"another tree", RunLine{at(2, 21), first}, RunLine{at(3, 31), at(9, 9)}, false},
		{"a line that names no run", RunLine{at(2, 21), first}, RunLine{at(3, 0), first}, false},
		{"a line that names no order", RunLine{at(0, 21), first}, RunLine{first}, false},
	} {
		if got, back := c.a.SameAttempt(c.b), c.b.SameAttempt(c.a); got != c.same || back != c.same {
			t.Errorf("%s: %t, and the other way round %t, want %t", c.name, got, back, c.same)
		}
	}
}
