package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/assistantproxy"
	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	maxAssistantMessageRunes = 4000
	maxAssistantToolCalls    = 12
	// assistantCleanupTimeout bounds the work done after a turn ends, which
	// must finish even when the client has gone.
	assistantCleanupTimeout = 5 * time.Second
)

// assistantPages are the pages the web names in AssistantPageContext.
var assistantPages = map[string]bool{
	"run": true, "approval": true, "job": true, "inventory": true, "service": true, "overview": true, "queue": true, "other": true,
}

type assistantChatRequest struct {
	Task           string                     `json:"task"`
	Message        string                     `json:"message" text:"multiline"`
	Context        assistantproxy.PageContext `json:"context"`
	ConversationID string                     `json:"conversation_id"`
}

// newAssistantUUID returns a random version 4 UUID.
func newAssistantUUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:], nil
}

// problem returns what is wrong with the body, or "".
func (req assistantChatRequest) problem() string {
	switch {
	case !assistantproxy.KnownTask(req.Task):
		return "task is not one the assistant serves"
	case req.Message == "" || utf8.RuneCountInString(req.Message) > maxAssistantMessageRunes:
		return "message must be 1 to 4000 characters"
	case !assistantPages[req.Context.Page]:
		return "context.page is not a known page"
	case len(req.Context.Environment) > 100:
		return "context.environment is too long"
	case len(req.Context.Service) > 200:
		return "context.service is too long"
	case (req.Context.Service == "") != (req.Context.Environment == "") && req.Context.Page == "service":
		return "context.service and context.environment go together"
	case req.Context.RunID < 0 || req.Context.JobID < 0:
		return "context ids must be positive"
	case (req.Task == assistantproxy.TaskExplainFailure || req.Task == assistantproxy.TaskPlanSummary || req.Task == assistantproxy.TaskWhatChanged || req.Task == assistantproxy.TaskExplainStuck) && req.Context.RunID == 0:
		return "context.run_id is required for this task"
	case req.Task == assistantproxy.TaskCheckDeploy && req.Context.RunID == 0 && req.Context.Service == "":
		return "context.run_id, or context.service and context.environment, is required for this task"
	case req.Task == assistantproxy.TaskExplainJob && req.Context.JobID == 0:
		return "context.job_id is required for this task"
	case req.ConversationID != "" && !uuidPattern.MatchString(req.ConversationID):
		return "conversation_id must be a UUID"
	}
	return ""
}

