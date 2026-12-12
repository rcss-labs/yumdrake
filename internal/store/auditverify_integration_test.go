//go:build integration

package store

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// insertVerifyEvents appends n events one minute apart from start, all waiting
// to be sealed, and returns their ids lowest first.
func insertVerifyEvents(t *testing.T, db DBTX, start time.Time, n int) []int64 {
	t.Helper()
	ctx := context.Background()
	for i := 0; i < n; i++ {
		e := AuditEntry{At: start.Add(time.Duration(i) * time.Minute), Actor: "system", Action: "test.event", Detail: []byte(`{"n": 1}`)}
		if err := InsertAudit(ctx, db, e); err != nil {
			t.Fatalf("InsertAudit: %v", err)
		}
	}
	rows, err := db.Query(ctx, "SELECT id FROM audit_log ORDER BY id")
	if err != nil {
		t.Fatalf("read ids: %v", err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan id: %v", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read ids: %v", err)
	}
	return ids
}

// linkRaw chains audit event auditID at seq, as the sealer does, and takes the
// event off the queue. The hashes are not checked here.
func linkRaw(t *testing.T, db DBTX, seq, auditID int64, prevHash, hash string) {
	t.Helper()
	ctx := context.Background()
	if _, err := db.Exec(ctx, `INSERT INTO audit_chain (seq, audit_id, prev_hash, hash, sealed_at) VALUES ($1, $2, $3, $4, now())`,
		seq, auditID, prevHash, hash); err != nil {
		t.Fatalf("insert audit_chain: %v", err)
	}
	if _, err := db.Exec(ctx, `DELETE FROM audit_unsealed WHERE audit_id = $1`, auditID); err != nil {
		t.Fatalf("dequeue audit event: %v", err)
	}
}

// testHash is a well-formed hash for the link at seq.
func testHash(seq int64) string { return fmt.Sprintf("%064x", seq) }

func mustExecSQL(t *testing.T, db DBTX, sql string, args ...any) {
	t.Helper()
	if _, err := db.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func TestListAuditChainPagesInSeqOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	ids := insertVerifyEvents(t, pool, nanosecondNow(), 5)
	// Inserted highest seq first: the order must come from seq, not from insertion.
	for i := len(ids) - 1; i >= 0; i-- {
		linkRaw(t, pool, int64(i+1), ids[i], testHash(int64(i)), testHash(int64(i+1)))
	}

	first, err := ListAuditChain(ctx, pool, 0, 2)
	if err != nil {
		t.Fatalf("ListAuditChain: %v", err)
	}
	if len(first) != 2 || first[0].Link.Seq != 1 || first[1].Link.Seq != 2 {
		t.Fatalf("first page = %+v, want seq 1 and 2", first)
	}
	link := first[0].Link
	if link.AuditID != ids[0] || link.PrevHash != testHash(0) || link.Hash != testHash(1) {
		t.Errorf("link of seq 1 = %+v", link)
	}
	if first[0].Entry == nil || first[0].Entry.ID != ids[0] || string(first[0].Entry.Detail) == "" {
		t.Errorf("entry of seq 1 = %+v, want event %d with its detail", first[0].Entry, ids[0])
	}

	second, err := ListAuditChain(ctx, pool, 2, 10)
	if err != nil {
		t.Fatalf("ListAuditChain: %v", err)
	}
	if len(second) != 3 || second[0].Link.Seq != 3 || second[2].Link.Seq != 5 {
		t.Fatalf("after seq 2 = %+v, want seq 3 to 5", second)
	}
	rest, err := ListAuditChain(ctx, pool, 5, 10)
	if err != nil || len(rest) != 0 {
		t.Fatalf("after the head = %+v, %v; want none", rest, err)
	}
	none, err := ListAuditChain(ctx, pool, 0, 0)
	if err != nil || len(none) != 0 {
		t.Fatalf("limit 0 = %+v, %v; want none", none, err)
	}
}

func TestUnchainedAuditFindsEventsRemovedFromTheQueue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	ids := insertVerifyEvents(t, pool, nanosecondNow(), 3)
	if id, count, err := UnchainedAudit(ctx, pool); err != nil || id != 0 || count != 0 {
		t.Fatalf("UnchainedAudit with every event queued = %d, %d, %v; want 0, 0", id, count, err)
	}

	mustExecSQL(t, pool, `DELETE FROM audit_unsealed WHERE audit_id = $1`, ids[1])
	linkRaw(t, pool, 1, ids[0], testHash(0), testHash(1))
	id, count, err := UnchainedAudit(ctx, pool)
	if err != nil || id != ids[1] || count != 1 {
		t.Fatalf("UnchainedAudit = %d, %d, %v; want event %d once", id, count, err, ids[1])
	}
}

func TestUnsealedAuditStats(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	count, oldest, err := UnsealedAuditStats(ctx, pool)
	if err != nil || count != 0 || oldest != nil {
		t.Fatalf("UnsealedAuditStats on an empty queue = %d, %v, %v; want 0 and nil", count, oldest, err)
	}

	start := nanosecondNow()
	ids := insertVerifyEvents(t, pool, start, 3)
	count, oldest, err = UnsealedAuditStats(ctx, pool)
	if err != nil || count != 3 || oldest == nil || !oldest.Equal(dbTime(start)) {
		t.Fatalf("UnsealedAuditStats = %d, %v, %v; want 3 and the first event's time", count, oldest, err)
	}

	linkRaw(t, pool, 1, ids[0], testHash(0), testHash(1))
	count, oldest, err = UnsealedAuditStats(ctx, pool)
	if err != nil || count != 2 || oldest == nil || !oldest.Equal(dbTime(start.Add(time.Minute))) {
		t.Fatalf("UnsealedAuditStats after one seal = %d, %v, %v; want 2 and the second event's time", count, oldest, err)
	}
}
