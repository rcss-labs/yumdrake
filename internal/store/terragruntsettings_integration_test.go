//go:build integration

package store

import (
	"context"
	"reflect"
	"testing"
)

func TestTerragruntSettingsDefaultsWhenEmpty(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)

	got, err := LoadTerragruntSettings(ctx, pool)
	if err != nil {
		t.Fatalf("LoadTerragruntSettings: %v", err)
	}
	want := DefaultTerragruntSettings()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("defaults = %+v, want %+v", got, want)
	}
}

func TestTerragruntSettingsSaveThenLoadRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)

	want := TerragruntSettings{
		Image:                  "ghcr.io/example/terragrunt@sha256:" + sha256Hex('a'),
		OtherImages:            []string{"ghcr.io/example/tofu@sha256:" + sha256Hex('b')},
		RunLocations:           []string{"prod-eu", "staging"},
		PlanTimeoutSeconds:     1800,
		ApprovalTimeoutSeconds: 7200,
		ApplyTimeoutSeconds:    3600,
		MaxParallelism:         8,
		PlanRetention:          RetentionLeg,
	}
	if err := SaveTerragruntSettings(ctx, pool, want, "Pavel Ratnitsky"); err != nil {
		t.Fatalf("SaveTerragruntSettings: %v", err)
	}
	got, err := LoadTerragruntSettings(ctx, pool)
	if err != nil {
		t.Fatalf("LoadTerragruntSettings: %v", err)
	}
	if got.UpdatedAt.IsZero() {
		t.Fatalf("UpdatedAt is zero after a save")
	}
	got.UpdatedAt = want.UpdatedAt
	got.UpdatedBy = want.UpdatedBy
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("after save = %+v, want %+v", got, want)
	}
}

func TestTerragruntSettingsSaveTwiceKeepsOneRowAndStoresUpdatedBy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)

	first := DefaultTerragruntSettings()
	first.Image = "ghcr.io/example/terragrunt@sha256:" + sha256Hex('c')
	if err := SaveTerragruntSettings(ctx, pool, first, "First Admin"); err != nil {
		t.Fatalf("first save: %v", err)
	}
	second := DefaultTerragruntSettings()
	second.RunLocations = []string{"prod-eu"}
	if err := SaveTerragruntSettings(ctx, pool, second, "Second Admin"); err != nil {
		t.Fatalf("second save: %v", err)
	}

	var rows int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM terragrunt_settings").Scan(&rows); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if rows != 1 {
		t.Fatalf("rows = %d, want 1", rows)
	}
	got, err := LoadTerragruntSettings(ctx, pool)
	if err != nil {
		t.Fatalf("LoadTerragruntSettings: %v", err)
	}
	if got.Image != "" || !reflect.DeepEqual(got.RunLocations, []string{"prod-eu"}) || got.UpdatedBy != "Second Admin" {
		t.Fatalf("after second save = %+v, want the second settings by Second Admin", got)
	}
}

// sha256Hex returns 64 hex digits, a digest for test images.
func sha256Hex(c byte) string {
	out := make([]byte, 64)
	for i := range out {
		out[i] = c
	}
	return string(out)
}
