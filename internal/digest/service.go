package digest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rcss-labs/yumdrake/internal/assistantproxy"
	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/notify"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	// claimLease is how long one orchestrator holds a digest it is building.
	claimLease = 10 * time.Minute
	// assistantCallTimeout bounds the one model call of a digest.
	assistantCallTimeout = 3 * time.Minute
	// cleanupTimeout bounds the ledger writes that must survive a cancelled ctx.
	cleanupTimeout = 10 * time.Second
)

// Service builds and queues the digests that are due. Several orchestrators
// may run it at once: store.ClaimDigestSend lets one of them build each digest.
type Service struct {
	Pool *pgxpool.Pool
	// Assistant is nil when the assistant is not configured; every digest then
	// uses the template.
	Assistant assistantproxy.Summariser
	PublicURL string
	Now       func() time.Time
	Log       *slog.Logger
}

// Run calls Tick once, then every interval until ctx ends. A Tick error is
// logged and the loop goes on.
func (s *Service) Run(ctx context.Context, every time.Duration) {
	tick := func() {
		if err := s.Tick(ctx); err != nil && ctx.Err() == nil {
			s.Log.Error("weekly digest tick failed", "error", err.Error())
		}
	}
	tick()
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			tick()
		}
	}
}

// Tick builds and queues every digest that is due now. One team's failure is
// logged and does not stop the others. When ctx ends, it stops and gives up
// the claim of the digest it was building, so the next orchestrator builds it.
func (s *Service) Tick(ctx context.Context) error {
	digests, err := store.ListTeamDigests(ctx, s.Pool)
	if err != nil {
		return err
	}
	for _, d := range digests {
		if ctx.Err() != nil {
			return nil
		}
		now := s.Now()
		due, ok := DueAt(d, now)
		if !ok {
			continue
		}
		send, ok, err := store.ClaimDigestSend(ctx, s.Pool, d.Channel, due, due.Add(-Period), due, now, claimLease)
		if err != nil {
			s.Log.Error("claim weekly digest failed", "channel", d.Channel, "error", err.Error())
			continue
		}
		if !ok {
			continue
		}
		if err := s.buildAndQueue(ctx, d, send, now); err != nil {
			if ctx.Err() != nil {
				s.release(ctx, send.ID)
				return nil
			}
			s.Log.Error("weekly digest failed", "channel", d.Channel, "error", err.Error())
			s.finishFailed(ctx, send.ID)
		}
	}
	return nil
}

// failedReason is what admins see for a send that could not be built; the
// cause is in the orchestrator log, where it cannot leak a database error.
const failedReason = "the digest could not be built; see the orchestrator log"

// finishFailed ends a send as failed. It uses a context that outlives ctx.
func (s *Service) finishFailed(ctx context.Context, sendID int64) {
	fresh, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	if err := store.FinishDigestSend(fresh, s.Pool, sendID, store.DigestFailed, "", "", failedReason, s.Now()); err != nil {
		s.Log.Error("finish failed weekly digest failed", "send", sendID, "error", err.Error())
	}
}

// release gives the claim of a send back after a shutdown, so the next
// orchestrator takes it over instead of the send ending failed for good.
func (s *Service) release(ctx context.Context, sendID int64) {
	fresh, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	if err := store.ReleaseDigestSend(fresh, s.Pool, sendID, s.Now()); err != nil {
		s.Log.Error("release weekly digest failed", "send", sendID, "error", err.Error())
	}
}

// built is a finished digest message and how it was made.
type built struct {
	text, summaryBy, requestID, fallbackReason string
	facts                                      Facts
}

func (s *Service) buildAndQueue(ctx context.Context, d store.TeamDigest, send store.DigestSend, now time.Time) error {
	facts, err := LoadFacts(ctx, s.Pool, d.Channel, send.PeriodFrom, send.DueAt)
	if err != nil {
		return fmt.Errorf("load facts: %w", err)
	}
	loc, err := time.LoadLocation(d.Timezone)
	if err != nil {
		loc = time.UTC
	}
	b := built{facts: facts, summaryBy: store.SummaryByTemplate}
	if !facts.Empty() && d.UseAssistant {
		answer, requestID, reason := s.askAssistant(ctx, d, send, facts, now)
		b.requestID = requestID
		if err := ctx.Err(); err != nil {
			return err
		}
		if reason == "" {
			b.text = Finish(answer, facts, s.PublicURL, loc)
			b.summaryBy = store.SummaryByAssistant
		} else {
			b.fallbackReason = reason
		}
	}
	if b.text == "" {
		b.text = Template(facts, s.PublicURL, loc)
	}
	return s.queue(ctx, d, send, b, now)
}

