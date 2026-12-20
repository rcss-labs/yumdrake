//go:build integration

package store

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// usageRow is one assistant request written for a usage test. A zero took
// leaves the request without ended_at.
type usageRow struct {
	id      int
	userID  int64
	started time.Time
	took    time.Duration
	outcome string
	task    string
	model   string
	in, out int64
	cost    int64
}

var usageOutcomes = []string{OutcomeOpen, OutcomeDone, OutcomeError, OutcomeCancelled, OutcomeBudget, OutcomeTimeout}

func usageID(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

func usageUTC(month time.Month, day, hour, minute int) time.Time {
	return time.Date(2031, month, day, hour, minute, 0, 0, time.UTC)
}

// usageMonth is one calendar month of 2031 in UTC.
func usageMonth(month time.Month) AssistantPeriod {
	return AssistantPeriod{
		From: time.Date(2031, month, 1, 0, 0, 0, 0, time.UTC),
		To:   time.Date(2031, month+1, 1, 0, 0, 0, 0, time.UTC),
		Zone: "UTC",
	}
}

func insertUsageRows(t *testing.T, pool *pgxpool.Pool, rows ...usageRow) {
	t.Helper()
	for _, row := range rows {
		task := row.task
		if task == "" {
			task = "ask"
		}
		model := row.model
		if model == "" {
			model = "fast"
		}
		r := AssistantRequest{
			ID: usageID(row.id), UserID: row.userID, StartedAt: row.started, Task: task,
			Provider: ProviderFake, Model: model, UnitsIn: row.in, UnitsOut: row.out,
			CostMicros: row.cost, Outcome: row.outcome,
		}
		if row.took > 0 {
			ended := row.started.Add(row.took)
			r.EndedAt = &ended
		}
		if err := InsertAssistantRequest(context.Background(), pool, r); err != nil {
			t.Fatalf("InsertAssistantRequest(%d): %v", row.id, err)
		}
	}
}

func insertUsageRead(t *testing.T, pool *pgxpool.Pool, at time.Time, detail string) {
	t.Helper()
	if err := InsertAudit(context.Background(), pool, AuditEntry{
		At: at, Actor: "tester", Action: "assistant.read", TargetType: "assistant_request",
		Detail: json.RawMessage(detail),
	}); err != nil {
		t.Fatalf("InsertAudit(assistant.read): %v", err)
	}
}

func TestAssistantUsageTotals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	insertUsageRows(t, pool,
		usageRow{id: 1, userID: 9101, started: usageUTC(time.March, 5, 10, 0), took: time.Second, outcome: OutcomeDone, in: 100, out: 50, cost: 1000},
		usageRow{id: 2, userID: 9101, started: usageUTC(time.March, 5, 11, 0), took: 2 * time.Second, outcome: OutcomeDone, in: 10, cost: 100},
		usageRow{id: 3, userID: 9102, started: usageUTC(time.March, 6, 9, 0), took: 3 * time.Second, outcome: OutcomeError},
		usageRow{id: 4, userID: 9102, started: usageUTC(time.March, 6, 10, 0), took: 4 * time.Second, outcome: OutcomeCancelled, in: 5, out: 5, cost: 50},
		usageRow{id: 5, userID: 9102, started: usageUTC(time.March, 7, 10, 0), took: 10 * time.Second, outcome: OutcomeDone, in: 1, out: 1, cost: 10},
		usageRow{id: 6, userID: 9101, started: usageUTC(time.March, 8, 10, 0), outcome: OutcomeOpen, in: 2, out: 2, cost: 20},
		usageRow{id: 7, userID: 9102, started: usageUTC(time.March, 1, 0, 0), outcome: OutcomeBudget},
		usageRow{id: 8, userID: 9101, started: usageUTC(time.April, 1, 0, 0), took: time.Second, outcome: OutcomeDone, cost: 99999},
	)

	got, err := AssistantUsageTotalsFor(ctx, pool, usageMonth(time.March))
	if err != nil {
		t.Fatalf("AssistantUsageTotalsFor: %v", err)
	}
	if got.Answers != 7 || got.UnitsIn != 118 || got.UnitsOut != 58 || got.CostMicros != 1180 || got.ActivePeople != 2 {
		t.Errorf("totals = answers %d, in %d, out %d, cost %d, people %d; want 7, 118, 58, 1180, 2",
			got.Answers, got.UnitsIn, got.UnitsOut, got.CostMicros, got.ActivePeople)
	}
	wantOutcomes := map[string]int64{OutcomeDone: 3, OutcomeError: 1, OutcomeCancelled: 1, OutcomeOpen: 1, OutcomeBudget: 1, OutcomeTimeout: 0}
	if len(got.Outcomes) != len(usageOutcomes) {
		t.Errorf("Outcomes has %d keys; want %d", len(got.Outcomes), len(usageOutcomes))
	}
	for outcome, want := range wantOutcomes {
		if got.Outcomes[outcome] != want {
			t.Errorf("Outcomes[%q] = %d; want %d", outcome, got.Outcomes[outcome], want)
		}
	}
	// The ended durations are 1, 2, 3, 4 and 10 seconds; the open and budget rows are left out.
	if math.Abs(got.MedianSeconds-3) > 1e-9 || math.Abs(got.P90Seconds-7.6) > 1e-9 {
		t.Errorf("median, p90 = %v, %v; want 3, 7.6", got.MedianSeconds, got.P90Seconds)
	}

	empty, err := AssistantUsageTotalsFor(ctx, pool, usageMonth(time.July))
	if err != nil {
		t.Fatalf("AssistantUsageTotalsFor(empty): %v", err)
	}
	if empty.Answers != 0 || empty.UnitsIn != 0 || empty.UnitsOut != 0 || empty.CostMicros != 0 ||
		empty.ActivePeople != 0 || empty.MedianSeconds != 0 || empty.P90Seconds != 0 {
		t.Errorf("empty period totals = %+v; want all zero", empty)
	}
	if len(empty.Outcomes) != len(usageOutcomes) {
		t.Errorf("empty period Outcomes has %d keys; want %d", len(empty.Outcomes), len(usageOutcomes))
	}
	for _, outcome := range usageOutcomes {
		if v, ok := empty.Outcomes[outcome]; !ok || v != 0 {
			t.Errorf("empty period Outcomes[%q] = %d, present %v; want 0, present", outcome, v, ok)
		}
	}
}

