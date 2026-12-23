package port

import "testing"

// Ids of starts are compared as two numbers, the epoch first (FG8).
func TestLaterStart(t *testing.T) {
	order := []string{"", "1-2", "1-9", "1-10", "2-3", "9-11", "10-4"}
	for i, a := range order {
		for j, b := range order {
			if got := LaterStart(a, b); got != (i > j) {
				t.Errorf("%q is later than %q: %t", a, b, got)
			}
		}
	}
	for _, id := range []string{"-", "7", "7-", "-7", "7-x", "7-1-1", "+7-1"} {
		if LaterStart(id, "") || !LaterStart("1-1", id) {
			t.Errorf("%q counts as the id of a start", id)
		}
	}
	if id := StartID(3, 17); id != "3-17" {
		t.Errorf("the id is %q", id)
	}
}