// queue puts the message, and the webhook call when the team has one, in the
// outbox and ends the send, all in one transaction.
func (s *Service) queue(ctx context.Context, d store.TeamDigest, send store.DigestSend, b built, now time.Time) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("queue digest: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := notify.EnqueueDigest(ctx, tx, d.Channel, b.text, now); err != nil {
		return fmt.Errorf("queue digest: %w", err)
	}
	if d.WebhookURL != "" {
		body := notify.DigestWebhook{
			Channel:   d.Channel,
			From:      send.PeriodFrom.UTC().Format(time.RFC3339),
			To:        send.PeriodTo.UTC().Format(time.RFC3339),
			SummaryBy: b.summaryBy,
			Text:      b.text,
			RunIDs:    mentionedRunIDs(b.facts),
			At:        now.UTC().Format(time.RFC3339),
		}
		if err := notify.EnqueueDigestWebhook(ctx, tx, d.WebhookURL, d.WebhookSecret, body, now); err != nil {
			return fmt.Errorf("queue digest webhook: %w", err)
		}
	}
	if err := store.FinishDigestSend(ctx, tx, send.ID, store.DigestQueued, b.summaryBy, b.requestID, b.fallbackReason, now); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("queue digest: %w", err)
	}
	return nil
}

// mentionedRunIDs is the distinct ids of every run in f, ascending.
func mentionedRunIDs(f Facts) []int64 {
	ids := []int64{}
	for _, runs := range [][]RunFact{f.Shipped, f.Failed, f.Restores} {
		for _, r := range runs {
			ids = append(ids, r.RunID)
		}
	}
	for _, drift := range f.Drift {
		ids = append(ids, drift.RunID)
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// askAssistant tries to have the assistant write the digest. When reason is
// not "", the template must be used and reason says why. requestID is the
// ledger row, "" when none was made.
func (s *Service) askAssistant(ctx context.Context, d store.TeamDigest, send store.DigestSend, facts Facts, now time.Time) (answer, requestID, reason string) {
	if s.Assistant == nil {
		return "", "", "the assistant is not configured"
	}
	settings, err := store.LoadAssistantSettings(ctx, s.Pool)
	if err != nil {
		s.Log.Error("load assistant settings failed", "channel", d.Channel, "error", err.Error())
		return "", "", "the assistant is not available"
	}
	if !settings.Enabled {
		return "", "", "the assistant is off"
	}
	if on, _ := assistantproxy.FeatureState(settings.Features, assistantproxy.TaskWeeklyDigest); !on {
		return "", "", "the weekly digest summary is turned off by an admin"
	}
	for _, label := range facts.Labels() {
		if !assistantproxy.Allows(assistantproxy.PolicyFor(settings.Policy, label).Send, settings.Provider) {
			shown := label
			if shown == "" {
				shown = "unlabelled"
			}
			return "", "", fmt.Sprintf("the data policy keeps %s data from %s", shown, assistantproxy.ProviderWord(settings.Provider))
		}
	}
	if used, err := s.monthlyBudgetUsed(ctx, settings, now); err != nil {
		s.Log.Error("check assistant budget failed", "channel", d.Channel, "error", err.Error())
		return "", "", "the assistant is not available"
	} else if used {
		return "", "", "the assistant's monthly budget is used up"
	}

	requestID, err = newUUID()
	if err != nil {
		s.Log.Error("make assistant request id failed", "error", err.Error())
		return "", "", "the assistant is not available"
	}
	if err := s.openLedgerRow(ctx, d, send, settings, requestID, now); err != nil {
		s.Log.Error("record assistant request failed", "channel", d.Channel, "error", err.Error())
		return "", "", "the assistant is not available"
	}

	callCtx, cancel := context.WithTimeout(ctx, assistantCallTimeout)
	defer cancel()
	result, callErr := s.Assistant.Digest(callCtx, assistantproxy.DigestRequest{
		RequestID:      requestID,
		Provider:       settings.Provider,
		Model:          settings.Models.Fast,
		ProviderConfig: providerConfig(settings),
		Policy:         settings.Policy,
		Labels:         facts.Labels(),
		Facts:          FactsText(facts),
		MaxUnits:       settings.Budget.TurnUnits,
	})

	outcome := store.OutcomeError
	switch {
	case callErr != nil && ctx.Err() != nil:
		outcome = store.OutcomeCancelled
		reason = "the assistant is not available"
	case callErr != nil:
		s.Log.Error("assistant digest call failed", "channel", d.Channel, "request", requestID, "error", callErr.Error())
		reason = "the assistant is not available"
	case result.Outcome == assistantproxy.DigestRefusal:
		outcome = store.OutcomeDone // the call finished and its units were spent
		reason = "the assistant declined to write it"
	case result.Outcome == assistantproxy.DigestLimitUnits:
		outcome = store.OutcomeBudget
		reason = "the assistant reached its per-answer limit"
	case result.Outcome == assistantproxy.DigestError:
		reason = "the assistant failed: " + result.Error
	case result.Outcome == assistantproxy.DigestDone && result.Text != "":
		outcome = store.OutcomeDone
		answer = result.Text
	case result.Outcome == assistantproxy.DigestDone:
		reason = "the assistant gave no answer"
	default:
		reason = "the assistant failed: unknown outcome " + result.Outcome
	}

	cleanup, cancelCleanup := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancelCleanup()
	if callErr == nil {
		price, priced := s.fastPrice(cleanup, settings)
		cost := store.AssistantCostMicros(result.UnitsIn, result.UnitsOut, price)
		if err := store.AddAssistantUsage(cleanup, s.Pool, requestID, result.UnitsIn, result.UnitsOut, cost, priced); err != nil {
			s.Log.Error("book assistant usage failed", "request", requestID, "error", err.Error())
		}
	}
	if err := store.CloseAssistantRequest(cleanup, s.Pool, requestID, outcome, s.Now()); err != nil {
		s.Log.Error("close assistant request failed", "request", requestID, "error", err.Error())
	}
	return answer, requestID, reason
}

// openLedgerRow writes the assistant request and its audit entry in one transaction.
func (s *Service) openLedgerRow(ctx context.Context, d store.TeamDigest, send store.DigestSend, settings store.AssistantSettings, requestID string, now time.Time) error {
	contextJSON := fmt.Sprintf(`{"channel":%q,"due_at":%q}`, d.Channel, send.DueAt.UTC().Format(time.RFC3339))
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	row := store.AssistantRequest{
		ID: requestID, UserID: 0, StartedAt: now, Task: assistantproxy.TaskWeeklyDigest,
		Provider: settings.Provider, Model: settings.Models.Fast, Context: []byte(contextJSON), Outcome: store.OutcomeOpen,
	}
	if err := store.InsertAssistantRequest(ctx, tx, row); err != nil {
		return err
	}
	event := audit.Event{Action: "assistant.digest", TargetType: "assistant_request", TargetID: requestID, Detail: map[string]any{
		"request": requestID, "channel": d.Channel, "provider": settings.Provider, "model": settings.Models.Fast,
	}}
	if err := audit.Record(ctx, tx, nil, now, event); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// monthlyBudgetUsed reports whether this month's assistant cost has reached
// the monthly cap, counting the cost booked so far.
func (s *Service) monthlyBudgetUsed(ctx context.Context, settings store.AssistantSettings, now time.Time) (bool, error) {
	if settings.Budget.MonthlyUSD <= 0 {
		return false, nil
	}
	general, err := store.LoadGeneralSettings(ctx, s.Pool)
	if err != nil {
		return false, err
	}
	location, err := time.LoadLocation(general.DefaultTimezone)
	if err != nil {
		return false, errors.New("the default time zone is unknown: " + err.Error())
	}
	local := now.In(location)
	month := time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, location)
	cost, err := store.AssistantCostSince(ctx, s.Pool, month)
	if err != nil {
		return false, err
	}
	return cost >= int64(settings.Budget.MonthlyUSD*1e6), nil
}

// fastPrice is the price to book a digest at, and whether one is known. The digest uses the fast model. When it
// cannot be read the digest is booked unpriced, like a chat turn, and the price refresh fills the cost in later.
func (s *Service) fastPrice(ctx context.Context, settings store.AssistantSettings) (store.AssistantPrice, bool) {
	book, err := store.LoadAssistantPriceBook(ctx, s.Pool)
	if err != nil {
		s.Log.Error("load assistant prices failed", "error", err.Error())
		return store.AssistantPrice{}, false
	}
	return book.EffectivePrice(settings, store.SlotFast)
}

func providerConfig(settings store.AssistantSettings) map[string]string {
	switch settings.Provider {
	case store.ProviderBedrock:
		return map[string]string{"region": settings.Providers.Bedrock.Region}
	case store.ProviderAnthropic:
		return map[string]string{"key_secret": settings.Providers.Anthropic.KeySecret}
	case store.ProviderOpenAI:
		return map[string]string{"key_secret": settings.Providers.OpenAI.KeySecret}
	case store.ProviderGemini:
		return map[string]string{"key_secret": settings.Providers.Gemini.KeySecret}
	}
	return map[string]string{}
}

// newUUID returns a random version 4 UUID.
func newUUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:], nil
}
