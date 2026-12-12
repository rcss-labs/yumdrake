package notify

import (
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

func reminderOn(rotateBy time.Time) store.SecretReminder {
	return store.SecretReminder{Name: "db_password", Label: "Database", Owner: "#ops", RotateBy: rotateBy}
}

func TestSecretReminderTextCountsDays(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 17, 23, 30, 0, 0, time.UTC)
	cases := []struct {
		name     string
		rotateBy time.Time
		want     string
	}{
		{"14 days", time.Date(2027, 1, 31, 0, 0, 0, 0, time.UTC), "Secret Database (db_password) should be rotated by 2027-01-31, in 14 days. https://yum.example/secrets"},
		{"3 days", time.Date(2027, 1, 20, 0, 0, 0, 0, time.UTC), "Secret Database (db_password) should be rotated by 2027-01-20, in 3 days. https://yum.example/secrets"},
		{"1 day", time.Date(2027, 1, 18, 0, 0, 0, 0, time.UTC), "Secret Database (db_password) should be rotated by 2027-01-18, in 1 day. https://yum.example/secrets"},
		{"today", time.Date(2027, 1, 17, 0, 0, 0, 0, time.UTC), "Secret Database (db_password) should be rotated by 2027-01-17, today. https://yum.example/secrets"},
	}
	for _, c := range cases {
		if got := secretReminderText(reminderOn(c.rotateBy), "https://yum.example/", now); got != c.want {
			t.Errorf("%s: text = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestSecretReminderTextOverdue(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 2, 2, 8, 0, 0, 0, time.UTC)
	got := secretReminderText(reminderOn(time.Date(2027, 1, 31, 0, 0, 0, 0, time.UTC)), "https://yum.example", now)
	want := "Secret Database (db_password) is overdue for rotation: it was due on 2027-01-31. https://yum.example/secrets"
	if got != want {
		t.Errorf("text = %q, want %q", got, want)
	}
}

func TestSecretReminderTextEscapesLabel(t *testing.T) {
	t.Parallel()
	r := reminderOn(time.Date(2027, 1, 31, 0, 0, 0, 0, time.UTC))
	r.Label = "<!channel> R&D"
	r.Name = "a&b"
	got := secretReminderText(r, "https://yum.example", time.Date(2027, 1, 17, 0, 0, 0, 0, time.UTC))
	want := "Secret " + slackEscape(r.Label) + " (a&amp;b) should be rotated by 2027-01-31, in 14 days. https://yum.example/secrets"
	if got != want {
		t.Errorf("text = %q, want %q", got, want)
	}
	if want == "" || got == "Secret <!channel> R&D (a&b) should be rotated by 2027-01-31, in 14 days. https://yum.example/secrets" {
		t.Errorf("label not escaped: %q", got)
	}
}
