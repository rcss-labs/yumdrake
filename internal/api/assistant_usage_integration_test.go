//go:build integration

package api

import (
	"context"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

const usageBase = "/api/v1/admin/assistant"

// usageSeed describes one ledger row of these tests.
type usageSeed struct {
	userID  int64
	at      time.Time
	task    string
	outcome string
	in, out int64
	cost    int64
	context string
	model   string
}

func (h *harness) seedUsage(rows ...usageSeed) []string {
	h.t.Helper()
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		id := newRequestID(h.t)
		ids = append(ids, id)
		if row.task == "" {
			row.task = "ask"
		}
		if row.model == "" {
			row.model = "test-model"
		}
		ended := row.at.Add(2 * time.Second)
		request := store.AssistantRequest{
			ID: id, UserID: row.userID, StartedAt: row.at, EndedAt: &ended, Task: row.task,
			Provider: "bedrock", Model: row.model, UnitsIn: row.in, UnitsOut: row.out,
			CostMicros: row.cost, Outcome: row.outcome,
		}
		if row.context != "" {
			request.Context = json.RawMessage(row.context)
		}
		if err := store.InsertAssistantRequest(context.Background(), h.pool, request); err != nil {
			h.t.Fatalf("InsertAssistantRequest: %v", err)
		}
	}
	return ids
}

// usageAdmin returns a configured assistant and a session of the administrator.
func (h *harness) usageAdmin() string {
	h.t.Helper()
	h.withAssistant()
	h.saveAssistant(func(*store.AssistantSettings) {})
	return h.newSession(h.admin.ID)
}

func (h *harness) usageGet(session, path string) (*httptest.ResponseRecorder, map[string]any) {
	h.t.Helper()
	rec := h.sessionSend(session, http.MethodGet, usageBase+path, nil)
	var body map[string]any
	if strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
	}
	return rec, body
}

func usageRowFor(t *testing.T, body map[string]any, list string, key string, id int64) map[string]any {
	t.Helper()
	items, _ := body[list].([]any)
	for _, item := range items {
		row, _ := item.(map[string]any)
		if row[key] == float64(id) {
			return row
		}
	}
	return nil
}

func TestAssistantUsageRoutesGuard(t *testing.T) {
	h := newHarness(t)
	paths := []string{"/usage", "/usage/people/1", "/usage/groups/1", "/activity", "/activity.csv"}
	for _, path := range paths {
		if code, _ := h.do(http.MethodGet, usageBase+path, nil); code != http.StatusNotFound {
			t.Errorf("unconfigured GET %s = %d, want 404", path, code)
		}
	}
	h.withAssistant()
	h.saveAssistant(func(*store.AssistantSettings) {})
	bob := h.newUser("bob")
	bobSession := h.newSession(bob.ID)
	for _, path := range paths {
		if code, _ := h.do(http.MethodGet, usageBase+path, nil); code != http.StatusForbidden {
			t.Errorf("bearer GET %s = %d, want 403", path, code)
		}
		if rec := h.sessionSend(bobSession, http.MethodGet, usageBase+path, nil); rec.Code != http.StatusForbidden {
			t.Errorf("non-admin GET %s = %d, want 403", path, rec.Code)
		}
	}
}

