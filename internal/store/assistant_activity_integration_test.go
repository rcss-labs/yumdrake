//go:build integration

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"
)

const (
	activityFromDay  = "5a000000-0000-4000-8000-0000000000a1"
	activityErrorReq = "5a000000-0000-4000-8000-0000000000a2"
	activityBoReq    = "5a000000-0000-4000-8000-0000000000a3"
	activityNextDay  = "5a000000-0000-4000-8000-0000000000a4"

	activityPageOne   = "5a000000-0000-4000-8000-0000000000b1"
	activityPageTwo   = "5a000000-0000-4000-8000-0000000000b2"
	activityPageThree = "5a000000-0000-4000-8000-0000000000b3"

	activityReadReq     = "5a000000-0000-4000-8000-0000000000c1"
	activityReadNoCards = "5a000000-0000-4000-8000-0000000000c2"
	activityCardCancel  = "5a000000-0000-4000-8000-0000000000d1"
	activityCardRun     = "5a000000-0000-4000-8000-0000000000d2"
	activityCardUnused  = "5a000000-0000-4000-8000-0000000000d3"
)

// activityTestUser creates a local person for one activity test.
func activityTestUser(t *testing.T, db DBTX, email, name string) int64 {
	t.Helper()
	u, err := CreateLocalUser(context.Background(), db, email, name, "local", "")
	if err != nil {
		t.Fatalf("CreateLocalUser(%s): %v", email, err)
	}
	return u.ID
}

// activityRequest is a finished ask by userID that started at startedAt.
func activityRequest(id string, userID int64, startedAt time.Time, outcome string) AssistantRequest {
	ended := startedAt.Add(time.Minute)
	return AssistantRequest{
		ID:        id,
		UserID:    userID,
		StartedAt: startedAt,
		EndedAt:   &ended,
		Task:      "ask",
		Provider:  ProviderFake,
		Model:     "fast",
		Outcome:   outcome,
	}
}

func insertActivityRequest(t *testing.T, db DBTX, r AssistantRequest) {
	t.Helper()
	if err := InsertAssistantRequest(context.Background(), db, r); err != nil {
		t.Fatalf("InsertAssistantRequest(%s): %v", r.ID, err)
	}
}

// activityIDs returns the request ids of rows, in order, keeping only the ids in mine.
func activityIDs(rows []AssistantActivityRow, mine ...string) []string {
	keep := make(map[string]bool, len(mine))
	for _, id := range mine {
		keep[id] = true
	}
	var ids []string
	for _, r := range rows {
		if keep[r.RequestID] {
			ids = append(ids, r.RequestID)
		}
	}
	return ids
}

func sameIDs(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func TestListAssistantActivityFilters(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	ada := activityTestUser(t, pool, "activity-ada@example.com", "Ada Activity")
	bo := activityTestUser(t, pool, "activity-bo@example.com", "")
	day := time.Date(2033, 5, 10, 0, 0, 0, 0, time.UTC)
	insertActivityRequest(t, pool, activityRequest(activityFromDay, ada, day, OutcomeDone))
	insertActivityRequest(t, pool, activityRequest(activityErrorReq, ada, day.Add(11*time.Hour), OutcomeError))
	insertActivityRequest(t, pool, activityRequest(activityBoReq, bo, day.Add(12*time.Hour), OutcomeDone))
	insertActivityRequest(t, pool, activityRequest(activityNextDay, ada, day.Add(24*time.Hour), OutcomeDone))
	period := func(f AssistantActivityFilter) AssistantActivityFilter {
		f.From = day
		f.To = day.Add(24 * time.Hour)
		f.Limit = 100
		return f
	}

	cases := []struct {
		name   string
		filter AssistantActivityFilter
		want   []string
	}{
		{
			name:   "period only, newest first, end excluded",
			filter: period(AssistantActivityFilter{}),
			want:   []string{activityBoReq, activityErrorReq, activityFromDay},
		},
		{
			name:   "outcome",
			filter: period(AssistantActivityFilter{Outcome: OutcomeError}),
			want:   []string{activityErrorReq},
		},
		{
			name:   "person",
			filter: period(AssistantActivityFilter{UserID: bo}),
			want:   []string{activityBoReq},
		},
		{
			name:   "person and outcome that do not meet",
			filter: period(AssistantActivityFilter{UserID: bo, Outcome: OutcomeError}),
			want:   nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rows, err := ListAssistantActivity(ctx, pool, tc.filter)
			if err != nil {
				t.Fatalf("ListAssistantActivity: %v", err)
			}
			got := activityIDs(rows, activityFromDay, activityErrorReq, activityBoReq, activityNextDay)
			if !sameIDs(got, tc.want) {
				t.Fatalf("ids = %v; want %v", got, tc.want)
			}
		})
	}

	rows, err := ListAssistantActivity(ctx, pool, period(AssistantActivityFilter{UserID: bo}))
	if err != nil || len(rows) != 1 {
		t.Fatalf("ListAssistantActivity(bo) = %d rows, %v; want 1", len(rows), err)
	}
	if rows[0].Name != "activity-bo@example.com" {
		t.Fatalf("name without a user name = %q; want the email", rows[0].Name)
	}
	rows, err = ListAssistantActivity(ctx, pool, period(AssistantActivityFilter{UserID: ada, Outcome: OutcomeError}))
	if err != nil || len(rows) != 1 || rows[0].Name != "Ada Activity" {
		t.Fatalf("ListAssistantActivity(ada, error) = %+v, %v; want one row named by the user", rows, err)
	}
}