// A weekly digest is booked under user 0, which is no person: its cost counts
// in the totals, but it is not an active person.
func TestAssistantUsageCountsNoPersonForDigests(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	insertUsageRows(t, pool,
		usageRow{id: 101, userID: 9201, started: usageUTC(time.March, 5, 10, 0), took: time.Second, outcome: OutcomeDone, in: 100, out: 50, cost: 1000},
		usageRow{id: 102, userID: 0, task: "weekly_digest", started: usageUTC(time.March, 5, 11, 0), took: time.Second, outcome: OutcomeDone, in: 10, out: 5, cost: 200},
	)

	got, err := AssistantUsageTotalsFor(context.Background(), pool, usageMonth(time.March))
	if err != nil {
		t.Fatalf("AssistantUsageTotalsFor: %v", err)
	}
	if got.Answers != 2 || got.UnitsIn != 110 || got.UnitsOut != 55 || got.CostMicros != 1200 {
		t.Errorf("totals = answers %d, in %d, out %d, cost %d; want 2, 110, 55, 1200 (digest included)",
			got.Answers, got.UnitsIn, got.UnitsOut, got.CostMicros)
	}
	if got.ActivePeople != 1 {
		t.Errorf("ActivePeople = %d; want 1 (user 0 is not a person)", got.ActivePeople)
	}
}

