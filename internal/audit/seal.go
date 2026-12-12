package audit

import (
	"context"
	"encoding/json"
	"fmt"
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
	n, err := seal(ctx, db, targets, now, limit)
	if err != nil {
		return 0, fmt.Errorf("audit seal: %w", err)
	}
	return n, nil
}

func seal(ctx context.Context, db store.DBTX, targets []string, now time.Time, limit int) (int, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	// After a successful Commit, Rollback is a no-op.
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	locked, err := store.TryLockAuditChain(ctx, tx)
	if err != nil || !locked {
		return 0, err
	}
	headSeq, headHash, err := store.AuditChainHead(ctx, tx)
	if err != nil {
		return 0, err
	}
	if headHash == "" {
		headHash = GenesisHash
	}
	events, err := store.UnsealedAudit(ctx, tx, limit)
	if err != nil || len(events) == 0 {
		return 0, err
	}

	links := make([]store.AuditLink, 0, len(events))
	chained := make([]ChainedEvent, 0, len(events))
	prevHash := headHash
	for i, e := range events {
		c, err := NewChainedEvent(headSeq+int64(i)+1, prevHash, e)
		if err != nil {
			return 0, err
		}
		chained = append(chained, c)
		links = append(links, store.AuditLink{Seq: c.Seq, AuditID: c.ID, PrevHash: c.PrevHash, Hash: c.Hash, SealedAt: now})
		prevHash = c.Hash
	}
	if err := store.InsertAuditLinks(ctx, tx, links); err != nil {
		return 0, err
	}
	for _, c := range chained {
		payload, err := json.Marshal(c)
		if err != nil {
			return 0, fmt.Errorf("encode event %d: %w", c.ID, err)
		}
		for _, target := range targets {
			if err := store.EnqueueAuditDelivery(ctx, tx, target, payload, now); err != nil {
				return 0, err
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(events), nil
}
