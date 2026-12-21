package api

import (
	"net/http"
	"slices"
	"time"

	"github.com/rcss-labs/yumdrake/internal/assistantproxy"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// assistantStatusBody tells the web whether to draw the assistant for this person.
type assistantStatusBody struct {
	Available      bool                  `json:"available"`
	Enabled        bool                  `json:"enabled"`
	MayUse         bool                  `json:"may_use"`
	Level          string                `json:"level"`
	Provider       string                `json:"provider"`
	Models         store.AssistantModels `json:"models"`
	DayUsed        int64                 `json:"day_used"`
	DayCap         int64                 `json:"day_cap"`
	MonthExhausted bool                  `json:"month_exhausted"`
	// FeaturesOff lists, sorted, the features an administrator switched off and those stopped because a tool they
	// need is off. Always a list.
	FeaturesOff []string `json:"features_off"`
	// DayResetsAt and MonthResetsAt are the next local midnight and the first of next month in the installation's
	// time zone (RFC 3339, with the zone's offset); empty when the assistant is not configured.
	DayResetsAt   string `json:"day_resets_at"`
	MonthResetsAt string `json:"month_resets_at"`
}

// assistantStatus answers 200 for any signed-in person, also when the
// assistant is not configured (then every field is zero).
func (s *server) assistantStatus(w http.ResponseWriter, r *http.Request) {
	if s.Assistant == nil {
		writeJSON(w, http.StatusOK, assistantStatusBody{FeaturesOff: []string{}})
		return
	}
	ctx := r.Context()
	principal, _ := PrincipalFrom(ctx)
	settings, err := store.LoadAssistantSettings(ctx, s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	general, err := store.LoadGeneralSettings(ctx, s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	now := s.Now()
	since, err := dayStart(now, general.DefaultTimezone)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	monthFrom, err := monthStart(now, general.DefaultTimezone)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	dayReset, err := nextDayStart(now, general.DefaultTimezone)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	monthReset, err := nextMonthStart(now, general.DefaultTimezone)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	usedToday, err := store.AssistantUnitsSince(ctx, s.Pool, principal.UserID, since)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	monthCost, err := store.AssistantCostSince(ctx, s.Pool, monthFrom)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	allow := budgetAllowance(settings.Budget, usedToday, monthCost)
	body := assistantStatusBody{
		Available:      true,
		Enabled:        settings.Enabled,
		MayUse:         principal.Via == viaSession && principal.CanSomewhere(auth.UseAssistant),
		Level:          settings.Level,
		DayUsed:        usedToday,
		DayCap:         settings.Budget.DailyUnits,
		MonthExhausted: allow.Refusal == "month",
		FeaturesOff:    featuresOff(settings.Features),
		DayResetsAt:    dayReset.Format(time.RFC3339),
		MonthResetsAt:  monthReset.Format(time.RFC3339),
	}
	if settings.Enabled {
		body.Provider = settings.Provider
		body.Models = settings.Models
	}
	writeJSON(w, http.StatusOK, body)
}

// featuresOff is the id of every feature that is off or stopped, sorted.
func featuresOff(f store.AssistantFeatures) []string {
	off := []string{}
	for _, feature := range assistantproxy.FeatureCatalogue.Features {
		if on, _ := assistantproxy.FeatureState(f, feature.ID); !on {
			off = append(off, feature.ID)
		}
	}
	slices.Sort(off)
	return off
}
