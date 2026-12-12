//go:build integration

package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/changewindow"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// windowNow is a Wednesday at 10:00 UTC; the windows below open at 20:00 or 09:00.
var windowNow = time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)

const closedWindowPrefix = "outside change window: "

// atWindowTime fixes the engine's clock at a known weekday and hour.
func (h *harness) atWindowTime() {
	h.t.Helper()
	h.clock.mu.Lock()
	h.clock.now = windowNow
	h.clock.mu.Unlock()
}

// window stores an enabled window on every weekday between start and end UTC.
func (h *harness) window(environment, label, start, end string, enabled bool) changewindow.Window {
	h.t.Helper()
	all := []time.Weekday{time.Sunday, time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday, time.Saturday}
	w, err := store.CreateChangeWindow(context.Background(), h.pool, changewindow.Window{
		Name: "test window", Environment: environment, Label: label, Weekdays: all,
		Start: start, End: end, Timezone: "UTC", Enabled: enabled, CreatedBy: h.admin.UserID,
	})
	if err != nil {
		h.t.Fatalf("CreateChangeWindow: %v", err)
	}
	return w
}

func (h *harness) expectWaitingForWindow(runID int64) {
	h.t.Helper()
	got := h.expectState(runID, "queued")
	if !strings.HasPrefix(got.WaitReason, closedWindowPrefix) {
		h.t.Fatalf("wait reason %q, want it to start with %q", got.WaitReason, closedWindowPrefix)
	}
	if locks := h.locks(runID); len(locks) != 0 {
		h.t.Fatalf("a run outside its window holds locks %v", locks)
	}
}

func TestQueuedRunOutsideWindowWaitsAndStartsWhenItOpens(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	h.atWindowTime()
	h.window(testEnvironment, "", "20:00", "22:00", true)
	run := h.queuedRun("s1")
	h.advance(run.ID)
	h.expectWaitingForWindow(run.ID)

	h.clock.Advance(10 * time.Hour) // 20:00
	h.advance(run.ID)
	got := h.expectState(run.ID, "running")
	if got.WaitReason != "" {
		t.Fatalf("a running run still shows the wait reason %q", got.WaitReason)
	}
}

func TestWindowsThatDoNotHold(t *testing.T) {
	cases := []struct {
		name string
		set  func(h *harness)
	}{
		{"disabled", func(h *harness) { h.window(testEnvironment, "", "20:00", "22:00", false) }},
		{"another environment", func(h *harness) { h.window("production", "", "20:00", "22:00", true) }},
		{"another label", func(h *harness) { h.window("", "prod", "20:00", "22:00", true) }},
		{"open now", func(h *harness) { h.window(testEnvironment, "", "09:00", "17:00", true) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, harnessOptions{})
			h.atWindowTime()
			tc.set(h)
			run := h.queuedRun("s1")
			h.advance(run.ID)
			h.expectState(run.ID, "running")
		})
	}
}

func TestLabelWindowHolds(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	h.atWindowTime()
	h.window("", testLabel, "20:00", "22:00", true)
	run := h.queuedRun("s1")
	h.advance(run.ID)
	h.expectWaitingForWindow(run.ID)
}

func TestRestoreIsNotHeldByWindow(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	h.atWindowTime()
	h.window(testEnvironment, "", "20:00", "22:00", true)
	restore := h.plannedRestore()
	if err := h.eng.Start(context.Background(), h.starter, restore.ID); err != nil {
		t.Fatalf("Start: %v", err)
	}
	h.advance(restore.ID)
	h.expectState(restore.ID, "running")

	err := h.eng.RequestEmergencyStart(context.Background(), h.starter, restore.ID, "why")
	if !errors.Is(err, ErrNoChangeWindow) {
		t.Fatalf("emergency start of a restore = %v, want ErrNoChangeWindow", err)
	}
}

func TestFreezeReasonWinsOverWindowInEngine(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	h.atWindowTime()
	h.window(testEnvironment, "", "20:00", "22:00", true)
	f := h.freeze(testEnvironment, nil, "quarter-end", 2*time.Hour)
	run := h.queuedRun("s1")
	h.advance(run.ID)
	h.expectFrozen(run.ID, f)
}

