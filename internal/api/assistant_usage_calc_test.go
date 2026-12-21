package api

import (
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

func TestResolveUsagePeriod(t *testing.T) {
	cases := []struct {
		name      string
		key       string
		now       string
		zone      string
		wantKey   string
		wantFrom  string // store range start, RFC3339
		wantTo    string // store range end (exclusive), RFC3339
		wantDays  [2]string
		wantError bool
	}{
		{
			name:     "empty key is this month",
			key:      "",
			now:      "2026-12-11T10:00:00Z",
			zone:     "UTC",
			wantKey:  "this_month",
			wantFrom: "2026-12-01T00:00:00Z",
			wantTo:   "2027-01-01T00:00:00Z",
			wantDays: [2]string{"2026-12-01", "2026-12-31"},
		},
		{
			name:     "this month on Dec 31 in UTC is December",
			key:      "this_month",
			now:      "2026-12-31T12:00:00Z",
			zone:     "UTC",
			wantKey:  "this_month",
			wantFrom: "2026-12-01T00:00:00Z",
			wantTo:   "2027-01-01T00:00:00Z",
			wantDays: [2]string{"2026-12-01", "2026-12-31"},
		},
		{
			name:     "this month on Jan 1 in Jerusalem is January, while UTC still says December",
			key:      "this_month",
			now:      "2026-12-31T23:30:00Z",
			zone:     "Asia/Jerusalem",
			wantKey:  "this_month",
			wantFrom: "2026-12-31T22:00:00Z",
			wantTo:   "2027-01-31T22:00:00Z",
			wantDays: [2]string{"2027-01-01", "2027-01-31"},
		},
		{
			name:     "last month on Jan 1 in Jerusalem is December",
			key:      "last_month",
			now:      "2026-12-31T22:30:00Z",
			zone:     "Asia/Jerusalem",
			wantKey:  "last_month",
			wantFrom: "2026-11-30T22:00:00Z",
			wantTo:   "2026-12-31T22:00:00Z",
			wantDays: [2]string{"2026-12-01", "2026-12-31"},
		},
		{
			name:     "last month in January goes back across the year",
			key:      "last_month",
			now:      "2027-01-15T12:00:00Z",
			zone:     "UTC",
			wantKey:  "last_month",
			wantFrom: "2026-12-01T00:00:00Z",
			wantTo:   "2027-01-01T00:00:00Z",
			wantDays: [2]string{"2026-12-01", "2026-12-31"},
		},
		{
			name:     "7d ends today in Jerusalem, which is already tomorrow in UTC",
			key:      "7d",
			now:      "2026-12-11T22:30:00Z",
			zone:     "Asia/Jerusalem",
			wantKey:  "7d",
			wantFrom: "2026-12-05T22:00:00Z",
			wantTo:   "2026-12-12T22:00:00Z",
			wantDays: [2]string{"2026-12-06", "2026-12-12"},
		},
		{
			name:     "7d on Jan 1 starts in the previous year",
			key:      "7d",
			now:      "2027-01-01T12:00:00Z",
			zone:     "UTC",
			wantKey:  "7d",
			wantFrom: "2026-12-26T00:00:00Z",
			wantTo:   "2027-01-02T00:00:00Z",
			wantDays: [2]string{"2026-12-26", "2027-01-01"},
		},
		{
			name:     "30d counts today and the 29 days before it",
			key:      "30d",
			now:      "2026-12-11T10:00:00Z",
			zone:     "UTC",
			wantKey:  "30d",
			wantFrom: "2026-11-12T00:00:00Z",
			wantTo:   "2026-12-12T00:00:00Z",
			wantDays: [2]string{"2026-11-12", "2026-12-11"},
		},
		{
			name:      "unknown key is an error",
			key:       "yesterday",
			now:       "2026-12-11T10:00:00Z",
			zone:      "UTC",
			wantError: true,
		},
		{
			name:      "bad zone is an error",
			key:       "this_month",
			now:       "2026-12-11T10:00:00Z",
			zone:      "Mars/Olympus",
			wantError: true,
		},
		{
			name:      "bad zone is an error for the empty key too",
			key:       "",
			now:       "2026-12-11T10:00:00Z",
			zone:      "Mars/Olympus",
			wantError: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			now := mustTime(t, tc.now)
			storePeriod, view, err := resolveUsagePeriod(tc.key, now, tc.zone)
			if tc.wantError {
				if err == nil {
					t.Fatalf("resolveUsagePeriod(%q, %s, %q) returned no error", tc.key, tc.now, tc.zone)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveUsagePeriod: %v", err)
			}
			if view.Key != tc.wantKey {
				t.Errorf("Key = %q, want %q", view.Key, tc.wantKey)
			}
			if view.From != tc.wantDays[0] || view.To != tc.wantDays[1] {
				t.Errorf("view days = %s..%s, want %s..%s (inclusive)", view.From, view.To, tc.wantDays[0], tc.wantDays[1])
			}
			if !storePeriod.From.Equal(mustTime(t, tc.wantFrom)) {
				t.Errorf("From = %s, want %s", storePeriod.From.UTC().Format(time.RFC3339), tc.wantFrom)
			}
			if !storePeriod.To.Equal(mustTime(t, tc.wantTo)) {
				t.Errorf("To = %s, want %s", storePeriod.To.UTC().Format(time.RFC3339), tc.wantTo)
			}
			if storePeriod.Zone != tc.zone {
				t.Errorf("Zone = %q, want %q", storePeriod.Zone, tc.zone)
			}
		})
	}
}

func TestProjectedMonthUSD(t *testing.T) {
	cases := []struct {
		name  string
		spent float64
		now   string
		zone  string
		want  float64
	}{
		{"last day of December in UTC, elapsed counts today", 100, "2026-12-31T10:00:00Z", "UTC", 100.00},
		{"Dec 31 23:30 UTC is already Jan 1 in Jerusalem, so the month is at its first day", 3, "2026-12-31T23:30:00Z", "Asia/Jerusalem", 93.00},
		{"the same instant in UTC is still Dec 31", 3, "2026-12-31T23:30:00Z", "UTC", 3.00},
		{"the first of the month projects from one day", 3, "2027-01-01T12:00:00Z", "UTC", 93.00},
		{"a leap February uses 29 days", 29, "2028-02-10T12:00:00Z", "UTC", 84.10},
		{"result is rounded to cents", 10, "2026-12-11T12:00:00Z", "UTC", 28.18},
		{"no spend projects to zero on the first", 0, "2027-01-01T12:00:00Z", "UTC", 0},
		{"no spend projects to zero mid-month", 0, "2026-12-11T12:00:00Z", "UTC", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := projectedMonthUSD(tc.spent, mustTime(t, tc.now), tc.zone)
			if err != nil {
				t.Fatalf("projectedMonthUSD: %v", err)
			}
			if math.Abs(got-tc.want) > 1e-9 {
				t.Fatalf("projectedMonthUSD = %v, want %v", got, tc.want)
			}
		})
	}

	t.Run("bad zone is an error", func(t *testing.T) {
		if _, err := projectedMonthUSD(1, mustTime(t, "2026-12-11T12:00:00Z"), "Mars/Olympus"); err == nil {
			t.Fatal("projectedMonthUSD with a bad zone returned no error")
		}
	})
}

