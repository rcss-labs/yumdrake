package engine

import (
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/changewindow"
	"github.com/rcss-labs/yumdrake/internal/spec"

	"github.com/rcss-labs/yumdrake/internal/store"
)

const windowReason = "outside change window: weekday hours; next opens 2026-12-14 09:00 UTC"

func queuedLegs() []store.Leg {
	return []store.Leg{leg(1, "resolve", "succeeded"), stepLeg(2, 10, "a", "pending")}
}

func TestQueuedRunOutsideWindowWaits(t *testing.T) {
	d := Decide(View{Run: run("queued"), Legs: queuedLegs(), OutsideWindow: windowReason})
	if d.WaitReason != windowReason {
		t.Fatalf("wait reason %q, want %q", d.WaitReason, windowReason)
	}
	if d.TryAcquireLocks || d.NewState != "" || d.CreateRevalidateLeg {
		t.Fatalf("a run outside its window must only wait: %+v", d)
	}
}

func TestQueuedRunOutsideWindowKeepsSameReason(t *testing.T) {
	r := run("queued")
	r.WaitReason = windowReason
	d := Decide(View{Run: r, Legs: queuedLegs(), OutsideWindow: windowReason})
	if d.WaitReason != "" || d.TryAcquireLocks || d.NewState != "" {
		t.Fatalf("an unchanged reason must not change the decision: %+v", d)
	}
}

func TestFreezeReasonWinsOverWindow(t *testing.T) {
	d := Decide(View{Run: run("queued"), Legs: queuedLegs(), Frozen: "change freeze", OutsideWindow: windowReason})
	if d.WaitReason != "frozen: change freeze" {
		t.Fatalf("wait reason %q, want the freeze's", d.WaitReason)
	}
}

func TestQueuedRunWithoutWindowProblemStarts(t *testing.T) {
	d := Decide(View{Run: run("queued"), Legs: queuedLegs()})
	if !d.TryAcquireLocks || d.NewState != "running" || !d.CreateRevalidateLeg {
		t.Fatalf("a run with no window problem should start: %+v", d)
	}
}

// A run that changes two environments starts only when both are open, so the
// next opening shown is the later of the two.
func TestNextOpeningIsTheLatestAmongClosedEnvironments(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC) // Monday
	windows := []changewindow.Window{
		{ID: 1, Name: "Own", Environment: "prod", Weekdays: []time.Weekday{time.Tuesday}, Start: "09:00", End: "16:00", Timezone: "UTC", Enabled: true},
		{ID: 2, Name: "Other", Environment: "prod-2", Weekdays: []time.Weekday{time.Thursday}, Start: "09:00", End: "16:00", Timezone: "UTC", Enabled: true},
		{ID: 3, Name: "Never", Environment: "prod-3", Weekdays: []time.Weekday{time.Friday}, Start: "09:00", End: "16:00", Timezone: "Mars/Olympus", Enabled: true},
	}
	run := store.Run{Environment: "prod", Label: "production"}
	changes := []spec.ForeignChange{{Account: "222222222222", Environments: []spec.ForeignEnvironment{{Name: "prod-2", Label: "production"}}}}
	got := evaluateWindows(windows, run, changes, nil, now)
	if want := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC); !got.NextOpensAt.Equal(want) {
		t.Errorf("NextOpensAt = %s, want the later opening %s", got.NextOpensAt, want)
	}
	changes[0].Environments = append(changes[0].Environments, spec.ForeignEnvironment{Name: "prod-3", Label: "production"})
	if got := evaluateWindows(windows, run, changes, nil, now); !got.NextOpensAt.IsZero() {
		t.Errorf("with an environment that never opens, NextOpensAt = %s, want zero (unknown)", got.NextOpensAt)
	}
}
