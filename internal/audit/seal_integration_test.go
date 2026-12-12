//go:build integration

package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// sealedRow is an audit_chain row with the event it chains, read back the way
// the sealer reads it.
type sealedRow struct {
	Seq            int64
	PrevHash, Hash string
	Event          store.AuditEntry
}

func writeEvent(t testing.TB, db store.DBTX, action string, detail string) {
	t.Helper()
	e := store.AuditEntry{At: time.Now(), Actor: "a@x", Action: action, TargetType: "run", TargetID: "1"}
	if detail != "" {
		e.Detail = json.RawMessage(detail)
	}
	if err := store.InsertAudit(context.Background(), db, e); err != nil {
		t.Errorf("InsertAudit: %v", err)
	}
}

func readChain(t testing.TB, pool *pgxpool.Pool) []sealedRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT c.seq, c.prev_hash, c.hash,
a.id, a.at, a.actor_id, a.actor, a.action, a.target_type, a.target_id, a.detail::text
FROM audit_chain c JOIN audit_log a ON a.id = c.audit_id ORDER BY c.seq`)
	if err != nil {
		t.Fatalf("read chain: %v", err)
	}
	defer rows.Close()
	var out []sealedRow
	for rows.Next() {
		var r sealedRow
		var detail *string
		if err := rows.Scan(&r.Seq, &r.PrevHash, &r.Hash, &r.Event.ID, &r.Event.At, &r.Event.ActorID, &r.Event.Actor,
			&r.Event.Action, &r.Event.TargetType, &r.Event.TargetID, &detail); err != nil {
			t.Fatalf("scan chain: %v", err)
		}
		if detail != nil {
			r.Event.Detail = json.RawMessage(*detail)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// checkChain asserts seqs are exactly 1..len(rows) and every link points at
// the hash before it and carries the hash of its re-read event.
func checkChain(t testing.TB, rows []sealedRow) {
	t.Helper()
	prev := GenesisHash
	for i, r := range rows {
		if r.Seq != int64(i+1) {
			t.Fatalf("link %d has seq %d", i, r.Seq)
		}
		if r.PrevHash != prev {
			t.Fatalf("seq %d prev_hash = %s, want %s", r.Seq, r.PrevHash, prev)
		}
		want, err := NewChainedEvent(r.Seq, r.PrevHash, r.Event)
		if err != nil {
			t.Fatalf("NewChainedEvent seq %d: %v", r.Seq, err)
		}
		if r.Hash != want.Hash {
			t.Fatalf("seq %d hash = %s, want %s", r.Seq, r.Hash, want.Hash)
		}
		prev = r.Hash
	}
}

func waiting(t testing.TB, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM audit_unsealed`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSealChainsWaitingEventsInIDOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	writeEvent(t, pool, "run.create", "")
	writeEvent(t, pool, "run.cancel", `{"b":1,"a":"<x>"}`)
	writeEvent(t, pool, "run.done", `{"n":1.50}`)

	n, err := Seal(ctx, pool, nil, time.Now(), 100)
	if err != nil || n != 3 {
		t.Fatalf("Seal = %d, %v; want 3", n, err)
	}
	rows := readChain(t, pool)
	if len(rows) != 3 {
		t.Fatalf("links = %d, want 3", len(rows))
	}
	checkChain(t, rows)
	for i := 1; i < len(rows); i++ {
		if rows[i].Event.ID <= rows[i-1].Event.ID {
			t.Fatalf("seq %d is event %d, after event %d", rows[i].Seq, rows[i].Event.ID, rows[i-1].Event.ID)
		}
	}
	if rows[0].PrevHash != GenesisHash {
		t.Fatalf("seq 1 prev = %s, want genesis", rows[0].PrevHash)
	}
	if got := waiting(t, pool); got != 0 {
		t.Fatalf("%d events still waiting", got)
	}
}

func TestSealContinuesAnExistingChain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	writeEvent(t, pool, "a.one", "")
	writeEvent(t, pool, "a.two", "")
	if n, err := Seal(ctx, pool, nil, time.Now(), 100); err != nil || n != 2 {
		t.Fatalf("first Seal = %d, %v", n, err)
	}
	writeEvent(t, pool, "a.three", "")
	if n, err := Seal(ctx, pool, nil, time.Now(), 100); err != nil || n != 1 {
		t.Fatalf("second Seal = %d, %v", n, err)
	}
	rows := readChain(t, pool)
	if len(rows) != 3 || rows[2].Seq != 3 || rows[2].PrevHash != rows[1].Hash {
		t.Fatalf("chain = %+v; want seq 3 after the hash of seq 2", rows)
	}
	checkChain(t, rows)
}