// readCategoryWant names the category of every pattern on the gate's
// allow-list, so a route allowed later without a category fails the test below.
var readCategoryWant = map[string]string{
	"GET /api/v1/runs/{id}/log":             "logs",
	"GET /api/v1/runs":                      "runs",
	"GET /api/v1/runs/{id}":                 "runs",
	"GET /api/v1/runs/{id}/plan":            "runs",
	"GET /api/v1/runs/{id}/changes":         "runs",
	"GET /api/v1/runs/{id}/blockers":        "runs",
	"GET /api/v1/approvals":                 "runs",
	"GET /api/v1/step-approvals":            "runs",
	"GET /api/v1/runs/{id}/step-approvals":  "runs",
	"GET /api/v1/queue":                     "runs",
	"GET /api/v1/jobs":                      "definitions",
	"GET /api/v1/jobs/{id}":                 "definitions",
	"GET /api/v1/jobs/{id}/versions":        "definitions",
	"GET /api/v1/jobs/{id}/triggers":        "definitions",
	"GET /api/v1/jobs/{id}/triggers/{name}": "definitions",
	"GET /api/v1/folders":                   "definitions",
	"GET /api/v1/inventory":                 "definitions",
	"GET /api/v1/inventory/services/{name}": "definitions",
	"GET /api/v1/services/{name}":           "definitions",
	"GET /api/v1/schedules":                 "definitions",
	"GET /api/v1/schedules/{id}":            "definitions",
	"GET /api/v1/freezes":                   "definitions",
	"GET /api/v1/me":                        "other",
	"GET /api/v1/analytics/overview":        "other",
	"GET /api/v1/versions/running":          "other",
	"GET /api/v1/settings/general":          "other",
	"GET /api/v1/admin/audit":               "other",

	"GET /api/v1/services/{name}/live/logs":          "logs",
	"GET /api/v1/services/{name}/live/health":        "other",
	"GET /api/v1/services/{name}/live/stopped-tasks": "other",
}

