package audit

import (
	"context"
	"fmt"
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
	if pageSize < 1 {
		pageSize = 1000
	}
	var report Report
	var brk *Break
	expected := int64(1)
	prev := GenesisHash
	afterSeq := int64(0)
walk:
	for {
		rows, err := store.ListAuditChain(ctx, db, afterSeq, pageSize)
		if err != nil {
			return Report{}, fmt.Errorf("verify audit chain: %w", err)
		}
		for _, row := range rows {
			link := row.Link
			switch {
			case link.Seq != expected:
				brk = &Break{Seq: expected, Problem: ProblemGap,
					Message: fmt.Sprintf("the chain skips from seq %d to %d: links were removed", expected-1, link.Seq)}
			case row.Entry == nil:
				brk = &Break{Seq: link.Seq, AuditID: link.AuditID, Problem: ProblemEventMissing,
					Message: fmt.Sprintf("seq %d: audit event %d is gone", link.Seq, link.AuditID)}
			case link.PrevHash != prev:
				brk = &Break{Seq: link.Seq, AuditID: link.AuditID, Problem: ProblemPrevHash,
					Message: fmt.Sprintf("seq %d (audit event %d) does not follow seq %d", link.Seq, link.AuditID, expected-1)}
			default:
				chained, err := NewChainedEvent(link.Seq, link.PrevHash, *row.Entry)
				if err != nil {
					return Report{}, fmt.Errorf("verify audit chain: %w", err)
				}
				if chained.Hash != link.Hash {
					brk = &Break{Seq: link.Seq, AuditID: link.AuditID, Problem: ProblemHash,
						Message: fmt.Sprintf("seq %d: audit event %d or its link was changed", link.Seq, link.AuditID)}
				}
			}
			if brk != nil {
				break walk
			}
			report.Checked++
			report.HeadSeq = link.Seq
			report.HeadHash = link.Hash
			prev = link.Hash
			expected++
		}
		if len(rows) < pageSize {
			break
		}
		afterSeq = rows[len(rows)-1].Link.Seq
	}
	report.Break = brk

	unsealed, oldest, err := store.UnsealedAuditStats(ctx, db)
	if err != nil {
		return Report{}, fmt.Errorf("verify audit chain: %w", err)
	}
	report.Unsealed = unsealed
	report.OldestUnsealed = oldest
	if report.Break == nil {
		firstID, unchained, err := store.UnchainedAudit(ctx, db)
		if err != nil {
			return Report{}, fmt.Errorf("verify audit chain: %w", err)
		}
		if unchained > 0 {
			report.Break = &Break{AuditID: firstID, Problem: ProblemUnchained,
				Message: fmt.Sprintf("%d audit events are neither chained nor waiting to be; the first is %d", unchained, firstID)}
		}
	}
	return report, nil
}
