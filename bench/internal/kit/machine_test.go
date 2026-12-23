package kit

import "testing"

// GT3 is compared with the memory that nobody has touched, so reading it must not force a collection.
func TestResidentForcesNoCollection(t *testing.T) {
	before := UsedNow().Forced
	if size := Resident(); size <= 0 {
		t.Errorf("the resident size is %d", size)
	}
	if n := UsedNow().Forced - before; n != 0 {
		t.Errorf("reading the resident size forced %d collections", n)
	}
}
