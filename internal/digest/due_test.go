package digest

import (
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// berlinDigest is a digest due Mondays at 09:00 Berlin, last changed long ago.
func berlinDigest(t *testing.T) store.TeamDigest {
	t.Helper()
	return store.TeamDigest{
		Channel:   "#deploys",
		Enabled:   true,
		Weekday:   time.Monday,
		LocalTime: "09:00",
		Timezone:  "Europe/Berlin",
		UpdatedAt: berlinTime(t, 2026, time.December, 1, 8, 0, 0),
	}
}

func berlinTime(t *testing.T, year int, month time.Month, day, hour, minute, second int) time.Time {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	return time.Date(year, month, day, hour, minute, second, 0, loc)
}

func TestDueAtJustAfterTheMoment(t *testing.T) {
	d := berlinDigest(t)
	now := berlinTime(t, 2026, time.December, 14, 9, 0, 30)
	due, ok := DueAt(d, now)
	want := berlinTime(t, 2026, time.December, 14, 9, 0, 0)
	if !ok || !due.Equal(want) {
		t.Errorf("DueAt() = %v, %t; want %v, true", due, ok, want)
	}
}

func TestDueAtBeforeTheMoment(t *testing.T) {
	d := berlinDigest(t)
	now := berlinTime(t, 2026, time.December, 14, 8, 59, 0)
	if due, ok := DueAt(d, now); ok {
		t.Errorf("DueAt() = %v, true; want nothing due before 09:00", due)
	}
}

func TestDueAtTooLate(t *testing.T) {
	d := berlinDigest(t)
	now := berlinTime(t, 2026, time.December, 14, 21, 30, 0)
	if due, ok := DueAt(d, now); ok {
		t.Errorf("DueAt() = %v, true; want nothing due, the moment is beyond CatchUp", due)
	}
}

func TestDueAtNotBeforeTheLastChange(t *testing.T) {
	d := berlinDigest(t)
	d.UpdatedAt = berlinTime(t, 2026, time.December, 14, 9, 10, 0)
	now := berlinTime(t, 2026, time.December, 14, 9, 20, 0)
	if due, ok := DueAt(d, now); ok {
		t.Errorf("DueAt() = %v, true; want nothing due, the digest changed after 09:00", due)
	}
}

func TestDueAtDisabled(t *testing.T) {
	d := berlinDigest(t)
	d.Enabled = false
	now := berlinTime(t, 2026, time.December, 14, 9, 0, 30)
	if due, ok := DueAt(d, now); ok {
		t.Errorf("DueAt() = %v, true; want false for a disabled digest", due)
	}
}

func TestNextAtIsNextWeek(t *testing.T) {
	d := berlinDigest(t)
	now := berlinTime(t, 2026, time.December, 14, 9, 0, 30)
	next, ok := NextAt(d, now)
	want := berlinTime(t, 2026, time.December, 21, 9, 0, 0)
	if !ok || !next.Equal(want) {
		t.Errorf("NextAt() = %v, %t; want %v, true", next, ok, want)
	}
}

func TestNextAtDisabled(t *testing.T) {
	d := berlinDigest(t)
	d.Enabled = false
	if next, ok := NextAt(d, time.Now()); ok {
		t.Errorf("NextAt() = %v, true; want false for a disabled digest", next)
	}
}
