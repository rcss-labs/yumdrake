package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/assistantproxy"
	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	paletteNoJobMessage      = "There is no job you may start that the assistant may read."
	paletteUnreadableMessage = "The assistant could not read that. Try other words."
	paletteOverLimitMessage  = "The answer went over the assistant's limit."
)

// paletteCandidates are the jobs and environments the person may start and
// the assistant may read, and the declaration of each job by its id.
type paletteCandidates struct {
	jobs         []assistantproxy.PaletteJob
	declarations map[string]spec.Job
	labels       []string
}

// assistantPalette serves POST /assistant/palette: it reads a person's words
// into run-form matches. It never starts, plans or changes a run; the person
// presses Run on the form as always. The model sees only jobs and
// environments the person holds run and use_assistant on and whose label the
// data policy lets reach the provider, and everything it answers is checked
// again against those candidates before it is returned.
func (s *server) assistantPalette(w http.ResponseWriter, r *http.Request) {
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
	if !assistantFeatureAllowed(w, settings, assistantproxy.TaskPaletteAsk) {
		return
	}
	filler, ok := s.Assistant.(assistantproxy.PaletteFiller)
	if !ok {
		notFound(w, "assistant")
		return
	}
	var req paletteAskRequest
	if !decodeBody(w, r, &req) {
		return
	}
	text := strings.TrimSpace(req.Text)
	if text == "" || utf8.RuneCountInString(text) > maxPaletteTextRunes {
		invalid(w, "text must be 1 to 300 characters")
		return
	}
	if !principal.CanSomewhere(auth.UseAssistant) {
		forbidden(w)
		return
	}

	// Budget, as the chat counts it.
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

	// Candidates come before the slot: an answer that needs no assistant takes none.
	candidates, err := s.paletteCandidates(ctx, principal, settings, text)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if len(candidates.jobs) == 0 {
		writeJSON(w, http.StatusOK, paletteAskResponse{Outcome: paletteNone, Message: paletteNoJobMessage, Matches: []paletteMatch{}})
		return
	}

	release, ok := s.assistantTurns.acquire(principal.UserID, s.MaxAssistantTurns, s.MaxAssistantTurnsPerUser)
	if !ok {
		w.Header().Set("Retry-After", strconv.Itoa(streamRetryAfterSeconds))
		writeError(w, http.StatusTooManyRequests, codeTooMany, "You already have two answers in progress.")
		return
	}

	requestID, err := newAssistantUUID()
	if err != nil {
		release()
		s.internalError(w, r, err)
		return
	}
	model := settings.Models.Fast
	price, priced, err := s.assistantSlotPrice(ctx, settings, store.SlotFast)
	if err != nil {
		release()
		s.internalError(w, r, err)
		return
	}
	outcome := store.OutcomeError
	booked := false
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), assistantCleanupTimeout)
		defer cancel()
		if booked {
			if err := store.CloseAssistantRequest(cleanup, s.Pool, requestID, outcome, s.Now()); err != nil {
				s.Log.Error("close assistant request failed", "request", requestID, "error", err.Error())
			}
		}
		release()
	}()

	// The words are not recorded: neither in the ledger row nor in the audit entry.
	detail := map[string]any{"request": requestID, "provider": settings.Provider, "model": model, "candidates": len(candidates.jobs)}
	err = s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		row := store.AssistantRequest{ID: requestID, UserID: principal.UserID, StartedAt: now, Task: assistantproxy.TaskPaletteAsk,
			Provider: settings.Provider, Model: model, Context: json.RawMessage(`{"page":"palette"}`), Outcome: store.OutcomeOpen}
		if err := store.InsertAssistantRequest(ctx, tx, row); err != nil {
			return audit.Event{}, err
		}
		return audit.Event{Action: actionAssistantPalette, TargetType: "assistant_request", TargetID: requestID, Detail: detail}, nil
	})
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	booked = true

	callCtx, cancelCall := context.WithTimeout(ctx, s.AssistantTurnTimeout)
	defer cancelCall()
	result, err := filler.Palette(callCtx, assistantproxy.PaletteRequest{
		RequestID:      requestID,
		Provider:       settings.Provider,
		Model:          model,
		ProviderConfig: providerConfig(settings),
		Policy:         settings.Policy,
		Labels:         candidates.labels,
		Text:           text,
		Jobs:           candidates.jobs,
		MaxUnits:       allowed.MaxUnits,
	})
	if err != nil {
		switch {
		case ctx.Err() != nil:
			outcome = store.OutcomeCancelled
			return
		case errors.Is(err, context.DeadlineExceeded):
			outcome = store.OutcomeTimeout
		}
		s.Log.Error("assistant palette failed", "request", requestID, "error", err.Error())
		writeError(w, http.StatusServiceUnavailable, codeAssistantUnavailable, "The assistant is not available right now.")
		return
	}

	// The call finished, so its units were spent whatever it said.
	booking, cancelBooking := context.WithTimeout(context.WithoutCancel(ctx), assistantCleanupTimeout)
	defer cancelBooking()
	if err := store.AddAssistantUsage(booking, s.Pool, requestID, result.UnitsIn, result.UnitsOut, store.AssistantCostMicros(result.UnitsIn, result.UnitsOut, price), priced); err != nil {
		s.Log.Error("book assistant usage failed", "request", requestID, "error", err.Error())
	}

	answer := paletteAskResponse{Outcome: paletteNone, Matches: []paletteMatch{}}
	switch result.Outcome {
	case assistantproxy.PaletteDone:
		outcome = store.OutcomeDone
		answer = resolvePalette(candidates.jobs, candidates.declarations, result.Choices)
	case assistantproxy.PaletteRefusal:
		outcome = store.OutcomeDone
		answer.Message = paletteUnreadableMessage
	case assistantproxy.PaletteLimitUnits:
		outcome = store.OutcomeBudget
		answer.Message = paletteOverLimitMessage
	default:
		answer.Message = paletteUnreadableMessage
		if result.Outcome == assistantproxy.PaletteError && result.Error != "" {
			answer.Message = result.Error
		}
	}
	writeJSON(w, http.StatusOK, answer)
}