func TestAssistantUsageView(t *testing.T) {
	h := newHarness(t)
	session := h.usageAdmin()
	alice, bob := h.newUser("alice"), h.newUser("bob")
	group, err := store.CreateGroup(context.Background(), h.pool, "g-"+uniqueEmail(t, "usage"), false)
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	for _, u := range []store.User{alice, bob} {
		if err := store.SetManualMembership(context.Background(), h.pool, u.ID, group.ID, true); err != nil {
			t.Fatalf("SetManualMembership: %v", err)
		}
	}
	now := time.Now()
	// Reads are counted over the whole log, so the split is checked against the baseline.
	_, before := h.usageGet(session, "/usage")
	readsBefore, _ := before["reads"].(map[string]any)
	for _, route := range []string{
		"GET /api/v1/runs/{id}/log", "GET /api/v1/runs/{id}/log", "GET /api/v1/runs/{id}", "GET /api/v1/jobs/{id}", "GET /api/v1/me",
	} {
		detail, _ := json.Marshal(map[string]any{"request": "r", "method": "GET", "route": route})
		if err := store.InsertAudit(context.Background(), h.pool, store.AuditEntry{
			At: now, Actor: "assistant", Action: "assistant.read", TargetType: "assistant_request", Detail: detail,
		}); err != nil {
			t.Fatalf("InsertAudit: %v", err)
		}
	}
	h.seedUsage(
		usageSeed{userID: alice.ID, at: now, task: "ask", outcome: "done", in: 100, out: 50, cost: 2_000_000},
		usageSeed{userID: alice.ID, at: now, task: "explain_failure", outcome: "done", in: 10, out: 10, cost: 500_000},
		usageSeed{userID: bob.ID, at: now, task: "ask", outcome: "error"},
		usageSeed{userID: bob.ID, at: now, task: "ask", outcome: "budget"},
	)

	rec, body := h.usageGet(session, "/usage")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET usage = %d %s, want 200", rec.Code, rec.Body.String())
	}
	period, _ := body["period"].(map[string]any)
	if period["key"] != "this_month" || period["from"] == "" || period["to"] == "" {
		t.Fatalf("period = %v, want this_month with days", period)
	}
	if body["monthly_cap_usd"] != float64(150) || body["daily_limit_units"] != float64(200000) {
		t.Errorf("cap and limit = %v, %v; want 150, 200000", body["monthly_cap_usd"], body["daily_limit_units"])
	}
	if body["projected_usd"] == nil {
		t.Errorf("projected_usd is null for this_month")
	}
	totals, _ := body["totals"].(map[string]any)
	if totals["answers"].(float64) < 4 || totals["finished"].(float64) < 2 || totals["cost_usd"].(float64) < 2.5 ||
		totals["active_people"].(float64) < 2 {
		t.Errorf("totals = %v, want at least 4 answers, 2 finished, $2.5, 2 people", totals)
	}
	outcomes, _ := body["outcomes"].(map[string]any)
	if len(outcomes) != 6 || outcomes["error"].(float64) < 1 || outcomes["budget"].(float64) < 1 {
		t.Errorf("outcomes = %v, want six keys with an error and a budget", outcomes)
	}
	days, _ := body["days"].([]any)
	if len(days) == 0 {
		t.Fatalf("days is empty")
	}
	for _, key := range []string{"tasks", "cards", "people", "groups", "alerts"} {
		if _, ok := body[key].([]any); !ok {
			t.Errorf("%s = %v, want a list", key, body[key])
		}
	}
	reads, _ := body["reads"].(map[string]any)
	if reads == nil {
		t.Fatalf("reads = %v, want an object", body["reads"])
	}
	for key, added := range map[string]float64{"total": 5, "logs": 2, "runs": 1, "definitions": 1, "other": 1} {
		got, _ := reads[key].(float64)
		was, _ := readsBefore[key].(float64)
		if got-was != added {
			t.Errorf("reads.%s grew by %v, want %v (reads %v, before %v)", key, got-was, added, reads, readsBefore)
		}
	}
	person := usageRowFor(t, body, "people", "user_id", alice.ID)
	if person == nil || person["answers"] != float64(2) || person["cost_usd"] != 2.5 || person["units_today"] != float64(170) {
		t.Errorf("alice row = %v, want 2 answers, $2.5, 170 units today", person)
	}
	if bobRow := usageRowFor(t, body, "people", "user_id", bob.ID); bobRow == nil || bobRow["limit_hits"] != float64(1) {
		t.Errorf("bob row = %v, want 1 limit hit", bobRow)
	}
	groupRow := usageRowFor(t, body, "groups", "group_id", group.ID)
	if groupRow == nil || groupRow["members"] != float64(2) || groupRow["active"] != float64(2) || groupRow["answers"] != float64(4) {
		t.Errorf("group row = %v, want 2 members, 2 active, 4 answers", groupRow)
	}
}

