//go:build integration

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	cardHeader    = "X-Yumdrake-Assistant-Card"
	cardRequestID = "11111111-1111-4111-8111-111111111111"
	cardID        = "22222222-2222-4222-8222-222222222222"
	otherCardID   = "33333333-3333-4333-8333-333333333333"
)

func runCardParams(environment string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"environment":%q}`, environment))
}

func cardPtr(v int64) *int64 { return &v }

// addCard stores a card of the given kind for userID, created age ago.
func (f *runFixture) addCard(id string, userID int64, kind string, runID, jobID *int64, age time.Duration) {
	f.t.Helper()
	f.addCardWithParams(id, userID, kind, runID, jobID, json.RawMessage(`{}`), age)
}

// addCardWithParams is addCard with the card's params, such as the environment a run card proposes.
func (f *runFixture) addCardWithParams(id string, userID int64, kind string, runID, jobID *int64, params json.RawMessage, age time.Duration) {
	f.t.Helper()
	f.exec(`INSERT INTO assistant_requests (id, user_id, started_at, task, provider, model) VALUES ($1, $2, now(), 'ask', 'fake', 'fake') ON CONFLICT DO NOTHING`, cardRequestID, userID)
	if err := store.InsertAssistantCard(context.Background(), f.pool, store.AssistantCard{
		ID: id, RequestID: cardRequestID, UserID: userID, Kind: kind, RunID: runID, JobID: jobID,
		Params: params, CreatedAt: time.Now().Add(-age),
	}); err != nil {
		f.t.Fatalf("InsertAssistantCard: %v", err)
	}
}

// sessionPost posts as the user's session, with the card header when card is not empty.
func (f *runFixture) sessionPost(userID int64, path, card string, body any) (int, map[string]any) {
	f.t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", path, strings.NewReader(string(raw)))
	req.Header.Set("Origin", publicURL)
	req.AddCookie(&http.Cookie{Name: "yumdrake_session", Value: f.newSession(userID)})
	if card != "" {
		req.Header.Set(cardHeader, card)
	}
	return f.serve(req)
}

func (f *runFixture) tokenPost(token, path, card string, body any) (int, map[string]any) {
	f.t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", path, strings.NewReader(string(raw)))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set(cardHeader, card)
	return f.serve(req)
}

func (f *runFixture) serve(req *http.Request) (int, map[string]any) {
	f.t.Helper()
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	var decoded map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &decoded)
	return rec.Code, decoded
}

func (f *runFixture) cardUsedAt(id string) *time.Time {
	f.t.Helper()
	var used *time.Time
	if err := f.pool.QueryRow(context.Background(), `SELECT used_at FROM assistant_cards WHERE id = $1`, id).Scan(&used); err != nil {
		f.t.Fatalf("read card: %v", err)
	}
	return used
}

// auditDetail is the detail of the newest audit entry of action for the target.
func (f *runFixture) auditDetail(action string, target int64) map[string]any {
	f.t.Helper()
	var raw []byte
	err := f.pool.QueryRow(context.Background(),
		`SELECT detail FROM audit_log WHERE action = $1 AND target_id = $2 ORDER BY id DESC LIMIT 1`, action, fmt.Sprint(target)).Scan(&raw)
	if err != nil {
		f.t.Fatalf("audit entry %s of %d: %v", action, target, err)
	}
	var detail map[string]any
	if err := json.Unmarshal(raw, &detail); err != nil {
		f.t.Fatalf("decode detail: %v", err)
	}
	return detail
}

func (f *runFixture) viaOfRun(id int64) string {
	f.t.Helper()
	var via string
	if err := f.pool.QueryRow(context.Background(), `SELECT via FROM runs WHERE id = $1`, id).Scan(&via); err != nil {
		f.t.Fatalf("read via: %v", err)
	}
	return via
}

func TestConfirmedCardYieldsViaAssistant(t *testing.T) {
	f := newRunFixture(t)
	_, userID := f.userWithID("owner", store.Grant{Action: "run"})
	source := f.finishedRun("partially_succeeded")
	f.addCard(cardID, userID, store.CardRerunFailed, cardPtr(source), nil, time.Minute)

	code, got := f.sessionPost(userID, runPath(source, "/rerun-failed"), cardID, map[string]any{})
	if code != http.StatusCreated {
		t.Fatalf("rerun-failed = %d %v, want 201", code, got)
	}
	newRun := int64(got["id"].(float64))
	if via := f.viaOfRun(newRun); via != "assistant" {
		t.Errorf("via = %q, want assistant", via)
	}
	detail := f.auditDetail("run.create", newRun)
	if detail["via"] != "assistant" || detail["assistant_card"] != cardID {
		t.Errorf("run.create detail = %v, want via assistant and the card id", detail)
	}
	if f.cardUsedAt(cardID) == nil {
		t.Error("the card has no used_at after the action")
	}
}

func TestRunCardOnCreate(t *testing.T) {
	f := newRunFixture(t)
	_, userID := f.userWithID("owner", store.Grant{Action: "run"})
	f.addCardWithParams(cardID, userID, store.CardRun, nil, cardPtr(f.jobID), runCardParams(devEnvironment), time.Minute)

	code, got := f.sessionPost(userID, fmt.Sprintf("/api/v1/jobs/%d/runs", f.jobID), cardID, selectionBody(devEnvironment, false, "s1"))
	if code != http.StatusCreated {
		t.Fatalf("create run = %d %v, want 201", code, got)
	}
	if via := f.viaOfRun(int64(got["id"].(float64))); via != "assistant" {
		t.Errorf("via = %q, want assistant", via)
	}
	if f.cardUsedAt(cardID) == nil {
		t.Error("the card has no used_at after the run was created")
	}
}

func TestCancelCard(t *testing.T) {
	f := newRunFixture(t)
	_, userID := f.userWithID("owner", store.Grant{Action: "run"}, store.Grant{Action: "cancel"})
	run := f.newRun(f.jobID, devEnvironment, "s1")
	f.addCard(cardID, userID, store.CardCancel, cardPtr(run), nil, time.Minute)

	code, got := f.sessionPost(userID, runPath(run, "/cancel"), cardID, nil)
	if code != http.StatusOK {
		t.Fatalf("cancel = %d %v, want 200", code, got)
	}
	detail := f.auditDetail("run.cancel", run)
	if detail["via"] != "assistant" || detail["assistant_card"] != cardID {
		t.Errorf("run.cancel detail = %v, want via assistant and the card id", detail)
	}
	if f.cardUsedAt(cardID) == nil {
		t.Error("the card has no used_at after the cancel")
	}
}

func TestCardHeaderNeverGrants(t *testing.T) {
	f := newRunFixture(t)
	_, userID := f.userWithID("nobody") // no run grant
	f.addCard(cardID, userID, store.CardRun, nil, cardPtr(f.jobID), time.Minute)

	code, got := f.sessionPost(userID, fmt.Sprintf("/api/v1/jobs/%d/runs", f.jobID), cardID, selectionBody(devEnvironment, false, "s1"))
	if code != http.StatusForbidden {
		t.Fatalf("create run without run = %d %v, want 403", code, got)
	}
	if f.cardUsedAt(cardID) != nil {
		t.Error("a refused action used the card")
	}
}

func TestWrongCardsAreRecordedAsWeb(t *testing.T) {
	f := newRunFixture(t)
	_, userID := f.userWithID("owner", store.Grant{Action: "run"})
	_, otherID := f.userWithID("other", store.Grant{Action: "run"})
	source := f.finishedRun("partially_succeeded")
	elsewhere := f.finishedRun("partially_succeeded")

	f.addCard("00000000-0000-4000-8000-000000000001", otherID, store.CardRerunFailed, cardPtr(source), nil, time.Minute)
	f.addCard("00000000-0000-4000-8000-000000000002", userID, store.CardCancel, cardPtr(source), nil, time.Minute)
	f.addCard("00000000-0000-4000-8000-000000000003", userID, store.CardRerunFailed, cardPtr(elsewhere), nil, time.Minute)
	f.addCard("00000000-0000-4000-8000-000000000004", userID, store.CardRerunFailed, cardPtr(source), nil, time.Minute)
	f.exec(`UPDATE assistant_cards SET used_at = now() WHERE id = '00000000-0000-4000-8000-000000000004'`)
	f.addCard("00000000-0000-4000-8000-000000000005", userID, store.CardRerunFailed, cardPtr(source), nil, 25*time.Hour)

	for name, card := range map[string]string{
		"another user's card": "00000000-0000-4000-8000-000000000001",
		"a cancel card":       "00000000-0000-4000-8000-000000000002",
		"a card of run 8":     "00000000-0000-4000-8000-000000000003",
		"a used card":         "00000000-0000-4000-8000-000000000004",
		"a card 25h old":      "00000000-0000-4000-8000-000000000005",
		"garbage":             "garbage",
		"no header":           "",
	} {
		code, got := f.sessionPost(userID, runPath(source, "/rerun-failed"), card, map[string]any{})
		if code != http.StatusCreated {
			t.Errorf("%s: rerun-failed = %d %v, want 201", name, code, got)
			continue
		}
		id := int64(got["id"].(float64))
		if via := f.viaOfRun(id); via != "web" {
			t.Errorf("%s: via = %q, want web", name, via)
		}
		if _, has := f.auditDetail("run.create", id)["assistant_card"]; has {
			t.Errorf("%s: the audit detail names a card", name)
		}
	}
	if f.cardUsedAt("00000000-0000-4000-8000-000000000001") != nil {
		t.Error("another user's card was marked used")
	}
}

func TestTokenWithACardHeaderIsCli(t *testing.T) {
	f := newRunFixture(t)
	token, userID := f.userWithID("owner", store.Grant{Action: "run"})
	source := f.finishedRun("partially_succeeded")
	f.addCard(cardID, userID, store.CardRerunFailed, cardPtr(source), nil, time.Minute)

	code, got := f.tokenPost(token, runPath(source, "/rerun-failed"), cardID, map[string]any{})
	if code != http.StatusCreated {
		t.Fatalf("rerun-failed = %d %v, want 201", code, got)
	}
	id := int64(got["id"].(float64))
	if via := f.viaOfRun(id); via != "cli" {
		t.Errorf("via = %q, want cli", via)
	}
	if _, has := f.auditDetail("run.create", id)["assistant_card"]; has {
		t.Error("a token request's audit detail names a card")
	}
	if f.cardUsedAt(cardID) != nil {
		t.Error("a token request used the card")
	}
}

func TestFailedActionLeavesTheCardUnused(t *testing.T) {
	f := newRunFixture(t)
	_, userID := f.userWithID("owner", store.Grant{Action: "run"})
	running := f.finishedRun("running") // not final: the engine refuses a re-run
	f.addCard(cardID, userID, store.CardRerunFailed, cardPtr(running), nil, time.Minute)

	code, got := f.sessionPost(userID, runPath(running, "/rerun-failed"), cardID, map[string]any{})
	if code != http.StatusConflict {
		t.Fatalf("rerun of a running run = %d %v, want 409", code, got)
	}
	if f.cardUsedAt(cardID) != nil {
		t.Error("a refused re-run used the card")
	}

	// The card is released, not spent: once the run is final the same card still counts.
	f.exec(`UPDATE runs SET state = 'partially_succeeded' WHERE id = $1`, running)
	code, got = f.sessionPost(userID, runPath(running, "/rerun-failed"), cardID, map[string]any{})
	if code != http.StatusCreated {
		t.Fatalf("retry = %d %v, want 201", code, got)
	}
	if via := f.viaOfRun(int64(got["id"].(float64))); via != "assistant" {
		t.Errorf("retry via = %q, want assistant", via)
	}
	if f.cardUsedAt(cardID) == nil {
		t.Error("the card has no used_at after the retry succeeded")
	}
}

func TestCardForAnotherEnvironmentIsNotUsed(t *testing.T) {
	f := newRunFixture(t)
	_, userID := f.userWithID("owner", store.Grant{Action: "run"})
	f.addCardWithParams(cardID, userID, store.CardRun, nil, cardPtr(f.jobID), runCardParams(prodEnvironment), time.Minute)

	code, got := f.sessionPost(userID, fmt.Sprintf("/api/v1/jobs/%d/runs", f.jobID), cardID, selectionBody(devEnvironment, false, "s1"))
	if code != http.StatusCreated {
		t.Fatalf("create run = %d %v, want 201", code, got)
	}
	id := int64(got["id"].(float64))
	if via := f.viaOfRun(id); via != "web" {
		t.Errorf("via = %q, want web", via)
	}
	if _, has := f.auditDetail("run.create", id)["assistant_card"]; has {
		t.Error("the audit detail names a card proposed for another environment")
	}
	if f.cardUsedAt(cardID) != nil {
		t.Error("a run in another environment used the card")
	}
}

func TestConcurrentRequestsUseACardOnce(t *testing.T) {
	f := newRunFixture(t)
	_, userID := f.userWithID("owner", store.Grant{Action: "run"})
	source := f.finishedRun("partially_succeeded")
	f.addCard(cardID, userID, store.CardRerunFailed, cardPtr(source), nil, time.Minute)

	const requests = 8
	vias := make(chan string, requests)
	var wg sync.WaitGroup
	for range requests {
		wg.Add(1)
		go func() {
			defer wg.Done()
			code, got := f.sessionPost(userID, runPath(source, "/rerun-failed"), cardID, map[string]any{})
			if code != http.StatusCreated {
				t.Errorf("rerun-failed = %d %v, want 201", code, got)
				return
			}
			vias <- f.viaOfRun(int64(got["id"].(float64)))
		}()
	}
	wg.Wait()
	close(vias)
	assistant := 0
	for via := range vias {
		if via == "assistant" {
			assistant++
		} else if via != "web" {
			t.Errorf("via = %q, want assistant or web", via)
		}
	}
	if assistant != 1 {
		t.Errorf("%d runs are via assistant, want exactly 1", assistant)
	}
	var audited int
	if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM audit_log WHERE action = 'run.create' AND detail->>'assistant_card' = $1`, cardID).Scan(&audited); err != nil {
		t.Fatalf("count audit: %v", err)
	}
	if audited != 1 {
		t.Errorf("%d audit entries name the card, want 1", audited)
	}
}
