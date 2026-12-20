package api

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// dayStart returns 00:00 of now's day in the given time zone.
func dayStart(now time.Time, zone string) (time.Time, error) {
	location, err := time.LoadLocation(zone)
	if err != nil {
		return time.Time{}, err
	}
	local := now.In(location)
	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, location), nil
}

// monthStart returns 00:00 of the first day of now's month in the given time zone.
func monthStart(now time.Time, zone string) (time.Time, error) {
	location, err := time.LoadLocation(zone)
	if err != nil {
		return time.Time{}, err
	}
	local := now.In(location)
	return time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, location), nil
}

// nextDayStart returns 00:00 of the day after now in the given time zone: when a day's allowance resets.
func nextDayStart(now time.Time, zone string) (time.Time, error) {
	start, err := dayStart(now, zone)
	if err != nil {
		return time.Time{}, err
	}
	return time.Date(start.Year(), start.Month(), start.Day()+1, 0, 0, 0, 0, start.Location()), nil
}

// nextMonthStart returns 00:00 of the first day of the month after now's in the given time zone: when the month's
// budget resets.
func nextMonthStart(now time.Time, zone string) (time.Time, error) {
	start, err := monthStart(now, zone)
	if err != nil {
		return time.Time{}, err
	}
	return time.Date(start.Year(), start.Month()+1, 1, 0, 0, 0, 0, start.Location()), nil
}

// allowance is how many units a person may still spend on one answer, and
// why no more may be spent when Refusal is set.
type allowance struct {
	MaxUnits int64
	Refusal  string
}

// budgetAllowance checks the monthly limit first, then the daily one. The monthly limit is checked against the cost
// booked so far, which needs no price at the time of the check.
func budgetAllowance(b store.AssistantBudget, usedToday, monthCostMicros int64) allowance {
	if b.MonthlyUSD > 0 && monthCostMicros >= int64(b.MonthlyUSD*1e6) {
		return allowance{MaxUnits: 0, Refusal: "month"}
	}
	if usedToday >= b.DailyUnits {
		return allowance{MaxUnits: 0, Refusal: "day"}
	}
	return allowance{MaxUnits: min(b.DailyUnits-usedToday, b.TurnUnits), Refusal: ""}
}

// budgetMessage tells the person why the assistant refused and when it resets.
func budgetMessage(refusal string, b store.AssistantBudget, resetAt time.Time) string {
	if refusal == "month" {
		return fmt.Sprintf("The assistant's monthly budget ($%s) is used up. It resets on %s.",
			groupThousands(int64(b.MonthlyUSD)), resetAt.Format("2 Jan"))
	}
	return fmt.Sprintf("You have used today's assistant allowance (%s units). It resets at 00:00 on %s.",
		groupThousands(b.DailyUnits), resetAt.Format("2 Jan"))
}

func groupThousands(value int64) string {
	digits := strconv.FormatInt(value, 10)
	var out strings.Builder
	for i, c := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			out.WriteByte(',')
		}
		out.WriteRune(c)
	}
	return out.String()
}