func TestAssistantUsageModelsAndOpenedCards(t *testing.T) {
	h := newHarness(t)
	session := h.usageAdmin()
	alice := h.newUser("alice")
	now := time.Now()
	ids := h.seedUsage(
		usageSeed{userID: alice.ID, at: now, task: "ask", model: "m-fast-9", outcome: "done", in: 100, out: 20, cost: 300_000},
		usageSeed{userID: alice.ID, at: now, task: "plan_summary", model: "m-fast-9", outcome: "done", in: 10, out: 5, cost: 100_000},
		usageSeed{userID: alice.ID, at: now, task: "explain_failure", model: "m-deep-9", outcome: "done", in: 500, out: 50, cost: 1_000_000},
		usageSeed{userID: 0, at: now, task: "weekly_digest", model: "m-fast-9", outcome: "done", in: 1, out: 1, cost: 10_000},
	)
	for i, kind := range []string{store.CardRun, store.CardRun, store.CardCancel} {
		card := store.AssistantCard{
			ID: newRequestID(t), RequestID: ids[0], UserID: alice.ID, Kind: kind,
			Params: json.RawMessage(`{}`), CreatedAt: now,
		}
		if err := store.InsertAssistantCard(context.Background(), h.pool, card); err != nil {
			t.Fatalf("InsertAssistantCard: %v", err)
		}
		if i < 2 {
			if _, err := h.pool.Exec(context.Background(), `UPDATE assistant_cards SET opened_at = created_at WHERE id = $1`, card.ID); err != nil {
				t.Fatalf("mark opened: %v", err)
			}
		}
	}

	rec, body := h.usageGet(session, "/usage")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET usage = %d %s, want 200", rec.Code, rec.Body.String())
	}
	models, _ := body["models"].([]any)
	byModel := map[string]map[string]any{}
	for _, m := range models {
		row, _ := m.(map[string]any)
		byModel[row["model"].(string)] = row
	}
	fast, deep := byModel["m-fast-9"], byModel["m-deep-9"]
	if fast == nil || fast["slot"] != "fast" || fast["answers"] != float64(3) || fast["cost_usd"] != 0.41 ||
		fast["units_in"] != float64(111) || fast["units_out"] != float64(26) {
		t.Errorf("fast row = %v; want slot fast, 3 answers, $0.41, 111 in, 26 out (digests count as fast)", fast)
	}
	if deep == nil || deep["slot"] != "deep" || deep["answers"] != float64(1) || deep["cost_usd"] != 1.0 {
		t.Errorf("deep row = %v; want slot deep, 1 answer, $1", deep)
	}
	cards, _ := body["cards"].([]any)
	for _, c := range cards {
		row, _ := c.(map[string]any)
		suggested, _ := row["suggested"].(float64)
		opened, ok := row["opened"].(float64)
		if !ok || opened > suggested {
			t.Errorf("card row %v: want an opened count no larger than suggested", row)
		}
		if row["kind"] == store.CardRun && opened < 2 {
			t.Errorf("run card row %v: want at least 2 opened", row)
		}
	}
}

func TestAssistantUsagePeriods(t *testing.T) {
	h := newHarness(t)
	session := h.usageAdmin()
	for _, key := range []string{"this_month", "last_month", "7d", "30d"} {
		rec, body := h.usageGet(session, "/usage?period="+key)
		if rec.Code != http.StatusOK {
			t.Fatalf("period %s = %d %s, want 200", key, rec.Code, rec.Body.String())
		}
		if (key == "this_month") != (body["projected_usd"] != nil) {
			t.Errorf("period %s: projected_usd = %v; it is set only for this_month", key, body["projected_usd"])
		}
	}
	rec, body := h.usageGet(session, "/usage?period=forever")
	if rec.Code != http.StatusBadRequest || errorCode(t, body) != "invalid" {
		t.Fatalf("bad period = %d %v, want 400 invalid", rec.Code, body)
	}
}

func TestAssistantUsageLimitAndErrorAlerts(t *testing.T) {
	h := newHarness(t)
	session := h.usageAdmin()
	alice := h.newUser("alice")
	now := time.Now()
	var rows []usageSeed
	for range 3 {
		rows = append(rows, usageSeed{userID: alice.ID, at: now, outcome: "budget"})
	}
	h.seedUsage(rows...)
	_, body := h.usageGet(session, "/usage?period=7d")
	alerts, _ := body["alerts"].([]any)
	found := false
	for _, a := range alerts {
		alert, _ := a.(map[string]any)
		if alert["kind"] == "limit_reached" && alert["user_id"] == float64(alice.ID) && alert["count"] == float64(3) {
			found = true
		}
	}
	if !found {
		t.Fatalf("alerts = %v, want limit_reached for alice with 3", alerts)
	}
}

