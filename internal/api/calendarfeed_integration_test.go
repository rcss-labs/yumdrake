//go:build integration

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const feedManagePath = "/api/v1/calendar/feed"

// makeFeed makes the person's link through the browser route and returns its
// URL and the path-and-query part to fetch it by.
func (f *runFixture) makeFeed(sessionID string) (link, path string) {
	f.t.Helper()
	rec := f.send(sent{method: "POST", path: feedManagePath, sessionID: sessionID, origin: publicURL})
	f.expect(rec, http.StatusCreated, "")
	link, _ = decodeObject(f.t, rec)["url"].(string)
	if !strings.HasPrefix(link, publicURL+"/api/v1/ical/ycal_") || !strings.HasSuffix(link, ".ics") {
		f.t.Fatalf("url shape = %q", link)
	}
	return link, strings.TrimPrefix(link, publicURL)
}

// fetchFeed fetches a feed path with no credentials at all.
func (f *runFixture) fetchFeed(path string) *httptest.ResponseRecorder {
	f.t.Helper()
	return f.send(sent{method: "GET", path: path})
}

func unfolded(body string) string { return strings.ReplaceAll(body, "\r\n ", "") }

func (f *runFixture) feedAuditDetails(action string) []map[string]any {
	f.t.Helper()
	var out []map[string]any
	for _, e := range f.auditEntries() {
		if e.Action != action {
			continue
		}
		var detail map[string]any
		if len(e.Detail) > 0 {
			if err := json.Unmarshal(e.Detail, &detail); err != nil {
				f.t.Fatalf("audit detail: %v", err)
			}
		}
		out = append(out, detail)
	}
	return out
}

func TestCalendarFeedLinkLifecycle(t *testing.T) {
	f := newRunFixture(t)
	token, userID := f.userWithID("lena")
	sessionID := f.newSession(userID)

	status := f.getJSON(token, feedManagePath, http.StatusOK)
	if status["exists"] != false || status["created_at"] != nil || status["last_used_at"] != nil {
		t.Fatalf("status before = %v", status)
	}

	rec := f.send(sent{method: "POST", path: feedManagePath, sessionID: sessionID, origin: publicURL})
	f.expect(rec, http.StatusCreated, "")
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("POST Cache-Control = %q, want no-store", got)
	}
	first := decodeObject(t, rec)
	oldLink := first["url"].(string)
	if _, err := time.Parse(time.RFC3339, first["created_at"].(string)); err != nil {
		t.Errorf("created_at = %v", first["created_at"])
	}
	oldPath := strings.TrimPrefix(oldLink, publicURL)
	if oldPath == oldLink || !strings.HasPrefix(oldPath, "/api/v1/ical/ycal_") || !strings.HasSuffix(oldPath, ".ics") {
		t.Fatalf("url = %q", oldLink)
	}

	status = f.getJSON(token, feedManagePath, http.StatusOK)
	if status["exists"] != true || status["created_at"] == nil || status["last_used_at"] != nil {
		t.Fatalf("status after create = %v", status)
	}

	rec = f.fetchFeed(oldPath)
	f.expect(rec, http.StatusOK, "")
	if ct := rec.Header().Get("Content-Type"); ct != "text/calendar; charset=utf-8" {
		t.Errorf("Content-Type = %q", ct)
	}
	for header, want := range map[string]string{
		"Cache-Control": "private, max-age=300", "Referrer-Policy": "no-referrer", "X-Robots-Tag": "noindex",
	} {
		if got := rec.Header().Get(header); got != want {
			t.Errorf("%s = %q, want %q", header, got, want)
		}
	}
	if !strings.Contains(rec.Body.String(), "BEGIN:VCALENDAR") {
		t.Errorf("body is not a calendar: %q", rec.Body.String())
	}
	status = f.getJSON(token, feedManagePath, http.StatusOK)
	if status["last_used_at"] == nil {
		t.Errorf("last_used_at not set after a fetch: %v", status)
	}

	_, newPath := f.makeFeed(sessionID)
	f.expect(f.fetchFeed(oldPath), http.StatusNotFound, "not_found")
	f.expect(f.fetchFeed(newPath), http.StatusOK, "")

	f.expect(f.as(token, "DELETE", feedManagePath, nil), http.StatusNoContent, "")
	f.expect(f.fetchFeed(newPath), http.StatusNotFound, "not_found")
	f.expect(f.as(token, "DELETE", feedManagePath, nil), http.StatusNotFound, "not_found")

	creates := f.feedAuditDetails("calendar_feed.create")
	if len(creates) != 2 || creates[0]["replaced"] != false || creates[1]["replaced"] != true {
		// ListAudit is newest first.
		if len(creates) != 2 || creates[0]["replaced"] != true || creates[1]["replaced"] != false {
			t.Fatalf("create audit details = %v, want replaced false then true", creates)
		}
	}
	if revokes := f.feedAuditDetails("calendar_feed.revoke"); len(revokes) != 1 {
		t.Fatalf("revoke audit entries = %d, want 1", len(revokes))
	}
	for _, e := range f.auditEntries() {
		if strings.HasPrefix(e.Action, "calendar_feed.") && strings.Contains(string(e.Detail)+e.TargetID, "ycal_") {
			t.Errorf("audit entry %s holds a token: %s", e.Action, e.Detail)
		}
	}
}

