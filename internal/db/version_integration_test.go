//go:build integration

package db

import (
	"context"
	"errors"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/testutil/testdb"
)

func TestCurrentVersionMigrated(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbURL := testdb.New(t)
	if err := Migrate(ctx, dbURL); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	pool, err := Open(ctx, dbURL)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer pool.Close()

	got, err := CurrentVersion(ctx, pool)
	if err != nil {
		t.Fatalf("CurrentVersion: %v", err)
	}
	if want := LatestVersion(); got != want {
		t.Fatalf("CurrentVersion = %d, want %d", got, want)
	}
}

func TestCurrentVersionNoTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, err := Open(ctx, testdb.New(t))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer pool.Close()

	if _, err := CurrentVersion(ctx, pool); !errors.Is(err, ErrNoVersionTable) {
		t.Fatalf("CurrentVersion error = %v, want ErrNoVersionTable", err)
	}
}