func TestListAssistantActivityPagesRowsWithSameStart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	cy := activityTestUser(t, pool, "activity-cy@example.com", "Cy Activity")
	start := time.Date(2033, 6, 1, 9, 0, 0, 0, time.UTC)
	ids := []string{activityPageOne, activityPageTwo, activityPageThree}
	for _, id := range ids {
		insertActivityRequest(t, pool, activityRequest(id, cy, start, OutcomeDone))
	}
	filter := AssistantActivityFilter{
		From:   time.Date(2033, 6, 1, 0, 0, 0, 0, time.UTC),
		To:     time.Date(2033, 6, 2, 0, 0, 0, 0, time.UTC),
		UserID: cy,
		Limit:  2,
	}

	var seen []string
	for page := 0; page < 3; page++ {
		rows, err := ListAssistantActivity(ctx, pool, filter)
		if err != nil {
			t.Fatalf("page %d: ListAssistantActivity: %v", page, err)
		}
		if len(rows) == 0 {
			break
		}
		seen = append(seen, activityIDs(rows, ids...)...)
		last := rows[len(rows)-1]
		filter.Before = &last.StartedAt
		filter.BeforeID = last.RequestID
	}

	if len(seen) != len(ids) {
		t.Fatalf("paged ids = %v; want each of %v once", seen, ids)
	}
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	for _, id := range seen {
		if !want[id] {
			t.Fatalf("paged ids = %v; unexpected %s", seen, id)
		}
		delete(want, id)
	}
}

