//go:build integration

package store

import (
	"context"
	"errors"
	"fmt"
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

	// tx1 claims everything and stays open. tx2 starts its claim only now, and
	// must block on the row locks tx1 holds; once tx1 commits, tx2 re-checks the
	// rows, finds them claimed and returns nothing. A non-atomic claim (select
	// first, then update) would hand the same reminders to both.
	tx1, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin tx1: %v", err)
	}
	defer tx1.Rollback(ctx) //nolint:errcheck // rolled back only if the test fails before the commit
	tx2, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin tx2: %v", err)
	}
	defer tx2.Rollback(ctx) //nolint:errcheck // rolled back only if the test fails before the commit
	var tx2Backend int
	if err := tx2.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&tx2Backend); err != nil {
		t.Fatalf("tx2 backend pid: %v", err)
	}

	first, err := ClaimSecretReminders(ctx, tx1, now)
	if err != nil {
		t.Fatalf("claim in tx1: %v", err)
	}
	if len(first) != 5 {
		t.Fatalf("tx1 claimed %d reminders, want 5", len(first))
	}

	type claim struct {
		reminders []SecretReminder
		err       error
	}
	second := make(chan claim, 1)
	go func() {
		reminders, err := ClaimSecretReminders(ctx, tx2, now)
		second <- claim{reminders, err}
	}()

	deadline := time.Now().Add(30 * time.Second)
	for {
		var waitingOnLock bool
		if err := pool.QueryRow(ctx,
			"SELECT COALESCE(bool_or(wait_event_type = 'Lock'), false) FROM pg_stat_activity WHERE pid = $1",
			tx2Backend).Scan(&waitingOnLock); err != nil {
			t.Fatalf("read tx2 wait state: %v", err)
		}
		if waitingOnLock {
			break
		}
		select {
		case got := <-second:
			t.Fatalf("tx2 returned %d reminders without waiting for tx1's row locks (err %v)", len(got.reminders), got.err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("tx2 never blocked on tx1's row locks")
		}
		time.Sleep(10 * time.Millisecond)
	}

	if err := tx1.Commit(ctx); err != nil {
		t.Fatalf("commit tx1: %v", err)
	}
	got := <-second
	if got.err != nil {
		t.Fatalf("claim in tx2: %v", got.err)
	}
	if err := tx2.Commit(ctx); err != nil {
		t.Fatalf("commit tx2: %v", err)
	}
	if len(got.reminders) != 0 {
		t.Errorf("tx2 claimed %v after tx1 claimed all five, want none", got.reminders)
	}
}
