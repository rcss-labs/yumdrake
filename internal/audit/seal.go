package audit

import (
	"context"
	"errors"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// SealBatch is how many events one Seal call chains at most.
const SealBatch = 500

// Seal chains up to limit waiting audit events in one transaction on db: it
// takes the seal lock (returning 0 at once when another sealer holds it),
// reads the head, links each waiting event (lowest id first) after the one
// before, inserts the links and, for every target, enqueues one outbox row per
// event with the ChainedEvent as JSON (store.EnqueueAuditDelivery). It returns
// how many events it sealed. Nothing is written if any step fails.
func Seal(ctx context.Context, db store.DBTX, targets []string, now time.Time, limit int) (int, error) {
	return 0, errors.New("not implemented")
}
