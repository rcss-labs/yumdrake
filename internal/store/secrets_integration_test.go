//go:build integration

package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestSecretByName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	const arn = "arn:aws:secretsmanager:eu-west-1:123456789012:secret:yumdrake-jobs/db-AbC123"

	if _, err := SecretByName(ctx, pool, "db_password"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SecretByName before create = %v, want ErrNotFound", err)
	}
	created, err := CreateSecret(ctx, pool, Secret{Name: "db_password", Label: "Database", ARN: arn}, 0, now)
	if err != nil {
		t.Fatalf("CreateSecret: %v", err)
	}
	got, err := SecretByName(ctx, pool, "db_password")
	if err != nil {
		t.Fatalf("SecretByName: %v", err)
	}
	if got.ID != created.ID || got.Name != "db_password" || got.Label != "Database" || got.ARN != arn || !got.CreatedAt.Equal(now) {
		t.Fatalf("SecretByName = %+v, want the created secret %+v", got, created)
	}
	if _, err := CreateSecret(ctx, pool, Secret{Name: "db_password", Label: "Other", ARN: arn}, 0, now); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("CreateSecret twice = %v, want ErrDuplicate", err)
	}
	if _, err := SecretByName(ctx, pool, "other"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SecretByName(other) = %v, want ErrNotFound", err)
	}
}