func TestSealRespectsLimit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	for i := 0; i < 5; i++ {
		writeEvent(t, pool, "a.event", "")
	}
	if n, err := Seal(ctx, pool, nil, time.Now(), 2); err != nil || n != 2 {
		t.Fatalf("Seal limit 2 = %d, %v", n, err)
	}
	if got := waiting(t, pool); got != 3 {
		t.Fatalf("waiting = %d, want 3", got)
	}
	if n, err := Seal(ctx, pool, nil, time.Now(), 10); err != nil || n != 3 {
		t.Fatalf("Seal rest = %d, %v", n, err)
	}
	checkChain(t, readChain(t, pool))
}

func TestSealWithNothingWaitingReturnsZero(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	if _, err := pool.Exec(context.Background(), `DELETE FROM audit_unsealed`); err != nil {
		t.Fatal(err)
	}
	n, err := Seal(context.Background(), pool, []string{"s3"}, time.Now(), 10)
	if err != nil || n != 0 {
		t.Fatalf("Seal = %d, %v; want 0, nil", n, err)
	}
}

func TestSealEnqueuesOneDeliveryPerTarget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	writeEvent(t, pool, "a.one", `{"k":"v"}`)
	writeEvent(t, pool, "a.two", "")
	if n, err := Seal(ctx, pool, []string{"s3", "webhook"}, time.Now(), 10); err != nil || n != 2 {
		t.Fatalf("Seal = %d, %v", n, err)
	}
	chain := readChain(t, pool)
	rows, err := pool.Query(ctx, `SELECT kind, run_id IS NULL, state, payload FROM notifications WHERE kind LIKE 'audit:%' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	perKind := map[string]int{}
	total := 0
	for rows.Next() {
		var kind, state string
		var noRun bool
		var payload []byte
		if err := rows.Scan(&kind, &noRun, &state, &payload); err != nil {
			t.Fatal(err)
		}
		total++
		perKind[kind]++
		if !noRun || state != "pending" {
			t.Errorf("%s row: run_id null = %v, state = %s", kind, noRun, state)
		}
		var ev ChainedEvent
		if err := json.Unmarshal(payload, &ev); err != nil {
			t.Fatalf("payload of %s: %v", kind, err)
		}
		if ev.Seq < 1 || int(ev.Seq) > len(chain) || ev.Hash != chain[ev.Seq-1].Hash || ev.PrevHash != chain[ev.Seq-1].PrevHash {
			t.Errorf("payload of %s = %+v does not match the stored chain", kind, ev)
		}
		if again, err := ev.ComputeHash(); err != nil || again != ev.Hash {
			t.Errorf("payload seq %d hash does not recompute: %v", ev.Seq, err)
		}
	}
	if total != 4 || perKind["audit:s3"] != 2 || perKind["audit:webhook"] != 2 {
		t.Fatalf("outbox = %d rows %v; want 2 per target", total, perKind)
	}

	// No targets, no rows.
	writeEvent(t, pool, "a.three", "")
	if n, err := Seal(ctx, pool, nil, time.Now(), 10); err != nil || n != 1 {
		t.Fatalf("Seal without targets = %d, %v", n, err)
	}
	var after int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM notifications WHERE kind LIKE 'audit:%'`).Scan(&after); err != nil || after != 4 {
		t.Fatalf("outbox rows = %d, %v; want still 4", after, err)
	}
}

func TestSealReturnsZeroWhileAnotherSealerHoldsTheLock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	writeEvent(t, pool, "a.one", "")
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if ok, err := store.TryLockAuditChain(ctx, holder); err != nil || !ok {
		t.Fatalf("holder lock = %v, %v", ok, err)
	}
	if n, err := Seal(ctx, pool, []string{"s3"}, time.Now(), 10); err != nil || n != 0 {
		t.Fatalf("Seal while locked = %d, %v; want 0, nil", n, err)
	}
	if got := waiting(t, pool); got != 1 {
		t.Fatalf("waiting = %d, want 1", got)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := Seal(ctx, pool, nil, time.Now(), 10); err != nil || n != 1 {
		t.Fatalf("Seal after release = %d, %v; want 1", n, err)
	}
}

func TestSealReleasesTheLockWhenItCommits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	writeEvent(t, pool, "a.one", "")
	c1, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c1.Release()
	c2, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Release()
	if n, err := Seal(ctx, c1.Conn(), nil, time.Now(), 10); err != nil || n != 1 {
		t.Fatalf("Seal = %d, %v; want 1", n, err)
	}
	tx, err := c2.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// A session-level lock would still be held by c1 here.
	if ok, err := store.TryLockAuditChain(ctx, tx); err != nil || !ok {
		t.Fatalf("lock after Seal committed = %v, %v; want true: the seal lock must end with its transaction", ok, err)
	}
}

