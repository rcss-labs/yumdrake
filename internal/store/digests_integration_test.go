//go:build integration

package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"
)

func TestTeamDigestRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	user, err := CreateLocalUser(ctx, pool, "digest-admin@example.com", "Digest Admin", "local", "")
	if err != nil {
		t.Fatalf("CreateLocalUser: %v", err)
	}

	if _, err := GetTeamDigest(ctx, pool, "#a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetTeamDigest of an unknown channel = %v, want ErrNotFound", err)
	}

	first := TeamDigest{
		Channel: "#a", Enabled: true, Weekday: time.Monday, LocalTime: "09:00", Timezone: "Europe/Berlin",
		UseAssistant: true, WebhookURL: "https://hooks.example.com/a", WebhookSecret: "TEAM_A_SECRET",
		UpdatedBy: &user.ID, UpdatedAt: time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC),
	}
	if err := UpsertTeamDigest(ctx, pool, first); err != nil {
		t.Fatalf("UpsertTeamDigest: %v", err)
	}
	got, err := GetTeamDigest(ctx, pool, "#a")
	if err != nil {
		t.Fatalf("GetTeamDigest: %v", err)
	}
	if !got.UpdatedAt.Equal(first.UpdatedAt) {
		t.Fatalf("UpdatedAt = %v, want %v", got.UpdatedAt, first.UpdatedAt)
	}
	got.UpdatedAt = first.UpdatedAt
	if !reflect.DeepEqual(got, first) {
		t.Errorf("GetTeamDigest = %+v, want %+v", got, first)
	}

	changed := TeamDigest{
		Channel: "#a", Enabled: false, Weekday: time.Friday, LocalTime: "18:30", Timezone: "UTC",
		UseAssistant: false, UpdatedBy: &user.ID, UpdatedAt: time.Date(2026, 12, 8, 18, 30, 0, 0, time.UTC),
	}
	if err := UpsertTeamDigest(ctx, pool, changed); err != nil {
		t.Fatalf("UpsertTeamDigest again: %v", err)
	}
	got, err = GetTeamDigest(ctx, pool, "#a")
	if err != nil {
		t.Fatalf("GetTeamDigest after the update: %v", err)
	}
	got.UpdatedAt = changed.UpdatedAt
	if !reflect.DeepEqual(got, changed) {
		t.Errorf("GetTeamDigest after the update = %+v, want %+v", got, changed)
	}

	other := TeamDigest{Channel: "#b", Enabled: true, Weekday: time.Sunday, LocalTime: "07:15", Timezone: "UTC", UseAssistant: true, UpdatedAt: first.UpdatedAt}
	if err := UpsertTeamDigest(ctx, pool, other); err != nil {
		t.Fatalf("UpsertTeamDigest #b: %v", err)
	}
	listed, err := ListTeamDigests(ctx, pool)
	if err != nil {
		t.Fatalf("ListTeamDigests: %v", err)
	}
	if len(listed) != 2 || listed[0].Channel != "#a" || listed[1].Channel != "#b" {
		t.Fatalf("ListTeamDigests channels = %+v, want #a then #b", listed)
	}

	if err := DeleteTeamDigest(ctx, pool, "#a"); err != nil {
		t.Fatalf("DeleteTeamDigest: %v", err)
	}
	if _, err := GetTeamDigest(ctx, pool, "#a"); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetTeamDigest after delete = %v, want ErrNotFound", err)
	}
	if err := DeleteTeamDigest(ctx, pool, "#a"); !errors.Is(err, ErrNotFound) {
		t.Errorf("DeleteTeamDigest again = %v, want ErrNotFound", err)
	}
}

func TestTeamDigestUpdatedByMayBeNil(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	d := TeamDigest{Channel: "#a", Enabled: true, Weekday: time.Monday, LocalTime: "09:00", Timezone: "UTC", UseAssistant: true, UpdatedAt: time.Now()}
	if err := UpsertTeamDigest(ctx, pool, d); err != nil {
		t.Fatalf("UpsertTeamDigest: %v", err)
	}
	got, err := GetTeamDigest(ctx, pool, "#a")
	if err != nil {
		t.Fatalf("GetTeamDigest: %v", err)
	}
	if got.UpdatedBy != nil {
		t.Errorf("UpdatedBy = %d, want nil", *got.UpdatedBy)
	}
}