func TestListAssistantActivityReadsAndCardUsed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	dee := activityTestUser(t, pool, "activity-dee@example.com", "Dee Activity")
	day := time.Date(2033, 7, 1, 0, 0, 0, 0, time.UTC)
	read := activityRequest(activityReadReq, dee, day.Add(8*time.Hour), OutcomeDone)
	read.UnitsIn, read.UnitsOut, read.CostMicros = 100, 50, 2500
	insertActivityRequest(t, pool, read)
	insertActivityRequest(t, pool, activityRequest(activityReadNoCards, dee, day.Add(8*time.Hour+30*time.Minute), OutcomeDone))

	auditRead := func(action, requestID string, at time.Time) {
		detail, err := json.Marshal(map[string]string{"request": requestID})
		if err != nil {
			t.Fatalf("marshal detail: %v", err)
		}
		if err := InsertAudit(ctx, pool, AuditEntry{At: at, Actor: "activity-dee@example.com", Action: action, TargetType: "run", TargetID: "1", Detail: detail}); err != nil {
			t.Fatalf("InsertAudit(%s): %v", action, err)
		}
	}
	auditRead("assistant.read", activityReadReq, day.Add(8*time.Hour+1*time.Minute))
	auditRead("assistant.read", activityReadReq, day.Add(8*time.Hour+2*time.Minute))
	auditRead("assistant.ask", activityReadReq, day.Add(8*time.Hour+3*time.Minute))
	auditRead("assistant.read", activityReadNoCards, day.Add(8*time.Hour+31*time.Minute))

	insertCard := func(id, kind string, usedAt *time.Time) {
		card := AssistantCard{ID: id, RequestID: activityReadReq, UserID: dee, Kind: kind, Params: json.RawMessage(`{}`), CreatedAt: day.Add(8 * time.Hour)}
		if err := InsertAssistantCard(ctx, pool, card); err != nil {
			t.Fatalf("InsertAssistantCard(%s): %v", kind, err)
		}
		if usedAt != nil {
			if _, err := pool.Exec(ctx, `UPDATE assistant_cards SET used_at = $2 WHERE id = $1`, id, *usedAt); err != nil {
				t.Fatalf("mark card used: %v", err)
			}
		}
	}
	cancelUsed := day.Add(8*time.Hour + 5*time.Minute)
	runUsed := day.Add(8*time.Hour + 10*time.Minute)
	insertCard(activityCardRun, "run", &runUsed)
	insertCard(activityCardCancel, "cancel", &cancelUsed)
	insertCard(activityCardUnused, "rerun_failed", nil)

	rows, err := ListAssistantActivity(ctx, pool, AssistantActivityFilter{
		From:   day,
		To:     day.Add(24 * time.Hour),
		UserID: dee,
		Limit:  10,
	})
	if err != nil {
		t.Fatalf("ListAssistantActivity: %v", err)
	}
	if len(rows) != 2 || rows[0].RequestID != activityReadNoCards || rows[1].RequestID != activityReadReq {
		t.Fatalf("rows = %+v; want the no-card request then the read request", rows)
	}
	noCards, withCards := rows[0], rows[1]
	if withCards.Reads != 2 {
		t.Fatalf("reads = %d; want 2 (assistant.ask and other requests do not count)", withCards.Reads)
	}
	if withCards.CardUsed != "cancel" {
		t.Fatalf("card used = %q; want the first card used, cancel", withCards.CardUsed)
	}
	if withCards.UnitsIn != 100 || withCards.UnitsOut != 50 || withCards.CostMicros != 2500 || withCards.Outcome != OutcomeDone || withCards.Task != "ask" {
		t.Fatalf("usage fields = %+v", withCards)
	}
	if noCards.Reads != 1 || noCards.CardUsed != "" {
		t.Fatalf("no-card row reads = %d, card used = %q; want 1 and \"\"", noCards.Reads, noCards.CardUsed)
	}
	if noCards.EndedAt == nil {
		t.Fatalf("ended_at is nil; want the request's end time")
	}
}

func TestListAssistantActivityNamesDeletedUsersAndCarriesEmail(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	eve := activityTestUser(t, pool, "activity-eve@example.com", "Eve Activity")
	const goneID = int64(987650001)
	day := time.Date(2033, 8, 1, 0, 0, 0, 0, time.UTC)
	insertActivityRequest(t, pool, activityRequest("5a000000-0000-4000-8000-0000000000e1", eve, day.Add(time.Hour), OutcomeDone))
	insertActivityRequest(t, pool, activityRequest("5a000000-0000-4000-8000-0000000000e2", goneID, day.Add(2*time.Hour), OutcomeDone))

	rows, err := ListAssistantActivity(ctx, pool, AssistantActivityFilter{From: day, To: day.Add(24 * time.Hour), Limit: 10})
	if err != nil {
		t.Fatalf("ListAssistantActivity: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %+v; want the two requests, the deleted user's included", rows)
	}
	if rows[0].UserID != goneID || rows[0].Name != "Deleted user #987650001" || rows[0].Email != "" {
		t.Fatalf("deleted user's row = %+v; want name \"Deleted user #987650001\" and no email", rows[0])
	}
	if rows[1].Name != "Eve Activity" || rows[1].Email != "activity-eve@example.com" {
		t.Fatalf("eve's row = %+v; want her name and email", rows[1])
	}
}

