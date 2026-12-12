package schedule

import (
	"strings"
	"testing"
	"time"
)

func mustUTC(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("parse %q: %v", s, err)
	}
	return v.UTC()
}

func weekly(zone, at string, days ...time.Weekday) Timing {
	return Timing{Kind: "weekly", Weekdays: days, LocalTime: at, Timezone: zone}
}

func TestNextWeekly(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		timing Timing
		after  string
		want   string
	}{
		{"same day later", weekly("UTC", "20:00", time.Thursday), "2026-12-03T10:00:00Z", "2026-12-03T20:00:00Z"},
		{"same day already passed goes to next week", weekly("UTC", "08:00", time.Thursday), "2026-12-03T10:00:00Z", "2026-12-10T08:00:00Z"},
		{"across the week boundary", weekly("UTC", "09:00", time.Monday, time.Friday), "2026-12-05T10:00:00Z", "2026-12-07T09:00:00Z"},
		{"sunday is day zero", weekly("UTC", "09:00", time.Sunday), "2026-12-03T10:00:00Z", "2026-12-06T09:00:00Z"},
		{"exactly at a firing returns the following one", weekly("UTC", "20:00", time.Thursday, time.Friday), "2026-12-03T20:00:00Z", "2026-12-04T20:00:00Z"},
		{"every day", weekly("UTC", "02:00", time.Sunday, time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday, time.Saturday), "2026-12-03T02:00:00Z", "2026-12-04T02:00:00Z"},
		{"a zone ahead of UTC", weekly("Europe/Berlin", "20:00", time.Thursday), "2026-12-03T10:00:00Z", "2026-12-03T19:00:00Z"},
		{"a zone behind UTC rolls into the next UTC day", weekly("America/New_York", "22:00", time.Thursday), "2026-12-03T10:00:00Z", "2026-12-04T03:00:00Z"},
		// 2027-03-28: Berlin skips 02:00 to 03:00; 02:30 does not exist.
		{"spring forward: the missing time fires at the first instant after the gap", weekly("Europe/Berlin", "02:30", time.Sunday), "2027-03-27T12:00:00Z", "2027-03-28T01:00:00Z"},
		{"spring forward: a missing time that is not on the half hour still gets the exact transition second", weekly("Europe/Berlin", "02:17", time.Sunday), "2027-03-27T12:00:00Z", "2027-03-28T01:00:00Z"},
		{"spring forward: the week after is the normal time", weekly("Europe/Berlin", "02:30", time.Sunday), "2027-03-28T01:00:00Z", "2027-04-04T00:30:00Z"},
		// 2027-10-31: Berlin repeats 02:00-03:00; 02:30 happens twice.
		{"fall back: the doubled time fires at the first occurrence", weekly("Europe/Berlin", "02:30", time.Sunday), "2027-10-30T12:00:00Z", "2027-10-31T00:30:00Z"},
		{"fall back: from the first occurrence the second is not returned", weekly("Europe/Berlin", "02:30", time.Sunday), "2027-10-31T00:30:00Z", "2027-11-07T01:30:00Z"},
		{"fall back: between the two occurrences the second is not returned", weekly("Europe/Berlin", "02:30", time.Sunday), "2027-10-31T01:00:00Z", "2027-11-07T01:30:00Z"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, ok := c.timing.Next(mustUTC(t, c.after))
			if !ok {
				t.Fatal("Next found nothing")
			}
			if want := mustUTC(t, c.want); !got.Equal(want) {
				t.Errorf("Next = %s, want %s", got.Format(time.RFC3339), want.Format(time.RFC3339))
			}
			if got.Location() != time.UTC {
				t.Errorf("Next is in %v, want UTC", got.Location())
			}
		})
	}
}

func TestNextOnce(t *testing.T) {
	t.Parallel()
	at := mustUTC(t, "2026-12-03T21:00:00Z")
	timing := Timing{Kind: "once", OnceAt: at, Timezone: "UTC"}
	if got, ok := timing.Next(at.Add(-time.Second)); !ok || !got.Equal(at) {
		t.Errorf("Next before the time = %v, %v; want %v", got, ok, at)
	}
	if _, ok := timing.Next(at); ok {
		t.Error("Next at the time itself returned one, want none (strictly after)")
	}
	if _, ok := timing.Next(at.Add(time.Hour)); ok {
		t.Error("Next after the time returned one, want none")
	}
}

func TestValidate(t *testing.T) {
	t.Parallel()
	now := mustUTC(t, "2026-12-03T10:00:00Z")
	cases := []struct {
		name    string
		timing  Timing
		wantErr string // substring; empty means valid
	}{
		{"weekly ok", weekly("Europe/Berlin", "20:00", time.Monday, time.Friday), ""},
		{"once ok", Timing{Kind: "once", OnceAt: now.Add(time.Hour), Timezone: "UTC"}, ""},
		{"once exactly 365 days ahead is ok", Timing{Kind: "once", OnceAt: now.Add(MaxAhead), Timezone: "UTC"}, ""},
		{"unknown kind", Timing{Kind: "monthly", Timezone: "UTC"}, "once or weekly"},
		{"unknown zone", weekly("Mars/Olympus", "20:00", time.Monday), "time zone"},
		{"empty zone", weekly("", "20:00", time.Monday), "time zone"},
		{"weekly with no weekday", weekly("UTC", "20:00"), "weekday"},
		{"weekly with a duplicate weekday", weekly("UTC", "20:00", time.Monday, time.Monday), "weekday"},
		{"weekly with an out of range weekday", weekly("UTC", "20:00", time.Weekday(7)), "weekday"},
		{"weekly with a bad time", weekly("UTC", "25:00", time.Monday), "HH:MM"},
		{"weekly with a one-digit hour", weekly("UTC", "9:00", time.Monday), "HH:MM"},
		{"weekly with no time", weekly("UTC", "", time.Monday), "HH:MM"},
		{"once in the past", Timing{Kind: "once", OnceAt: now.Add(-time.Minute), Timezone: "UTC"}, "future"},
		{"once now", Timing{Kind: "once", OnceAt: now, Timezone: "UTC"}, "future"},
		{"once zero", Timing{Kind: "once", Timezone: "UTC"}, "future"},
		{"once too far ahead", Timing{Kind: "once", OnceAt: now.Add(MaxAhead + time.Second), Timezone: "UTC"}, "365 days"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			err := c.timing.Validate(now)
			switch {
			case c.wantErr == "" && err != nil:
				t.Errorf("Validate = %v, want nil", err)
			case c.wantErr != "" && err == nil:
				t.Errorf("Validate = nil, want an error mentioning %q", c.wantErr)
			case c.wantErr != "" && !strings.Contains(err.Error(), c.wantErr):
				t.Errorf("Validate = %q, want it to mention %q", err, c.wantErr)
			}
		})
	}
}

