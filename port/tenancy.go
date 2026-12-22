package port

import "github.com/veyraco/fingers/core"

// Tenancy tells where an organization's rows live (T18).
type Tenancy interface {
	// DataShard returns the number of the organization's shard. It is not the run
	// shard of FG29.
	DataShard(org core.OrgID) int16
}
