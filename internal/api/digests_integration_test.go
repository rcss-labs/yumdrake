//go:build integration

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
)

const digestWebhookURL = "https://hooks.example.com/digest"

// digestBody is a valid digest for #payments with the given fields replaced.
func digestBody(overrides map[string]any) map[string]any {
	body := map[string]any{
		"enabled": true, "weekday": 5, "local_time": "16:30", "timezone": "America/New_York",
		"use_assistant": true, "webhook_url": digestWebhookURL, "webhook_secret": "digest_key",
	}
	for k, v := range overrides {
		body[k] = v
	}
	return body
}

// insertJobChannel makes a job source whose last good file names channel in notify.slack.
func insertJobChannel(t *testing.T, h *harness, path, channel string) {
	t.Helper()
	folderID := h.createFolder("digests " + path)
	_, err := h.pool.Exec(context.Background(),
		`INSERT INTO job_sources (folder_id, repo, branch, path, last_good) VALUES ($1, 'example-org/jobs', 'main', $2, $3::jsonb)`,
		folderID, path, `{"slack_channel":"`+channel+`"}`)
	if err != nil {
		t.Fatalf("insert job source %s: %v", path, err)
	}
}

// digestTeams returns the teams of GET /api/v1/admin/digests, keyed by channel.
func digestTeams(t *testing.T, h *harness) map[string]map[string]any {
	t.Helper()
	got := h.mustDo("GET", "/api/v1/admin/digests", nil, http.StatusOK)
	teams, ok := got["teams"].([]any)
	if !ok {
		t.Fatalf("teams = %v, want a list", got["teams"])
	}
	byChannel := map[string]map[string]any{}
	for _, item := range teams {
		team := item.(map[string]any)
		byChannel[team["channel"].(string)] = team
	}
	return byChannel
}

func TestDigestsListJobChannelsUnconfigured(t *testing.T) {
	h := newHarness(t)
	if empty := h.mustDo("GET", "/api/v1/admin/digests", nil, http.StatusOK); !reflect.DeepEqual(empty["teams"], []any{}) || empty["assistant_available"] != false {
		t.Fatalf("empty database = %v, want teams [] and assistant_available false", empty)
	}

	insertJobChannel(t, h, "jobs/payments.yaml", "#payments")
	insertJobChannel(t, h, "jobs/web.yaml", "#web")

	got := h.mustDo("GET", "/api/v1/admin/digests", nil, http.StatusOK)
	if got["assistant_available"] != false {
		t.Errorf("assistant_available = %v, want false without an assistant", got["assistant_available"])
	}
	teams := digestTeams(t, h)
	if len(teams) != 2 {
		t.Fatalf("teams = %v, want #payments and #web", got["teams"])
	}
	for _, channel := range []string{"#payments", "#web"} {
		team := teams[channel]
		want := map[string]any{
			"channel": channel, "configured": false, "enabled": false, "weekday": float64(1),
			"local_time": "09:00", "timezone": "UTC", "use_assistant": true,
			"webhook_url": "", "webhook_secret": "", "updated_by_name": "",
			"updated_at": nil, "next_at": nil, "last_send": nil,
		}
		if !reflect.DeepEqual(team, want) {
			t.Errorf("%s = %v, want %v", channel, team, want)
		}
	}
}

func TestPutDigestThenGetShowsIt(t *testing.T) {
	h := newHarness(t)
	insertJobChannel(t, h, "jobs/payments.yaml", "#payments")

	put := h.mustDo("PUT", "/api/v1/admin/digests/payments", digestBody(nil), http.StatusOK)
	if put["channel"] != "#payments" || put["configured"] != true || put["enabled"] != true ||
		put["weekday"] != float64(5) || put["local_time"] != "16:30" || put["timezone"] != "America/New_York" ||
		put["use_assistant"] != true || put["webhook_url"] != digestWebhookURL || put["webhook_secret"] != "digest_key" {
		t.Fatalf("PUT = %v, want the digest as sent, configured", put)
	}
	if put["updated_by_name"] != h.admin.Name {
		t.Errorf("updated_by_name = %v, want %q", put["updated_by_name"], h.admin.Name)
	}
	if put["next_at"] == nil {
		t.Errorf("next_at is null for an enabled digest")
	}

	if got := digestTeams(t, h)["#payments"]; !reflect.DeepEqual(got, put) {
		t.Errorf("GET item = %v, want the PUT answer %v", got, put)
	}
}

