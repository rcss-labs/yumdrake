//go:build integration

package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

const testRequestID = "11111111-1111-4111-8111-111111111111"

func TestAssistantTokensAreNotListedOrManaged(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	owner, err := CreateLocalUser(ctx, pool, "assistant-hidden@example.com", "Owner", "local", "h")
	if err != nil {
		t.Fatalf("CreateLocalUser: %v", err)
	}
	tok, err := CreateAssistantToken(ctx, pool, owner.ID, testRequestID, []byte{51, 1}, time.Now().Add(5*time.Minute))
	if err != nil {
		t.Fatalf("CreateAssistantToken: %v", err)
	}
	if tok.Kind != "assistant" || tok.AssistantRequestID == nil || *tok.AssistantRequestID != testRequestID || tok.FullAccess || !tok.ReadOnly || tok.Name != "assistant" {
		t.Errorf("token = %+v", tok)
	}
	if len(tok.Grants) != 4 {
		t.Errorf("grants = %+v, want four", tok.Grants)
	}
	listed, err := ListTokens(ctx, pool, owner.ID)
	if err != nil || len(listed) != 0 {
		t.Errorf("ListTokens = %v, %v; want none", listed, err)
	}
	active, err := ListActiveTokensWithOwners(ctx, pool)
	if err != nil || len(active) != 0 {
		t.Errorf("ListActiveTokensWithOwners = %v, %v; want none", active, err)
	}
	if err := RevokeToken(ctx, pool, tok.ID, owner.ID, time.Now()); !errors.Is(err, ErrNotFound) {
		t.Errorf("RevokeToken = %v, want ErrNotFound", err)
	}
	if _, err := RevokeTokenByID(ctx, pool, tok.ID, time.Now()); !errors.Is(err, ErrNotFound) {
		t.Errorf("RevokeTokenByID = %v, want ErrNotFound", err)
	}
	if _, _, err := SetTokenPermissions(ctx, pool, tok.ID, owner.ID, TokenPermissions{FullAccess: true}); !errors.Is(err, ErrNotFound) {
		t.Errorf("SetTokenPermissions = %v, want ErrNotFound", err)
	}
	if _, err := TokenByHash(ctx, pool, []byte{51, 1}); err != nil {
		t.Errorf("TokenByHash must see every kind: %v", err)
	}
	// A personal token of the same owner is still listed.
	if _, err := CreateToken(ctx, pool, owner.ID, "mine", []byte{51, 2}, time.Time{}, TokenPermissions{ReadOnly: true}); err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	if listed, _ = ListTokens(ctx, pool, owner.ID); len(listed) != 1 {
		t.Errorf("ListTokens = %d tokens, want the personal one", len(listed))
	}
}

func TestRevokeAllTokensReachesAssistantTokens(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	owner, err := CreateLocalUser(ctx, pool, "assistant-all@example.com", "Owner", "local", "h")
	if err != nil {
		t.Fatalf("CreateLocalUser: %v", err)
	}
	if _, err := CreateAssistantToken(ctx, pool, owner.ID, testRequestID, []byte{52, 1}, time.Now().Add(time.Minute)); err != nil {
		t.Fatalf("CreateAssistantToken: %v", err)
	}
	n, err := RevokeAllTokens(ctx, pool, owner.ID, time.Now())
	if err != nil || n != 1 {
		t.Errorf("RevokeAllTokens = %d, %v; want 1", n, err)
	}
}

func TestPurgeAssistantTokens(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	owner, err := CreateLocalUser(ctx, pool, "assistant-purge@example.com", "Owner", "local", "h")
	if err != nil {
		t.Fatalf("CreateLocalUser: %v", err)
	}
	now := time.Now()
	old, err := CreateAssistantToken(ctx, pool, owner.ID, testRequestID, []byte{53, 1}, now.Add(-25*time.Hour))
	if err != nil {
		t.Fatalf("CreateAssistantToken: %v", err)
	}
	recent, err := CreateAssistantToken(ctx, pool, owner.ID, "22222222-2222-4222-8222-222222222222", []byte{53, 2}, now.Add(-23*time.Hour))
	if err != nil {
		t.Fatalf("CreateAssistantToken: %v", err)
	}
	personal, err := CreateToken(ctx, pool, owner.ID, "old", []byte{53, 3}, now.Add(-30*24*time.Hour), TokenPermissions{ReadOnly: true})
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	n, err := PurgeAssistantTokens(ctx, pool, now.Add(-24*time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("PurgeAssistantTokens = %d, %v; want 1", n, err)
	}
	if _, err := TokenByID(ctx, pool, old.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("expired 25h ago: %v, want deleted", err)
	}
	for name, id := range map[string]int64{"23h": recent.ID, "personal": personal.ID} {
		if _, err := TokenByID(ctx, pool, id); err != nil {
			t.Errorf("%s token must stay: %v", name, err)
		}
	}
}

func TestRevokeAssistantTokens(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	owner, err := CreateLocalUser(ctx, pool, "assistant-revoke@example.com", "Owner", "local", "h")
	if err != nil {
		t.Fatalf("CreateLocalUser: %v", err)
	}
	at := time.Now()
	a, _ := CreateAssistantToken(ctx, pool, owner.ID, testRequestID, []byte{54, 1}, at.Add(time.Minute))
	b, _ := CreateAssistantToken(ctx, pool, owner.ID, "22222222-2222-4222-8222-222222222222", []byte{54, 2}, at.Add(time.Minute))
	n, err := RevokeAssistantTokens(ctx, pool, testRequestID, at)
	if err != nil || n != 1 {
		t.Fatalf("RevokeAssistantTokens = %d, %v; want 1", n, err)
	}
	if got, _ := TokenByID(ctx, pool, a.ID); got.RevokedAt == nil {
		t.Error("the request's token is not revoked")
	}
	if got, _ := TokenByID(ctx, pool, b.ID); got.RevokedAt != nil {
		t.Error("another request's token was revoked")
	}
	if n, err := RevokeAssistantTokens(ctx, pool, testRequestID, at); err != nil || n != 0 {
		t.Errorf("second revoke = %d, %v; want 0", n, err)
	}
	if n, err := RevokeAssistantTokens(ctx, pool, "garbage", at); err != nil || n != 0 {
		t.Errorf("garbage id = %d, %v; want 0, nil", n, err)
	}
}