func TestTeamChannelsFromJobFiles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	channels := map[string]string{"b": "#b", "a": "#a", "a2": "#a", "none": ""}
	for name, channel := range channels {
		job, err := CreateJobSource(ctx, pool, JobSource{Repo: "acme/jobs", Branch: "main", Path: name + ".yaml"})
		if err != nil {
			t.Fatalf("CreateJobSource %s: %v", name, err)
		}
		good := fmt.Sprintf(`{"slack_channel":%q}`, channel)
		if err := SaveJobGood(ctx, pool, job.ID, []byte(good), "", "job-"+name, name, "abc123", time.Now()); err != nil {
			t.Fatalf("SaveJobGood %s: %v", name, err)
		}
	}
	if _, err := CreateJobSource(ctx, pool, JobSource{FolderID: fx.folderID, Repo: "acme/jobs", Branch: "main", Path: "unread.yaml"}); err != nil {
		t.Fatalf("CreateJobSource without a good read: %v", err)
	}

	got, err := TeamChannels(ctx, pool)
	if err != nil {
		t.Fatalf("TeamChannels: %v", err)
	}
	if want := []string{"#a", "#b"}; !reflect.DeepEqual(got, want) {
		t.Errorf("TeamChannels = %v, want %v", got, want)
	}
}

func TestLatestDigestSendsPicksTheNewestPerChannel(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)

	empty, err := LatestDigestSends(ctx, pool)
	if err != nil {
		t.Fatalf("LatestDigestSends on an empty table: %v", err)
	}
	if empty == nil || len(empty) != 0 {
		t.Fatalf("LatestDigestSends on an empty table = %v, want an empty map", empty)
	}

	monday := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	older := insertDigestSend(t, pool, "#a", monday.AddDate(0, 0, -7), "template", nil)
	newer := insertDigestSend(t, pool, "#a", monday, "template", nil)
	requestID := "5f0c2d7e-8b1a-4c3e-9d2f-1a2b3c4d5e6f"
	assisted := insertDigestSend(t, pool, "#b", monday, "assistant", &requestID)

	sends, err := LatestDigestSends(ctx, pool)
	if err != nil {
		t.Fatalf("LatestDigestSends: %v", err)
	}
	if len(sends) != 2 {
		t.Fatalf("LatestDigestSends has %d channels, want 2: %+v", len(sends), sends)
	}
	if sends["#a"].ID != newer || sends["#a"].ID == older {
		t.Errorf("latest #a send = %d, want the newer %d", sends["#a"].ID, newer)
	}
	if sends["#a"].AssistantRequestID != nil {
		t.Errorf("#a AssistantRequestID = %v, want nil", *sends["#a"].AssistantRequestID)
	}
	if sends["#b"].ID != assisted {
		t.Errorf("latest #b send = %d, want %d", sends["#b"].ID, assisted)
	}
	if sends["#b"].AssistantRequestID == nil || *sends["#b"].AssistantRequestID != requestID {
		t.Errorf("#b AssistantRequestID = %v, want %s", sends["#b"].AssistantRequestID, requestID)
	}
}

// insertDigestSend writes a queued send for channel due at dueAt and returns its id.
func insertDigestSend(t *testing.T, pool DBTX, channel string, dueAt time.Time, summaryBy string, requestID *string) int64 {
	t.Helper()
	var id int64
	err := pool.QueryRow(context.Background(),
		`INSERT INTO team_digest_sends (channel, due_at, period_from, period_to, state, summary_by, assistant_request_id, created_at)
		 VALUES ($1, $2, $3, $2, 'queued', $4, $5, $2) RETURNING id`,
		channel, dueAt, dueAt.AddDate(0, 0, -7), summaryBy, requestID).Scan(&id)
	if err != nil {
		t.Fatalf("insert team_digest_sends for %s: %v", channel, err)
	}
	return id
}
