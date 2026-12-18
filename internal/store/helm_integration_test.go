//go:build integration

package store

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"testing"
)

func TestHelmSettingsDefaultsWhenEmpty(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)

	got, err := LoadHelmSettings(ctx, pool)
	if err != nil {
		t.Fatalf("LoadHelmSettings: %v", err)
	}
	if want := DefaultHelmSettings(); !reflect.DeepEqual(got, want) {
		t.Fatalf("defaults = %+v, want %+v", got, want)
	}
	if got.KubectlVersion != "" {
		t.Fatalf("default KubectlVersion = %q, want empty (k8s-* steps unconfigured)", got.KubectlVersion)
	}
}

func TestHelmSettingsSaveThenLoadRoundTripReplacesClusters(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)

	first := HelmSettings{
		Image:                  "ghcr.io/example/helm@sha256:" + sha256Hex('a'),
		HelmVersion:            "3.16.2",
		DiffVersion:            "3.9.11",
		KubectlVersion:         "1.31.2",
		Clusters:               []HelmCluster{{RunLocation: "staging", Cluster: "stg"}, {RunLocation: "prod-eu", Cluster: "eu-1"}, {RunLocation: "prod-eu", Cluster: "eu-1"}},
		DiffTimeoutSeconds:     900,
		ApprovalTimeoutSeconds: 7200,
		HelmTimeoutSeconds:     600,
	}
	if err := SaveHelmSettings(ctx, pool, first, "Pavel Ratnitsky"); err != nil {
		t.Fatalf("SaveHelmSettings: %v", err)
	}
	got, err := LoadHelmSettings(ctx, pool)
	if err != nil {
		t.Fatalf("LoadHelmSettings: %v", err)
	}
	if got.KubectlVersion != "1.31.2" {
		t.Fatalf("KubectlVersion = %q, want 1.31.2", got.KubectlVersion)
	}
	if got.UpdatedAt.IsZero() || got.UpdatedBy != "Pavel Ratnitsky" {
		t.Fatalf("UpdatedAt/UpdatedBy not stored: %v %q", got.UpdatedAt, got.UpdatedBy)
	}
	wantClusters := []HelmCluster{{RunLocation: "prod-eu", Cluster: "eu-1"}, {RunLocation: "staging", Cluster: "stg"}}
	if !reflect.DeepEqual(got.Clusters, wantClusters) {
		t.Fatalf("clusters = %+v, want %+v (sorted, duplicates dropped)", got.Clusters, wantClusters)
	}
	want := first
	want.Clusters = wantClusters
	got.UpdatedAt, got.UpdatedBy = want.UpdatedAt, want.UpdatedBy
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("after save = %+v, want %+v", got, want)
	}

	second := first
	second.Clusters = []HelmCluster{{RunLocation: "prod-us", Cluster: "us-1"}}
	second.Image = ""
	if err := SaveHelmSettings(ctx, pool, second, "Someone Else"); err != nil {
		t.Fatalf("second SaveHelmSettings: %v", err)
	}
	got, err = LoadHelmSettings(ctx, pool)
	if err != nil {
		t.Fatalf("LoadHelmSettings after second save: %v", err)
	}
	if !reflect.DeepEqual(got.Clusters, second.Clusters) {
		t.Fatalf("clusters after second save = %+v, want %+v", got.Clusters, second.Clusters)
	}
	if got.Image != "" || got.UpdatedBy != "Someone Else" {
		t.Fatalf("second save not stored: image %q by %q", got.Image, got.UpdatedBy)
	}
}

func TestHelmRepositoryLifecycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	cipher := []byte{0x00, 0xfe, 'p', 'w'}

	created, err := CreateHelmRepository(ctx, pool, HelmRepository{
		Name: "charts", URL: "https://charts.example.com", Username: "bot", PasswordHint: "abcd",
	}, cipher)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.ID == 0 || created.Version != 1 || created.PasswordHint != "abcd" || created.CreatedAt.IsZero() {
		t.Fatalf("created = %+v", created)
	}
	if _, err := CreateHelmRepository(ctx, pool, HelmRepository{Name: "charts", URL: "oci://other.example.com"}, cipher); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate name err = %v; want ErrDuplicate", err)
	}
	if _, err := CreateHelmRepository(ctx, pool, HelmRepository{Name: "other", URL: "https://charts.example.com"}, cipher); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate url err = %v; want ErrDuplicate", err)
	}
	if _, err := CreateHelmRepository(ctx, pool, HelmRepository{Name: "registry", URL: "oci://registry.example.com/team"}, []byte("oci")); err != nil {
		t.Fatalf("Create second: %v", err)
	}

	list, err := ListHelmRepositories(ctx, pool)
	if err != nil || len(list) != 2 || list[0].Name != "charts" || list[1].Name != "registry" {
		t.Fatalf("List = %+v, %v; want charts then registry", list, err)
	}

	byName, gotCipher, err := HelmRepositoryByName(ctx, pool, "charts")
	if err != nil || byName.ID != created.ID || !bytes.Equal(gotCipher, cipher) {
		t.Fatalf("ByName = %+v, %v, %v", byName, gotCipher, err)
	}

	// An edit without a password keeps the stored ciphertext and bumps the version.
	edited := created
	edited.URL, edited.Username = "https://charts2.example.com", "robot"
	updated, err := UpdateHelmRepository(ctx, pool, edited, nil)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if updated.Version != 2 || updated.URL != "https://charts2.example.com" || updated.Username != "robot" ||
		updated.Name != "charts" || updated.PasswordHint != "abcd" {
		t.Fatalf("updated = %+v", updated)
	}
	if _, kept, _ := HelmRepositoryByName(ctx, pool, "charts"); !bytes.Equal(kept, cipher) {
		t.Fatalf("password changed by an edit without one: %v", kept)
	}

	// A new password replaces the ciphertext and the hint.
	edited = updated
	edited.PasswordHint = "wxyz"
	if _, err := UpdateHelmRepository(ctx, pool, edited, []byte("new")); err != nil {
		t.Fatalf("Update with password: %v", err)
	}
	got, kept, _ := HelmRepositoryByName(ctx, pool, "charts")
	if string(kept) != "new" || got.PasswordHint != "wxyz" || got.Version != 3 {
		t.Fatalf("after password change: %+v %q", got, kept)
	}

	if _, err := UpdateHelmRepository(ctx, pool, edited, nil); !errors.Is(err, ErrStale) {
		t.Fatalf("stale update err = %v; want ErrStale", err)
	}
	if _, err := UpdateHelmRepository(ctx, pool, HelmRepository{ID: 999999, URL: "https://x.example.com", Version: 1}, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing update err = %v; want ErrNotFound", err)
	}
	clash := edited
	clash.Version, clash.URL = 3, "oci://registry.example.com/team"
	if _, err := UpdateHelmRepository(ctx, pool, clash, nil); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("update to a taken url err = %v; want ErrDuplicate", err)
	}

	deleted, err := DeleteHelmRepository(ctx, pool, created.ID)
	if err != nil || deleted.Name != "charts" {
		t.Fatalf("Delete = %+v, %v", deleted, err)
	}
	if _, _, err := HelmRepositoryByName(ctx, pool, "charts"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ByName after delete err = %v; want ErrNotFound", err)
	}
	if _, err := DeleteHelmRepository(ctx, pool, created.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second Delete err = %v; want ErrNotFound", err)
	}
	if _, _, err := HelmRepositoryByName(ctx, pool, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown ByName err = %v; want ErrNotFound", err)
	}
}