func TestAssistantUsageErrorBurstAlert(t *testing.T) {
	h := newHarness(t)
	session := h.usageAdmin()
	alice := h.newUser("alice")
	// Noon today, so the day is in this month whatever time the test runs at.
	at := time.Now().UTC().Truncate(24 * time.Hour).Add(12 * time.Hour)
	var rows []usageSeed
	for range 10 {
		rows = append(rows, usageSeed{userID: alice.ID, at: at, outcome: "error"})
	}
	h.seedUsage(rows...)
	_, body := h.usageGet(session, "/usage")
	alerts, _ := body["alerts"].([]any)
	for _, a := range alerts {
		alert, _ := a.(map[string]any)
		if alert["kind"] == "error_burst" && alert["severity"] == "error" && alert["count"].(float64) >= 10 && alert["day"] != "" {
			return
		}
	}
	t.Fatalf("alerts = %v, want error_burst with 10+ errors", alerts)
}

func TestAssistantUsagePerson(t *testing.T) {
	h := newHarness(t)
	session := h.usageAdmin()
	alice, bob := h.newUser("alice"), h.newUser("bob")
	now := time.Now()
	h.seedUsage(
		usageSeed{userID: alice.ID, at: now, task: "ask", outcome: "done", in: 10, out: 5, cost: 1_000_000},
		usageSeed{userID: bob.ID, at: now, task: "explain_job", outcome: "done", in: 99, cost: 9_000_000},
	)
	rec, body := h.usageGet(session, fmt.Sprintf("/usage/people/%d", alice.ID))
	if rec.Code != http.StatusOK {
		t.Fatalf("person = %d %s, want 200", rec.Code, rec.Body.String())
	}
	tasks, _ := body["tasks"].([]any)
	if len(tasks) != 1 || tasks[0].(map[string]any)["task"] != "ask" || tasks[0].(map[string]any)["cost_usd"] != float64(1) {
		t.Errorf("tasks = %v, want only alice's ask at $1", tasks)
	}
	days, _ := body["days"].([]any)
	var answers float64
	for _, d := range days {
		answers += d.(map[string]any)["answers"].(float64)
	}
	if answers != 1 {
		t.Errorf("days hold %v answers, want 1", answers)
	}
	if _, has := body["member_costs"]; has {
		t.Errorf("person view has member_costs")
	}
	for path, want := range map[string]int{
		"/usage/people/999999999": http.StatusNotFound,
		"/usage/people/0":         http.StatusBadRequest,
		"/usage/people/-3":        http.StatusBadRequest,
		"/usage/people/abc":       http.StatusBadRequest,
		"/usage/groups/999999999": http.StatusNotFound,
		"/usage/groups/abc":       http.StatusBadRequest,
	} {
		if rec, _ := h.usageGet(session, path); rec.Code != want {
			t.Errorf("GET %s = %d, want %d", path, rec.Code, want)
		}
	}
}

func TestAssistantUsageGroup(t *testing.T) {
	h := newHarness(t)
	session := h.usageAdmin()
	alice, bob, outsider := h.newUser("alice"), h.newUser("bob"), h.newUser("outsider")
	group, err := store.CreateGroup(context.Background(), h.pool, "g-"+uniqueEmail(t, "grp"), false)
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	for _, u := range []store.User{alice, bob} {
		if err := store.SetManualMembership(context.Background(), h.pool, u.ID, group.ID, true); err != nil {
			t.Fatalf("SetManualMembership: %v", err)
		}
	}
	now := time.Now()
	h.seedUsage(
		usageSeed{userID: alice.ID, at: now, task: "ask", outcome: "done", cost: 3_000_000},
		usageSeed{userID: bob.ID, at: now, task: "ask", outcome: "done", cost: 1_000_000},
		usageSeed{userID: outsider.ID, at: now, task: "plan_summary", outcome: "done", cost: 7_000_000},
	)
	rec, body := h.usageGet(session, fmt.Sprintf("/usage/groups/%d", group.ID))
	if rec.Code != http.StatusOK {
		t.Fatalf("group = %d %s, want 200", rec.Code, rec.Body.String())
	}
	costs, _ := body["member_costs"].([]any)
	if len(costs) != 2 || costs[0].(map[string]any)["user_id"] != float64(alice.ID) || costs[1].(map[string]any)["user_id"] != float64(bob.ID) {
		t.Fatalf("member_costs = %v, want alice then bob", costs)
	}
	tasks, _ := body["tasks"].([]any)
	if len(tasks) != 1 || tasks[0].(map[string]any)["cost_usd"] != float64(4) {
		t.Errorf("tasks = %v, want only the members' ask at $4", tasks)
	}
}

