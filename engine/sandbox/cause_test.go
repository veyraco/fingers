package sandbox

import (
	"testing"
	"time"

	"github.com/veyraco/fingers/port"
)

// Only a machine that was taken away is made good. A command whose sandbox was lost for any other reason, or for one that
// nobody knows, ends with words of its own: nothing is run again and no time is noted as lost.
func TestOnlyATakenMachineIsMadeGood(t *testing.T) {
	for name, c := range map[string]struct {
		cause port.SandboxCause
		words string
	}{
		"out of memory": {port.SandboxCauseOutOfMemory, "ran out of memory"},
		"crash":         {port.SandboxCauseCrashed, "The sandbox crashed"},
		"closed":        {port.SandboxCauseClosed, "The sandbox was closed"},
		"not known":     {port.SandboxCauseUnknown, "why is not known"},
	} {
		t.Run(name, func(t *testing.T) {
			inOffice(t, 5, func(o *office) func() {
				spares(o, 1)
				j := o.place(7200)
				j.says(0, writes("notes", "closes at six"))
				j.says(0, runs("slow b"))
				j.says(30*time.Second, reads("notes"))
				j.says(0)
				o.after(func() bool { return o.begun["slow b"] == 1 }, time.Second,
					func() { o.host.Sandboxes.LoseAs(j.rc.Run, c.cause) })
				return func() {
					j.told(j.finished(), c.words, 1)
					if boxes := j.boxes(); len(boxes) != 2 || len(boxes[1].Ran) != 1 {
						t.Errorf("the run had the sandboxes %+v, want the second to run only the read", boxes)
					}
					if row := j.row(); row.Repeating || row.FaultSeconds != 0 || row.RedoThrough != 0 {
						t.Errorf("the run notes %+v", row.SpareRecord)
					}
				}
			})
		})
	}
}
