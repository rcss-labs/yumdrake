package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/ical"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// A person's calendar feed link is a secret in a URL: whoever holds it reads
// the freezes and scheduled runs the person may view, until it is replaced or
// revoked. The fetch route below therefore has no session and no token (the
// link is the credential), checks the person again on every fetch, and never
// writes the link to a log.
const (
	messageFeedNeedsSession = "Sign in with your browser to make a calendar link"

	// Past and future bound what one fetch shows: [now - feedLookBack, now + feedLookAhead).
	feedLookBack  = 30 * 24 * time.Hour
	feedLookAhead = 60 * 24 * time.Hour

	// feedFetchLimit fetches per person in feedFetchWindow. Calendar clients poll
	// a few times an hour at most.
	feedFetchLimit  = 10
	feedFetchWindow = 10 * time.Minute
	// feedTouchEvery is how seldom a fetch writes last_used_at.
	feedTouchEvery = time.Minute

	feedCacheControl = "private, max-age=300"
)

func (s *server) calendarFeedRoutes() []routeDef {
	return []routeDef{
		{"GET /api/v1/calendar/feed", auth.View, s.getCalendarFeed},
		{"POST /api/v1/calendar/feed", auth.View, s.createCalendarFeed},
		{"DELETE /api/v1/calendar/feed", auth.View, s.revokeCalendarFeed},
	}
}

// getCalendarFeed serves GET /api/v1/calendar/feed: whether the caller has a
// link, never the link itself (only its hash is stored).
func (s *server) getCalendarFeed(w http.ResponseWriter, r *http.Request) {
	principal, _ := PrincipalFrom(r.Context())
	out := struct {
		Exists     bool       `json:"exists"`
		CreatedAt  *time.Time `json:"created_at"`
		LastUsedAt *time.Time `json:"last_used_at"`
	}{}
	feed, err := store.CalendarFeedOf(r.Context(), s.Pool, principal.UserID)
	switch {
	case errors.Is(err, store.ErrNotFound):
	case err != nil:
		s.internalError(w, r, err)
		return
	default:
		out.Exists, out.CreatedAt, out.LastUsedAt = true, utcPtr(&feed.CreatedAt), utcPtr(feed.LastUsedAt)
	}
	writeJSON(w, http.StatusOK, out)
}

// createCalendarFeed serves POST /api/v1/calendar/feed: makes the caller's link
// (replacing an earlier one) and shows it this once. Only a browser session may
// do it, so a leaked API token cannot mint a long-lived link of its own.
func (s *server) createCalendarFeed(w http.ResponseWriter, r *http.Request) {
	principal, _ := PrincipalFrom(r.Context())
	if principal.Via != viaSession {
		writeError(w, http.StatusForbidden, codeForbidden, messageFeedNeedsSession)
		return
	}
	plaintext, hash, err := auth.NewFeedToken()
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	var feed store.CalendarFeed
	err = s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		_, existed := store.CalendarFeedOf(ctx, tx, principal.UserID)
		if existed != nil && !errors.Is(existed, store.ErrNotFound) {
			return audit.Event{}, existed
		}
		var err error
		feed, err = store.PutCalendarFeed(ctx, tx, principal.UserID, hash, s.Now())
		return audit.Event{
			Action: "calendar_feed.create", TargetType: "calendar_feed", TargetID: idString(principal.UserID),
			Detail: map[string]any{"replaced": existed == nil},
		}, err
	})
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, map[string]any{
		"url":        strings.TrimSuffix(s.PublicURL, "/") + "/api/v1/ical/" + plaintext + ".ics",
		"created_at": feed.CreatedAt.UTC(),
	})
}