func TestCalendarFeedNeedsABrowserSessionToCreate(t *testing.T) {
	f := newRunFixture(t)
	_, userID := f.userWithID("tom")
	plain, _ := f.newToken(userID)
	readOnly, _, err := auth.NewToken(context.Background(), f.pool, userID, "ro", time.Hour, time.Now(), store.TokenPermissions{ReadOnly: true})
	if err != nil {
		t.Fatalf("NewToken: %v", err)
	}
	for name, bearer := range map[string]string{"full-access token": plain, "read-only token": readOnly} {
		rec := f.as(bearer, "POST", feedManagePath, nil)
		if rec.Code != http.StatusForbidden || errorCodeOf(rec) != "forbidden" {
			t.Errorf("%s: got %d %s, want 403 forbidden", name, rec.Code, failure(rec))
		}
	}
	if _, err := store.CalendarFeedOf(context.Background(), f.pool, userID); err == nil {
		t.Error("a feed exists after refused requests")
	}
}

func TestCalendarFeedShowsFreezesAndScheduledRuns(t *testing.T) {
	f := newRunFixture(t)
	schedulerToken, userID := f.schedulers("noa")
	f.saved(schedulerToken, "Weekday evenings")
	now := time.Now().UTC()
	f.calendarFreeze(devEnvironment, now.Add(-time.Hour), now.Add(48*time.Hour), time.Time{})
	_, path := f.makeFeed(f.newSession(userID))

	body := func(query url.Values, want int) string {
		t.Helper()
		target := path
		if len(query) > 0 {
			target += "?" + query.Encode()
		}
		rec := f.fetchFeed(target)
		f.expect(rec, want, "")
		return unfolded(rec.Body.String())
	}
	all := body(nil, http.StatusOK)
	for _, want := range []string{"SUMMARY:Freeze: " + devEnvironment, "SUMMARY:release in " + devEnvironment} {
		if !strings.Contains(all, want) {
			t.Errorf("feed lacks %q:\n%s", want, all)
		}
	}
	other := body(url.Values{"environment": {prodEnvironment}}, http.StatusOK)
	if strings.Contains(other, "SUMMARY:Freeze") || strings.Contains(other, "SUMMARY:release") {
		t.Errorf("environment filter kept items:\n%s", other)
	}
	if got := body(url.Values{"label": {"dev"}}, http.StatusOK); !strings.Contains(got, "SUMMARY:Freeze: "+devEnvironment) {
		t.Errorf("label dev lost the dev freeze:\n%s", got)
	}
	if got := body(url.Values{"label": {"prod"}}, http.StatusOK); strings.Contains(got, "SUMMARY:") {
		t.Errorf("label prod kept dev items:\n%s", got)
	}
	rec := f.fetchFeed(path + "?label=" + url.QueryEscape("Not A Label"))
	f.expect(rec, http.StatusBadRequest, "invalid")
	if msg := messageOf(rec); msg != `unknown label "Not A Label"` {
		t.Errorf("message = %q", msg)
	}
	f.expect(f.fetchFeed(path+"?environment="+strings.Repeat("e", 201)), http.StatusBadRequest, "invalid")
	f.expect(f.fetchFeed(path+"?environment=a%00b"), http.StatusBadRequest, "invalid")
}

