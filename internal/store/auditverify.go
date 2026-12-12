package store

import (
	"context"
	"time"
)

// ChainRow is one link of the audit chain with the event it seals. Entry is nil
// when the link's audit_log row is gone.
type ChainRow struct {
	Link  AuditLink
	Entry *AuditEntry
}

// ListAuditChain returns up to limit links with seq > afterSeq, lowest seq
// first, each with its event (audit_chain LEFT JOIN audit_log, the event read
// with auditEntryColumnsOf). limit < 1 returns none.
func ListAuditChain(ctx context.Context, db DBTX, afterSeq int64, limit int) ([]ChainRow, error) {
	return nil, errNotImplemented
}

// UnchainedAudit counts the audit events that are neither in audit_chain nor
// waiting in audit_unsealed (someone removed them from the queue), and returns
// the lowest such id (0 when count is 0).
func UnchainedAudit(ctx context.Context, db DBTX) (firstID int64, count int, err error) {
	return 0, 0, errNotImplemented
}

// UnsealedAuditStats counts the events waiting in audit_unsealed and returns
// the time (audit_log.at) of the oldest of them, nil when none wait.
func UnsealedAuditStats(ctx context.Context, db DBTX) (count int, oldest *time.Time, err error) {
	return 0, nil, errNotImplemented
}
