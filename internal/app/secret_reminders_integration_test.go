//go:build integration

package app

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/db"
	"github.com/rcss-labs/yumdrake/internal/notify"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/testutil/migrateddb"
)

func TestSendSecretRemindersQueuesOneSlackMessagePerDueSecret(t *testing.T) {
	ctx := context.Background()
	pool, err := db.Open(ctx, migrateddb.New(t))
	if err != nil {
		t.Fatalf("open pool: %v", err)
	}
	t.Cleanup(pool.Close)
	now := time.Date(2027, 1, 10, 9, 0, 0, 0, time.UTC)
	due := time.Date(2027, 1, 12, 0, 0, 0, 0, time.UTC)
	const arn = "arn:aws:secretsmanager:eu-west-1:123456789012:secret:yumdrake-jobs/x-AbC123"
	for _, s := range []store.Secret{
		{Name: "with_owner", Label: "Database", ARN: arn, Owner: "#ops", RotateBy: &due},
		{Name: "no_owner", Label: "Cache", ARN: arn, RotateBy: &due},
	} {
		if _, err := store.CreateSecret(ctx, pool, s, 0, now); err != nil {
			t.Fatalf("CreateSecret %s: %v", s.Name, err)
		}
	}

	for round := 1; round <= 2; round++ {
		n, err := sendSecretReminders(ctx, pool, "https://yum.example", now)
		if err != nil {
			t.Fatalf("sendSecretReminders round %d: %v", round, err)
		}
		if want := map[int]int{1: 1, 2: 0}[round]; n != want {
			t.Errorf("round %d queued %d, want %d", round, n, want)
		}
	}

	rows, err := pool.Query(ctx, `SELECT kind, channel, payload FROM notifications`)
	if err != nil {
		t.Fatalf("query notifications: %v", err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var kind, channel string
		var payload []byte
		if err := rows.Scan(&kind, &channel, &payload); err != nil {
			t.Fatalf("scan: %v", err)
		}
		count++
		var body struct{ Text string }
		if err := json.Unmarshal(payload, &body); err != nil {
			t.Fatalf("payload %q: %v", payload, err)
		}
		if kind != notify.KindSecretRotation || channel != "#ops" {
			t.Errorf("notification kind %q channel %q, want secret_rotation and #ops", kind, channel)
		}
		if !strings.Contains(body.Text, "Database") || !strings.Contains(body.Text, "2027-01-12") || strings.Contains(body.Text, "arn:") {
			t.Errorf("text = %q, want the label and the date and no ARN", body.Text)
		}
	}
	if count != 1 {
		t.Errorf("%d notifications, want 1", count)
	}
}
