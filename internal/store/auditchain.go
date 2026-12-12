package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// errNotImplemented marks the contract stubs of the audit stream; every one is
// replaced by its task before the feature merges. T1 no longer uses it, but
// the stubs of other tasks (auditoutbox.go, auditverify.go) still do.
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
	var locked bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, auditSealLockKey).Scan(&locked); err != nil {
		return false, fmt.Errorf("lock audit chain: %w", mapError(err))
	}
	return locked, nil
}

// AuditChainHead returns the seq and hash of the last link, or 0 and "" when
// the chain is empty. Call it after TryLockAuditChain, in the same transaction.
func AuditChainHead(ctx context.Context, db DBTX) (seq int64, hash string, err error) {
	err = db.QueryRow(ctx, `SELECT seq, hash FROM audit_chain ORDER BY seq DESC LIMIT 1`).Scan(&seq, &hash)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, "", nil
		}
		return 0, "", fmt.Errorf("audit chain head: %w", mapError(err))
	}
	return seq, hash, nil
}

// UnsealedAudit returns up to limit audit events waiting in audit_unsealed,
// lowest id first, read with auditEntryColumnsOf. limit < 1 returns none.
func UnsealedAudit(ctx context.Context, db DBTX, limit int) ([]AuditEntry, error) {
	if limit < 1 {
		return nil, nil
	}
	rows, err := db.Query(ctx, `SELECT `+auditEntryColumnsOf("a")+`
FROM audit_unsealed u JOIN audit_log a ON a.id = u.audit_id
ORDER BY u.audit_id LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("read unsealed audit: %w", mapError(err))
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		e, err := scanAuditEntry(rows)
		if err != nil {
			return nil, fmt.Errorf("scan unsealed audit: %w", err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read unsealed audit: %w", mapError(err))
	}
	return out, nil
}

// InsertAuditLinks inserts links into audit_chain and deletes their events
// from audit_unsealed, in db's transaction. It fails (and the caller rolls
// back) if a seq or an event is already chained.
func InsertAuditLinks(ctx context.Context, db DBTX, links []AuditLink) error {
	if len(links) == 0 {
		return nil
	}
	seqs := make([]int64, len(links))
	auditIDs := make([]int64, len(links))
	prevHashes := make([]string, len(links))
	hashes := make([]string, len(links))
	sealedAts := make([]time.Time, len(links))
	for i, l := range links {
		seqs[i], auditIDs[i], prevHashes[i], hashes[i], sealedAts[i] = l.Seq, l.AuditID, l.PrevHash, l.Hash, dbTime(l.SealedAt)
	}
	// One statement, so the links and the queue change together even if db is
	// not a transaction.
	_, err := db.Exec(ctx, `WITH inserted AS (
    INSERT INTO audit_chain (seq, audit_id, prev_hash, hash, sealed_at)
    SELECT * FROM unnest($1::bigint[], $2::bigint[], $3::text[], $4::text[], $5::timestamptz[])
    RETURNING audit_id
)
DELETE FROM audit_unsealed WHERE audit_id IN (SELECT audit_id FROM inserted)`,
		seqs, auditIDs, prevHashes, hashes, sealedAts)
	if err != nil {
		return fmt.Errorf("insert audit links: %w", mapError(err))
	}
	return nil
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