func TestReadCategory(t *testing.T) {
	for pattern := range assistantAllowed {
		if _, ok := readCategoryWant[pattern]; !ok {
			t.Errorf("%q is allowed for the assistant but has no expected read category", pattern)
		}
	}
	for pattern, want := range readCategoryWant {
		t.Run(pattern, func(t *testing.T) {
			if !assistantAllowed[pattern] {
				t.Fatalf("%q is not on assistantAllowed", pattern)
			}
			if got := readCategory(pattern); got != want {
				t.Fatalf("readCategory(%q) = %q, want %q", pattern, got, want)
			}
		})
	}
	if got := readCategory(""); got != "other" {
		t.Errorf("readCategory(\"\") = %q, want other", got)
	}
}

func TestUsageAlerts(t *testing.T) {
	ptr := func(v float64) *float64 { return &v }

	cases := []struct {
		name string
		in   usageAlertInput
		want []assistantAlert
	}{
		{
			name: "empty input gives an empty, non-nil list",
			in:   usageAlertInput{},
			want: []assistantAlert{},
		},
		{
			name: "a slot with no price is a price_missing error",
			in: usageAlertInput{PriceSlots: []priceSlotState{
				{Slot: "fast", Model: "anthropic.claude-haiku-5-5", State: store.PriceStateMissing},
				{Slot: "deep", Model: "anthropic.claude-sonnet-5-5", State: store.PriceStateLive},
			}},
			want: []assistantAlert{{Kind: alertPriceMissing, Severity: "error", Slot: "fast", Model: "anthropic.claude-haiku-5-5"}},
		},
		{
			name: "a stale price is a price_stale warning; free and live raise nothing",
			in: usageAlertInput{PriceSlots: []priceSlotState{
				{Slot: "fast", Model: "scripted", State: store.PriceStateFree},
				{Slot: "deep", Model: "anthropic.claude-sonnet-5-5", State: store.PriceStateStale},
			}},
			want: []assistantAlert{{Kind: alertPriceStale, Severity: "warning", Slot: "deep", Model: "anthropic.claude-sonnet-5-5"}},
		},
		{
			name: "price alerts come first, missing before stale",
			in: usageAlertInput{
				MonthlyCapUSD: 100, ProjectedUSD: ptr(120),
				PriceSlots: []priceSlotState{
					{Slot: "fast", Model: "a", State: store.PriceStateStale},
					{Slot: "deep", Model: "b", State: store.PriceStateMissing},
				},
			},
			want: []assistantAlert{
				{Kind: alertPriceMissing, Severity: "error", Slot: "deep", Model: "b"},
				{Kind: alertPriceStale, Severity: "warning", Slot: "fast", Model: "a"},
				{Kind: alertOverPace, Severity: "warning", ProjectedUSD: 120},
			},
		},
		{
			name: "projected spend over the cap is an over_pace warning",
			in:   usageAlertInput{MonthlyCapUSD: 100, ProjectedUSD: ptr(120)},
			want: []assistantAlert{{Kind: alertOverPace, Severity: "warning", ProjectedUSD: 120}},
		},
		{
			name: "projected spend equal to the cap is not an alert",
			in:   usageAlertInput{MonthlyCapUSD: 100, ProjectedUSD: ptr(100)},
			want: []assistantAlert{},
		},
		{
			name: "no cap set means no over_pace",
			in:   usageAlertInput{MonthlyCapUSD: 0, ProjectedUSD: ptr(50)},
			want: []assistantAlert{},
		},
		{
			name: "no projection (not this month) means no over_pace",
			in:   usageAlertInput{MonthlyCapUSD: 100},
			want: []assistantAlert{},
		},
		{
			name: "one day with 10 errors and at least half of them is an error_burst",
			in: usageAlertInput{ErrorsByDay: []dayCount{
				{Day: "2026-12-10", Count: 4},
				{Day: "2026-12-11", Count: 12},
			}},
			want: []assistantAlert{{Kind: alertErrorBurst, Severity: "error", Day: "2026-12-11", Count: 12}},
		},
		{
			name: "exactly half of the errors on one day is still an error_burst",
			in: usageAlertInput{ErrorsByDay: []dayCount{
				{Day: "2026-12-10", Count: 10},
				{Day: "2026-12-11", Count: 5},
				{Day: "2026-12-12", Count: 5},
			}},
			want: []assistantAlert{{Kind: alertErrorBurst, Severity: "error", Day: "2026-12-10", Count: 10}},
		},
		{
			name: "9 errors on the busiest day is not an error_burst",
			in: usageAlertInput{ErrorsByDay: []dayCount{
				{Day: "2026-12-11", Count: 9},
			}},
			want: []assistantAlert{},
		},
		{
			name: "a day with 10 errors that is under half of all errors is not an error_burst",
			in: usageAlertInput{ErrorsByDay: []dayCount{
				{Day: "2026-12-10", Count: 10},
				{Day: "2026-12-11", Count: 6},
				{Day: "2026-12-12", Count: 6},
			}},
			want: []assistantAlert{},
		},
		{
			name: "two days tied for the most errors is not an error_burst (no single day)",
			in: usageAlertInput{ErrorsByDay: []dayCount{
				{Day: "2026-12-10", Count: 10},
				{Day: "2026-12-11", Count: 10},
			}},
			want: []assistantAlert{},
		},
		{
			name: "a person with exactly 3 limit hits is a limit_reached warning",
			in: usageAlertInput{LimitHits7d: []personCount{
				{UserID: 7, Name: "Ada", Count: 3},
			}},
			want: []assistantAlert{{Kind: alertLimitReached, Severity: "warning", UserID: 7, Name: "Ada", Count: 3}},
		},
		{
			name: "people under 3 limit hits are skipped",
			in: usageAlertInput{LimitHits7d: []personCount{
				{UserID: 2, Name: "Ben", Count: 2},
			}},
			want: []assistantAlert{},
		},
		{
			name: "limit_reached keeps at most three people, most hits first",
			in: usageAlertInput{LimitHits7d: []personCount{
				{UserID: 1, Name: "Ada", Count: 5},
				{UserID: 2, Name: "Ben", Count: 2},
				{UserID: 3, Name: "Cy", Count: 3},
				{UserID: 4, Name: "Dee", Count: 9},
				{UserID: 5, Name: "Eve", Count: 4},
			}},
			want: []assistantAlert{
				{Kind: alertLimitReached, Severity: "warning", UserID: 4, Name: "Dee", Count: 9},
				{Kind: alertLimitReached, Severity: "warning", UserID: 1, Name: "Ada", Count: 5},
				{Kind: alertLimitReached, Severity: "warning", UserID: 5, Name: "Eve", Count: 4},
			},
		},
		{
			name: "all three kinds come in the order over_pace, error_burst, limit_reached",
			in: usageAlertInput{
				MonthlyCapUSD: 50,
				ProjectedUSD:  ptr(80),
				ErrorsByDay:   []dayCount{{Day: "2026-12-11", Count: 11}},
				LimitHits7d:   []personCount{{UserID: 9, Name: "Fay", Count: 4}},
			},
			want: []assistantAlert{
				{Kind: alertOverPace, Severity: "warning", ProjectedUSD: 80},
				{Kind: alertErrorBurst, Severity: "error", Day: "2026-12-11", Count: 11},
				{Kind: alertLimitReached, Severity: "warning", UserID: 9, Name: "Fay", Count: 4},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := usageAlerts(tc.in)
			if got == nil {
				t.Fatal("usageAlerts returned nil, want a non-nil slice")
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("usageAlerts = %+v, want %+v", got, tc.want)
			}
		})
	}
}
