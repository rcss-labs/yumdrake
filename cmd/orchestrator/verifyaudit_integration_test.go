//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/store"
)

func runVerifyAudit(t *testing.T, env map[string]string, args ...string) adminRun {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), append([]string{"yumdrake-orchestrator", "verify-audit"}, args...), envFrom(env), nil, &stdout, &stderr)
	return adminRun{code, stdout.String(), stderr.String()}
}

// chainAuditEvents writes n events and chains them from seq 1, as the sealer
// does. It returns the hash of the last link and the event ids, lowest first.
func chainAuditEvents(t *testing.T, pool store.DBTX, n int) (string, []int64) {
	t.Helper()
	ctx := context.Background()
	for i := 0; i < n; i++ {
		e := store.AuditEntry{At: time.Now().UTC(), Actor: "system", Action: "test.event", Detail: json.RawMessage(fmt.Sprintf(`{"n": %d}`, i))}
		if err := store.InsertAudit(ctx, pool, e); err != nil {
			t.Fatalf("InsertAudit: %v", err)
		}
	}
	list, err := store.ListAudit(ctx, pool, store.AuditFilter{Limit: 100})
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	prev := audit.GenesisHash
	var ids []int64
	for i := len(list) - 1; i >= 0; i-- {
		e := list[i]
		seq := int64(len(ids) + 1)
		chained, err := audit.NewChainedEvent(seq, prev, e)
		if err != nil {
			t.Fatalf("NewChainedEvent: %v", err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO audit_chain (seq, audit_id, prev_hash, hash, sealed_at) VALUES ($1, $2, $3, $4, now())`,
			seq, e.ID, prev, chained.Hash); err != nil {
			t.Fatalf("insert audit_chain: %v", err)
		}
		if _, err := pool.Exec(ctx, `DELETE FROM audit_unsealed WHERE audit_id = $1`, e.ID); err != nil {
			t.Fatalf("dequeue: %v", err)
		}
		prev = chained.Hash
		ids = append(ids, e.ID)
	}
	return prev, ids
}

func TestVerifyAuditIntact(t *testing.T) {
	env, dbURL := adminEnv(t)
	pool := openPool(t, dbURL)
	head, _ := chainAuditEvents(t, pool, 3)

	got := runVerifyAudit(t, env)
	want := fmt.Sprintf("audit chain intact: 3 events, head seq 3 %s\n", head)
	if got.code != 0 || got.stdout != want || got.stderr != "" {
		t.Fatalf("verify-audit = %d, stdout %q, stderr %q; want 0 and %q", got.code, got.stdout, got.stderr, want)
	}
}

func TestVerifyAuditBroken(t *testing.T) {
	env, dbURL := adminEnv(t)
	pool := openPool(t, dbURL)
	_, ids := chainAuditEvents(t, pool, 3)
	ctx := context.Background()
	// Tamper with the second event as the owner, with the user triggers off.
	for _, sql := range []string{`ALTER TABLE audit_log DISABLE TRIGGER USER`,
		`UPDATE audit_log SET detail = '{"n": 999}'::jsonb WHERE id = $1`, `ALTER TABLE audit_log ENABLE TRIGGER USER`} {
		args := []any{}
		if strings.Contains(sql, "$1") {
			args = append(args, ids[1])
		}
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}

	got := runVerifyAudit(t, env)
	if got.code != 3 || got.stderr != "" || !strings.HasPrefix(got.stdout, "audit chain BROKEN: seq 2:") ||
		!strings.Contains(got.stdout, "checked 1 events before the break\n") {
		t.Fatalf("verify-audit = %d, stdout %q, stderr %q; want 3, a break at seq 2 and 1 event checked", got.code, got.stdout, got.stderr)
	}
}

func TestVerifyAuditRejectsArguments(t *testing.T) {
	env, _ := adminEnv(t)
	got := runVerifyAudit(t, env, "extra")
	if got.code != 2 || got.stdout != "" || !strings.HasPrefix(got.stderr, "verify-audit: no arguments are accepted\n\nusage: yumdrake-orchestrator verify-audit") {
		t.Errorf("stray argument: exit %d, stdout %q, stderr %q; want 2 and the usage text", got.code, got.stdout, got.stderr)
	}
	if got := runVerifyAudit(t, env, "--strict"); got.code != 2 || got.stdout != "" || !strings.Contains(got.stderr, "usage") {
		t.Errorf("unknown flag: exit %d, stdout %q, stderr %q; want 2 and usage text", got.code, got.stdout, got.stderr)
	}
}