func TestCalendarFeedStopsForADisabledOrDeletedPerson(t *testing.T) {
	f := newRunFixture(t)
	ctx := context.Background()
	_, userID := f.userWithID("dina")
	_, path := f.makeFeed(f.newSession(userID))
	f.expect(f.fetchFeed(path), http.StatusOK, "")
	unknownBody := f.unknownFeedBody()

	if err := store.SetDisabled(ctx, f.pool, userID, true); err != nil {
		t.Fatal(err)
	}
	rec := f.fetchFeed(path)
	f.expect(rec, http.StatusNotFound, "not_found")
	if rec.Body.String() != unknownBody {
		t.Errorf("disabled person: body %q differs from an unknown link's %q", rec.Body.String(), unknownBody)
	}
	if err := store.SetDisabled(ctx, f.pool, userID, false); err != nil {
		t.Fatal(err)
	}
	f.expect(f.fetchFeed(path), http.StatusOK, "")

	// Making a link is audited, which gives the person history and keeps them
	// from being deleted; a person with a link and no history is stored directly.
	_, goneID := f.userWithID("gone")
	plain, hash, err := auth.NewFeedToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.PutCalendarFeed(ctx, f.pool, goneID, hash, time.Now()); err != nil {
		t.Fatal(err)
	}
	gonePath := "/api/v1/ical/" + plain + ".ics"
	f.expect(f.fetchFeed(gonePath), http.StatusOK, "")
	if err := store.DeleteUser(ctx, f.pool, goneID); err != nil {
		t.Fatal(err)
	}
	rec = f.fetchFeed(gonePath)
	f.expect(rec, http.StatusNotFound, "not_found")
	if rec.Body.String() != unknownBody {
		t.Errorf("deleted person: body %q differs from an unknown link's %q", rec.Body.String(), unknownBody)
	}
}

// unknownFeedBody is the 404 body of a well-formed token nobody holds.
func (f *runFixture) unknownFeedBody() string {
	f.t.Helper()
	unknown, _, err := auth.NewFeedToken()
	if err != nil {
		f.t.Fatal(err)
	}
	rec := f.fetchFeed("/api/v1/ical/" + unknown + ".ics")
	f.expect(rec, http.StatusNotFound, "not_found")
	return rec.Body.String()
}

