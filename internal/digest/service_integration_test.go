//go:build integration

package digest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/assistantproxy"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// The digest of #payments is due on Monday 23 Nov 2026 at 09:00 UTC; the tests
// run five minutes later.
var (
	serviceDue = time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC)
	serviceNow = serviceDue.Add(5 * time.Minute)
)

const (
	payments  = "#payments"
	publicURL = "https://yd.example.com"
)

// fakeSummariser records the requests it gets and answers with answer or err.
type fakeSummariser struct {
	mu       sync.Mutex
	requests []assistantproxy.DigestRequest
	answer   func(req assistantproxy.DigestRequest) assistantproxy.DigestResult
	err      error
}

func (f *fakeSummariser) Digest(_ context.Context, req assistantproxy.DigestRequest) (assistantproxy.DigestResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, req)
	if f.err != nil {
		return assistantproxy.DigestResult{}, f.err
	}
	return f.answer(req), nil
}

func (f *fakeSummariser) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

type serviceFixture struct {
	*factsFixture
	fake *fakeSummariser
}

func newServiceFixture(t *testing.T) *serviceFixture {
	t.Helper()
	return &serviceFixture{factsFixture: newFactsFixture(t), fake: &fakeSummariser{}}
}

func (f *serviceFixture) service() *Service {
	return &Service{
		Pool: f.pool, Assistant: f.fake, PublicURL: publicURL,
		Now: func() time.Time { return serviceNow }, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func (f *serviceFixture) tick(svc *Service) {
	f.t.Helper()
	if err := svc.Tick(context.Background()); err != nil {
		f.t.Fatalf("Tick: %v", err)
	}
}

func (f *serviceFixture) digest(d store.TeamDigest) {
	f.t.Helper()
	if d.Channel == "" {
		d.Channel = payments
	}
	d.Weekday, d.LocalTime, d.Timezone = time.Monday, "09:00", "UTC"
	d.UpdatedAt = serviceNow.Add(-30 * 24 * time.Hour)
	if err := store.UpsertTeamDigest(context.Background(), f.pool, d); err != nil {
		f.t.Fatalf("UpsertTeamDigest: %v", err)
	}
}

// shipRun seeds one succeeded run of #payments in the digest's week.
func (f *serviceFixture) shipRun() int64 {
	return f.add(seedRun{state: "succeeded", channel: payments, title: "Deploy API", finished: serviceDue.Add(-24 * time.Hour)})
}

func (f *serviceFixture) assistant(s store.AssistantSettings) {
	f.t.Helper()
	s.Enabled = true
	if s.Level == "" {
		s.Level = store.LevelExplain
	}
	if s.Provider == "" {
		s.Provider = store.ProviderBedrock
	}
	s.Providers.Bedrock.Region = "eu-west-1"
	s.Models.Fast = "anthropic.fast"
	s.Models.Deep = "anthropic.deep"
	if s.Policy.Default == (store.LabelPolicy{}) {
		s.Policy.Default = store.LabelPolicy{Send: store.SendAny}
	}
	if s.Budget.TurnUnits == 0 {
		s.Budget = store.AssistantBudget{DailyUnits: 200000, TurnUnits: 60000}
	}
	if err := store.SaveAssistantSettings(context.Background(), f.pool, s); err != nil {
		f.t.Fatalf("SaveAssistantSettings: %v", err)
	}
}

func (f *serviceFixture) sends(channel string) []store.DigestSend {
	f.t.Helper()
	sends, err := store.LatestDigestSends(context.Background(), f.pool)
	if err != nil {
		f.t.Fatalf("LatestDigestSends: %v", err)
	}
	var out []store.DigestSend
	if s, ok := sends[channel]; ok {
		out = append(out, s)
	}
	return out
}

func (f *serviceFixture) count(query string, args ...any) int {
	f.t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		f.t.Fatalf("count: %v", err)
	}
	return n
}

// digestText returns the text of the only weekly_digest message of channel.
func (f *serviceFixture) digestText(channel string) string {
	f.t.Helper()
	if n := f.count(`SELECT count(*) FROM notifications WHERE kind = 'weekly_digest' AND channel = $1`, channel); n != 1 {
		f.t.Fatalf("weekly_digest rows for %s = %d, want 1", channel, n)
	}
	var payload []byte
	if err := f.pool.QueryRow(context.Background(),
		`SELECT payload FROM notifications WHERE kind = 'weekly_digest' AND channel = $1`, channel).Scan(&payload); err != nil {
		f.t.Fatalf("read digest: %v", err)
	}
	var msg struct{ Text string }
	if err := json.Unmarshal(payload, &msg); err != nil {
		f.t.Fatalf("decode digest: %v", err)
	}
	return msg.Text
}

func (f *serviceFixture) onlySend() store.DigestSend {
	f.t.Helper()
	sends := f.sends(payments)
	if len(sends) != 1 {
		f.t.Fatalf("sends of %s = %d, want 1", payments, len(sends))
	}
	return sends[0]
}

func answering(text string) func(assistantproxy.DigestRequest) assistantproxy.DigestResult {
	return func(assistantproxy.DigestRequest) assistantproxy.DigestResult {
		return assistantproxy.DigestResult{Outcome: assistantproxy.DigestDone, Text: text, UnitsIn: 1000, UnitsOut: 200}
	}
}

func TestTickQueuesTheDigestOnceWhenDue(t *testing.T) {
	f := newServiceFixture(t)
	runID := f.shipRun()
	f.digest(store.TeamDigest{Enabled: true})
	// A disabled team and a team whose day is not today get nothing.
	f.add(seedRun{state: "succeeded", channel: "#off", title: "Deploy API", finished: serviceDue.Add(-time.Hour)})
	f.digest(store.TeamDigest{Channel: "#off", Enabled: false})
	f.digest(store.TeamDigest{Channel: "#later", Enabled: true})
	if _, err := f.pool.Exec(context.Background(), `UPDATE team_digests SET weekday = 3 WHERE channel = '#later'`); err != nil {
		t.Fatal(err)
	}

	svc := f.service()
	f.tick(svc)
	f.tick(svc)

	text := f.digestText(payments)
	if !strings.Contains(text, "*Weekly digest for #payments*") || !strings.Contains(text, fmt.Sprintf("<%s/runs/%d|run %d>", publicURL, runID, runID)) {
		t.Errorf("text = %q, want the header and a run link", text)
	}
	send := f.onlySend()
	if send.State != store.DigestQueued || send.SummaryBy != store.SummaryByTemplate || send.FallbackReason != "" {
		t.Errorf("send = %+v, want queued by template without a reason", send)
	}
	if n := f.count(`SELECT count(*) FROM notifications WHERE kind = 'weekly_digest'`); n != 1 {
		t.Errorf("weekly_digest rows = %d, want 1", n)
	}
	if n := f.count(`SELECT count(*) FROM team_digest_sends WHERE channel <> $1`, payments); n != 0 {
		t.Errorf("sends of other teams = %d, want 0", n)
	}
	if f.fake.calls() != 0 {
		t.Errorf("assistant called %d times for a team that did not ask for it", f.fake.calls())
	}
}

func TestTickUsesTheAssistantAndBooksTheLedger(t *testing.T) {
	f := newServiceFixture(t)
	runID := f.shipRun()
	f.digest(store.TeamDigest{Enabled: true, UseAssistant: true})
	f.assistant(store.AssistantSettings{Prices: store.AssistantPrices{
		Fast: store.AssistantPrice{In: 1, Out: 5}, Deep: store.AssistantPrice{In: 3, Out: 15}}})
	f.fake.answer = answering(fmt.Sprintf("run %d shipped.", runID))

	f.tick(f.service())

	text := f.digestText(payments)
	if !strings.Contains(text, fmt.Sprintf("<%s/runs/%d|run %d> shipped.", publicURL, runID, runID)) || !strings.Contains(text, "Written by the assistant") {
		t.Errorf("text = %q, want the linked run and the footer", text)
	}
	send := f.onlySend()
	if send.SummaryBy != store.SummaryByAssistant || send.AssistantRequestID == nil || send.FallbackReason != "" {
		t.Fatalf("send = %+v, want written by the assistant with a request id", send)
	}
	row, err := store.AssistantRequestByID(context.Background(), f.pool, *send.AssistantRequestID)
	if err != nil {
		t.Fatalf("AssistantRequestByID: %v", err)
	}
	if row.UserID != 0 || row.Task != assistantproxy.TaskWeeklyDigest || row.Outcome != store.OutcomeDone ||
		row.UnitsIn != 1000 || row.UnitsOut != 200 || row.CostMicros != 2000 || row.Model != "anthropic.fast" {
		t.Errorf("ledger row = %+v", row)
	}
	if n := f.count(`SELECT count(*) FROM audit_log WHERE action = 'assistant.digest' AND target_id = $1`, row.ID); n != 1 {
		t.Errorf("assistant.digest audit rows = %d, want 1", n)
	}
	if f.fake.calls() != 1 {
		t.Fatalf("assistant called %d times, want 1", f.fake.calls())
	}
	req := f.fake.requests[0]
	facts, err := LoadFacts(context.Background(), f.pool, payments, serviceDue.Add(-Period), serviceDue)
	if err != nil {
		t.Fatal(err)
	}
	if req.Facts != FactsText(facts) || strings.Join(req.Labels, ",") != strings.Join(facts.Labels(), ",") ||
		req.RequestID != row.ID || req.Provider != store.ProviderBedrock || req.MaxUnits != 60000 {
		t.Errorf("request = %+v", req)
	}
}

func TestTickFallsBackWhenThePolicyRefuses(t *testing.T) {
	f := newServiceFixture(t)
	f.shipRun()
	f.digest(store.TeamDigest{Enabled: true, UseAssistant: true})
	f.assistant(store.AssistantSettings{Provider: store.ProviderAnthropic, Policy: store.AssistantPolicy{
		Default: store.LabelPolicy{Send: store.SendAny},
		Labels:  map[string]store.LabelPolicy{"prod": {Send: store.SendBedrockOnly}},
	}})
	f.fake.answer = answering("never")

	f.tick(f.service())

	send := f.onlySend()
	if send.SummaryBy != store.SummaryByTemplate || send.AssistantRequestID != nil ||
		!strings.Contains(send.FallbackReason, "prod") || !strings.Contains(send.FallbackReason, "the Anthropic API") {
		t.Errorf("send = %+v, want the template and a policy reason", send)
	}
	if f.fake.calls() != 0 {
		t.Errorf("assistant called %d times, want 0", f.fake.calls())
	}
	if n := f.count(`SELECT count(*) FROM assistant_requests`); n != 0 {
		t.Errorf("ledger rows = %d, want 0", n)
	}
}

func TestTickFallsBackWhenTheAssistantFails(t *testing.T) {
	f := newServiceFixture(t)
	f.shipRun()
	f.digest(store.TeamDigest{Enabled: true, UseAssistant: true})
	f.assistant(store.AssistantSettings{})
	f.fake.err = errors.New("connection refused")

	f.tick(f.service())

	send := f.onlySend()
	if send.SummaryBy != store.SummaryByTemplate || send.FallbackReason != "the assistant is not available" || send.AssistantRequestID == nil {
		t.Fatalf("send = %+v, want the template, the reason and the request id", send)
	}
	row, err := store.AssistantRequestByID(context.Background(), f.pool, *send.AssistantRequestID)
	if err != nil {
		t.Fatal(err)
	}
	if row.Outcome != store.OutcomeError || row.EndedAt == nil {
		t.Errorf("ledger row = %+v, want closed with outcome error", row)
	}
	if !strings.Contains(f.digestText(payments), "*Shipped* (1)") {
		t.Errorf("the template was not queued")
	}
}

func TestTickFallsBackWhenTheMonthlyBudgetIsUsed(t *testing.T) {
	f := newServiceFixture(t)
	f.shipRun()
	f.digest(store.TeamDigest{Enabled: true, UseAssistant: true})
	f.assistant(store.AssistantSettings{
		Prices: store.AssistantPrices{Fast: store.AssistantPrice{In: 1, Out: 5}, Deep: store.AssistantPrice{In: 3, Out: 15}},
		Budget: store.AssistantBudget{MonthlyUSD: 2, DailyUnits: 200000, TurnUnits: 60000},
	})
	if err := store.InsertAssistantRequest(context.Background(), f.pool, store.AssistantRequest{
		ID: "0b1f8c64-9d0e-4f5a-8a52-5f0c1e8f2a11", UserID: 1, StartedAt: serviceNow.Add(-time.Hour), Task: "explain",
		Provider: store.ProviderBedrock, Model: "m", CostMicros: 2_000_000, Outcome: store.OutcomeDone,
	}); err != nil {
		t.Fatalf("InsertAssistantRequest: %v", err)
	}
	f.fake.answer = answering("never")

	f.tick(f.service())

	send := f.onlySend()
	if send.SummaryBy != store.SummaryByTemplate || send.FallbackReason != "the assistant's monthly budget is used up" {
		t.Errorf("send = %+v, want the template and the budget reason", send)
	}
	if f.fake.calls() != 0 {
		t.Errorf("assistant called %d times, want 0", f.fake.calls())
	}
}

func TestTickEscapesTheAssistantsText(t *testing.T) {
	f := newServiceFixture(t)
	runID := f.shipRun()
	f.digest(store.TeamDigest{Enabled: true, UseAssistant: true})
	f.assistant(store.AssistantSettings{})
	f.fake.answer = answering(fmt.Sprintf("<!channel> run %d", runID))

	f.tick(f.service())

	text := f.digestText(payments)
	if strings.Contains(text, "<!channel>") {
		t.Errorf("text = %q, want the broadcast mention escaped", text)
	}
}

func TestTickAlsoQueuesTheWebhook(t *testing.T) {
	f := newServiceFixture(t)
	older := f.shipRun()
	newer := f.add(seedRun{state: "failed", channel: payments, title: "Deploy API", endReason: "boom", finished: serviceDue.Add(-2 * time.Hour)})
	f.digest(store.TeamDigest{Enabled: true, WebhookURL: "https://hooks.example.com/digest", WebhookSecret: "digest_hook"})

	f.tick(f.service())

	var address string
	var payload []byte
	if err := f.pool.QueryRow(context.Background(),
		`SELECT channel, payload FROM notifications WHERE kind = 'webhook:weekly_digest'`).Scan(&address, &payload); err != nil {
		t.Fatalf("read webhook row: %v", err)
	}
	var row struct {
		SecretName string `json:"secret_name"`
		Body       struct {
			Channel, Text, From, To string
			SummaryBy               string  `json:"summary_by"`
			RunIDs                  []int64 `json:"run_ids"`
		}
	}
	if err := json.Unmarshal(payload, &row); err != nil {
		t.Fatal(err)
	}
	if address != "https://hooks.example.com/digest" || row.SecretName != "digest_hook" {
		t.Errorf("address %q, secret %q", address, row.SecretName)
	}
	if row.Body.Channel != payments || row.Body.SummaryBy != "template" || row.Body.Text != f.digestText(payments) ||
		row.Body.From != serviceDue.Add(-Period).Format(time.RFC3339) || row.Body.To != serviceDue.Format(time.RFC3339) {
		t.Errorf("body = %+v", row.Body)
	}
	if len(row.Body.RunIDs) != 2 || row.Body.RunIDs[0] != min(older, newer) || row.Body.RunIDs[1] != max(older, newer) {
		t.Errorf("run_ids = %v, want %d and %d ascending", row.Body.RunIDs, older, newer)
	}
}

func TestTickQuietWeekUsesTheTemplate(t *testing.T) {
	f := newServiceFixture(t)
	f.digest(store.TeamDigest{Enabled: true, UseAssistant: true})
	f.assistant(store.AssistantSettings{})
	f.fake.answer = answering("never")

	f.tick(f.service())

	if text := f.digestText(payments); !strings.Contains(text, "Nothing ran for this team this week.") {
		t.Errorf("text = %q", text)
	}
	if send := f.onlySend(); send.SummaryBy != store.SummaryByTemplate || send.FallbackReason != "" {
		t.Errorf("send = %+v, want the template without a reason", send)
	}
	if f.fake.calls() != 0 {
		t.Errorf("assistant called %d times, want 0", f.fake.calls())
	}
}

func TestTickTwoServicesBuildOneDigest(t *testing.T) {
	f := newServiceFixture(t)
	f.shipRun()
	f.digest(store.TeamDigest{Enabled: true})

	var wg sync.WaitGroup
	for range 2 {
		svc := f.service()
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := svc.Tick(context.Background()); err != nil {
				t.Errorf("Tick: %v", err)
			}
		}()
	}
	wg.Wait()

	if n := f.count(`SELECT count(*) FROM notifications WHERE kind = 'weekly_digest'`); n != 1 {
		t.Errorf("weekly_digest rows = %d, want 1", n)
	}
}

