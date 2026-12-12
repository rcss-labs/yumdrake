//go:build integration

package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/db"
	"github.com/rcss-labs/yumdrake/internal/testutil/testroles"
)

func chainHash(c byte) string { return strings.Repeat(string(c), 64) }

func auditCount(t *testing.T, db DBTX, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func insertAuditEvents(t *testing.T, db DBTX, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		if err := InsertAudit(context.Background(), db, AuditEntry{At: time.Now(), Actor: "a@x", Action: "run.create"}); err != nil {
			t.Fatalf("InsertAudit: %v", err)
		}
	}
}

func TestAuditInsertQueuesForSealing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	insertAuditEvents(t, pool, 1)
	if got := auditCount(t, pool, `SELECT count(*) FROM audit_unsealed u JOIN audit_log a ON a.id = u.audit_id`); got != 1 {
		t.Fatalf("queued after insert = %d, want 1", got)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	insertAuditEvents(t, tx, 1)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if got := auditCount(t, pool, `SELECT count(*) FROM audit_unsealed`); got != 1 {
		t.Fatalf("queued after a rolled-back insert = %d, want 1", got)
	}
}

func TestUnsealedAuditOrderAndLimit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	insertAuditEvents(t, pool, 4)

	all, err := UnsealedAudit(ctx, pool, 10)
	if err != nil {
		t.Fatalf("UnsealedAudit: %v", err)
	}
	if len(all) != 4 {
		t.Fatalf("got %d events, want 4", len(all))
	}
	for i := 1; i < len(all); i++ {
		if all[i].ID <= all[i-1].ID {
			t.Fatalf("not in id order: %d after %d", all[i].ID, all[i-1].ID)
		}
	}
	two, err := UnsealedAudit(ctx, pool, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(two) != 2 || two[0].ID != all[0].ID || two[1].ID != all[1].ID {
		t.Fatalf("limit 2 = %+v, want the first two of %+v", two, all)
	}
	none, err := UnsealedAudit(ctx, pool, 0)
	if err != nil || len(none) != 0 {
		t.Fatalf("limit 0 = %v, %v; want none", none, err)
	}
}

func TestAuditChainHeadOfEmptyChain(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	seq, hash, err := AuditChainHead(context.Background(), pool)
	if err != nil {
		t.Fatalf("AuditChainHead: %v", err)
	}
	if seq != 0 || hash != "" {
		t.Fatalf("head = %d, %q; want 0, empty", seq, hash)
	}
}

func TestInsertAuditLinksRemovesFromQueue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	insertAuditEvents(t, pool, 3)
	events, err := UnsealedAudit(ctx, pool, 10)
	if err != nil {
		t.Fatal(err)
	}
	now := nanosecondNow()
	links := []AuditLink{
		{Seq: 1, AuditID: events[0].ID, PrevHash: chainHash('0'), Hash: chainHash('a'), SealedAt: now},
		{Seq: 2, AuditID: events[1].ID, PrevHash: chainHash('a'), Hash: chainHash('b'), SealedAt: now},
	}
	if err := InsertAuditLinks(ctx, pool, links); err != nil {
		t.Fatalf("InsertAuditLinks: %v", err)
	}
	seq, hash, err := AuditChainHead(ctx, pool)
	if err != nil || seq != 2 || hash != chainHash('b') {
		t.Fatalf("head = %d, %q, %v; want 2, %q", seq, hash, err, chainHash('b'))
	}
	left, err := UnsealedAudit(ctx, pool, 10)
	if err != nil || len(left) != 1 || left[0].ID != events[2].ID {
		t.Fatalf("still waiting = %+v, %v; want only event %d", left, err, events[2].ID)
	}
	var sealedAt time.Time
	if err := pool.QueryRow(ctx, `SELECT sealed_at FROM audit_chain WHERE seq = 1`).Scan(&sealedAt); err != nil {
		t.Fatal(err)
	}
	if !sealedAt.Equal(dbTime(now)) {
		t.Fatalf("sealed_at = %v, want %v", sealedAt, dbTime(now))
	}
	if err := InsertAuditLinks(ctx, pool, nil); err != nil {
		t.Fatalf("InsertAuditLinks with no links: %v", err)
	}
}

