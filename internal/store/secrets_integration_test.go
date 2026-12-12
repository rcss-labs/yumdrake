//go:build integration

package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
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

const reminderARN = "arn:aws:secretsmanager:eu-west-1:123456789012:secret:yumdrake-jobs/x-AbC123"

// reminderSecret creates a secret with an owner and rotate-by date (nil for none).
func reminderSecret(t *testing.T, db DBTX, name, owner string, rotateBy *time.Time) Secret {
	t.Helper()
	s, err := CreateSecret(context.Background(), db, Secret{Name: name, Label: "Label " + name, ARN: reminderARN, Owner: owner, RotateBy: rotateBy}, 0, time.Now())
	if err != nil {
		t.Fatalf("CreateSecret %s: %v", name, err)
	}
	return s
}

func dayAfter(t time.Time, plusDays int) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day()+plusDays, 0, 0, 0, 0, time.UTC)
}

func claimDays(t *testing.T, db DBTX, now time.Time) []SecretReminder {
	t.Helper()
	got, err := ClaimSecretReminders(context.Background(), db, now)
	if err != nil {
		t.Fatalf("ClaimSecretReminders: %v", err)
	}
	return got
}

func TestClaimSecretRemindersSendsEachReminderOnce(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	now := time.Date(2027, 1, 10, 9, 30, 0, 0, time.UTC)
	rotateBy := dayAfter(now, 14)
	s := reminderSecret(t, pool, "db_password", "#ops", &rotateBy)

	got := claimDays(t, pool, now)
	if len(got) != 1 || got[0].ID != s.ID || got[0].Days != 14 || got[0].Owner != "#ops" || got[0].Name != "db_password" ||
		got[0].Label != "Label db_password" || !got[0].RotateBy.Equal(rotateBy) {
		t.Fatalf("first claim = %+v, want one 14-day reminder for %+v", got, s)
	}
	if got := claimDays(t, pool, now); len(got) != 0 {
		t.Fatalf("second claim at the same time = %+v, want none", got)
	}
	if got := claimDays(t, pool, now.AddDate(0, 0, 10)); len(got) != 0 {
		t.Fatalf("claim 4 days before the date = %+v, want none", got)
	}
	threeDays := rotateBy.AddDate(0, 0, -3).Add(time.Hour)
	got = claimDays(t, pool, threeDays)
	if len(got) != 1 || got[0].Days != 3 {
		t.Fatalf("claim 3 days before = %+v, want one 3-day reminder", got)
	}
	if got := claimDays(t, pool, threeDays); len(got) != 0 {
		t.Fatalf("second 3-day claim = %+v, want none", got)
	}
	if got := claimDays(t, pool, rotateBy.AddDate(0, 0, 5)); len(got) != 0 {
		t.Fatalf("claim after the date = %+v, want none", got)
	}
}

func TestClaimSecretRemindersSkipsToThreeDaysWhenLate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	now := time.Date(2027, 1, 10, 9, 30, 0, 0, time.UTC)
	soon := dayAfter(now, 2)
	reminderSecret(t, pool, "soon", "#ops", &soon)
	late := dayAfter(now, 30)
	overdue := reminderSecret(t, pool, "overdue", "#ops", &late)
	if _, err := pool.Exec(ctx, `UPDATE secrets SET rotate_by = $2::date WHERE id = $1`, overdue.ID, dayAfter(now, -5)); err != nil {
		t.Fatalf("set overdue: %v", err)
	}

	got := claimDays(t, pool, now)
	if len(got) != 2 || got[0].Name != "overdue" || got[1].Name != "soon" {
		t.Fatalf("claim = %+v, want overdue and soon, ordered by name", got)
	}
	for _, r := range got {
		if r.Days != 3 {
			t.Errorf("%s reminder Days = %d, want 3", r.Name, r.Days)
		}
	}
	if !got[0].RotateBy.Equal(dayAfter(now, -5)) {
		t.Errorf("overdue RotateBy = %v, want %v", got[0].RotateBy, dayAfter(now, -5))
	}
	if got := claimDays(t, pool, now); len(got) != 0 {
		t.Fatalf("second claim = %+v, want none", got)
	}
}

func TestClaimSecretRemindersNeedsOwnerAndDate(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	now := time.Date(2027, 1, 10, 9, 30, 0, 0, time.UTC)
	soon, far := dayAfter(now, 3), dayAfter(now, 15)
	reminderSecret(t, pool, "no_owner", "", &soon)
	reminderSecret(t, pool, "no_date", "#ops", nil)
	reminderSecret(t, pool, "too_far", "#ops", &far)

	if got := claimDays(t, pool, now); len(got) != 0 {
		t.Fatalf("claim = %+v, want none", got)
	}
}

func TestClaimSecretRemindersRearmsOnANewDate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	now := time.Date(2027, 1, 10, 9, 30, 0, 0, time.UTC)
	soon := dayAfter(now, 3)
	s := reminderSecret(t, pool, "db_password", "#ops", &soon)
	if got := claimDays(t, pool, now); len(got) != 1 || got[0].Days != 3 {
		t.Fatalf("first claim = %+v, want one 3-day reminder", got)
	}

	next := dayAfter(now, 14)
	if _, err := UpdateSecret(ctx, pool, s.ID, SecretUpdate{Label: s.Label, ARN: s.ARN, RotateBy: &next, Owner: s.Owner}, 0, now); err != nil {
		t.Fatalf("UpdateSecret: %v", err)
	}
	got := claimDays(t, pool, now)
	if len(got) != 1 || got[0].Days != 14 || !got[0].RotateBy.Equal(next) {
		t.Fatalf("claim after a new date = %+v, want one 14-day reminder for %v", got, next)
	}
}

func TestClaimSecretRemindersConcurrentClaimsDoNotDuplicate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	now := time.Date(2027, 1, 10, 9, 30, 0, 0, time.UTC)
	soon := dayAfter(now, 3)
	for i := 0; i < 5; i++ {
		reminderSecret(t, pool, fmt.Sprintf("secret_%d", i), "#ops", &soon)
	}

	var wg sync.WaitGroup
	results := make([][]SecretReminder, 2)
	errs := make([]error, 2)
	for i := range results {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("Begin: %v", err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i] = ClaimSecretReminders(ctx, tx, now)
			if errs[i] == nil {
				errs[i] = tx.Commit(ctx)
			} else {
				_ = tx.Rollback(ctx)
			}
		}()
	}
	wg.Wait()
	seen := map[string]int{}
	for i, rs := range results {
		if errs[i] != nil {
			t.Fatalf("claim %d: %v", i, errs[i])
		}
		for _, r := range rs {
			seen[r.Name]++
		}
	}
	if len(seen) != 5 {
		t.Fatalf("claimed %v, want 5 secrets", seen)
	}
	for name, n := range seen {
		if n != 1 {
			t.Errorf("%s claimed %d times, want once", name, n)
		}
	}
}
