//go:build integration

package auth

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

const testAssistantRequestID = "33333333-3333-4333-8333-333333333333"

func newOwner(t *testing.T, db store.DBTX, email string, admin bool, grants ...store.Grant) store.User {
	t.Helper()
	ctx := context.Background()
	owner, err := store.CreateLocalUser(ctx, db, email, "Owner", "local", "hash")
	if err != nil {
		t.Fatalf("CreateLocalUser: %v", err)
	}
	group, err := store.CreateGroup(ctx, db, "group-"+email, admin)
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	if err := store.SetManualMembership(ctx, db, owner.ID, group.ID, true); err != nil {
		t.Fatalf("SetManualMembership: %v", err)
	}
	for _, g := range grants {
		g.GroupID = group.ID
		if _, err := store.CreateGrant(ctx, db, g); err != nil {
			t.Fatalf("CreateGrant: %v", err)
		}
	}
	return owner
}

func resolveAssistant(t *testing.T, db store.DBTX, userID int64, now time.Time) Principal {
	t.Helper()
	ctx := context.Background()
	plain, _, err := NewAssistantToken(ctx, db, userID, testAssistantRequestID, now)
	if err != nil {
		t.Fatalf("NewAssistantToken: %v", err)
	}
	tok, err := VerifyTokenRecord(ctx, db, plain, now)
	if err != nil {
		t.Fatalf("VerifyTokenRecord: %v", err)
	}
	p, err := ResolveToken(ctx, db, tok)
	if err != nil {
		t.Fatalf("ResolveToken: %v", err)
	}
	return p
}

func TestNewAssistantTokenShape(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	owner := newOwner(t, pool, "shape@example.com", true)
	now := time.Now()
	plain, tok, err := NewAssistantToken(ctx, pool, owner.ID, testAssistantRequestID, now)
	if err != nil {
		t.Fatalf("NewAssistantToken: %v", err)
	}
	if !strings.HasPrefix(plain, "ymd_") {
		t.Errorf("plaintext prefix: %q", plain[:4])
	}
	if tok.Name != "assistant" || tok.Kind != "assistant" || tok.FullAccess || !tok.ReadOnly {
		t.Errorf("token = %+v", tok)
	}
	if tok.AssistantRequestID == nil || *tok.AssistantRequestID != testAssistantRequestID {
		t.Errorf("AssistantRequestID = %v", tok.AssistantRequestID)
	}
	if tok.ExpiresAt == nil || !tok.ExpiresAt.Equal(now.Add(5*time.Minute).UTC().Truncate(time.Microsecond)) {
		t.Errorf("ExpiresAt = %v, want now+5m", tok.ExpiresAt)
	}
	got := map[string]bool{}
	for _, g := range tok.Grants {
		if g.Label != "" || g.Environment != "" || g.FolderID != 0 {
			t.Errorf("grant %+v is scoped", g)
		}
		got[g.Action] = true
	}
	if len(tok.Grants) != 4 || !got["view_logs"] || !got["view_inventory"] || !got["view_audit"] || !got["use_assistant"] {
		t.Errorf("grants = %+v", tok.Grants)
	}
}

func TestAssistantTokenResolvesAsAssistant(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	prod := Target{Label: "prod"}
	dev := Target{Label: "dev"}

	admin := resolveAssistant(t, pool, newOwner(t, pool, "admin@example.com", true).ID, time.Now())
	if admin.Via != ViaAssistant || admin.Admin || !admin.Token.ReadOnly || admin.AssistantRequestID != testAssistantRequestID {
		t.Errorf("admin principal = %+v", admin)
	}
	if !admin.Can(ViewLogs, prod) || admin.Can(ManageAccess, Target{}) || admin.Can(Run, prod) {
		t.Errorf("admin assistant principal reaches wrongly")
	}

	scoped := resolveAssistant(t, pool, newOwner(t, pool, "scoped@example.com", false,
		store.Grant{Action: "view_logs", Label: "dev"}).ID, time.Now())
	if !scoped.Can(ViewLogs, dev) || scoped.Can(ViewLogs, prod) {
		t.Errorf("scoped owner: dev=%v prod=%v", scoped.Can(ViewLogs, dev), scoped.Can(ViewLogs, prod))
	}

	without := resolveAssistant(t, pool, newOwner(t, pool, "without@example.com", false,
		store.Grant{Action: "view_logs"}).ID, time.Now())
	if without.Can(UseAssistant, dev) || without.Can(UseAssistant, Target{}) {
		t.Errorf("an owner without use_assistant must not pass")
	}
}

func TestGrantRemovedMidTurnStopsAtOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	owner := newOwner(t, pool, "midturn@example.com", false, store.Grant{Action: "view_logs"})
	now := time.Now()
	plain, _, err := NewAssistantToken(ctx, pool, owner.ID, testAssistantRequestID, now)
	if err != nil {
		t.Fatalf("NewAssistantToken: %v", err)
	}
	tok, err := VerifyTokenRecord(ctx, pool, plain, now)
	if err != nil {
		t.Fatalf("VerifyTokenRecord: %v", err)
	}
	dev := Target{Label: "dev"}
	p, err := ResolveToken(ctx, pool, tok)
	if err != nil || !p.Can(ViewLogs, dev) {
		t.Fatalf("before: err=%v can=%v", err, err == nil && p.Can(ViewLogs, dev))
	}
	grants, err := store.GrantsOfUser(ctx, pool, owner.ID)
	if err != nil {
		t.Fatalf("GrantsOfUser: %v", err)
	}
	for _, g := range grants {
		if err := store.DeleteGrant(ctx, pool, g.ID); err != nil {
			t.Fatalf("DeleteGrant: %v", err)
		}
	}
	if p, err = ResolveToken(ctx, pool, tok); err != nil || p.Can(ViewLogs, dev) {
		t.Errorf("after: err=%v, the grant still counts", err)
	}
}

func TestAssistantTokenEndsOnRevokeAndExpiry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	owner := newOwner(t, pool, "ends@example.com", true)
	now := time.Now()
	plain, _, err := NewAssistantToken(ctx, pool, owner.ID, testAssistantRequestID, now)
	if err != nil {
		t.Fatalf("NewAssistantToken: %v", err)
	}
	if _, err := VerifyTokenRecord(ctx, pool, plain, now.Add(5*time.Minute)); !errors.Is(err, ErrBadToken) {
		t.Errorf("at now+5m: %v, want ErrBadToken", err)
	}
	if _, err := VerifyTokenRecord(ctx, pool, plain, now.Add(time.Minute)); err != nil {
		t.Errorf("at now+1m: %v", err)
	}
	if n, err := store.RevokeAssistantTokens(ctx, pool, testAssistantRequestID, now); err != nil || n != 1 {
		t.Fatalf("RevokeAssistantTokens = %d, %v", n, err)
	}
	if _, err := VerifyTokenRecord(ctx, pool, plain, now.Add(time.Minute)); !errors.Is(err, ErrBadToken) {
		t.Errorf("after revoke: %v, want ErrBadToken", err)
	}
}

func TestMintWritesNoAuditEntry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	owner := newOwner(t, pool, "audit@example.com", true)
	if _, _, err := NewAssistantToken(ctx, pool, owner.ID, testAssistantRequestID, time.Now()); err != nil {
		t.Fatalf("NewAssistantToken: %v", err)
	}
	entries, err := store.ListAudit(ctx, pool, store.AuditFilter{Limit: 100})
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	for _, e := range entries {
		if e.Action == "token.create" {
			t.Errorf("minting wrote %+v", e)
		}
	}
}

func TestResolveRefusesAWidenedAssistantRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	owner := newOwner(t, pool, "widened@example.com", true)
	now := time.Now()
	for name, set := range map[string]string{"full access": "full_access = true", "not read-only": "read_only = false"} {
		_, tok, err := NewAssistantToken(ctx, pool, owner.ID, testAssistantRequestID, now)
		if err != nil {
			t.Fatalf("NewAssistantToken: %v", err)
		}
		if _, err := pool.Exec(ctx, "UPDATE api_tokens SET "+set+" WHERE id = $1", tok.ID); err != nil {
			t.Fatalf("widen: %v", err)
		}
		stored, err := store.TokenByID(ctx, pool, tok.ID)
		if err != nil {
			t.Fatalf("TokenByID: %v", err)
		}
		if _, err := ResolveToken(ctx, pool, stored); err == nil {
			t.Errorf("%s: ResolveToken accepted a widened assistant row", name)
		}
	}
}