func TestSealUnderConcurrentWriters(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	const writers, perWriter = 8, 25
	var committed atomic.Int64
	var writersDone atomic.Bool

	var writing sync.WaitGroup
	for w := 0; w < writers; w++ {
		writing.Add(1)
		go func() {
			defer writing.Done()
			for i := 0; i < perWriter; i++ {
				tx, err := pool.Begin(ctx)
				if err != nil {
					t.Errorf("Begin: %v", err)
					return
				}
				events := 1 + rand.IntN(2)
				for e := 0; e < events; e++ {
					writeEvent(t, tx, fmt.Sprintf("w%d.event", w), `{"i":`+fmt.Sprint(i)+`,"s":"<&>"}`)
					time.Sleep(time.Duration(rand.IntN(3000)) * time.Microsecond)
				}
				if i%5 == 4 {
					if err := tx.Rollback(ctx); err != nil {
						t.Errorf("Rollback: %v", err)
					}
					continue
				}
				if err := tx.Commit(ctx); err != nil {
					t.Errorf("Commit: %v", err)
					return
				}
				committed.Add(int64(events))
			}
		}()
	}

	var sealing sync.WaitGroup
	for s := 0; s < 3; s++ {
		sealing.Add(1)
		go func() {
			defer sealing.Done()
			for {
				done := writersDone.Load()
				n, err := Seal(ctx, pool, []string{"s3"}, time.Now(), 7)
				if err != nil {
					t.Errorf("Seal: %v", err)
					return
				}
				if n == 0 {
					if done && waiting(t, pool) == 0 {
						return
					}
					time.Sleep(time.Millisecond)
				}
			}
		}()
	}
	writing.Wait()
	writersDone.Store(true)
	sealing.Wait()
	if t.Failed() {
		return
	}

	want := int(committed.Load())
	var inLog int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit_log`).Scan(&inLog); err != nil || inLog != want {
		t.Fatalf("audit_log has %d events, %d were committed (%v)", inLog, want, err)
	}
	rows := readChain(t, pool)
	if len(rows) != want {
		t.Fatalf("chain has %d links, want %d (every committed event once, no rolled-back one)", len(rows), want)
	}
	checkChain(t, rows)
	var unchained int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit_log a WHERE NOT EXISTS (SELECT 1 FROM audit_chain c WHERE c.audit_id = a.id)`).Scan(&unchained); err != nil || unchained != 0 {
		t.Fatalf("%d committed events have no link (%v)", unchained, err)
	}
	var queued int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM notifications WHERE kind = 'audit:s3'`).Scan(&queued); err != nil || queued != want {
		t.Fatalf("outbox rows = %d, want %d (%v)", queued, want, err)
	}
}

func TestSealLeavesNothingOnFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	writeEvent(t, pool, "a.one", "")
	writeEvent(t, pool, "a.two", "")
	writeEvent(t, pool, "a.three", "")
	events, err := store.UnsealedAudit(ctx, pool, 10)
	if err != nil || len(events) != 3 {
		t.Fatalf("UnsealedAudit = %d, %v", len(events), err)
	}
	// The second event is already chained (as the table owner, leaving it in
	// the queue), so sealing the batch fails after the first link is built.
	zero := "0000000000000000000000000000000000000000000000000000000000000000"
	if _, err := pool.Exec(ctx, `INSERT INTO audit_chain (seq, audit_id, prev_hash, hash, sealed_at) VALUES (1, $1, $2, $2, now())`, events[1].ID, zero); err != nil {
		t.Fatal(err)
	}
	if n, err := Seal(ctx, pool, []string{"s3"}, time.Now(), 10); err == nil || n != 0 {
		t.Fatalf("Seal = %d, %v; want 0 and an error", n, err)
	} else if got := err.Error(); len(got) < 10 || got[:10] != "audit seal" {
		t.Fatalf("error %q is not wrapped as \"audit seal: ...\"", got)
	}
	var links, outbox int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit_chain`).Scan(&links); err != nil || links != 1 {
		t.Fatalf("links = %d, want only the pre-existing one (%v)", links, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM notifications WHERE kind LIKE 'audit:%'`).Scan(&outbox); err != nil || outbox != 0 {
		t.Fatalf("outbox rows = %d, want 0 (%v)", outbox, err)
	}
	if got := waiting(t, pool); got != 3 {
		t.Fatalf("waiting = %d, want 3", got)
	}
}