func TestCalendarFeedStopsForStaleSSO(t *testing.T) {
	f := newRunFixture(t)
	ctx := context.Background()
	fresh, err := store.UpsertSAMLUser(ctx, f.pool, uniqueEmail(t, "samlfresh"), "Fresh", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	stale, err := store.UpsertSAMLUser(ctx, f.pool, uniqueEmail(t, "samlstale"), "Stale", time.Now().Add(-DefaultTokenSSOMaxAge-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	never, err := store.UpsertSAMLUser(ctx, f.pool, uniqueEmail(t, "samlnever"), "Never", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	f.exec("UPDATE users SET last_login_at = NULL WHERE id = $1", never.ID)
	paths := map[int64]string{}
	for _, user := range []store.User{fresh, stale, never} {
		plain, hash, err := auth.NewFeedToken()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.PutCalendarFeed(ctx, f.pool, user.ID, hash, time.Now()); err != nil {
			t.Fatal(err)
		}
		paths[user.ID] = "/api/v1/ical/" + plain + ".ics"
	}
	f.expect(f.fetchFeed(paths[fresh.ID]), http.StatusOK, "")
	unknownBody := f.unknownFeedBody()
	for name, user := range map[string]store.User{"stale sign-in": stale, "no sign-in recorded": never} {
		rec := f.fetchFeed(paths[user.ID])
		f.expect(rec, http.StatusNotFound, "not_found")
		if rec.Body.String() != unknownBody {
			t.Errorf("%s: body %q differs from an unknown link's %q", name, rec.Body.String(), unknownBody)
		}
	}
}

func TestCalendarFeedIsRateLimited(t *testing.T) {
	f := newRunFixture(t)
	_, userID := f.userWithID("rae")
	_, otherID := f.userWithID("sam")
	_, path := f.makeFeed(f.newSession(userID))
	_, otherPath := f.makeFeed(f.newSession(otherID))
	for i := 1; i <= 10; i++ {
		if rec := f.fetchFeed(path); rec.Code != http.StatusOK {
			t.Fatalf("fetch %d = %d, want 200", i, rec.Code)
		}
	}
	rec := f.fetchFeed(path)
	f.expect(rec, http.StatusTooManyRequests, "too_many_requests")
	if rec.Header().Get("Retry-After") == "" {
		t.Error("no Retry-After on the 429")
	}
	f.expect(f.fetchFeed(otherPath), http.StatusOK, "")
}

func TestCalendarFeedRefusesMalformedLinks(t *testing.T) {
	f := newRunFixture(t)
	_, userID := f.userWithID("mia")
	link, _ := f.makeFeed(f.newSession(userID))
	good := strings.TrimSuffix(strings.TrimPrefix(link, publicURL+"/api/v1/ical/"), ".ics")
	unknown, _, err := auth.NewFeedToken()
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"no .ics":       "/api/v1/ical/" + good,
		"wrong prefix":  "/api/v1/ical/ycab_" + strings.TrimPrefix(good, "ycal_") + ".ics",
		"short":         "/api/v1/ical/" + good[:20] + ".ics",
		"unknown token": "/api/v1/ical/" + unknown + ".ics",
		"just .ics":     "/api/v1/ical/.ics",
		"other suffix":  "/api/v1/ical/" + good + ".txt",
	}
	var wantBody string
	for name, path := range cases {
		rec := f.fetchFeed(path)
		if rec.Code != http.StatusNotFound || errorCodeOf(rec) != "not_found" {
			t.Errorf("%s: got %d %s, want 404 not_found", name, rec.Code, failure(rec))
			continue
		}
		if wantBody == "" {
			wantBody = rec.Body.String()
		} else if rec.Body.String() != wantBody {
			t.Errorf("%s: body %q differs from %q", name, rec.Body.String(), wantBody)
		}
	}
}

func TestCalendarFeedNeverLogsTheToken(t *testing.T) {
	f := newRunFixture(t)
	_, userID := f.userWithID("ola")
	link, path := f.makeFeed(f.newSession(userID))
	tokenText := strings.TrimSuffix(strings.TrimPrefix(link, publicURL+"/api/v1/ical/"), ".ics")

	f.expect(f.fetchFeed(path), http.StatusOK, "")
	f.expect(f.fetchFeed(strings.Replace(path, "ycal_", "ycal_x", 1)), http.StatusNotFound, "not_found")
	// Break the one table the feed's freeze query reads, in this test's own database.
	f.exec("DROP TABLE freezes CASCADE")
	rec := f.fetchFeed(path + "?environment=" + devEnvironment)
	f.expect(rec, http.StatusInternalServerError, "internal")

	logged := f.logs.String()
	if !strings.Contains(logged, "calendar feed failed") {
		t.Fatalf("the failure was not logged:\n%s", logged)
	}
	if strings.Contains(logged, tokenText) || strings.Contains(logged, "ycal_") || strings.Contains(logged, "/api/v1/ical") {
		t.Errorf("the log holds the link:\n%s", logged)
	}
	if strings.Contains(rec.Body.String(), tokenText) {
		t.Error("the error body holds the token")
	}
}

func TestCalendarFeedWhenValkeyIsDownIs503WithItsOwnMessage(t *testing.T) {
	f := newRunFixture(t)
	_, userID := f.userWithID("val")
	_, path := f.makeFeed(f.newSession(userID))
	shortenValkeyTimeout(t)
	dead := openValkey(t, "127.0.0.1:1")
	f.rebuild(func(d *Deps) { d.Valkey = dead })

	rec := f.fetchFeed(path)
	f.expect(rec, http.StatusServiceUnavailable, "unavailable")
	if msg := messageOf(rec); msg != "The calendar feed is temporarily unavailable" {
		t.Errorf("message = %q", msg)
	}
	logged := f.logs.String()
	if !strings.Contains(logged, "calendar feed") {
		t.Errorf("the failure was not logged:\n%s", logged)
	}
	if strings.Contains(logged, "ycal_") || strings.Contains(logged, "/api/v1/ical") {
		t.Errorf("the log holds the link:\n%s", logged)
	}
}