func TestAssistantDailyUsageZone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	jerusalem, err := time.LoadLocation("Asia/Jerusalem")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	insertUsageRows(t, pool,
		// 21:30 UTC is 23:30 in Jerusalem on March 1: it belongs to March 1.
		usageRow{id: 1, userID: 9201, started: usageUTC(time.March, 1, 21, 30), outcome: OutcomeDone, in: 1, out: 2, cost: 200},
		// 22:30 UTC is 00:30 in Jerusalem on March 2: it belongs to March 2.
		usageRow{id: 2, userID: 9201, started: usageUTC(time.March, 1, 22, 30), outcome: OutcomeDone, in: 10, out: 20, cost: 500},
		// 22:00 UTC on March 3 is local midnight of March 4, outside the period.
		usageRow{id: 3, userID: 9201, started: usageUTC(time.March, 3, 22, 0), outcome: OutcomeDone, cost: 99999},
	)

	period := AssistantPeriod{
		From: time.Date(2031, time.March, 1, 0, 0, 0, 0, jerusalem),
		To:   time.Date(2031, time.March, 4, 0, 0, 0, 0, jerusalem),
		Zone: "Asia/Jerusalem",
	}
	days, err := AssistantDailyUsage(ctx, pool, period, nil)
	if err != nil {
		t.Fatalf("AssistantDailyUsage: %v", err)
	}
	if len(days) != 3 {
		t.Fatalf("got %d days; want 3 (March 1 to 3, zeros included)", len(days))
	}
	wantAnswers := []int64{1, 1, 0}
	wantCost := []int64{200, 500, 0}
	wantUnits := []int64{3, 30, 0}
	for i, d := range days {
		wantDay := time.Date(2031, time.March, 1+i, 0, 0, 0, 0, jerusalem)
		if !d.Day.Equal(wantDay) {
			t.Errorf("days[%d].Day = %v; want %v", i, d.Day, wantDay)
		}
		if d.Answers != wantAnswers[i] || d.CostMicros != wantCost[i] || d.Units != wantUnits[i] {
			t.Errorf("days[%d] = answers %d, cost %d, units %d; want %d, %d, %d",
				i, d.Answers, d.CostMicros, d.Units, wantAnswers[i], wantCost[i], wantUnits[i])
		}
	}
}

func TestAssistantDailyUsageUsers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	insertUsageRows(t, pool,
		usageRow{id: 1, userID: 9301, started: usageUTC(time.March, 5, 10, 0), outcome: OutcomeDone, cost: 100},
		usageRow{id: 2, userID: 9302, started: usageUTC(time.March, 5, 11, 0), outcome: OutcomeDone, cost: 200},
	)
	march := usageMonth(time.March)

	all, err := AssistantDailyUsage(ctx, pool, march, nil)
	if err != nil {
		t.Fatalf("AssistantDailyUsage(nil): %v", err)
	}
	if len(all) != 31 {
		t.Fatalf("got %d days; want 31", len(all))
	}
	if all[4].CostMicros != 300 || all[4].Answers != 2 {
		t.Errorf("everyone on March 5 = cost %d, answers %d; want 300, 2", all[4].CostMicros, all[4].Answers)
	}

	one, err := AssistantDailyUsage(ctx, pool, march, []int64{9301})
	if err != nil {
		t.Fatalf("AssistantDailyUsage([9301]): %v", err)
	}
	if one[4].CostMicros != 100 || one[4].Answers != 1 {
		t.Errorf("person 9301 on March 5 = cost %d, answers %d; want 100, 1", one[4].CostMicros, one[4].Answers)
	}

	none, err := AssistantDailyUsage(ctx, pool, march, []int64{})
	if err != nil {
		t.Fatalf("AssistantDailyUsage([]): %v", err)
	}
	if len(none) != 31 {
		t.Fatalf("empty user list gave %d days; want 31", len(none))
	}
	for _, d := range none {
		if d.Answers != 0 || d.CostMicros != 0 {
			t.Fatalf("empty user list counted %+v; want zeros", d)
		}
	}
}