func TestAssistantActivityNamesDigests(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	day := time.Date(2033, 9, 1, 0, 0, 0, 0, time.UTC)
	digest := activityRequest("5a000000-0000-4000-8000-0000000000d1", 0, day.Add(time.Hour), OutcomeDone)
	digest.Task = "weekly_digest"
	insertActivityRequest(t, pool, digest)

	rows, err := ListAssistantActivity(ctx, pool, AssistantActivityFilter{From: day, To: day.Add(24 * time.Hour), Limit: 10})
	if err != nil {
		t.Fatalf("ListAssistantActivity: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %+v; want the digest request", rows)
	}
	if rows[0].UserID != 0 || rows[0].Name != "Weekly digests" || rows[0].Email != "" {
		t.Fatalf("digest row = %+v; want user 0 named \"Weekly digests\" with no email", rows[0])
	}
}

func TestEachAssistantActivityStreamsEveryRowAndStopsOnError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fay := activityTestUser(t, pool, "activity-fay@example.com", "Fay Activity")
	day := time.Date(2033, 9, 1, 0, 0, 0, 0, time.UTC)
	for i := range 5 {
		id := fmt.Sprintf("5a000000-0000-4000-8000-0000000000f%d", i+1)
		insertActivityRequest(t, pool, activityRequest(id, fay, day.Add(time.Duration(i)*time.Minute), OutcomeDone))
	}
	filter := AssistantActivityFilter{From: day, To: day.Add(24 * time.Hour), UserID: fay, Limit: 2}

	var starts []time.Time
	err := EachAssistantActivity(ctx, pool, filter, func(r AssistantActivityRow) error {
		starts = append(starts, r.StartedAt)
		return nil
	})
	if err != nil {
		t.Fatalf("EachAssistantActivity: %v", err)
	}
	if len(starts) != 5 {
		t.Fatalf("got %d rows; want all 5 whatever Limit says", len(starts))
	}
	if !starts[0].After(starts[4]) {
		t.Fatalf("rows are not newest first: %v", starts)
	}

	stop := errors.New("stop here")
	calls := 0
	err = EachAssistantActivity(ctx, pool, filter, func(AssistantActivityRow) error {
		calls++
		if calls == 3 {
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) || calls != 3 {
		t.Fatalf("err = %v after %d calls; want the callback's error after 3", err, calls)
	}
}

func TestAssistantActivityCarriesFeedback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	user := activityTestUser(t, pool, "feedback@example.test", "Fee Dback")
	at := time.Date(2031, time.May, 4, 9, 0, 0, 0, time.UTC)
	const (
		helpful = "5a000000-0000-4000-8000-0000000000e1"
		unhelp  = "5a000000-0000-4000-8000-0000000000e2"
		unrated = "5a000000-0000-4000-8000-0000000000e3"
	)
	insertActivityRequest(t, pool, activityRequest(helpful, user, at, OutcomeDone))
	insertActivityRequest(t, pool, activityRequest(unhelp, user, at.Add(time.Hour), OutcomeDone))
	insertActivityRequest(t, pool, activityRequest(unrated, user, at.Add(2*time.Hour), OutcomeDone))
	for id, rating := range map[string]int{helpful: 1, unhelp: -1} {
		if _, err := pool.Exec(ctx, `UPDATE assistant_requests SET feedback = $2 WHERE id = $1`, id, rating); err != nil {
			t.Fatalf("rate %s: %v", id, err)
		}
	}

	rows, err := ListAssistantActivity(ctx, pool, AssistantActivityFilter{
		From: at.Add(-time.Hour), To: at.Add(24 * time.Hour), UserID: user, Limit: 10,
	})
	if err != nil {
		t.Fatalf("ListAssistantActivity: %v", err)
	}
	got := map[string]int{}
	for _, row := range rows {
		got[row.RequestID] = row.Feedback
	}
	want := map[string]int{helpful: 1, unhelp: -1, unrated: 0}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("feedback by request = %v; want %v (0 means not rated)", got, want)
	}
}
