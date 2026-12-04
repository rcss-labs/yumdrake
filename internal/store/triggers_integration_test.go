//go:build integration

package store

import (
	"context"
	"testing"
	"time"
)

func newTrigger(fx runFixture, name, kind, definition string) Trigger {
	return Trigger{JobSourceID: fx.sourceID, Name: name, Kind: kind, Definition: definition, Environment: "prod-eu", OwnerID: fx.userID}
}

func TestSwitchOnStartsFromNothingAndAgainForgetsWhatWasSeen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

	on, err := SwitchOnTrigger(ctx, pool, newTrigger(fx, "new-backend", "new-version", "d1"), now)
	if err != nil {
		t.Fatalf("SwitchOnTrigger: %v", err)
	}
	if on.State != "active" || on.Baseline != nil || on.Pending != "" || on.NextPollAt == nil || !on.NextPollAt.Equal(now) || on.OwnerName != "Requester" {
		t.Errorf("switched on = %+v", on)
	}
	if err := SaveTriggerLook(ctx, pool, on.ID, TriggerLook{Baseline: []byte(`["1.0.0"]`), Pending: "1.0.1", NextPollAt: now.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	again, err := SwitchOnTrigger(ctx, pool, newTrigger(fx, "new-backend", "new-version", "d2"), now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != on.ID || again.Definition != "d2" || again.Baseline != nil || again.Pending != "" {
		t.Errorf("switching on again must keep the row and forget the look: %+v", again)
	}
	hook, err := SwitchOnTrigger(ctx, pool, newTrigger(fx, "from-pipeline", "webhook", "w1"), now)
	if err != nil || hook.NextPollAt != nil {
		t.Errorf("a webhook trigger is never polled: %+v, %v", hook, err)
	}
}

func TestReconcileSwitchesOffAChangedTriggerAndDropsARemovedOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	now := time.Now()
	keep, _ := SwitchOnTrigger(ctx, pool, newTrigger(fx, "keep", "webhook", "same"), now)
	change, _ := SwitchOnTrigger(ctx, pool, newTrigger(fx, "change", "new-version", "old"), now)
	gone, _ := SwitchOnTrigger(ctx, pool, newTrigger(fx, "gone", "webhook", "x"), now)

	changed, err := ReconcileTriggers(ctx, pool, fx.sourceID, []TriggerDefinition{
		{Name: "keep", Kind: "webhook", Fingerprint: "same"}, {Name: "change", Kind: "new-version", Fingerprint: "new"}, {Name: "fresh", Kind: "webhook", Fingerprint: "f"}})
	if err != nil || len(changed) != 2 {
		t.Fatalf("ReconcileTriggers = %+v, %v", changed, err)
	}
	if got, _ := GetTrigger(ctx, pool, keep.ID); got.State != "active" {
		t.Errorf("an unchanged trigger stays on: %+v", got)
	}
	got, _ := GetTrigger(ctx, pool, change.ID)
	if got.State != "off" || got.OffReason == "" || got.NextPollAt != nil {
		t.Errorf("a changed trigger is off with a reason: %+v", got)
	}
	if _, err := GetTrigger(ctx, pool, gone.ID); err == nil {
		t.Error("a trigger removed from the file is deleted")
	}
	// A trigger that is already off stays as it is, reason and all.
	changed, _ = ReconcileTriggers(ctx, pool, fx.sourceID, []TriggerDefinition{{Name: "keep", Kind: "webhook", Fingerprint: "same"}, {Name: "change", Kind: "new-version", Fingerprint: "newer"}})
	if len(changed) != 0 {
		t.Errorf("an off trigger is not switched off twice: %+v", changed)
	}
}

func TestClaimDueTriggersGivesEachTriggerToOneCaller(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	now := time.Now()
	on, _ := SwitchOnTrigger(ctx, pool, newTrigger(fx, "a", "new-version", "d"), now)
	_, _ = SwitchOnTrigger(ctx, pool, newTrigger(fx, "w", "webhook", "d"), now)

	first, err := ClaimDueTriggers(ctx, pool, now, 10, 5*time.Minute)
	if err != nil || len(first) != 1 || first[0].ID != on.ID {
		t.Fatalf("first claim = %+v, %v", first, err)
	}
	second, err := ClaimDueTriggers(ctx, pool, now, 10, 5*time.Minute)
	if err != nil || len(second) != 0 {
		t.Fatalf("a claimed trigger is not due again within its lease: %+v, %v", second, err)
	}
	later, _ := ClaimDueTriggers(ctx, pool, now.Add(6*time.Minute), 10, 5*time.Minute)
	if len(later) != 1 {
		t.Errorf("a trigger whose lease ran out is due again: %+v", later)
	}
}

func TestWebhookDigestIsAcceptedOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	now := time.Now()
	hook, _ := SwitchOnTrigger(ctx, pool, newTrigger(fx, "w", "webhook", "d"), now)
	if fresh, err := RecordWebhookSeen(ctx, pool, hook.ID, []byte("abc"), now); err != nil || !fresh {
		t.Fatalf("first = %v, %v", fresh, err)
	}
	if fresh, err := RecordWebhookSeen(ctx, pool, hook.ID, []byte("abc"), now); err != nil || fresh {
		t.Fatalf("the same digest again must be a replay: %v, %v", fresh, err)
	}
	if n, _ := CountWebhookRequestsSince(ctx, pool, hook.ID, now.Add(-time.Minute)); n != 1 {
		t.Errorf("count = %d", n)
	}
	if err := PruneWebhookSeen(ctx, pool, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if n, _ := CountWebhookRequestsSince(ctx, pool, hook.ID, now.Add(-time.Minute)); n != 0 {
		t.Errorf("after pruning count = %d", n)
	}
}