func TestAssistantUsageByTask(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	insertUsageRows(t, pool,
		usageRow{id: 1, userID: 9401, started: usageUTC(time.March, 2, 9, 0), outcome: OutcomeDone, task: "ask", cost: 100},
		usageRow{id: 2, userID: 9401, started: usageUTC(time.March, 3, 9, 0), outcome: OutcomeDone, task: "ask", cost: 200},
		usageRow{id: 3, userID: 9401, started: usageUTC(time.March, 4, 9, 0), outcome: OutcomeDone, task: "report", cost: 300},
		usageRow{id: 4, userID: 9401, started: usageUTC(time.March, 5, 9, 0), outcome: OutcomeDone, task: "explain", cost: 50},
		usageRow{id: 5, userID: 9402, started: usageUTC(time.March, 6, 9, 0), outcome: OutcomeDone, task: "explain", cost: 1000},
		usageRow{id: 6, userID: 9401, started: usageUTC(time.April, 2, 9, 0), outcome: OutcomeDone, task: "explain", cost: 5000},
	)
	march := usageMonth(time.March)

	all, err := AssistantUsageByTask(ctx, pool, march, nil)
	if err != nil {
		t.Fatalf("AssistantUsageByTask(nil): %v", err)
	}
	// Most cost first; the two tasks with 300 are ordered by name.
	want := []AssistantTaskUsage{
		{Task: "explain", Answers: 2, CostMicros: 1050},
		{Task: "ask", Answers: 2, CostMicros: 300},
		{Task: "report", Answers: 1, CostMicros: 300},
	}
	if fmt.Sprint(all) != fmt.Sprint(want) {
		t.Errorf("AssistantUsageByTask(nil) = %+v; want %+v", all, want)
	}

	one, err := AssistantUsageByTask(ctx, pool, march, []int64{9401})
	if err != nil {
		t.Fatalf("AssistantUsageByTask([9401]): %v", err)
	}
	wantOne := []AssistantTaskUsage{
		{Task: "ask", Answers: 2, CostMicros: 300},
		{Task: "report", Answers: 1, CostMicros: 300},
		{Task: "explain", Answers: 1, CostMicros: 50},
	}
	if fmt.Sprint(one) != fmt.Sprint(wantOne) {
		t.Errorf("AssistantUsageByTask([9401]) = %+v; want %+v", one, wantOne)
	}
}

func TestAssistantUsageByModel(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	insertUsageRows(t, pool,
		usageRow{id: 1, userID: 9601, started: usageUTC(time.March, 2, 9, 0), outcome: OutcomeDone, task: "ask", model: "model-fast", in: 100, out: 10, cost: 100},
		usageRow{id: 2, userID: 9601, started: usageUTC(time.March, 3, 9, 0), outcome: OutcomeDone, task: "plan_summary", model: "model-fast", in: 50, out: 5, cost: 50},
		usageRow{id: 3, userID: 9601, started: usageUTC(time.March, 4, 9, 0), outcome: OutcomeDone, task: "explain_failure", model: "model-deep", in: 400, out: 40, cost: 900},
		usageRow{id: 4, userID: 9601, started: usageUTC(time.April, 2, 9, 0), outcome: OutcomeDone, task: "ask", model: "model-fast", cost: 7},
	)

	got, err := AssistantUsageByModel(ctx, pool, usageMonth(time.March))
	if err != nil {
		t.Fatalf("AssistantUsageByModel: %v", err)
	}
	// Most cost first; one row per task and model, the slot is the caller's to work out.
	want := []AssistantModelUsage{
		{Task: "explain_failure", Model: "model-deep", Answers: 1, UnitsIn: 400, UnitsOut: 40, CostMicros: 900},
		{Task: "ask", Model: "model-fast", Answers: 1, UnitsIn: 100, UnitsOut: 10, CostMicros: 100},
		{Task: "plan_summary", Model: "model-fast", Answers: 1, UnitsIn: 50, UnitsOut: 5, CostMicros: 50},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("AssistantUsageByModel = %+v; want %+v", got, want)
	}
}

