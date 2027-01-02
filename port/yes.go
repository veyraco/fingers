package port

import (
	"time"

	"github.com/veyraco/fingers/core"
)

// Yes is a yes to one planned call of a run (U18, S-101, GR667): of a person, or of the host for a call that it holds. It
// lets one call with this digest pass, once. Over a park for a service that is away (core.ParkServiceDown) the yes of a
// person stays good; every other park ends it.
type Yes struct {
	Digest core.Digest // ToolPlan.Digest of the call it was given for; other arguments have another digest
	// Until is the end of the yes, on the clock of the host. From then on it lets no call start, also when the run got it
	// before. The zero time says that it has no end of its own.
	Until time.Time
}
