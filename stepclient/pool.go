package stepclient

import (
	"github.com/veyraco/fingers/dialect/stepwire"
	"github.com/veyraco/fingers/port"
)

// poolRecord carries the pool record of the wire over; nil when the hop named no pool.
func poolRecord(p *stepwire.PoolRecord) *port.PoolRecord {
	if p == nil {
		return nil
	}
	return &port.PoolRecord{
		Pool: p.Pool, Family: p.Family, Switches: p.Switches,
		Window: p.Window, MaxOutput: p.MaxOutput, ImagesIn: p.ImagesIn,
	}
}