func TestEmergencyStartNeedsTwoPeopleAndIsAudited(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, harnessOptions{})
	h.atWindowTime()
	h.window(testEnvironment, "", "20:00", "22:00", true)
	run := h.queuedRun("s1")
	h.advance(run.ID)
	h.expectWaitingForWindow(run.ID)

	if err := h.eng.RequestEmergencyStart(ctx, h.starter, run.ID, "  customer outage  "); err != nil {
		t.Fatalf("RequestEmergencyStart: %v", err)
	}
	h.advance(run.ID)
	h.expectWaitingForWindow(run.ID) // asking is not enough

	if err := h.eng.ConfirmEmergencyStart(ctx, h.approver, run.ID); err != nil {
		t.Fatalf("ConfirmEmergencyStart: %v", err)
	}
	// The confirmation advances a queued run at once.
	h.expectState(run.ID, "running")
	if !h.pub.has("runs", run.ID) {
		t.Errorf("no runs wake-up was published for run %d", run.ID)
	}

	requests, confirms := h.audits("run.emergency_start_request"), h.audits("run.emergency_start_confirm")
	if len(requests) != 1 || len(confirms) != 1 {
		t.Fatalf("audit rows: %d requests, %d confirms, want one of each", len(requests), len(confirms))
	}
	if requests[0].TargetID != fmt.Sprint(run.ID) || !strings.Contains(string(requests[0].Detail), "customer outage") {
		t.Errorf("request audit row = %+v", requests[0])
	}
	if !strings.Contains(string(confirms[0].Detail), "customer outage") {
		t.Errorf("confirm audit row = %+v", confirms[0])
	}
	lines := strings.Join(h.runLines(run.ID), "\n")
	if !strings.Contains(lines, "starter") || !strings.Contains(lines, "customer outage") || !strings.Contains(lines, "approver") {
		t.Errorf("run log does not name the people and the reason:\n%s", lines)
	}
}