// resetTime is when a refused budget comes back: the start of the next month
// or day in the installation zone.
func resetTime(refusal string, now time.Time, zone string) (time.Time, error) {
	if refusal == "month" {
		start, err := monthStart(now, zone)
		return start.AddDate(0, 1, 0), err
	}
	start, err := dayStart(now, zone)
	return start.AddDate(0, 0, 1), err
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

// assistantChat serves POST /assistant/chat: one turn of the assistant.
// Nothing is forwarded to the assistant until every check has passed. From the
// moment the request row exists, one deferred block ends the turn however it
// ends: it revokes the token, closes the row and gives the slot back.
func (s *server) assistantChat(w http.ResponseWriter, r *http.Request) {
	if !s.assistantConfigured(w) {
		return
	}
	ctx := r.Context()
	settings, ok := s.assistantEnabled(w, r)
	if !ok {
		return
	}
	principal, ok := sessionOnly(w, r)
	if !ok {
		return
	}
	var req assistantChatRequest
	if !decodeBody(w, r, &req) {
		return
	}
	if problem := req.problem(); problem != "" {
		invalid(w, problem)
		return
	}
	if !assistantFeatureAllowed(w, settings, req.Task) {
		return
	}

	// The target of the question decides whether the person may ask it.
	var run *store.Run
	if req.Context.RunID != 0 {
		found, err := store.GetRun(ctx, s.Pool, req.Context.RunID)
		switch {
		case errors.Is(err, store.ErrNotFound):
			notFound(w, "run")
			return
		case err != nil:
			s.internalError(w, r, err)
			return
		}
		run = &found
		if !principal.Can(auth.UseAssistant, targetOfRun(found)) {
			forbidden(w)
			return
		}
	}
	if req.Context.JobID != 0 {
		source, err := store.GetJobSource(ctx, s.Pool, req.Context.JobID)
		switch {
		case errors.Is(err, store.ErrNotFound):
			notFound(w, "job")
			return
		case err != nil:
			s.internalError(w, r, err)
			return
		}
		allowed, err := s.assistantMayUseJob(r, principal, source)
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		if !allowed {
			forbidden(w)
			return
		}
	}
	var serviceLabel string
	if req.Context.Service != "" && req.Context.Environment != "" {
		scope, refusal := s.liveScopeOf(r.Context(), req.Context.Service, req.Context.Environment)
		if refusal != nil {
			refusal.write(w, s, r)
			return
		}
		if !principal.Can(auth.UseAssistant, auth.Target{Label: scope.env.Label, Environment: scope.env.Name}) {
			forbidden(w)
			return
		}
		serviceLabel = scope.env.Label
	}
	if run == nil && req.Context.JobID == 0 && serviceLabel == "" && !principal.CanSomewhere(auth.UseAssistant) {
		forbidden(w)
		return
	}

	// Data policy: what the run's label allows to reach this provider.
	if run != nil {
		send := assistantproxy.PolicyFor(settings.Policy, run.Label).Send
		if !assistantproxy.Allows(send, settings.Provider) {
			writeError(w, http.StatusForbidden, codeDataPolicy, assistantproxy.Refusal(run.Label, send, settings.Provider))
			return
		}
	}

	if serviceLabel != "" {
		send := assistantproxy.PolicyFor(settings.Policy, serviceLabel).Send
		if !assistantproxy.Allows(send, settings.Provider) {
			writeError(w, http.StatusForbidden, codeDataPolicy, assistantproxy.Refusal(serviceLabel, send, settings.Provider))
			return
		}
	}

	// Budget.
	general, err := store.LoadGeneralSettings(ctx, s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	now := s.Now()
	today, err := dayStart(now, general.DefaultTimezone)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	month, err := monthStart(now, general.DefaultTimezone)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	usedToday, err := store.AssistantUnitsSince(ctx, s.Pool, principal.UserID, today)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	monthCost, err := store.AssistantCostSince(ctx, s.Pool, month)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	allowed := budgetAllowance(settings.Budget, usedToday, monthCost)
	if allowed.Refusal != "" {
		resetAt, err := resetTime(allowed.Refusal, now, general.DefaultTimezone)
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		writeError(w, http.StatusTooManyRequests, codeAssistantBudget, budgetMessage(allowed.Refusal, settings.Budget, resetAt))
		return
	}

	// A place for one more answer in progress.
	release, ok := s.assistantTurns.acquire(principal.UserID, s.MaxAssistantTurns, s.MaxAssistantTurnsPerUser)
	if !ok {
		w.Header().Set("Retry-After", strconv.Itoa(streamRetryAfterSeconds))
		writeError(w, http.StatusTooManyRequests, codeTooMany, "You already have two answers in progress.")
		return
	}

	// From here the turn is booked: every way out ends it.
	requestID, err := newAssistantUUID()
	if err != nil {
		release()
		s.internalError(w, r, err)
		return
	}
	slot, _ := assistantproxy.SlotFor(req.Task)
	model := settings.SlotModel(slot)
	price, priced, err := s.assistantSlotPrice(ctx, settings, slot)
	if err != nil {
		release()
		s.internalError(w, r, err)
		return
	}
	outcome := store.OutcomeError
	booked := false // the request row and the token exist
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), assistantCleanupTimeout)
		defer cancel()
		if booked {
			at := s.Now()
			if _, err := store.RevokeAssistantTokens(cleanup, s.Pool, requestID, at); err != nil {
				s.Log.Error("revoke assistant token failed", "request", requestID, "error", err.Error())
			}
			if err := store.CloseAssistantRequest(cleanup, s.Pool, requestID, outcome, at); err != nil {
				s.Log.Error("close assistant request failed", "request", requestID, "error", err.Error())
			}
		}
		release()
	}()

	pageJSON, err := json.Marshal(req.Context)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	askDetail := map[string]any{"request": requestID, "task": req.Task, "provider": settings.Provider, "model": model}
	if req.Context.RunID != 0 {
		askDetail["run_id"] = req.Context.RunID
	}
	if req.Context.JobID != 0 {
		askDetail["job_id"] = req.Context.JobID
	}
	var delegated string
	err = s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		row := store.AssistantRequest{ID: requestID, UserID: principal.UserID, StartedAt: now, Task: req.Task,
			Provider: settings.Provider, Model: model, Context: pageJSON, Outcome: store.OutcomeOpen}
		if err := store.InsertAssistantRequest(ctx, tx, row); err != nil {
			return audit.Event{}, err
		}
		var mintErr error
		delegated, _, mintErr = auth.NewAssistantToken(ctx, tx, principal.UserID, requestID, now)
		if mintErr != nil {
			return audit.Event{}, mintErr
		}
		return audit.Event{Action: "assistant.ask", TargetType: "assistant_request", TargetID: requestID, Detail: askDetail}, nil
	})
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	booked = true

	envelope := assistantproxy.Envelope{
		RequestID:      requestID,
		User:           assistantproxy.EnvelopeUser{ID: principal.UserID, Name: principal.Name},
		Task:           req.Task,
		Message:        req.Message,
		Context:        req.Context,
		DelegatedToken: delegated,
		Provider:       settings.Provider,
		Model:          model,
		ProviderConfig: providerConfig(settings),
		Policy:         settings.Policy,
		Cards:          settings.Level == store.LevelSuggest,
		Limits:         assistantproxy.Limits{MaxUnits: allowed.MaxUnits, MaxToolCalls: maxAssistantToolCalls},
		DisabledTools:  assistantproxy.DisabledTools(settings.Features),
	}
	if req.ConversationID != "" {
		envelope.ConversationID = &req.ConversationID
	}

	turnCtx, cancelTurn := context.WithTimeout(ctx, s.AssistantTurnTimeout)
	defer cancelTurn()
	upstream, err := s.Assistant.Chat(turnCtx, envelope)
	if err != nil {
		if ctx.Err() != nil {
			outcome = store.OutcomeCancelled
			return
		}
		s.Log.Error("assistant chat failed", "request", requestID, "error", err.Error())
		writeError(w, http.StatusServiceUnavailable, codeAssistantUnavailable, "The assistant is not available right now.")
		return
	}

	controller := http.NewResponseController(w)
	_ = controller.SetWriteDeadline(time.Time{})
	header := w.Header()
	header.Set("Content-Type", "text/event-stream")
	header.Set("Cache-Control", "no-cache")
	header.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	_ = controller.Flush()
	send := func(data []byte) error {
		if _, err := w.Write(data); err != nil {
			return err
		}
		return controller.Flush()
	}

	bookingCtx := context.WithoutCancel(ctx)
	var totalUnits int64
	outcome = assistantproxy.Relay(turnCtx, upstream, send, s.AssistantKeepAlive, assistantproxy.Hooks{
		RequestID: requestID,
		OnUsage: func(u assistantproxy.Usage) bool {
			totalUnits += u.In + u.Out
			booking, cancel := context.WithTimeout(bookingCtx, assistantCleanupTimeout)
			defer cancel()
			if err := store.AddAssistantUsage(booking, s.Pool, requestID, u.In, u.Out, store.AssistantCostMicros(u.In, u.Out, price), priced); err != nil {
				s.Log.Error("book assistant usage failed", "request", requestID, "error", err.Error())
			}
			return totalUnits >= allowed.MaxUnits
		},
		OnCard: func(c assistantproxy.CardEvent) (assistantproxy.CardEvent, bool) {
			return s.vetAndStoreCard(bookingCtx, principal.UserID, requestID, settings.Level, c)
		},
	})
}