// revokeCalendarFeed serves DELETE /api/v1/calendar/feed.
func (s *server) revokeCalendarFeed(w http.ResponseWriter, r *http.Request) {
	principal, _ := PrincipalFrom(r.Context())
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		err := store.DeleteCalendarFeed(ctx, tx, principal.UserID)
		return audit.Event{Action: "calendar_feed.revoke", TargetType: "calendar_feed", TargetID: idString(principal.UserID)}, err
	})
	if errors.Is(err, store.ErrNotFound) {
		notFound(w, "calendar feed")
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// feedFailed answers 500 for the feed route. It is not internalError, which
// logs the request path, and the path holds the link.
func (s *server) feedFailed(w http.ResponseWriter, userID int64, err error) {
	s.Log.Error("calendar feed failed", "user", userID, "error", err.Error())
	writeError(w, http.StatusInternalServerError, codeInternal, "internal error")
}

// feedNotFound is the one answer for every feed that cannot be served: no such
// link, a malformed one, a disabled or deleted person, stale single sign-on.
func feedNotFound(w http.ResponseWriter) { notFound(w, "calendar feed") }

// serveCalendarFeed serves GET /api/v1/ical/{file}, file being "<token>.ics".
func (s *server) serveCalendarFeed(w http.ResponseWriter, r *http.Request) {
	token, hasSuffix := strings.CutSuffix(r.PathValue("file"), ".ics")
	if !hasSuffix {
		feedNotFound(w)
		return
	}
	hash, ok := auth.HashFeedToken(token)
	if !ok {
		feedNotFound(w)
		return
	}
	query := r.URL.Query()
	environment, label := query.Get("environment"), query.Get("label")
	if utf8.RuneCountInString(environment) > 200 {
		invalid(w, "environment must be at most 200 characters")
		return
	}
	if label != "" && !spec.ValidLabel(label) {
		invalid(w, fmt.Sprintf("unknown label %q", label))
		return
	}
	if refusedText(r) {
		invalid(w, "the request path or query contains a control character or invalid text")
		return
	}
	ctx := r.Context()
	feed, err := store.CalendarFeedByHash(ctx, s.Pool, hash)
	if errors.Is(err, store.ErrNotFound) {
		feedNotFound(w)
		return
	}
	if err != nil {
		s.feedFailed(w, 0, err)
		return
	}
	if !s.allowFeedFetch(w, r, feed.UserID) {
		return
	}
	principal, err := auth.Resolve(ctx, s.Pool, feed.UserID, "calendar_feed")
	if errors.Is(err, auth.ErrDisabled) || errors.Is(err, store.ErrNotFound) {
		feedNotFound(w)
		return
	}
	if err != nil {
		s.feedFailed(w, feed.UserID, err)
		return
	}
	// Memberships from the identity provider are refreshed only at SSO sign-in,
	// so a SAML person's link works only for a while after the last one (as a token does).
	if principal.Source == "saml" && (principal.LastSignInAt == nil || s.Now().Sub(*principal.LastSignInAt) > s.TokenSSOMaxAge) {
		feedNotFound(w)
		return
	}

	now := s.Now()
	from, to := now.Add(-feedLookBack).UTC(), now.Add(feedLookAhead).UTC()
	world, err := s.loadScheduleWorld(ctx)
	if err != nil {
		s.feedFailed(w, feed.UserID, err)
		return
	}
	freezes, err := s.calendarFreezes(ctx, world, from, to, now, environment, label)
	if err != nil {
		s.feedFailed(w, feed.UserID, err)
		return
	}
	occurrences, _, err := s.calendarOccurrences(ctx, world, from, to, now, environment, label)
	if err != nil {
		s.feedFailed(w, feed.UserID, err)
		return
	}
	// View is open to every person today; asking per item makes the feed follow
	// any later narrowing of View with no further change.
	freezes = keepViewable(freezes, principal, func(f calendarFreezeView) auth.Target {
		return auth.Target{Label: f.Label, Environment: f.Environment}
	})
	occurrences = keepViewable(occurrences, principal, func(o calendarOccurrenceView) auth.Target {
		return auth.Target{Label: o.Label, Environment: o.Environment}
	})

	var body bytes.Buffer
	err = ical.Write(&body, ical.Calendar{Name: "Yumdrake", Stamp: now, Events: feedEvents(freezes, occurrences, s.PublicURL)})
	if err != nil {
		s.feedFailed(w, feed.UserID, err)
		return
	}
	if err := store.TouchCalendarFeed(ctx, s.Pool, feed.UserID, now, feedTouchEvery); err != nil {
		s.Log.Error("calendar feed failed", "user", feed.UserID, "error", err.Error())
	}
	w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
	w.Header().Set("Cache-Control", feedCacheControl)
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Robots-Tag", "noindex")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body.Bytes())
}

func keepViewable[T any](items []T, principal auth.Principal, target func(T) auth.Target) []T {
	kept := items[:0:0]
	for _, item := range items {
		if principal.Can(auth.View, target(item)) {
			kept = append(kept, item)
		}
	}
	return kept
}

// allowFeedFetch counts a fetch of this person's feed and answers 429 past
// feedFetchLimit in feedFetchWindow, or 503 when the counter is unavailable.
func (s *server) allowFeedFetch(w http.ResponseWriter, r *http.Request, userID int64) bool {
	key := s.KeyPrefix + "calendar-feed:" + idString(userID)
	ctx, cancel := context.WithTimeout(r.Context(), valkeyTimeout)
	defer cancel()
	reply, err := confirmCountScript.Exec(ctx, s.Valkey, []string{key}, []string{strconv.FormatInt(feedFetchWindow.Milliseconds(), 10)}).AsIntSlice()
	if err != nil || len(reply) != 2 {
		s.Log.Error("calendar feed failed", "user", userID, "error", errors.Join(err, errors.New("feed counter")).Error())
		writeError(w, http.StatusServiceUnavailable, codeUnavailable, "The calendar feed is temporarily unavailable")
		return false
	}
	if reply[0] > feedFetchLimit {
		wait := max(time.Duration(reply[1])*time.Millisecond, time.Second)
		w.Header().Set("Retry-After", strconv.FormatInt(int64((wait+time.Second-1)/time.Second), 10))
		writeError(w, http.StatusTooManyRequests, codeTooMany, "too many requests; try again later")
		return false
	}
	return true
}