func TestAssistantCardUsage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	insertUsageRows(t, pool, usageRow{id: 1, userID: 9501, started: usageUTC(time.March, 5, 9, 0), outcome: OutcomeDone})

	cards := []struct {
		n       int
		kind    string
		created time.Time
		used    bool
		opened  bool
	}{
		{n: 1, kind: CardRun, created: usageUTC(time.March, 5, 9, 1), used: true, opened: true},
		{n: 2, kind: CardRun, created: usageUTC(time.March, 6, 9, 1), opened: true},
		{n: 3, kind: CardCancel, created: usageUTC(time.March, 6, 9, 2), used: true},
		{n: 4, kind: CardRun, created: usageUTC(time.April, 2, 9, 1), opened: true},
	}
	for _, c := range cards {
		card := AssistantCard{
			ID: usageID(100 + c.n), RequestID: usageID(1), UserID: 9501,
			Kind: c.kind, Params: json.RawMessage(`{}`), CreatedAt: c.created,
		}
		if err := InsertAssistantCard(ctx, pool, card); err != nil {
			t.Fatalf("InsertAssistantCard(%d): %v", c.n, err)
		}
		if c.used {
			if _, err := pool.Exec(ctx, `UPDATE assistant_cards SET used_at = created_at WHERE id = $1`, card.ID); err != nil {
				t.Fatalf("mark card %d used: %v", c.n, err)
			}
		}
		if c.opened {
			if _, err := pool.Exec(ctx, `UPDATE assistant_cards SET opened_at = created_at WHERE id = $1`, card.ID); err != nil {
				t.Fatalf("mark card %d opened: %v", c.n, err)
			}
		}
	}

	got, err := AssistantCardUsageFor(ctx, pool, usageMonth(time.March))
	if err != nil {
		t.Fatalf("AssistantCardUsageFor: %v", err)
	}
	want := []AssistantCardUsage{
		{Kind: CardRun, Suggested: 2, Used: 1, Opened: 2},
		{Kind: CardRerunFailed, Suggested: 0, Used: 0},
		{Kind: CardCancel, Suggested: 1, Used: 1},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("AssistantCardUsageFor = %+v; want %+v", got, want)
	}

	empty, err := AssistantCardUsageFor(ctx, pool, usageMonth(time.July))
	if err != nil {
		t.Fatalf("AssistantCardUsageFor(empty): %v", err)
	}
	wantEmpty := []AssistantCardUsage{
		{Kind: CardRun}, {Kind: CardRerunFailed}, {Kind: CardCancel},
	}
	if fmt.Sprint(empty) != fmt.Sprint(wantEmpty) {
		t.Errorf("AssistantCardUsageFor(empty period) = %+v; want three zero kinds in order", empty)
	}
}

func TestAssistantReadsByRoute(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	insertUsageRead(t, pool, usageUTC(time.March, 5, 9, 0), `{"route":"/v1/runs/logs","request":"a"}`)
	insertUsageRead(t, pool, usageUTC(time.March, 5, 9, 1), `{"route":"/v1/runs/logs","request":"a"}`)
	insertUsageRead(t, pool, usageUTC(time.March, 5, 9, 2), `{"route":"/v1/runs/logs","request":"b"}`)
	insertUsageRead(t, pool, usageUTC(time.March, 5, 9, 3), `{"route":"/v1/jobs","request":"b"}`)
	insertUsageRead(t, pool, usageUTC(time.March, 5, 9, 4), `{"route":"/v1/runs","request":"b"}`)
	insertUsageRead(t, pool, usageUTC(time.March, 5, 9, 5), `{"request":"c"}`)
	insertUsageRead(t, pool, usageUTC(time.March, 5, 9, 6), ``)
	insertUsageRead(t, pool, usageUTC(time.April, 1, 0, 0), `{"route":"/v1/jobs"}`)
	if err := InsertAudit(ctx, pool, AuditEntry{At: usageUTC(time.March, 5, 9, 7), Actor: "tester", Action: "assistant.cancel", Detail: json.RawMessage(`{"route":"/v1/runs/logs"}`)}); err != nil {
		t.Fatalf("InsertAudit(assistant.cancel): %v", err)
	}

	got, err := AssistantReadsByRoute(ctx, pool, usageMonth(time.March))
	if err != nil {
		t.Fatalf("AssistantReadsByRoute: %v", err)
	}
	// Most reads first; ties by route, and a read with no route counts as "".
	want := []AssistantReadCount{
		{Route: "/v1/runs/logs", Count: 3},
		{Route: "", Count: 2},
		{Route: "/v1/jobs", Count: 1},
		{Route: "/v1/runs", Count: 1},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("AssistantReadsByRoute = %+v; want %+v", got, want)
	}
}