// vetAndStoreCard drops a card the assistant may not propose and stores one it
// may, giving it the id the person will confirm it with.
func (s *server) vetAndStoreCard(ctx context.Context, userID int64, requestID, level string, c assistantproxy.CardEvent) (assistantproxy.CardEvent, bool) {
	if level != store.LevelSuggest {
		return c, false
	}
	ctx, cancel := context.WithTimeout(ctx, assistantCleanupTimeout)
	defer cancel()
	var found bool
	var err error
	switch c.Kind {
	case store.CardRerunFailed, store.CardCancel:
		found, err = recordExists(c.RunID, func(id int64) error { _, err := store.GetRun(ctx, s.Pool, id); return err })
	case store.CardRun:
		found, err = recordExists(c.JobID, func(id int64) error { _, err := store.GetJobSource(ctx, s.Pool, id); return err })
	default:
		return c, false
	}
	if err != nil {
		s.Log.Error("check assistant card target failed", "request", requestID, "error", err.Error())
		return c, false
	}
	if !found {
		return c, false
	}
	id, err := newAssistantUUID()
	if err != nil {
		return c, false
	}
	params := c.Params
	if len(params) == 0 || string(params) == "null" {
		params = json.RawMessage("{}")
	}
	card := store.AssistantCard{ID: id, RequestID: requestID, UserID: userID, Kind: c.Kind, RunID: c.RunID, JobID: c.JobID,
		Params: params, CreatedAt: s.Now()}
	if err := store.InsertAssistantCard(ctx, s.Pool, card); err != nil {
		s.Log.Error("store assistant card failed", "request", requestID, "error", err.Error())
		return c, false
	}
	c.ID = id
	return c, true
}

// recordExists runs look for a target id; a missing id or row is false, not an error.
func recordExists(id *int64, look func(int64) error) (bool, error) {
	if id == nil || *id <= 0 {
		return false, nil
	}
	switch err := look(*id); {
	case errors.Is(err, store.ErrNotFound):
		return false, nil
	case err != nil:
		return false, err
	}
	return true, nil
}
