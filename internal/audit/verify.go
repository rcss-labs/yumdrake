package audit

import (
	"context"
	"errors"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// The kinds of chain break Verify reports.
const (
	ProblemGap          = "gap"           // a seq is missing: a link was removed
	ProblemEventMissing = "event_missing" // the link's audit_log row is gone
	ProblemPrevHash     = "prev_hash"     // the link does not point at the hash of the link before
	ProblemHash         = "hash"          // the event or its link was changed
	ProblemUnchained    = "unchained"     // an event is neither chained nor waiting to be
)

// Break is the first place the chain does not hold. Seq is the seq expected
// or found there (0 for ProblemUnchained); AuditID the event's id when known.
type Break struct {
	Seq, AuditID int64
	Problem      string
	Message      string // one sentence for people, naming seq and id
}

// Report is what Verify found.
type Report struct {
	Checked        int64  // links checked before the first break, or all of them
	HeadSeq        int64  // seq of the last link checked (0: empty chain)
	HeadHash       string // its hash ("" for an empty chain)
	Unsealed       int    // events waiting to be sealed
	OldestUnsealed *time.Time
	Break          *Break // nil: the chain holds
}

// Verify walks the whole chain from seq 1, pageSize links at a time, and
// reports the first break. Pass a REPEATABLE READ transaction so every page is
// from the same moment. An error means the check could not be done, not that
// the chain is broken.
func Verify(ctx context.Context, db store.DBTX, pageSize int) (Report, error) {
	return Report{}, errors.New("not implemented")
}
