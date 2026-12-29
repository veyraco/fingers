package mem

import (
	"github.com/veyraco/fingers/core"
)

// KeepRequest writes a standing request into the row of an order (storetest.Platform). No step of the platform leaves a
// queued order with a request, so only the tests have this.
func (db *Database) KeepRequest(org core.OrgID, id core.OrderID, cause string) error {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.orders[orderKey{org, id}].row.CloseCause = cause
	return nil
}