func TestDescribe(t *testing.T) {
	t.Parallel()
	cases := []struct {
		timing Timing
		want   string
	}{
		{weekly("Europe/Berlin", "20:00", time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday), "Mon-Fri 20:00 Europe/Berlin"},
		{weekly("Europe/Berlin", "02:00", time.Sunday, time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday, time.Saturday), "Every day 02:00 Europe/Berlin"},
		{weekly("UTC", "09:30", time.Friday, time.Monday, time.Wednesday), "Mon, Wed, Fri 09:30 UTC"},
		{weekly("UTC", "09:30", time.Sunday), "Sun 09:30 UTC"},
		{weekly("UTC", "09:30", time.Saturday, time.Sunday), "Sat, Sun 09:30 UTC"},
		{Timing{Kind: "once", OnceAt: time.Date(2026, 12, 3, 21, 0, 0, 0, time.UTC), Timezone: "Europe/Berlin"}, "Once, Thu 3 Dec 22:00 Europe/Berlin"},
	}
	for _, c := range cases {
		if got := Describe(c.timing); got != c.want {
			t.Errorf("Describe = %q, want %q", got, c.want)
		}
	}
}

func TestLimits(t *testing.T) {
	t.Parallel()
	if MissedAfter != 10*time.Minute || MaxAhead != 365*24*time.Hour || MaxPerOwner != 50 {
		t.Errorf("limits = %v, %v, %d", MissedAfter, MaxAhead, MaxPerOwner)
	}
}

func checkBetween(t *testing.T, got []time.Time, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("Between returned %d times, want %d: %v", len(got), len(want), got)
	}
	for i, w := range want {
		if !got[i].Equal(mustUTC(t, w)) {
			t.Errorf("Between[%d] = %s, want %s", i, got[i].Format(time.RFC3339), w)
		}
	}
}

func TestBetweenWeekly(t *testing.T) {
	t.Parallel()
	timing := weekly("Europe/Berlin", "20:00", time.Monday, time.Friday)
	got := timing.Between(mustUTC(t, "2026-12-07T00:00:00Z"), mustUTC(t, "2026-12-21T00:00:00Z"), 100)
	checkBetween(t, got, "2026-12-07T19:00:00Z", "2026-12-11T19:00:00Z", "2026-12-14T19:00:00Z", "2026-12-18T19:00:00Z")
}

func TestBetweenIncludesFromAndExcludesTo(t *testing.T) {
	t.Parallel()
	timing := weekly("Europe/Berlin", "20:00", time.Monday, time.Friday)
	got := timing.Between(mustUTC(t, "2026-12-07T19:00:00Z"), mustUTC(t, "2026-12-11T19:00:00Z"), 100)
	checkBetween(t, got, "2026-12-07T19:00:00Z")
}

func TestBetweenStopsAtTheLimit(t *testing.T) {
	t.Parallel()
	timing := weekly("UTC", "09:00", time.Sunday, time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday, time.Saturday)
	got := timing.Between(mustUTC(t, "2026-12-07T00:00:00Z"), mustUTC(t, "2027-01-06T00:00:00Z"), 5)
	if len(got) != 5 {
		t.Fatalf("Between returned %d times, want 5", len(got))
	}
}

func TestBetweenOnce(t *testing.T) {
	t.Parallel()
	at := mustUTC(t, "2026-12-10T12:00:00Z")
	timing := Timing{Kind: "once", OnceAt: at, Timezone: "UTC"}
	checkBetween(t, timing.Between(mustUTC(t, "2026-12-10T00:00:00Z"), mustUTC(t, "2026-12-11T00:00:00Z"), 10), "2026-12-10T12:00:00Z")
	checkBetween(t, timing.Between(mustUTC(t, "2026-12-11T00:00:00Z"), mustUTC(t, "2026-12-12T00:00:00Z"), 10))
}

func TestBetweenEmpty(t *testing.T) {
	t.Parallel()
	from := mustUTC(t, "2026-12-07T00:00:00Z")
	to := mustUTC(t, "2026-12-21T00:00:00Z")
	daily := weekly("UTC", "09:00", time.Monday)
	if got := daily.Between(from, from, 10); len(got) != 0 {
		t.Errorf("from == to returned %v, want none", got)
	}
	if got := daily.Between(from, to, 0); len(got) != 0 {
		t.Errorf("limit 0 returned %v, want none", got)
	}
	bad := weekly("Nowhere/Bad", "09:00", time.Monday)
	if got := bad.Between(from, to, 10); len(got) != 0 {
		t.Errorf("bad zone returned %v, want none", got)
	}
}