// paletteCandidates lists the runnable jobs the person may start in at least
// one environment the assistant may read, at most maxPaletteCandidateJobs of
// them, the ones sharing the most words with the text first.
func (s *server) paletteCandidates(ctx context.Context, principal auth.Principal, settings store.AssistantSettings, text string) (paletteCandidates, error) {
	found := paletteCandidates{jobs: []assistantproxy.PaletteJob{}, declarations: map[string]spec.Job{}, labels: []string{}}
	world, err := s.loadScheduleWorld(ctx)
	if err != nil {
		return found, err
	}
	names := make([]string, 0, len(world.labels))
	for name := range world.labels {
		names = append(names, name)
	}
	sort.Strings(names)

	type scored struct {
		job   assistantproxy.PaletteJob
		score int
	}
	var all []scored
	words := paletteWords(text)
	labels := map[string]bool{}
	sourceIDs := make([]int64, 0, len(world.sources))
	for id := range world.sources {
		sourceIDs = append(sourceIDs, id)
	}
	slices.Sort(sourceIDs)
	for _, id := range sourceIDs {
		source := world.sources[id]
		if !source.Runnable || len(source.LastGood) == 0 || source.JobID == "" {
			continue
		}
		var declared spec.Job
		if err := json.Unmarshal(source.LastGood, &declared); err != nil {
			continue
		}
		candidate := assistantproxy.PaletteJob{ID: source.JobID, Title: source.Title, Environments: []assistantproxy.PaletteEnvironment{}}
		for _, name := range names {
			label := world.labels[name]
			if !slices.Contains(declared.Labels, label) {
				continue
			}
			target := auth.Target{Label: label, Environment: name, FolderID: source.FolderID}
			if !principal.Can(auth.Run, target) || !principal.Can(auth.UseAssistant, target) {
				continue
			}
			if !assistantproxy.Allows(assistantproxy.PolicyFor(settings.Policy, label).Send, settings.Provider) {
				continue
			}
			candidate.Environments = append(candidate.Environments, assistantproxy.PaletteEnvironment{Name: name, Label: label})
		}
		if len(candidate.Environments) == 0 {
			continue
		}
		for _, input := range declared.Inputs {
			candidate.Inputs = append(candidate.Inputs, assistantproxy.PaletteInput{
				Name: input.Name, Title: input.Title, Type: input.Type, Options: input.Options, Min: input.Min, Max: input.Max})
		}
		for _, group := range declared.Groups {
			candidate.Groups = append(candidate.Groups, assistantproxy.PaletteGroup{
				ID: group.ID, Label: group.Label, Services: group.Services, NeedsVersion: declared.GroupNeedsVersion(group.ID)})
		}
		if _, taken := found.declarations[candidate.ID]; taken {
			continue
		}
		found.declarations[candidate.ID] = declared
		own := paletteWords(candidate.ID + " " + candidate.Title)
		for _, environment := range candidate.Environments {
			own = append(own, paletteWords(environment.Name)...)
		}
		all = append(all, scored{job: candidate, score: paletteOverlap(words, own)})
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].score != all[j].score {
			return all[i].score > all[j].score
		}
		return all[i].job.ID < all[j].job.ID
	})
	if len(all) > maxPaletteCandidateJobs {
		all = all[:maxPaletteCandidateJobs]
	}
	kept := map[string]spec.Job{}
	for _, entry := range all {
		found.jobs = append(found.jobs, entry.job)
		kept[entry.job.ID] = found.declarations[entry.job.ID]
		for _, environment := range entry.job.Environments {
			labels[environment.Label] = true
		}
	}
	found.declarations = kept
	for label := range labels {
		found.labels = append(found.labels, label)
	}
	sort.Strings(found.labels)
	return found, nil
}

// paletteWords is the distinct lowercase words of text.
func paletteWords(text string) []string {
	fields := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	seen := map[string]bool{}
	out := make([]string, 0, len(fields))
	for _, field := range fields {
		if !seen[field] {
			seen[field] = true
			out = append(out, field)
		}
	}
	return out
}

func paletteOverlap(wanted, own []string) int {
	set := make(map[string]bool, len(own))
	for _, word := range own {
		set[word] = true
	}
	n := 0
	for _, word := range wanted {
		if set[word] {
			n++
		}
	}
	return n
}