func TestPutDigestRejectsBadInput(t *testing.T) {
	h := newHarness(t)
	insertJobChannel(t, h, "jobs/payments.yaml", "#payments")

	tests := []struct {
		name string
		path string
		body map[string]any
	}{
		{"weekday 7", "/api/v1/admin/digests/payments", digestBody(map[string]any{"weekday": 7})},
		{"local time without a leading zero", "/api/v1/admin/digests/payments", digestBody(map[string]any{"local_time": "9:00"})},
		{"unknown timezone", "/api/v1/admin/digests/payments", digestBody(map[string]any{"timezone": "Mars/Base"})},
		{"webhook that is not https", "/api/v1/admin/digests/payments", digestBody(map[string]any{"webhook_url": "ftp://x"})},
		{"secret without a webhook", "/api/v1/admin/digests/payments", digestBody(map[string]any{"webhook_url": "", "webhook_secret": "digest_key"})},
		{"channel no job sends to", "/api/v1/admin/digests/nobody", digestBody(nil)},
		{"name that is not a channel name", "/api/v1/admin/digests/" + url.PathEscape("Pay Ments"), digestBody(nil)},
		{"unknown body field", "/api/v1/admin/digests/payments", digestBody(map[string]any{"owner": "someone"})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, body := h.do("PUT", tt.path, tt.body)
			if code != http.StatusBadRequest || errorCode(t, body) != "invalid" {
				t.Errorf("PUT %s = %d %v, want 400 invalid", tt.path, code, body)
			}
		})
	}
	if team := digestTeams(t, h)["#payments"]; team["configured"] != false {
		t.Errorf("a refused PUT stored a digest: %v", team)
	}
}

func TestPutDigestChecksTheSecretNameLikeAJobSecret(t *testing.T) {
	h := newHarness(t)
	insertJobChannel(t, h, "jobs/payments.yaml", "#payments")

	for _, name := range []string{"DIGEST_KEY", "digest-key", "1key", "key name"} {
		code, body := h.do("PUT", "/api/v1/admin/digests/payments", digestBody(map[string]any{"webhook_secret": name}))
		want := "webhook_secret must use lower-case letters, digits and underscores, starting with a letter"
		if code != http.StatusBadRequest || errorMessage(body) != want {
			t.Errorf("secret %q: PUT = %d %q, want 400 %q", name, code, errorMessage(body), want)
		}
	}
}

func TestDeleteDigest(t *testing.T) {
	h := newHarness(t)
	insertJobChannel(t, h, "jobs/payments.yaml", "#payments")
	h.mustDo("PUT", "/api/v1/admin/digests/payments", digestBody(nil), http.StatusOK)

	h.mustDo("DELETE", "/api/v1/admin/digests/payments", nil, http.StatusNoContent)
	if team := digestTeams(t, h)["#payments"]; team["configured"] != false || team["enabled"] != false {
		t.Errorf("after DELETE the team = %v, want unconfigured", team)
	}
	code, body := h.do("DELETE", "/api/v1/admin/digests/payments", nil)
	if code != http.StatusNotFound || errorCode(t, body) != "not_found" {
		t.Errorf("second DELETE = %d %v, want 404 not_found", code, body)
	}
}

func TestDigestChangesAreAudited(t *testing.T) {
	h := newHarness(t)
	insertJobChannel(t, h, "jobs/payments.yaml", "#payments")
	h.mustDo("PUT", "/api/v1/admin/digests/payments", digestBody(nil), http.StatusOK)
	h.mustDo("DELETE", "/api/v1/admin/digests/payments", nil, http.StatusNoContent)

	actions := strings.Join(h.auditActions(), ",")
	if !strings.Contains(actions, "digest.set") || !strings.Contains(actions, "digest.delete") {
		t.Fatalf("audit actions %s, want digest.set and digest.delete", actions)
	}
	for _, e := range h.auditEntries() {
		if e.Action != "digest.set" {
			continue
		}
		if strings.Contains(string(e.Detail), digestWebhookURL) || strings.Contains(string(e.Detail), "digest_key") {
			t.Errorf("digest.set detail %s holds the webhook URL or the secret name", e.Detail)
		}
		var detail map[string]any
		if err := json.Unmarshal(e.Detail, &detail); err != nil {
			t.Fatalf("decode detail: %v", err)
		}
		if detail["webhook"] != true || detail["weekday"] != float64(5) || detail["local_time"] != "16:30" {
			t.Errorf("digest.set detail = %v, want the schedule and webhook true", detail)
		}
	}
}

func TestDigestsShowTheLastSend(t *testing.T) {
	h := newHarness(t)
	insertJobChannel(t, h, "jobs/payments.yaml", "#payments")
	dueAt := time.Date(2026, 12, 18, 14, 30, 0, 0, time.UTC)
	_, err := h.pool.Exec(context.Background(), `
		INSERT INTO team_digest_sends (channel, due_at, period_from, period_to, state, summary_by, fallback_reason, created_at)
		VALUES ('#payments', $1, $2, $1, 'queued', 'template', 'the assistant is off', $1)`,
		dueAt, dueAt.AddDate(0, 0, -7))
	if err != nil {
		t.Fatalf("insert send: %v", err)
	}

	last, ok := digestTeams(t, h)["#payments"]["last_send"].(map[string]any)
	if !ok {
		t.Fatalf("last_send = %v, want the send", digestTeams(t, h)["#payments"]["last_send"])
	}
	want := map[string]any{
		"due_at": "2026-12-18T14:30:00Z", "state": "queued", "summary_by": "template",
		"fallback_reason": "the assistant is off", "finished_at": nil,
	}
	if !reflect.DeepEqual(last, want) {
		t.Errorf("last_send = %v, want %v", last, want)
	}
}
