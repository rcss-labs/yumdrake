package api

import (
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

func mustTime(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatalf("parse %q: %v", value, err)
	}
	return parsed
}

func TestDayStartFollowsTheInstallationZone(t *testing.T) {
	cases := []struct {
		name string
		now  string
		zone string
		want string
	}{
		{"jerusalem evening is the same local day", "2026-12-11T22:30:00Z", "Asia/Jerusalem", "2026-12-11T22:00:00Z"},
		{"utc is a different day", "2026-12-11T22:30:00Z", "UTC", "2026-12-11T00:00:00Z"},
		{"day the clocks go forward starts at local midnight", "2026-03-27T12:00:00Z", "Asia/Jerusalem", "2026-03-26T22:00:00Z"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := dayStart(mustTime(t, tc.now), tc.zone)
			if err != nil {
				t.Fatalf("dayStart: %v", err)
			}
			if !got.Equal(mustTime(t, tc.want)) {
				t.Fatalf("dayStart = %s, want %s", got.UTC().Format(time.RFC3339), tc.want)
			}
		})
	}

	// On the spring-forward day the next local midnight is 23 hours later.
	today, err := dayStart(mustTime(t, "2026-03-27T12:00:00Z"), "Asia/Jerusalem")
	if err != nil {
		t.Fatalf("dayStart: %v", err)
	}
	tomorrow, err := dayStart(mustTime(t, "2026-03-28T12:00:00Z"), "Asia/Jerusalem")
	if err != nil {
		t.Fatalf("dayStart: %v", err)
	}
	if gap := tomorrow.Sub(today); gap != 23*time.Hour {
		t.Fatalf("gap between day starts = %s, want 23h0m0s", gap)
	}

	if _, err := dayStart(mustTime(t, "2026-12-11T22:30:00Z"), "Nope/Zone"); err == nil {
		t.Fatal("dayStart with an unknown zone returned no error")
	}
}

func TestMonthStart(t *testing.T) {
	got, err := monthStart(mustTime(t, "2026-12-11T22:30:00Z"), "Asia/Jerusalem")
	if err != nil {
		t.Fatalf("monthStart: %v", err)
	}
	if want := mustTime(t, "2026-11-30T22:00:00Z"); !got.Equal(want) {
		t.Fatalf("monthStart = %s, want %s", got.UTC().Format(time.RFC3339), want.Format(time.RFC3339))
	}
}

func TestCostMicros(t *testing.T) {
	cases := []struct {
		name     string
		unitsIn  int64
		unitsOut int64
		price    store.AssistantPrice
		want     int64
	}{
		{"input and output", 10000, 2000, store.AssistantPrice{In: 3.0, Out: 15.0}, 60000},
		{"fractions round down", 1, 0, store.AssistantPrice{In: 0.1, Out: 0.5}, 0},
		{"half rounds up", 5, 0, store.AssistantPrice{In: 0.1, Out: 0.5}, 1},
		{"zero price costs nothing", 10000, 2000, store.AssistantPrice{}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := costMicros(tc.unitsIn, tc.unitsOut, tc.price); got != tc.want {
				t.Fatalf("costMicros = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestBudgetAllowance(t *testing.T) {
	defaults := store.AssistantBudget{MonthlyUSD: 300, DailyUnits: 400000, TurnUnits: 60000}
	prices := true
	noPrices := false
	cases := []struct {
		name      string
		budget    store.AssistantBudget
		hasPrices bool
		usedToday int64
		monthCost int64
		want      allowance
	}{
		{"nothing used", defaults, prices, 0, 0, allowance{60000, ""}},
		{"part of the day left", defaults, prices, 380000, 0, allowance{20000, ""}},
		{"day used up", defaults, prices, 400000, 0, allowance{0, "day"}},
		{"one unit left", defaults, prices, 399999, 0, allowance{1, ""}},
		{"month used up with prices", defaults, prices, 0, 300000000, allowance{0, "month"}},
		{"month cost ignored without prices", defaults, noPrices, 0, 300000000, allowance{60000, ""}},
		{"no monthly limit ignores the month", store.AssistantBudget{MonthlyUSD: 0, DailyUnits: 400000, TurnUnits: 60000}, prices, 0, 300000000, allowance{60000, ""}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := budgetAllowance(tc.budget, tc.hasPrices, tc.usedToday, tc.monthCost)
			if got != tc.want {
				t.Fatalf("budgetAllowance = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestBudgetMessage(t *testing.T) {
	defaults := store.AssistantBudget{MonthlyUSD: 300, DailyUnits: 400000, TurnUnits: 60000}
	dayReset := mustTime(t, "2026-12-12T00:00:00Z")
	monthReset := mustTime(t, "2027-01-01T00:00:00Z")

	if got, want := budgetMessage("day", defaults, dayReset),
		"You have used today's assistant allowance (400,000 units). It resets at 00:00 on 12 Dec."; got != want {
		t.Fatalf("day message = %q, want %q", got, want)
	}
	if got, want := budgetMessage("month", defaults, monthReset),
		"The assistant's monthly budget ($300) is used up. It resets on 1 Jan."; got != want {
		t.Fatalf("month message = %q, want %q", got, want)
	}
}
