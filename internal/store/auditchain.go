package store

import (
	"context"
	"errors"
	"time"
)

// errNotImplemented marks the contract stubs of the audit stream; every one is
// replaced by its task before the feature merges.
var errNotImplemented = errors.New("not implemented")

// auditSealLockKey is the transaction-level advisory lock that lets only one
// sealer extend the audit chain at a time ("ydaudit").
const auditSealLockKey int64 = 0x79646175646974

// AuditLink is one row of audit_chain: the place of audit event AuditID in the
// hash chain.
type AuditLink struct {
	Seq, AuditID   int64
	PrevHash, Hash string
	SealedAt       time.Time
}

// TryLockAuditChain takes the seal lock (pg_try_advisory_xact_lock on
// auditSealLockKey) for the rest of tx's transaction. false: another sealer
// holds it. tx must be a transaction, not a pool.
func TryLockAuditChain(ctx context.Context, tx DBTX) (bool, error) {
	_ = auditSealLockKey // used by the implementation (task T1)
	return false, errNotImplemented
}

// AuditChainHead returns the seq and hash of the last link, or 0 and "" when
// the chain is empty. Call it after TryLockAuditChain, in the same transaction.
func AuditChainHead(ctx context.Context, db DBTX) (seq int64, hash string, err error) {
	return 0, "", errNotImplemented
}

// UnsealedAudit returns up to limit audit events waiting in audit_unsealed,
// lowest id first, read with auditEntryColumnsOf. limit < 1 returns none.
func UnsealedAudit(ctx context.Context, db DBTX, limit int) ([]AuditEntry, error) {
	_ = auditEntryColumnsOf // used by the implementation (task T1)
	return nil, errNotImplemented
}

// InsertAuditLinks inserts links into audit_chain and deletes their events
// from audit_unsealed, in db's transaction. It fails (and the caller rolls
// back) if a seq or an event is already chained.
func InsertAuditLinks(ctx context.Context, db DBTX, links []AuditLink) error {
	return errNotImplemented
}

// KindAuditPrefix starts the kind of an outbox row that delivers one sealed
// audit event to one audit stream target; the rest is the target's name
// ("audit:s3"). These rows have no run, are claimed only by ClaimDueAudit and
// are never given up on (see internal/auditstream).
const KindAuditPrefix = "audit:"

// EnqueueAuditDelivery adds an outbox row that delivers payload (one
// audit.ChainedEvent as JSON) to target, due at now, in db's transaction.
func EnqueueAuditDelivery(ctx context.Context, db DBTX, target string, payload []byte, now time.Time) error {
	return EnqueueNotification(ctx, db, Notification{
		Kind: KindAuditPrefix + target, Payload: payload, NextAttemptAt: now, CreatedAt: now,
	})
}