func TestEmergencyStartErrors(t *testing.T) {
	ctx := context.Background()
	t.Run("the requester cannot confirm, an admin neither", func(t *testing.T) {
		h := newHarness(t, harnessOptions{})
		h.atWindowTime()
		h.window(testEnvironment, "", "20:00", "22:00", true)
		run := h.queuedRun("s1")
		if err := h.eng.RequestEmergencyStart(ctx, h.starterApprover, run.ID, "outage"); err != nil {
			t.Fatalf("request: %v", err)
		}
		if err := h.eng.ConfirmEmergencyStart(ctx, h.starterApprover, run.ID); !errors.Is(err, ErrSecondPersonRequired) {
			t.Errorf("confirm by the requester = %v, want ErrSecondPersonRequired", err)
		}
		if err := h.eng.RequestEmergencyStart(ctx, h.admin, run.ID, "again"); !errors.Is(err, ErrEmergencyAlreadyRequested) {
			t.Errorf("second request = %v, want ErrEmergencyAlreadyRequested", err)
		}
	})
	t.Run("an admin who asked cannot confirm", func(t *testing.T) {
		h := newHarness(t, harnessOptions{})
		h.atWindowTime()
		h.window(testEnvironment, "", "20:00", "22:00", true)
		run := h.queuedRun("s1")
		if err := h.eng.RequestEmergencyStart(ctx, h.admin, run.ID, "outage"); err != nil {
			t.Fatalf("request: %v", err)
		}
		if err := h.eng.ConfirmEmergencyStart(ctx, h.admin, run.ID); !errors.Is(err, ErrSecondPersonRequired) {
			t.Errorf("confirm by the admin who asked = %v, want ErrSecondPersonRequired", err)
		}
	})
	t.Run("confirm without a request", func(t *testing.T) {
		h := newHarness(t, harnessOptions{})
		h.atWindowTime()
		h.window(testEnvironment, "", "20:00", "22:00", true)
		run := h.queuedRun("s1")
		if err := h.eng.ConfirmEmergencyStart(ctx, h.approver, run.ID); !errors.Is(err, ErrNoEmergencyRequest) {
			t.Errorf("confirm without request = %v, want ErrNoEmergencyRequest", err)
		}
	})
	t.Run("a second confirm", func(t *testing.T) {
		h := newHarness(t, harnessOptions{})
		h.atWindowTime()
		h.window(testEnvironment, "", "20:00", "22:00", true)
		run := h.queuedRun("s1")
		if err := h.eng.RequestEmergencyStart(ctx, h.starter, run.ID, "outage"); err != nil {
			t.Fatalf("request: %v", err)
		}
		if err := h.eng.ConfirmEmergencyStart(ctx, h.approver, run.ID); err != nil {
			t.Fatalf("confirm: %v", err)
		}
		if err := h.eng.ConfirmEmergencyStart(ctx, h.admin, run.ID); !errors.Is(err, ErrNoEmergencyRequest) {
			t.Errorf("second confirm = %v, want ErrNoEmergencyRequest", err)
		}
	})
	t.Run("ungoverned run", func(t *testing.T) {
		h := newHarness(t, harnessOptions{})
		h.atWindowTime()
		h.window("production", "", "20:00", "22:00", true)
		run := h.planned(h.starter, "s1")
		if err := h.eng.RequestEmergencyStart(ctx, h.starter, run.ID, "outage"); !errors.Is(err, ErrNoChangeWindow) {
			t.Errorf("request without a window = %v, want ErrNoChangeWindow", err)
		}
	})
	t.Run("no run permission", func(t *testing.T) {
		h := newHarness(t, harnessOptions{})
		h.atWindowTime()
		h.window(testEnvironment, "", "20:00", "22:00", true)
		run := h.queuedRun("s1")
		if err := h.eng.RequestEmergencyStart(ctx, h.approver, run.ID, "outage"); !errors.Is(err, ErrForbidden) {
			t.Errorf("request without run = %v, want ErrForbidden", err)
		}
	})
	t.Run("no approve permission to confirm", func(t *testing.T) {
		h := newHarness(t, harnessOptions{})
		h.atWindowTime()
		h.window(testEnvironment, "", "20:00", "22:00", true)
		run := h.queuedRun("s1")
		if err := h.eng.RequestEmergencyStart(ctx, h.admin, run.ID, "outage"); err != nil {
			t.Fatalf("request: %v", err)
		}
		if err := h.eng.ConfirmEmergencyStart(ctx, h.stranger, run.ID); !errors.Is(err, ErrForbidden) {
			t.Errorf("confirm without approve = %v, want ErrForbidden", err)
		}
	})
	t.Run("reason is needed and bounded", func(t *testing.T) {
		h := newHarness(t, harnessOptions{})
		h.atWindowTime()
		h.window(testEnvironment, "", "20:00", "22:00", true)
		run := h.queuedRun("s1")
		for _, reason := range []string{"", "   ", strings.Repeat("x", MaxEmergencyReasonRunes+1)} {
			if err := h.eng.RequestEmergencyStart(ctx, h.starter, run.ID, reason); !errors.Is(err, store.ErrInvalid) {
				t.Errorf("reason of %d characters = %v, want store.ErrInvalid", len(reason), err)
			}
		}
	})
	t.Run("run past queued", func(t *testing.T) {
		h := newHarness(t, harnessOptions{})
		h.atWindowTime()
		run := h.running("s1")
		h.window(testEnvironment, "", "20:00", "22:00", true)
		if err := h.eng.RequestEmergencyStart(ctx, h.starter, run.ID, "outage"); !errors.Is(err, ErrWrongState) {
			t.Errorf("request on a running run = %v, want ErrWrongState", err)
		}
	})
}

func TestConfirmedEmergencyStartDoesNotBypassFreeze(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, harnessOptions{})
	h.atWindowTime()
	h.window(testEnvironment, "", "20:00", "22:00", true)
	f := h.freeze(testEnvironment, nil, "quarter-end", 2*time.Hour)
	run := h.queuedRun("s1")
	if err := h.eng.RequestEmergencyStart(ctx, h.starter, run.ID, "outage"); err != nil {
		t.Fatalf("request: %v", err)
	}
	if err := h.eng.ConfirmEmergencyStart(ctx, h.approver, run.ID); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	h.advance(run.ID)
	h.expectFrozen(run.ID, f)
}

// ---- windows of the foreign accounts a run changes ----------------------------

