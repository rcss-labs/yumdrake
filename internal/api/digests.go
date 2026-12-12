package api

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/digest"
	"github.com/rcss-labs/yumdrake/internal/schedule"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// digestChannelPattern is the shape of a Slack channel name without its "#".
var digestChannelPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,79}$`)

// maxDigestSecretRunes bounds the name of the secret that signs a digest's webhook call.
const maxDigestSecretRunes = 200

// digestsResponse is GET /api/v1/admin/digests: every team and whether the
// assistant can write digests.
type digestsResponse struct {
	Teams              []teamDigestView `json:"teams"`
	AssistantAvailable bool             `json:"assistant_available"`
}

// teamDigestView is one team. Configured is false for a channel with no digest set.
type teamDigestView struct {
	Channel       string          `json:"channel"`
	Configured    bool            `json:"configured"`
	Enabled       bool            `json:"enabled"`
	Weekday       int             `json:"weekday"`
	LocalTime     string          `json:"local_time"`
	Timezone      string          `json:"timezone"`
	UseAssistant  bool            `json:"use_assistant"`
	WebhookURL    string          `json:"webhook_url"`
	WebhookSecret string          `json:"webhook_secret"`
	UpdatedByName string          `json:"updated_by_name"`
	UpdatedAt     *time.Time      `json:"updated_at"`
	NextAt        *time.Time      `json:"next_at"`
	LastSend      *digestSendView `json:"last_send"`
}

// digestSendView is the newest digest of a team.
type digestSendView struct {
	DueAt          time.Time  `json:"due_at"`
	State          string     `json:"state"`
	SummaryBy      string     `json:"summary_by"`
	FallbackReason string     `json:"fallback_reason"`
	FinishedAt     *time.Time `json:"finished_at"`
}

// putDigestRequest is the body of PUT /api/v1/admin/digests/{name}.
type putDigestRequest struct {
	Enabled       bool   `json:"enabled"`
	Weekday       int    `json:"weekday"`
	LocalTime     string `json:"local_time"`
	Timezone      string `json:"timezone"`
	UseAssistant  bool   `json:"use_assistant"`
	WebhookURL    string `json:"webhook_url"`
	WebhookSecret string `json:"webhook_secret"`
}

func (s *server) digestRoutes() []routeDef {
	return []routeDef{
		{"GET /api/v1/admin/digests", auth.ManageConnections, s.listDigests},
		{"PUT /api/v1/admin/digests/{name}", auth.ManageConnections, s.putDigest},
		{"DELETE /api/v1/admin/digests/{name}", auth.ManageConnections, s.deleteDigest},
	}
}

func (s *server) listDigests(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	settings, err := store.LoadGeneralSettings(ctx, s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	assistant, err := store.LoadAssistantSettings(ctx, s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	stored, err := store.ListTeamDigests(ctx, s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	channels, err := store.TeamChannels(ctx, s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	sends, err := store.LatestDigestSends(ctx, s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}

	storedByChannel := map[string]store.TeamDigest{}
	teamSet := map[string]bool{}
	for _, d := range stored {
		storedByChannel[d.Channel] = d
		teamSet[d.Channel] = true
	}
	for _, channel := range channels {
		teamSet[channel] = true
	}
	teamChannels := make([]string, 0, len(teamSet))
	for channel := range teamSet {
		teamChannels = append(teamChannels, channel)
	}
	slices.Sort(teamChannels)

	names := map[int64]string{}
	teams := []teamDigestView{}
	for _, channel := range teamChannels {
		var stored *store.TeamDigest
		if d, ok := storedByChannel[channel]; ok {
			stored = &d
		}
		view, err := s.teamDigestView(ctx, names, channel, stored, settings, sends)
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		teams = append(teams, view)
	}
	writeJSON(w, http.StatusOK, digestsResponse{
		Teams:              teams,
		AssistantAvailable: s.Assistant != nil && assistant.Enabled,
	})
}

// teamDigestView describes one team. stored is nil when the channel has no digest set.
func (s *server) teamDigestView(ctx context.Context, names map[int64]string, channel string,
	stored *store.TeamDigest, settings store.GeneralSettings, sends map[string]store.DigestSend) (teamDigestView, error) {
	view := teamDigestView{
		Channel: channel, Weekday: int(time.Monday), LocalTime: "09:00",
		Timezone: settings.DefaultTimezone, UseAssistant: true,
	}
	if stored != nil {
		view.Configured = true
		view.Enabled = stored.Enabled
		view.Weekday = int(stored.Weekday)
		view.LocalTime = stored.LocalTime
		view.Timezone = stored.Timezone
		view.UseAssistant = stored.UseAssistant
		view.WebhookURL = stored.WebhookURL
		view.WebhookSecret = stored.WebhookSecret
		updatedAt := stored.UpdatedAt.UTC()
		view.UpdatedAt = &updatedAt
		if stored.UpdatedBy != nil {
			name, err := s.personName(ctx, names, *stored.UpdatedBy)
			if err != nil {
				return teamDigestView{}, err
			}
			view.UpdatedByName = name
		}
		if next, ok := digest.NextAt(*stored, s.Now()); ok {
			nextAt := next.UTC()
			view.NextAt = &nextAt
		}
	}
	if send, ok := sends[channel]; ok {
		view.LastSend = &digestSendView{
			DueAt: send.DueAt.UTC(), State: send.State, SummaryBy: send.SummaryBy,
			FallbackReason: send.FallbackReason, FinishedAt: utcTimePtr(send.FinishedAt),
		}
	}
	return view, nil
}

func utcTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	utc := t.UTC()
	return &utc
}

// digestChannel reads the {name} of a digest route as its Slack channel ("#name").
func digestChannel(w http.ResponseWriter, r *http.Request) (string, bool) {
	name := r.PathValue("name")
	if !digestChannelPattern.MatchString(name) {
		invalid(w, "name is not a Slack channel name")
		return "", false
	}
	return "#" + name, true
}

func (s *server) putDigest(w http.ResponseWriter, r *http.Request) {
	channel, ok := digestChannel(w, r)
	if !ok {
		return
	}
	var req putDigestRequest
	if !decodeBody(w, r, &req) {
		return
	}
	if req.Weekday < int(time.Sunday) || req.Weekday > int(time.Saturday) {
		invalid(w, "weekday must be 0 (Sunday) to 6 (Saturday)")
		return
	}
	timing := schedule.Timing{
		Kind: schedule.Weekly, Weekdays: []time.Weekday{time.Weekday(req.Weekday)},
		LocalTime: req.LocalTime, Timezone: req.Timezone,
	}
	if err := timing.Validate(s.Now()); err != nil {
		invalid(w, err.Error())
		return
	}
	if req.WebhookURL != "" {
		if problem := spec.WebhookURLProblem(req.WebhookURL); problem != "" {
			invalid(w, "webhook_url: "+problem)
			return
		}
	}
	switch {
	case req.WebhookSecret != "" && req.WebhookURL == "":
		invalid(w, "webhook_secret needs a webhook_url")
		return
	case utf8.RuneCountInString(req.WebhookSecret) > maxDigestSecretRunes:
		invalid(w, "webhook_secret is too long")
		return
	}

	ctx := r.Context()
	known, err := s.digestChannelKnown(ctx, channel)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if !known {
		invalid(w, "no job sends to "+channel)
		return
	}

	principal, _ := PrincipalFrom(ctx)
	team := store.TeamDigest{
		Channel: channel, Enabled: req.Enabled, Weekday: time.Weekday(req.Weekday),
		LocalTime: req.LocalTime, Timezone: req.Timezone, UseAssistant: req.UseAssistant,
		WebhookURL: req.WebhookURL, WebhookSecret: req.WebhookSecret,
		UpdatedBy: &principal.UserID, UpdatedAt: s.Now(),
	}
	err = s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		if err := store.UpsertTeamDigest(ctx, tx, team); err != nil {
			return audit.Event{}, err
		}
		// The webhook's URL and secret name stay out of the audit log.
		return audit.Event{Action: "digest.set", TargetType: "digest", TargetID: channel, Detail: map[string]any{
			"enabled": req.Enabled, "weekday": req.Weekday, "local_time": req.LocalTime,
			"timezone": req.Timezone, "use_assistant": req.UseAssistant, "webhook": req.WebhookURL != "",
		}}, nil
	})
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	view, err := s.teamDigestByChannel(ctx, channel)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// digestChannelKnown says whether a job names channel in notify.slack or a
// digest is already stored for it.
func (s *server) digestChannelKnown(ctx context.Context, channel string) (bool, error) {
	channels, err := store.TeamChannels(ctx, s.Pool)
	if err != nil {
		return false, err
	}
	if slices.Contains(channels, channel) {
		return true, nil
	}
	_, err = store.GetTeamDigest(ctx, s.Pool, channel)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// teamDigestByChannel is the view of one team, as GET /api/v1/admin/digests lists it.
func (s *server) teamDigestByChannel(ctx context.Context, channel string) (teamDigestView, error) {
	settings, err := store.LoadGeneralSettings(ctx, s.Pool)
	if err != nil {
		return teamDigestView{}, err
	}
	sends, err := store.LatestDigestSends(ctx, s.Pool)
	if err != nil {
		return teamDigestView{}, err
	}
	var stored *store.TeamDigest
	d, err := store.GetTeamDigest(ctx, s.Pool, channel)
	switch {
	case err == nil:
		stored = &d
	case !errors.Is(err, store.ErrNotFound):
		return teamDigestView{}, err
	}
	return s.teamDigestView(ctx, map[int64]string{}, channel, stored, settings, sends)
}

func (s *server) deleteDigest(w http.ResponseWriter, r *http.Request) {
	channel, ok := digestChannel(w, r)
	if !ok {
		return
	}
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		if err := store.DeleteTeamDigest(ctx, tx, channel); err != nil {
			return audit.Event{}, err
		}
		return audit.Event{Action: "digest.delete", TargetType: "digest", TargetID: channel}, nil
	})
	switch {
	case errors.Is(err, store.ErrNotFound):
		notFound(w, "digest")
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