func TestTickFallsBackForALabelOnlyInStepHealth(t *testing.T) {
	f := newServiceFixture(t)
	f.shipRun()
	// A cancelled prod run is in no list, but step health counts its legs.
	f.add(seedRun{state: "cancelled", channel: payments, label: "prod", finished: serviceDue.Add(-2 * time.Hour), legs: []seedLeg{
		{use: "deploy", service: "api", state: "succeeded", dur: time.Second},
	}})
	// The listed run is staging, so only step health shows prod.
	if _, err := f.pool.Exec(context.Background(), `UPDATE runs SET label = 'staging' WHERE state = 'succeeded'`); err != nil {
		t.Fatal(err)
	}
	f.digest(store.TeamDigest{Enabled: true, UseAssistant: true})
	f.assistant(store.AssistantSettings{Provider: store.ProviderAnthropic, Policy: store.AssistantPolicy{
		Default: store.LabelPolicy{Send: store.SendAny},
		Labels:  map[string]store.LabelPolicy{"prod": {Send: store.SendBedrockOnly}},
	}})
	f.fake.answer = answering("never")

	f.tick(f.service())

	send := f.onlySend()
	if send.SummaryBy != store.SummaryByTemplate || !strings.Contains(send.FallbackReason, "prod") {
		t.Errorf("send = %+v, want the template and a policy reason naming prod", send)
	}
	if f.fake.calls() != 0 {
		t.Errorf("assistant called %d times, want 0: prod step names must not reach the provider", f.fake.calls())
	}
}