func TestWindowOnAForeignAccountEnvironmentHoldsTheRunAndAnEmergencyStartOpensIt(t *testing.T) {
	ctx := context.Background()
	h := newForeignHarness(t, harnessOptions{})
	h.atWindowTime()
	h.window("prod-2", "", "20:00", "22:00", true) // the run's own environment, dev, has no window
	both, _ := h.scopedPerson("both", grant("run", "dev", ""), grant("run", "prod", ""))
	run := h.plannedFor(both, selectionOf("g", "s1"))
	if err := h.eng.Start(ctx, both, run.ID); err != nil {
		t.Fatal(err)
	}
	h.advance(run.ID)
	got := h.expectState(run.ID, "queued")
	wantSuffix := "(environment prod-2, account " + foreignAccount + ")"
	if !strings.HasPrefix(got.WaitReason, closedWindowPrefix) || !strings.HasSuffix(got.WaitReason, wantSuffix) {
		t.Fatalf("wait reason %q, want it to start with %q and end with %q", got.WaitReason, closedWindowPrefix, wantSuffix)
	}
	if locks := h.locks(run.ID); len(locks) != 0 {
		t.Fatalf("a run outside a foreign window holds locks %v", locks)
	}

	if err := h.eng.RequestEmergencyStart(ctx, both, run.ID, "outage"); err != nil {
		t.Fatalf("RequestEmergencyStart: %v", err)
	}
	approver, _ := h.scopedPerson("window-confirmer", grant("approve", "dev", ""), grant("approve", "prod", ""))
	if err := h.eng.ConfirmEmergencyStart(ctx, approver, run.ID); err != nil {
		t.Fatalf("ConfirmEmergencyStart: %v", err)
	}
	h.advance(run.ID)
	h.expectState(run.ID, "running")
}

func TestWindowOnTheChildsForeignEnvironmentHoldsTheParent(t *testing.T) {
	ctx := context.Background()
	h := newForeignChildHarness(t)
	h.atWindowTime()
	h.window("prod-2", "", "20:00", "22:00", true)
	both, _ := h.scopedPerson("both", grant("run", "dev", ""), grant("run", "prod", ""))
	run := h.foreignChildPlanned(both)
	if err := h.eng.Start(ctx, both, run.ID); err != nil {
		t.Fatal(err)
	}
	full, _ := h.scopedPerson("full", grant("approve", "dev", ""), grant("approve", "prod", ""))
	if h.run(run.ID).State == "waiting_approval" {
		if err := h.eng.Approve(ctx, full, run.ID, h.run(run.ID).ManifestID, ""); err != nil {
			t.Fatal(err)
		}
	}
	h.advance(run.ID)
	got := h.expectState(run.ID, "queued")
	wantSuffix := "(job fchild, started by step go; environment prod-2, account " + foreignAccount + ")"
	if !strings.HasPrefix(got.WaitReason, closedWindowPrefix) || !strings.HasSuffix(got.WaitReason, wantSuffix) {
		t.Fatalf("wait reason %q, want it to start with %q and end with %q", got.WaitReason, closedWindowPrefix, wantSuffix)
	}

	// Only the child's foreign account is governed: an emergency start is accepted for it.
	if err := h.eng.RequestEmergencyStart(ctx, both, run.ID, "outage"); err != nil {
		t.Fatalf("RequestEmergencyStart: %v", err)
	}
	if err := h.eng.ConfirmEmergencyStart(ctx, full, run.ID); err != nil {
		t.Fatalf("ConfirmEmergencyStart: %v", err)
	}
	h.advance(run.ID)
	h.expectState(run.ID, "running")
}

func TestEmergencyStartNeedsRunInTheForeignEnvironments(t *testing.T) {
	ctx := context.Background()
	h := newForeignHarness(t, harnessOptions{})
	h.atWindowTime()
	h.window("prod-2", "", "20:00", "22:00", true)
	both, _ := h.scopedPerson("both", grant("run", "dev", ""), grant("run", "prod", ""))
	run := h.plannedFor(both, selectionOf("g", "s1"))
	if err := h.eng.Start(ctx, both, run.ID); err != nil {
		t.Fatal(err)
	}
	h.advance(run.ID)
	devOnly, _ := h.scopedPerson("dev-only", grant("run", "dev", ""))
	if err := h.eng.RequestEmergencyStart(ctx, devOnly, run.ID, "outage"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("request without run in the foreign account = %v, want ErrForbidden", err)
	}
}
