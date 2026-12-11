package api

import (
	"errors"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

var errUsageCalcTODO = errors.New("api: assistant usage calculation not implemented")

// resolveUsagePeriod turns a ?period= key into its range in zone; "" is
// this_month. this_month and last_month are calendar months; 7d and 30d end
// at the end of today and start 7 or 30 local days earlier, today included.
func resolveUsagePeriod(key string, now time.Time, zone string) (store.AssistantPeriod, assistantUsagePeriod, error) {
	return store.AssistantPeriod{}, assistantUsagePeriod{}, errUsageCalcTODO
}

// projectedMonthUSD extends this month's spend at its pace so far to the
// whole month: spent / elapsed days * days in month, elapsed counting today.
func projectedMonthUSD(spentUSD float64, now time.Time, zone string) (float64, error) {
	return 0, errUsageCalcTODO
}

// readCategory puts an assistant.read route pattern in logs, runs,
// definitions or other.
func readCategory(route string) string {
	return "other"
}

// usageAlerts derives the alerts of the usage screen, in the order
// over_pace, error_burst, limit_reached (most hits first).
func usageAlerts(in usageAlertInput) []assistantAlert {
	return nil
}

// usageAlertInput is what usageAlerts needs.
type usageAlertInput struct {
	MonthlyCapUSD float64
	ProjectedUSD  *float64
	ErrorsByDay   []dayCount // the period's errors per local day
	LimitHits7d   []personCount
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
