//go:build integration

package store

import (
	"bytes"
	"context"
	"errors"
	"testing"
)

const snykTestOrgID = "0b6a4f2e-1c3d-4e5f-8a9b-0c1d2e3f4a5b"

func TestSnykConnectionCreateGetUpdateDelete(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	cipher := []byte{0x00, 0xfe, 'k', 'e', 'y'}

	if _, err := GetSnykConnection(ctx, pool); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get before create err = %v; want ErrNotFound", err)
	}

	created, err := SaveSnykConnection(ctx, pool, SnykConnection{Region: "eu", OrgID: snykTestOrgID, TokenHint: "abcd"}, 0,
		SecretChange{Set: true, Ciphertext: cipher})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.Version != 1 || created.Region != "eu" || created.OrgID != snykTestOrgID || created.TokenHint != "abcd" {
		t.Fatalf("created = %+v", created)
	}

	got, gotToken, err := GetSnykConnectionWithToken(ctx, pool)
	if err != nil || got.Version != 1 || got.TokenHint != "abcd" || !bytes.Equal(gotToken, cipher) {
		t.Fatalf("GetWithToken = %+v, %v, %v", got, gotToken, err)
	}

	// An edit without a token keeps the stored token and bumps the version.
	updated, err := SaveSnykConnection(ctx, pool, SnykConnection{Region: "us", OrgID: snykTestOrgID}, 1, SecretChange{})
	if err != nil {
		t.Fatalf("Update without token: %v", err)
	}
	if updated.Version != 2 || updated.Region != "us" || updated.TokenHint != "abcd" {
		t.Fatalf("updated = %+v", updated)
	}
	if !updated.UpdatedAt.After(created.UpdatedAt) {
		t.Fatalf("updated_at did not move: %v then %v", created.UpdatedAt, updated.UpdatedAt)
	}
	if _, kept, _ := GetSnykConnectionWithToken(ctx, pool); !bytes.Equal(kept, cipher) {
		t.Fatalf("token changed by an edit without a token: %v", kept)
	}

	// A new token replaces the ciphertext and the hint.
	replaced, err := SaveSnykConnection(ctx, pool, updated, 2, SecretChange{Set: true, Ciphertext: []byte("new")})
	if err != nil {
		t.Fatalf("Update with token: %v", err)
	}
	if replaced.Version != 3 {
		t.Fatalf("replaced version = %d; want 3", replaced.Version)
	}
	reread, kept, _ := GetSnykConnectionWithToken(ctx, pool)
	if string(kept) != "new" || reread.TokenHint != "abcd" || reread.Version != 3 {
		t.Fatalf("after token change: %+v %q", reread, kept)
	}

	if err := DeleteSnykConnection(ctx, pool, 1); !errors.Is(err, ErrStale) {
		t.Fatalf("stale delete err = %v; want ErrStale", err)
	}
	if err := DeleteSnykConnection(ctx, pool, 3); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := GetSnykConnection(ctx, pool); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get after delete err = %v; want ErrNotFound", err)
	}
	if err := DeleteSnykConnection(ctx, pool, 3); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete err = %v; want ErrNotFound", err)
	}
}

func TestSnykConnectionStale(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)

	if _, err := SaveSnykConnection(ctx, pool, SnykConnection{Region: "us", OrgID: snykTestOrgID}, 1, SecretChange{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update with no row err = %v; want ErrNotFound", err)
	}

	first, err := SaveSnykConnection(ctx, pool, SnykConnection{Region: "us", OrgID: snykTestOrgID, TokenHint: "abcd"}, 0,
		SecretChange{Set: true, Ciphertext: []byte("one")})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := SaveSnykConnection(ctx, pool, first, 7, SecretChange{}); !errors.Is(err, ErrStale) {
		t.Fatalf("wrong version err = %v; want ErrStale", err)
	}
	if _, err := SaveSnykConnection(ctx, pool, first, 1, SecretChange{Set: true, Ciphertext: []byte("two")}); err != nil {
		t.Fatalf("Update with the current version: %v", err)
	}
	if _, err := SaveSnykConnection(ctx, pool, first, 1, SecretChange{Set: true, Ciphertext: []byte("three")}); !errors.Is(err, ErrStale) {
		t.Fatalf("update with the old version err = %v; want ErrStale", err)
	}
	if _, kept, _ := GetSnykConnectionWithToken(ctx, pool); string(kept) != "two" {
		t.Fatalf("a stale update changed the token: %q", kept)
	}
}

func TestSnykConnectionCreateNeedsToken(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)

	if _, err := SaveSnykConnection(ctx, pool, SnykConnection{Region: "us", OrgID: snykTestOrgID}, 0, SecretChange{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("create without token err = %v; want ErrInvalid", err)
	}
	if _, err := SaveSnykConnection(ctx, pool, SnykConnection{Region: "mars", OrgID: snykTestOrgID}, 0,
		SecretChange{Set: true, Ciphertext: []byte("x")}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("create with unknown region err = %v; want ErrInvalid", err)
	}
	if _, err := GetSnykConnection(ctx, pool); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rejected create left a row: err = %v", err)
	}
}

func TestSnykConnectionOnlyOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)

	if _, err := SaveSnykConnection(ctx, pool, SnykConnection{Region: "us", OrgID: snykTestOrgID}, 0,
		SecretChange{Set: true, Ciphertext: []byte("x")}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := SaveSnykConnection(ctx, pool, SnykConnection{Region: "eu", OrgID: snykTestOrgID}, 0,
		SecretChange{Set: true, Ciphertext: []byte("y")}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("second create err = %v; want ErrDuplicate", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO snyk_connection (id, region, org_id, token_ciphertext)
		VALUES (false, 'us', $1, $2)`, snykTestOrgID, []byte("z")); err == nil {
		t.Fatalf("a row with id = false was accepted")
	}
}
