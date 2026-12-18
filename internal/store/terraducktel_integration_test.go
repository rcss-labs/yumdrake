//go:build integration

package store

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"
)

func TestTerraDuckTelConnectionLifecycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	cipher := []byte{0x00, 0xfe, 'k', 'e', 'y'}

	created, err := CreateTerraDuckTelConnection(ctx, pool, TerraDuckTelConnection{
		Name: "prod", URL: "https://tdt.example.com", KeyHint: "abcd", AllowedLabels: []string{"prod"},
		PlanTimeout: 30 * time.Minute, ApprovalTimeout: 24 * time.Hour, ApplyTimeout: time.Hour,
	}, cipher)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.ID == 0 || created.Version != 1 || created.KeyHint != "abcd" || created.PlanTimeout != 30*time.Minute {
		t.Fatalf("created = %+v", created)
	}
	if _, err := CreateTerraDuckTelConnection(ctx, pool, TerraDuckTelConnection{
		Name: "prod", URL: "https://x", PlanTimeout: time.Minute, ApprovalTimeout: time.Minute, ApplyTimeout: time.Minute,
	}, cipher); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate name err = %v; want ErrDuplicate", err)
	}

	byName, gotCipher, err := TerraDuckTelConnectionByName(ctx, pool, "prod")
	if err != nil || byName.ID != created.ID || !bytes.Equal(gotCipher, cipher) {
		t.Fatalf("ByName = %+v, %v, %v", byName, gotCipher, err)
	}

	// An edit without a key keeps the stored key and bumps the version.
	edited := created
	edited.URL, edited.AllowedLabels, edited.ApplyTimeout = "https://tdt2.example.com", []string{}, 2*time.Hour
	updated, err := UpdateTerraDuckTelConnection(ctx, pool, edited, 1, SecretChange{})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if updated.Version != 2 || updated.URL != "https://tdt2.example.com" || updated.KeyHint != "abcd" ||
		updated.Name != "prod" || len(updated.AllowedLabels) != 0 || updated.ApplyTimeout != 2*time.Hour {
		t.Fatalf("updated = %+v", updated)
	}
	if !updated.UpdatedAt.After(created.UpdatedAt) {
		t.Fatalf("updated_at did not move: %v then %v", created.UpdatedAt, updated.UpdatedAt)
	}
	if _, kept, _ := TerraDuckTelConnectionByName(ctx, pool, "prod"); !bytes.Equal(kept, cipher) {
		t.Fatalf("key changed by an edit without a key: %v", kept)
	}

	// A new key replaces the ciphertext and the hint.
	edited.KeyHint = "wxyz"
	if _, err := UpdateTerraDuckTelConnection(ctx, pool, edited, 2, SecretChange{Set: true, Ciphertext: []byte("new")}); err != nil {
		t.Fatalf("Update with key: %v", err)
	}
	got, kept, _ := TerraDuckTelConnectionByName(ctx, pool, "prod")
	if string(kept) != "new" || got.KeyHint != "wxyz" || got.Version != 3 {
		t.Fatalf("after key change: %+v %q", got, kept)
	}

	if _, err := UpdateTerraDuckTelConnection(ctx, pool, edited, 1, SecretChange{}); !errors.Is(err, ErrStale) {
		t.Fatalf("stale update err = %v; want ErrStale", err)
	}
	missing := edited
	missing.ID = 999999
	if _, err := UpdateTerraDuckTelConnection(ctx, pool, missing, 1, SecretChange{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing update err = %v; want ErrNotFound", err)
	}

	list, err := ListTerraDuckTelConnections(ctx, pool)
	if err != nil || len(list) != 1 || list[0].Name != "prod" {
		t.Fatalf("List = %+v, %v", list, err)
	}

	if err := DeleteTerraDuckTelConnection(ctx, pool, created.ID, 1); !errors.Is(err, ErrStale) {
		t.Fatalf("stale delete err = %v; want ErrStale", err)
	}
	if err := DeleteTerraDuckTelConnection(ctx, pool, created.ID, 3); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := DeleteTerraDuckTelConnection(ctx, pool, created.ID, 3); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete err = %v; want ErrNotFound", err)
	}
	if list, _ := ListTerraDuckTelConnections(ctx, pool); len(list) != 0 {
		t.Fatalf("list after delete = %+v", list)
	}
}
