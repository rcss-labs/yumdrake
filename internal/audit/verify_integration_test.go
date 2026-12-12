//go:build integration

package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// appendVerifyEvents writes n events one minute apart from start, all waiting
// to be sealed, and returns just those, read back, lowest id first.
func appendVerifyEvents(t *testing.T, pool *pgxpool.Pool, start time.Time, n int) []store.AuditEntry {
	t.Helper()
	ctx := context.Background()
	before := len(entries(t, pool))
	for i := 0; i < n; i++ {
		e := store.AuditEntry{
			At: start.Add(time.Duration(i) * time.Minute), Actor: "system", Action: "test.event",
			TargetType: "test", TargetID: strconv.Itoa(i), Detail: json.RawMessage(fmt.Sprintf(`{"n": %d}`, i)),
		}
		if err := store.InsertAudit(ctx, pool, e); err != nil {
			t.Fatalf("InsertAudit: %v", err)
		}
	}
	// entries lists newest first, so the new events are its first ones.
	list := entries(t, pool)
	added := len(list) - before
	out := make([]store.AuditEntry, 0, added)
	for i := added - 1; i >= 0; i-- {
		out = append(out, list[i])
	}
	return out
}

// sealVerifyLink chains e at seq after prevHash, as the sealer does (the link
// row and the queue removal), and returns the hash the link carries.
func sealVerifyLink(t *testing.T, pool *pgxpool.Pool, seq int64, prevHash string, e store.AuditEntry) string {
	t.Helper()
	ctx := context.Background()
	chained, err := NewChainedEvent(seq, prevHash, e)
	if err != nil {
		t.Fatalf("NewChainedEvent: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO audit_chain (seq, audit_id, prev_hash, hash, sealed_at) VALUES ($1, $2, $3, $4, now())`,
		seq, e.ID, prevHash, chained.Hash); err != nil {
		t.Fatalf("insert audit_chain: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM audit_unsealed WHERE audit_id = $1`, e.ID); err != nil {
		t.Fatalf("dequeue: %v", err)
	}
	return chained.Hash
}

// sealVerifyChain chains events from seq 1 and returns the hash of the last link.
func sealVerifyChain(t *testing.T, pool *pgxpool.Pool, events []store.AuditEntry) string {
	t.Helper()
	prev := GenesisHash
	for i, e := range events {
		prev = sealVerifyLink(t, pool, int64(i+1), prev, e)
	}
	return prev
}

// tamperAuditLog runs one statement as the owner, with the audit_log user triggers off.
func tamperAuditLog(t *testing.T, pool *pgxpool.Pool, statement string, args ...any) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `ALTER TABLE audit_log DISABLE TRIGGER USER`); err != nil {
		t.Fatalf("disable triggers: %v", err)
	}
	if _, err := pool.Exec(ctx, statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	if _, err := pool.Exec(ctx, `ALTER TABLE audit_log ENABLE TRIGGER USER`); err != nil {
		t.Fatalf("enable triggers: %v", err)
	}
}

func verifyChain(t *testing.T, pool *pgxpool.Pool, pageSize int) Report {
	t.Helper()
	report, err := Verify(context.Background(), pool, pageSize)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	return report
}

func TestVerifyEmptyChain(t *testing.T) {
	t.Parallel()
	report := verifyChain(t, newPool(t), 1000)
	if report.Break != nil || report.Checked != 0 || report.HeadSeq != 0 || report.HeadHash != "" ||
		report.Unsealed != 0 || report.OldestUnsealed != nil {
		t.Fatalf("report of an empty chain = %+v", report)
	}
}

func TestVerifyIntactChainAcrossPages(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	events := appendVerifyEvents(t, pool, time.Now().UTC(), 7)
	head := sealVerifyChain(t, pool, events)

	report := verifyChain(t, pool, 3)
	if report.Break != nil {
		t.Fatalf("Break = %+v, want none", report.Break)
	}
	if report.Checked != 7 || report.HeadSeq != 7 || report.HeadHash != head || report.Unsealed != 0 || report.OldestUnsealed != nil {
		t.Fatalf("report = %+v, want 7 links, head seq 7 %s and nothing waiting", report, head)
	}
}

func TestVerifyReportsUnsealedEvents(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	start := time.Now().UTC()
	events := appendVerifyEvents(t, pool, start, 3)
	sealVerifyChain(t, pool, events)
	waiting := appendVerifyEvents(t, pool, start.Add(time.Hour), 2)

	report := verifyChain(t, pool, 1000)
	if report.Break != nil {
		t.Fatalf("Break = %+v, want none: events waiting to be sealed are not a break", report.Break)
	}
	if report.Checked != 3 || report.Unsealed != 2 || report.OldestUnsealed == nil || !report.OldestUnsealed.Equal(waiting[0].At) {
		t.Fatalf("report = %+v, want 3 links and 2 waiting since %v", report, waiting[0].At)
	}
}

func TestVerifyFindsAChangedEvent(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	events := appendVerifyEvents(t, pool, time.Now().UTC(), 7)
	sealVerifyChain(t, pool, events)
	tamperAuditLog(t, pool, `UPDATE audit_log SET detail = '{"n": 999}'::jsonb WHERE id = $1`, events[3].ID)

	report := verifyChain(t, pool, 3)
	if report.Break == nil || report.Break.Problem != ProblemHash || report.Break.Seq != 4 || report.Break.AuditID != events[3].ID {
		t.Fatalf("Break = %+v, want a hash break at seq 4 (event %d)", report.Break, events[3].ID)
	}
	if report.Checked != 3 {
		t.Errorf("Checked = %d, want the 3 links before the break", report.Checked)
	}
}

func TestVerifyFindsARemovedLink(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	events := appendVerifyEvents(t, pool, time.Now().UTC(), 5)
	sealVerifyChain(t, pool, events)
	for _, sql := range []string{`ALTER TABLE audit_chain DISABLE TRIGGER USER`,
		`DELETE FROM audit_chain WHERE seq = 3`, `ALTER TABLE audit_chain ENABLE TRIGGER USER`} {
		if _, err := pool.Exec(context.Background(), sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}

	report := verifyChain(t, pool, 2)
	if report.Break == nil || report.Break.Problem != ProblemGap || report.Break.Seq != 3 {
		t.Fatalf("Break = %+v, want a gap at seq 3", report.Break)
	}
	if report.Checked != 2 || report.HeadSeq != 2 {
		t.Errorf("report = %+v, want 2 links before the gap", report)
	}
}

func TestVerifyFindsAForgedPrevHash(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	events := appendVerifyEvents(t, pool, time.Now().UTC(), 3)
	prev := sealVerifyChain(t, pool, events[:2])
	// Seq 3 is well formed for its own content, but does not follow seq 2.
	forged := strings.Repeat("b", 64)
	if forged == prev {
		t.Fatal("test setup: the forged hash must differ from the real one")
	}
	sealVerifyLink(t, pool, 3, forged, events[2])

	report := verifyChain(t, pool, 1000)
	if report.Break == nil || report.Break.Problem != ProblemPrevHash || report.Break.Seq != 3 || report.Break.AuditID != events[2].ID {
		t.Fatalf("Break = %+v, want a prev_hash break at seq 3 (event %d)", report.Break, events[2].ID)
	}
	if report.Checked != 2 {
		t.Errorf("Checked = %d, want 2", report.Checked)
	}
}

func TestVerifyFindsUnchainedEvents(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	events := appendVerifyEvents(t, pool, time.Now().UTC(), 3)
	sealVerifyChain(t, pool, events)
	lost := appendVerifyEvents(t, pool, time.Now().UTC().Add(time.Hour), 1)
	if _, err := pool.Exec(context.Background(), `DELETE FROM audit_unsealed WHERE audit_id = $1`, lost[0].ID); err != nil {
		t.Fatalf("dequeue: %v", err)
	}

	report := verifyChain(t, pool, 1000)
	if report.Break == nil || report.Break.Problem != ProblemUnchained || report.Break.Seq != 0 || report.Break.AuditID != lost[0].ID {
		t.Fatalf("Break = %+v, want an unchained break naming event %d", report.Break, lost[0].ID)
	}
	if report.Checked != 3 {
		t.Errorf("Checked = %d, want the 3 chained links", report.Checked)
	}
}

// Deleting a chained event needs DDL (the link's foreign key protects it), so
// the test drops the key on its own database to play an attacker who can.
func TestVerifyFindsAMissingEvent(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	events := appendVerifyEvents(t, pool, time.Now().UTC(), 4)
	sealVerifyChain(t, pool, events)
	for _, sql := range []string{`ALTER TABLE audit_chain DROP CONSTRAINT audit_chain_audit_id_fkey`,
		`ALTER TABLE audit_unsealed DROP CONSTRAINT audit_unsealed_audit_id_fkey`} {
		if _, err := pool.Exec(context.Background(), sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	tamperAuditLog(t, pool, `DELETE FROM audit_log WHERE id = $1`, events[2].ID)

	report := verifyChain(t, pool, 2)
	if report.Break == nil || report.Break.Problem != ProblemEventMissing || report.Break.Seq != 3 || report.Break.AuditID != events[2].ID {
		t.Fatalf("Break = %+v, want the event of seq 3 (id %d) missing", report.Break, events[2].ID)
	}
	if report.Checked != 2 {
		t.Errorf("Checked = %d, want 2", report.Checked)
	}
}
