//go:build integration

package store

import (
	"context"
	"testing"
	"time"
)

func TestAssistantErrorsByDay(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	jerusalem, err := time.LoadLocation("Asia/Jerusalem")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	insertUsageRows(t, pool,
		// Jerusalem is UTC+3 in June: 20:30 UTC is 23:30 on June 1; 21:30 UTC is 00:30 on June 2.
		usageRow{id: 6101, userID: 6001, started: usageUTC(time.June, 1, 20, 30), outcome: OutcomeError},
		usageRow{id: 6102, userID: 6001, started: usageUTC(time.June, 1, 21, 30), outcome: OutcomeError},
		usageRow{id: 6103, userID: 6002, started: usageUTC(time.June, 1, 23, 0), outcome: OutcomeError},
		usageRow{id: 6104, userID: 6002, started: usageUTC(time.June, 1, 23, 5), outcome: OutcomeDone},
		usageRow{id: 6105, userID: 6002, started: usageUTC(time.June, 1, 23, 6), outcome: OutcomeTimeout},
		// Outside the period.
		usageRow{id: 6106, userID: 6002, started: usageUTC(time.June, 5, 12, 0), outcome: OutcomeError},
	)
	period := AssistantPeriod{
		From: time.Date(2031, time.June, 1, 0, 0, 0, 0, jerusalem),
		To:   time.Date(2031, time.June, 4, 0, 0, 0, 0, jerusalem),
		Zone: "Asia/Jerusalem",
	}
	got, err := AssistantErrorsByDay(ctx, pool, period)
	if err != nil {
		t.Fatalf("AssistantErrorsByDay: %v", err)
	}
	want := []AssistantDayErrors{
		{Day: time.Date(2031, time.June, 1, 0, 0, 0, 0, jerusalem), Count: 1},
		{Day: time.Date(2031, time.June, 2, 0, 0, 0, 0, jerusalem), Count: 2},
	}
	if len(got) != len(want) {
		t.Fatalf("days = %v; want %v", got, want)
	}
	for i := range want {
		if !got[i].Day.Equal(want[i].Day) || got[i].Count != want[i].Count {
			t.Errorf("day %d = %v; want %v", i, got[i], want[i])
		}
	}
}

func TestAssistantErrorsByDayNone(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	got, err := AssistantErrorsByDay(context.Background(), pool, AssistantPeriod{
		From: time.Date(2032, time.June, 1, 0, 0, 0, 0, time.UTC),
		To:   time.Date(2032, time.June, 8, 0, 0, 0, 0, time.UTC),
		Zone: "UTC",
	})
	if err != nil || len(got) != 0 {
		t.Fatalf("AssistantErrorsByDay = %v, %v; want none", got, err)
	}
}
