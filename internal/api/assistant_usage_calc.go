package api

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	errorBurstMinErrors = 10
	limitAlertMinHits   = 3
	limitAlertMaxPeople = 3
	usageDayLayout      = "2006-01-02"
)

// resolveUsagePeriod turns a ?period= key into its range in zone; "" is
// this_month. this_month and last_month are calendar months; 7d and 30d end
// at the end of today and start 7 or 30 local days earlier, today included.
func resolveUsagePeriod(key string, now time.Time, zone string) (store.AssistantPeriod, assistantUsagePeriod, error) {
	if key == "" {
		key = periodThisMonth
	}
	var from, to time.Time
	var err error
	switch key {
	case periodThisMonth:
		from, err = monthStart(now, zone)
		to = from.AddDate(0, 1, 0)
	case periodLastMonth:
		to, err = monthStart(now, zone)
		from = to.AddDate(0, -1, 0)
	case period7Days, period30Days:
		var today time.Time
		today, err = dayStart(now, zone)
		back := 6
		if key == period30Days {
			back = 29
		}
		from = today.AddDate(0, 0, -back)
		to = today.AddDate(0, 0, 1)
	default:
		return store.AssistantPeriod{}, assistantUsagePeriod{}, fmt.Errorf("api: unknown usage period %q", key)
	}
	if err != nil {
		return store.AssistantPeriod{}, assistantUsagePeriod{}, err
	}
	view := assistantUsagePeriod{
		Key:  key,
		From: from.Format(usageDayLayout),
		To:   to.AddDate(0, 0, -1).Format(usageDayLayout),
	}
	return store.AssistantPeriod{From: from, To: to, Zone: zone}, view, nil
}

// projectedMonthUSD extends this month's spend at its pace so far to the
// whole month: spent / elapsed days * days in month, elapsed counting today.
func projectedMonthUSD(spentUSD float64, now time.Time, zone string) (float64, error) {
	monthFirst, err := monthStart(now, zone)
	if err != nil {
		return 0, err
	}
	elapsedDays := now.In(monthFirst.Location()).Day()
	daysInMonth := monthFirst.AddDate(0, 1, -1).Day()
	projected := spentUSD / float64(elapsedDays) * float64(daysInMonth)
	return math.Round(projected*100) / 100, nil
}

// readCategory puts the route pattern the gate wrote into an assistant.read
// audit entry ("GET /api/v1/runs/{id}/log") in logs, runs, definitions or
// other. The run log is logs; the other run, approval and queue reads are
// runs; jobs, inventory, folders, services, schedules and freezes are
// definitions. A pattern it does not know is other.
func readCategory(pattern string) string {
	path := pattern
	if _, rest, found := strings.Cut(pattern, " "); found {
		path = rest
	}
	resource, _, _ := strings.Cut(strings.TrimPrefix(path, "/api/v1/"), "/")
	switch resource {
	case "runs":
		if strings.HasSuffix(path, "/log") {
			return "logs"
		}
		return "runs"
	case "approvals", "step-approvals", "queue":
		return "runs"
	case "services":
		// The live reads of a service in AWS: its logs count as logs, its
		// health and stopped tasks as other; the service page is a definition.
		switch {
		case strings.HasSuffix(path, "/live/logs"):
			return "logs"
		case strings.Contains(path, "/live/"):
			return "other"
		}
		return "definitions"
	case "jobs", "inventory", "folders", "schedules", "freezes":
		return "definitions"
	default:
		return "other"
	}
}

// usageAlerts derives the alerts of the usage screen, in the order price_missing, price_stale, over_pace,
// error_burst, limit_reached (most hits first). It never returns nil.
func usageAlerts(in usageAlertInput) []assistantAlert {
	alerts := []assistantAlert{}
	for _, state := range []string{store.PriceStateMissing, store.PriceStateStale} {
		for _, slot := range in.PriceSlots {
			if slot.State != state {
				continue
			}
			if state == store.PriceStateMissing {
				alerts = append(alerts, assistantAlert{Kind: alertPriceMissing, Severity: "error", Slot: slot.Slot, Model: slot.Model})
			} else {
				alerts = append(alerts, assistantAlert{Kind: alertPriceStale, Severity: "warning", Slot: slot.Slot, Model: slot.Model})
			}
		}
	}
	if in.ProjectedUSD != nil && in.MonthlyCapUSD > 0 && *in.ProjectedUSD > in.MonthlyCapUSD {
		alerts = append(alerts, assistantAlert{Kind: alertOverPace, Severity: "warning", ProjectedUSD: *in.ProjectedUSD})
	}
	if burst, ok := errorBurstDay(in.ErrorsByDay); ok {
		alerts = append(alerts, assistantAlert{Kind: alertErrorBurst, Severity: "error", Day: burst.Day, Count: burst.Count})
	}
	people := []personCount{}
	for _, person := range in.LimitHits7d {
		if person.Count >= limitAlertMinHits {
			people = append(people, person)
		}
	}
	// Ties on hits are ordered by name, then id, so the list is stable.
	slices.SortFunc(people, func(a, b personCount) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), strings.Compare(a.Name, b.Name), cmp.Compare(a.UserID, b.UserID))
	})
	for _, person := range people[:min(len(people), limitAlertMaxPeople)] {
		alerts = append(alerts, assistantAlert{
			Kind:     alertLimitReached,
			Severity: "warning",
			UserID:   person.UserID,
			Name:     person.Name,
			Count:    person.Count,
		})
	}
	return alerts
}

// errorBurstDay returns the one day with the most errors when that day has
// at least errorBurstMinErrors and at least half of all the period's errors.
// A tie for the most errors names no single day, so it is not a burst.
func errorBurstDay(days []dayCount) (dayCount, bool) {
	var total int64
	var top dayCount
	topDays := 0
	for _, day := range days {
		total += day.Count
		switch {
		case day.Count > top.Count:
			top, topDays = day, 1
		case day.Count == top.Count:
			topDays++
		}
	}
	if topDays != 1 || top.Count < errorBurstMinErrors || 2*top.Count < total {
		return dayCount{}, false
	}
	return top, true
}

// usageAlertInput is what usageAlerts needs.
type usageAlertInput struct {
	MonthlyCapUSD float64
	ProjectedUSD  *float64
	ErrorsByDay   []dayCount // the period's errors per local day
	LimitHits7d   []personCount
	PriceSlots    []priceSlotState // the state of each slot's price
}

// priceSlotState is the state of one slot's price (store.PriceStateLive and the others).
type priceSlotState struct {
	Slot  string
	Model string
	State string
}

type dayCount struct {
	Day   string
	Count int64
}

type personCount struct {
	UserID int64
	Name   string
	Count  int64
}
