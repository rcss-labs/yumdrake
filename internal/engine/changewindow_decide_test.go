package engine

import (
	"testing"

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
