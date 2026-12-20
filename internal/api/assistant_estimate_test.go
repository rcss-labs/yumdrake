package api

import (
	"math"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

func TestAssistantEstimateProjectsTheMonthPerSlot(t *testing.T) {
	// Day 10 of a 30-day month: three times what is booked so far.
	now := time.Date(2026, time.June, 10, 12, 0, 0, 0, time.UTC)
	tasks := []store.AssistantTaskUsage{
		{Task: "ask", Answers: 20, CostMicros: 2_000_000},
		{Task: "plan_summary", Answers: 10, CostMicros: 1_000_000},
		{Task: "explain_failure", Answers: 4, CostMicros: 4_000_000},
		{Task: "weekly_digest", Answers: 1, CostMicros: 500_000},
		{Task: "palette_ask", Answers: 5, CostMicros: 500_000},
	}
	got, err := buildAssistantEstimate(tasks, now, "UTC")
	if err != nil {
		t.Fatalf("buildAssistantEstimate: %v", err)
	}
	if len(got.Slots) != 2 || got.Slots[0].Slot != "fast" || got.Slots[1].Slot != "deep" {
		t.Fatalf("slots = %+v, want fast then deep", got.Slots)
	}
	// Fast: ask, plan_summary, weekly_digest and palette_ask. Deep: explain_failure.
	if fast := got.Slots[0]; fast.Answers != 108 || math.Abs(fast.USD-12) > 1e-9 {
		t.Errorf("fast = %+v, want 108 answers and $12", fast)
	}
	if deep := got.Slots[1]; deep.Answers != 12 || math.Abs(deep.USD-12) > 1e-9 {
		t.Errorf("deep = %+v, want 12 answers and $12", deep)
	}
	if math.Abs(got.TotalUSD-24) > 1e-9 {
		t.Errorf("total = %v, want 24", got.TotalUSD)
	}
}

func TestAssistantEstimateWithNoUseIsZeroNotAbsent(t *testing.T) {
	got, err := buildAssistantEstimate(nil, time.Date(2026, time.June, 10, 0, 0, 0, 0, time.UTC), "UTC")
	if err != nil {
		t.Fatalf("buildAssistantEstimate: %v", err)
	}
	if got.TotalUSD != 0 || len(got.Slots) != 2 {
		t.Errorf("estimate = %+v, want zero over both slots", got)
	}
}