func TestInsertAuditLinksRefusesADuplicateSeqOrEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	insertAuditEvents(t, pool, 3)
	events, err := UnsealedAudit(ctx, pool, 10)
	if err != nil {
		t.Fatal(err)
	}
	now := nanosecondNow()
	first := AuditLink{Seq: 1, AuditID: events[0].ID, PrevHash: chainHash('0'), Hash: chainHash('a'), SealedAt: now}
	if err := InsertAuditLinks(ctx, pool, []AuditLink{first}); err != nil {
		t.Fatal(err)
	}
	sameSeq := AuditLink{Seq: 1, AuditID: events[1].ID, PrevHash: chainHash('0'), Hash: chainHash('c'), SealedAt: now}
	if err := InsertAuditLinks(ctx, pool, []AuditLink{sameSeq}); err == nil {
		t.Fatal("a second link at seq 1 was accepted")
	}
	sameEvent := AuditLink{Seq: 2, AuditID: events[0].ID, PrevHash: chainHash('a'), Hash: chainHash('c'), SealedAt: now}
	if err := InsertAuditLinks(ctx, pool, []AuditLink{sameEvent}); err == nil {
		t.Fatal("a second link for the same event was accepted")
	}
	if got := auditCount(t, pool, `SELECT count(*) FROM audit_chain`); got != 1 {
		t.Fatalf("links = %d, want 1", got)
	}
	// A failing batch leaves the queue alone, even for its valid rows.
	valid := AuditLink{Seq: 2, AuditID: events[1].ID, PrevHash: chainHash('a'), Hash: chainHash('b'), SealedAt: now}
	if err := InsertAuditLinks(ctx, pool, []AuditLink{valid, sameSeq}); err == nil {
		t.Fatal("a batch with a duplicate seq was accepted")
	}
	if got := auditCount(t, pool, `SELECT count(*) FROM audit_unsealed`); got != 2 {
		t.Fatalf("waiting = %d, want 2 (events 2 and 3)", got)
	}
}

func TestAuditChainIsAppendOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ownerURL, orchestratorURL, _ := testroles.New(t)
	owner, err := db.Open(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	insertAuditEvents(t, owner, 1)
	events, err := UnsealedAudit(ctx, owner, 1)
	if err != nil {
		t.Fatal(err)
	}
	orchestrator, err := db.Open(ctx, orchestratorURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(orchestrator.Close)
	link := AuditLink{Seq: 1, AuditID: events[0].ID, PrevHash: chainHash('0'), Hash: chainHash('a'), SealedAt: nanosecondNow()}
	if err := InsertAuditLinks(ctx, orchestrator, []AuditLink{link}); err != nil {
		t.Fatalf("the orchestrator role cannot seal: %v", err)
	}
	for _, statement := range []string{
		`UPDATE audit_chain SET hash = repeat('f', 64)`,
		`DELETE FROM audit_chain`,
		`TRUNCATE audit_chain`,
	} {
		if _, err := orchestrator.Exec(ctx, statement); err == nil {
			t.Errorf("%s succeeded for the orchestrator role", statement)
		}
	}
	if got := auditCount(t, owner, `SELECT count(*) FROM audit_chain WHERE hash = $1`, chainHash('a')); got != 1 {
		t.Fatalf("the link did not survive: %d", got)
	}
}

func TestTryLockAuditChainIsExclusive(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	first, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback(ctx) }()
	second, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Rollback(ctx) }()

	if got, err := TryLockAuditChain(ctx, first); err != nil || !got {
		t.Fatalf("first lock = %v, %v; want true", got, err)
	}
	if got, err := TryLockAuditChain(ctx, second); err != nil || got {
		t.Fatalf("second lock while held = %v, %v; want false", got, err)
	}
	if err := first.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := TryLockAuditChain(ctx, second); err != nil || !got {
		t.Fatalf("second lock after release = %v, %v; want true", got, err)
	}
}