func TestAssistantActivityPagingAndFilters(t *testing.T) {
	h := newHarness(t)
	session := h.usageAdmin()
	alice, bob := h.newUser("alice"), h.newUser("bob")
	same := time.Now().Add(-time.Minute).Truncate(time.Microsecond)
	var rows []usageSeed
	for range 5 {
		rows = append(rows, usageSeed{userID: alice.ID, at: same, outcome: "done", in: 1, out: 2, cost: 30,
			context: `{"page":"run","run_id":77,"job_id":8}`})
	}
	rows = append(rows, usageSeed{userID: alice.ID, at: same.Add(-time.Hour), outcome: "error"})
	rows = append(rows, usageSeed{userID: bob.ID, at: same, outcome: "done"})
	h.seedUsage(rows...)

	seen := map[string]bool{}
	cursor := ""
	pages := 0
	for {
		path := fmt.Sprintf("/activity?user=%d&limit=2", alice.ID)
		if cursor != "" {
			path += "&before=" + url.QueryEscape(cursor)
		}
		rec, body := h.usageGet(session, path)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %s, want 200", path, rec.Code, rec.Body.String())
		}
		items, _ := body["items"].([]any)
		for _, it := range items {
			item := it.(map[string]any)
			id := item["request_id"].(string)
			if seen[id] {
				t.Fatalf("request %s repeated across pages", id)
			}
			seen[id] = true
			if item["user_id"] != float64(alice.ID) {
				t.Errorf("item of user %v on alice's list", item["user_id"])
			}
		}
		pages++
		cursor, _ = body["next"].(string)
		if cursor == "" || pages > 10 {
			break
		}
	}
	if len(seen) != 6 || pages != 4 {
		t.Fatalf("paging returned %d rows in %d pages, want 6 in 4 (the last page is empty: a full page always names a next)", len(seen), pages)
	}

	_, body := h.usageGet(session, fmt.Sprintf("/activity?user=%d&outcome=error", alice.ID))
	items, _ := body["items"].([]any)
	if len(items) != 1 || body["next"] != "" {
		t.Fatalf("outcome filter = %v next %q, want one item and no next", items, body["next"])
	}
	_, body = h.usageGet(session, fmt.Sprintf("/activity?user=%d&outcome=done&limit=1", alice.ID))
	item := body["items"].([]any)[0].(map[string]any)
	if item["run_id"] != float64(77) || item["job_id"] != float64(8) || item["units"] != float64(3) || item["cost_usd"] != 0.00003 {
		t.Errorf("item = %v, want run 77, job 8, 3 units, $0.00003", item)
	}
	if _, has := item["question"]; has {
		t.Errorf("item carries question text")
	}
	// A limit above 500 is capped, not refused.
	if rec, _ := h.usageGet(session, fmt.Sprintf("/activity?user=%d&limit=9999", alice.ID)); rec.Code != http.StatusOK {
		t.Errorf("limit 9999 = %d, want 200", rec.Code)
	}
}

func TestAssistantActivityBadParameters(t *testing.T) {
	h := newHarness(t)
	session := h.usageAdmin()
	goodCursor := base64.RawURLEncoding.EncodeToString([]byte(time.Now().UTC().Format(time.RFC3339Nano) + "|" + newRequestID(t)))
	badTime := base64.RawURLEncoding.EncodeToString([]byte("yesterday|" + newRequestID(t)))
	badID := base64.RawURLEncoding.EncodeToString([]byte(time.Now().UTC().Format(time.RFC3339Nano) + "|not-a-uuid"))
	for _, query := range []string{
		"period=forever", "outcome=exploded", "limit=0", "limit=-1", "limit=many", "user=0", "user=x",
		"before=!!!", "before=" + badTime, "before=" + badID, "before=" + base64.RawURLEncoding.EncodeToString([]byte("nopipe")),
	} {
		rec, body := h.usageGet(session, "/activity?"+query)
		if rec.Code != http.StatusBadRequest || errorCode(t, body) != "invalid" {
			t.Errorf("GET activity?%s = %d %v, want 400 invalid", query, rec.Code, body)
		}
	}
	if rec, _ := h.usageGet(session, "/activity?before="+goodCursor+"&outcome="); rec.Code != http.StatusOK {
		t.Errorf("good cursor = %d, want 200", rec.Code)
	}
}