func TestTickAFailedBuildEndsFailedWithAFixedReason(t *testing.T) {
	f := newServiceFixture(t)
	f.shipRun()
	f.digest(store.TeamDigest{Enabled: true})
	if _, err := f.pool.Exec(context.Background(), `ALTER TABLE legs RENAME TO legs_gone`); err != nil {
		t.Fatal(err)
	}

	f.tick(f.service())

	send := f.onlySend()
	if send.State != store.DigestFailed || send.FinishedAt == nil ||
		send.FallbackReason != "the digest could not be built; see the orchestrator log" {
		t.Errorf("send = %+v, want failed with the fixed reason and no database error", send)
	}
	if n := f.count(`SELECT count(*) FROM notifications WHERE kind = 'weekly_digest'`); n != 0 {
		t.Errorf("weekly_digest rows = %d, want 0", n)
	}
}

func TestTickReleasesTheClaimWhenShutDownDuringTheAssistantCall(t *testing.T) {
	f := newServiceFixture(t)
	f.shipRun()
	f.digest(store.TeamDigest{Enabled: true, UseAssistant: true})
	f.assistant(store.AssistantSettings{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.fake.answer = func(assistantproxy.DigestRequest) assistantproxy.DigestResult {
		cancel() // the orchestrator is shut down while the model answers
		return assistantproxy.DigestResult{Outcome: assistantproxy.DigestDone, Text: "late"}
	}

	if err := f.service().Tick(ctx); err != nil {
		t.Fatalf("Tick: %v", err)
	}

	send := f.onlySend()
	if send.State != store.DigestBuilding {
		t.Fatalf("send = %+v, want still building", send)
	}
	if n := f.count(`SELECT count(*) FROM notifications WHERE kind = 'weekly_digest'`); n != 0 {
		t.Errorf("weekly_digest rows = %d, want 0", n)
	}
	due, ok := DueAt(store.TeamDigest{Channel: payments, Enabled: true, Weekday: time.Monday, LocalTime: "09:00", Timezone: "UTC",
		UpdatedAt: serviceNow.Add(-30 * 24 * time.Hour)}, serviceNow)
	if !ok {
		t.Fatal("the digest is not due")
	}
	_, claimed, err := store.ClaimDigestSend(context.Background(), f.pool, payments, due, due.Add(-Period), due, serviceNow.Add(time.Second), claimLease)
	if err != nil || !claimed {
		t.Errorf("the next orchestrator's claim = %v, %v; want it to take the send over", claimed, err)
	}
}

func TestTickBooksARefusalAsAFinishedCallWithItsUnits(t *testing.T) {
	f := newServiceFixture(t)
	f.shipRun()
	f.digest(store.TeamDigest{Enabled: true, UseAssistant: true})
	f.assistant(store.AssistantSettings{Prices: store.AssistantPrices{
		Fast: store.AssistantPrice{In: 1, Out: 5}, Deep: store.AssistantPrice{In: 3, Out: 15}}})
	f.fake.answer = func(assistantproxy.DigestRequest) assistantproxy.DigestResult {
		return assistantproxy.DigestResult{Outcome: assistantproxy.DigestRefusal, UnitsIn: 1000, UnitsOut: 10}
	}

	f.tick(f.service())

	send := f.onlySend()
	if send.SummaryBy != store.SummaryByTemplate || send.FallbackReason != "the assistant declined to write it" || send.AssistantRequestID == nil {
		t.Fatalf("send = %+v, want the template, the reason and the request id", send)
	}
	row, err := store.AssistantRequestByID(context.Background(), f.pool, *send.AssistantRequestID)
	if err != nil {
		t.Fatal(err)
	}
	if row.Outcome != store.OutcomeDone || row.UnitsIn != 1000 || row.UnitsOut != 10 {
		t.Errorf("ledger row = %+v, want outcome done with the units booked", row)
	}
}

func TestQueueLeavesNoOutboxRowWhenTheSendIsAlreadyQueued(t *testing.T) {
	f := newServiceFixture(t)
	f.shipRun()
	d := store.TeamDigest{Channel: payments, Enabled: true, WebhookURL: "https://hooks.example.com/digest"}
	f.digest(d)
	send, ok, err := store.ClaimDigestSend(context.Background(), f.pool, payments, serviceDue, serviceDue.Add(-Period), serviceDue, serviceNow, claimLease)
	if err != nil || !ok {
		t.Fatalf("claim = %v, %v", ok, err)
	}
	// Another orchestrator finished the same send first.
	if err := store.FinishDigestSend(context.Background(), f.pool, send.ID, store.DigestQueued, store.SummaryByTemplate, "", "", serviceNow); err != nil {
		t.Fatal(err)
	}

	err = f.service().queue(context.Background(), d, send, built{text: "late", summaryBy: store.SummaryByTemplate}, serviceNow)

	if !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("queue error = %v, want ErrNotFound", err)
	}
	if n := f.count(`SELECT count(*) FROM notifications`); n != 0 {
		t.Errorf("outbox rows = %d, want 0: enqueue and finish are one transaction", n)
	}
}

// With the feature switch off the digest still goes out, from the template, and says why.
func TestTickFallsBackWhenTheDigestFeatureIsSwitchedOff(t *testing.T) {
	f := newServiceFixture(t)
	f.shipRun()
	f.digest(store.TeamDigest{Enabled: true, UseAssistant: true})
	f.assistant(store.AssistantSettings{Features: store.AssistantFeatures{Off: []string{assistantproxy.TaskWeeklyDigest}}})
	f.fake.answer = answering("never")

	f.tick(f.service())

	send := f.onlySend()
	if send.SummaryBy != store.SummaryByTemplate || send.AssistantRequestID != nil ||
		send.FallbackReason != "the weekly digest summary is turned off by an admin" {
		t.Errorf("send = %+v, want the template and the switch as the reason", send)
	}
	if f.fake.calls() != 0 {
		t.Errorf("assistant called %d times, want 0", f.fake.calls())
	}
	if n := f.count(`SELECT count(*) FROM assistant_requests`); n != 0 {
		t.Errorf("ledger rows = %d, want 0", n)
	}
	if !strings.Contains(f.digestText(payments), "*Shipped* (1)") {
		t.Errorf("the template digest was not queued")
	}
}
