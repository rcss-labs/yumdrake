//go:build integration

package store

import (
	"context"
	"testing"
)

func TestGeneralSettingsDefaultThenRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)

	got, err := LoadGeneralSettings(ctx, pool)
	if err != nil {
		t.Fatalf("LoadGeneralSettings: %v", err)
	}
	if got.WeekStart != WeekStartSunday || got.DefaultTimezone != "UTC" {
		t.Fatalf("defaults = %+v, want sunday and UTC", got)
	}

	want := GeneralSettings{WeekStart: WeekStartMonday, DefaultTimezone: "Asia/Jerusalem"}
	if err := SaveGeneralSettings(ctx, pool, want); err != nil {
		t.Fatalf("SaveGeneralSettings: %v", err)
	}
	if got, err = LoadGeneralSettings(ctx, pool); err != nil || got != want {
		t.Fatalf("after save = %+v, %v, want %+v", got, err, want)
	}

	// A second save replaces the first.
	want = GeneralSettings{WeekStart: WeekStartSunday, DefaultTimezone: "Europe/Berlin", DefaultJobRepo: "example-org/deploy", DefaultJobBranch: "dev"}
	if err := SaveGeneralSettings(ctx, pool, want); err != nil {
		t.Fatalf("SaveGeneralSettings again: %v", err)
	}
	if got, err = LoadGeneralSettings(ctx, pool); err != nil || got != want {
		t.Fatalf("after second save = %+v, %v, want %+v", got, err, want)
	}
}
