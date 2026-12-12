package store

import (
	"context"
	"fmt"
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
	if limit < 1 {
		return nil, nil
	}
	rows, err := db.Query(ctx, `SELECT c.seq, c.audit_id, c.prev_hash, c.hash, c.sealed_at, `+auditEntryColumnsOf("a")+
		` FROM audit_chain c LEFT JOIN audit_log a ON a.id = c.audit_id WHERE c.seq > $1 ORDER BY c.seq LIMIT $2`,
		afterSeq, limit)
	if err != nil {
		return nil, fmt.Errorf("list audit chain: %w", err)
	}
	defer rows.Close()
	var out []ChainRow
	for rows.Next() {
		var row ChainRow
		// The event columns are NULL when its audit_log row is gone.
		var (
			entryID                             *int64
			at                                  *time.Time
			actorID                             *int64
			actor, action, targetType, targetID *string
			detail                              *string
		)
		if err := rows.Scan(&row.Link.Seq, &row.Link.AuditID, &row.Link.PrevHash, &row.Link.Hash, &row.Link.SealedAt,
			&entryID, &at, &actorID, &actor, &action, &targetType, &targetID, &detail); err != nil {
			return nil, fmt.Errorf("scan audit chain: %w", err)
		}
		if entryID != nil {
			e := AuditEntry{ID: *entryID, At: *at, ActorID: actorID, Actor: *actor, Action: *action,
				TargetType: *targetType, TargetID: *targetID}
			if detail != nil {
				e.Detail = []byte(*detail)
			}
			row.Entry = &e
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// UnchainedAudit counts the audit events that are neither in audit_chain nor
// waiting in audit_unsealed (someone removed them from the queue), and returns
// the lowest such id (0 when count is 0).
func UnchainedAudit(ctx context.Context, db DBTX) (firstID int64, count int, err error) {
	var first *int64
	var n int64
	err = db.QueryRow(ctx, `SELECT min(a.id), count(*) FROM audit_log a
WHERE NOT EXISTS (SELECT 1 FROM audit_chain c WHERE c.audit_id = a.id)
  AND NOT EXISTS (SELECT 1 FROM audit_unsealed u WHERE u.audit_id = a.id)`).Scan(&first, &n)
	if err != nil {
		return 0, 0, fmt.Errorf("unchained audit: %w", err)
	}
	if first != nil {
		firstID = *first
	}
	return firstID, int(n), nil
}

// UnsealedAuditStats counts the events waiting in audit_unsealed and returns
// the time (audit_log.at) of the oldest of them, nil when none wait.
func UnsealedAuditStats(ctx context.Context, db DBTX) (count int, oldest *time.Time, err error) {
	var n int64
	err = db.QueryRow(ctx, `SELECT count(*), min(a.at) FROM audit_unsealed u JOIN audit_log a ON a.id = u.audit_id`).
		Scan(&n, &oldest)
	if err != nil {
		return 0, nil, fmt.Errorf("unsealed audit stats: %w", err)
	}
	return int(n), oldest, nil
}