func TestAssistantActivityCSV(t *testing.T) {
	h := newHarness(t)
	session := h.usageAdmin()
	alice := h.newUser("=alice")
	at := time.Now().Add(-time.Minute).Truncate(time.Microsecond)
	var rows []usageSeed
	// More rows than one page of 500, to exercise the paging.
	for i := range 503 {
		rows = append(rows, usageSeed{userID: alice.ID, at: at.Add(-time.Duration(i) * time.Millisecond), outcome: "done", in: 4, out: 6, cost: 1500,
			context: `{"page":"run","run_id":5}`})
	}
	ids := h.seedUsage(rows...)
	if _, err := h.pool.Exec(context.Background(), `UPDATE assistant_requests SET feedback = -1 WHERE id = $1`, ids[0]); err != nil {
		t.Fatalf("rate the newest request: %v", err)
	}

	rec, _ := h.usageGet(session, fmt.Sprintf("/activity.csv?user=%d", alice.ID))
	if rec.Code != http.StatusOK {
		t.Fatalf("csv = %d %s, want 200", rec.Code, rec.Body.String()[:min(200, rec.Body.Len())])
	}
	if got := rec.Header().Get("Content-Type"); got != "text/csv; charset=utf-8" {
		t.Errorf("Content-Type = %q", got)
	}
	disposition := rec.Header().Get("Content-Disposition")
	if !strings.HasPrefix(disposition, `attachment; filename="assistant-activity-`) || !strings.HasSuffix(disposition, `.csv"`) {
		t.Errorf("Content-Disposition = %q", disposition)
	}
	records, err := csv.NewReader(rec.Body).ReadAll()
	if err != nil {
		t.Fatalf("parse csv: %v", err)
	}
	wantHeader := "started_at,person,email,task,run_id,job_id,reads,units_in,units_out,cost_usd,seconds,outcome,card_used,model,feedback"
	if strings.Join(records[0], ",") != wantHeader {
		t.Fatalf("header = %v, want %s", records[0], wantHeader)
	}
	if len(records) != 504 {
		t.Fatalf("csv has %d lines, want 504 (header and 503 rows)", len(records))
	}
	first := records[1]
	if first[1] != "'=alice" || first[2] != "'"+alice.Email || first[3] != "ask" || first[4] != "5" || first[5] != "" ||
		first[6] != "0" || first[7] != "4" || first[8] != "6" || first[9] != "0.001500" || first[10] != "2.000" ||
		first[11] != "done" || first[12] != "" || first[13] != "test-model" || first[14] != "not_helpful" ||
		records[2][14] != "" {
		t.Errorf("first row = %q", first)
	}
	if records[1][0] < records[503][0] {
		t.Errorf("newest row %s is older than the last row %s", records[1][0], records[503][0])
	}
}

func TestAssistantUsageListsAreNeverNull(t *testing.T) {
	h := newHarness(t)
	session := h.usageAdmin()
	quiet := h.newUser("quiet")
	group, err := store.CreateGroup(context.Background(), h.pool, "g-"+uniqueEmail(t, "quiet"), false)
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	for path, lists := range map[string][]string{
		"/usage?period=30d":                        {"days", "tasks", "models", "cards", "people", "groups", "alerts"},
		fmt.Sprintf("/usage/people/%d", quiet.ID):  {"days", "tasks"},
		fmt.Sprintf("/usage/groups/%d", group.ID):  {"days", "tasks"},
		fmt.Sprintf("/activity?user=%d", quiet.ID): {"items"},
	} {
		rec, body := h.usageGet(session, path)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %s, want 200", path, rec.Code, rec.Body.String())
		}
		for _, key := range lists {
			if _, ok := body[key].([]any); !ok {
				t.Errorf("GET %s: %s = %v, want a list", path, key, body[key])
			}
		}
	}
}
