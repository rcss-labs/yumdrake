//go:build integration

package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// unknownForeignRun builds a running run that changes the foreign account, whose
// deploy leg for s1 ended unknown, in needs_reconciliation.
func unknownForeignRun(t *testing.T, h *harness) (store.Run, store.Leg) {
	t.Helper()
	both, _ := h.scopedPerson("starter-both", grant("run", "dev", ""), grant("run", "prod", ""))
	run := h.plannedFor(both, selectionOf("g", "s1"))
	if err := h.eng.Start(context.Background(), both, run.ID); err != nil {
		t.Fatal(err)
	}
	h.expectState(run.ID, "running")
	h.pastRevalidation(run.ID)
	unknown := h.stepLeg(run.ID, "deploy", "s1")
	h.setLeg(unknown.ID, "unknown")
	h.setLeg(h.stepLeg(run.ID, "wipe", "s1").ID, "succeeded")
	h.advance(run.ID)
	return h.expectState(run.ID, "needs_reconciliation"), unknown
}

func TestCheckAgainOfARunNeedsRunInEveryForeignAccountItChanges(t *testing.T) {
	cases := []struct {
		name        string
		foreignRun  bool
		grants      []store.Grant
		wantRefused bool
	}{
		{"restore only in the run's environment is refused", true, []store.Grant{grant("restore", "dev", "")}, true},
		{"restore in the run's environment and run in the foreign one is allowed", true, []store.Grant{grant("restore", "dev", ""), grant("run", "prod", "")}, false},
		{"a run without foreign accounts needs only restore", false, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			var h *harness
			var run store.Run
			var unknown store.Leg
			var person auth.Principal
			if tc.foreignRun {
				h = newForeignHarness(t, harnessOptions{})
				run, unknown = unknownForeignRun(t, h)
				person, _ = h.scopedPerson("checker", tc.grants...)
			} else {
				h = newHarness(t, harnessOptions{})
				run, unknown = unknownRun(t, h)
				person = h.starter
			}
			err := h.eng.CheckAgain(ctx, person, run.ID, unknown.ID)
			if tc.wantRefused {
				var refusal *ForeignChangeError
				if !errors.Is(err, ErrForbidden) || !errors.As(err, &refusal) || !strings.Contains(refusal.Message, "you may not run jobs in prod-1, prod-2 there") {
					t.Fatalf("CheckAgain with restore only in the run's environment = %v, want a foreign-change refusal naming prod-1, prod-2", err)
				}
				if got := h.stepLeg(run.ID, "deploy", "s1").State; got != "unknown" {
					t.Errorf("a refused check again changed the leg to %s", got)
				}
				// Recording what happened changes nothing in AWS: restore in the run's environment is enough.
				if err := h.eng.Reconcile(ctx, person, run.ID, unknown.ID, "failed"); err != nil {
					t.Errorf("Reconcile with restore only: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("CheckAgain: %v", err)
			}
			if tc.foreignRun {
				if got := h.stepLeg(run.ID, "deploy", "s1").State; got != "queued" {
					t.Errorf("leg is %s, want queued", got)
				}
			}
		})
	}
}

func TestCheckAgainIsRefusedWhileAForeignEnvironmentIsFrozen(t *testing.T) {
	h := newForeignHarness(t, harnessOptions{})
	run, unknown := unknownForeignRun(t, h)
	f := h.freeze("prod-2", nil, "prod change freeze", 2*time.Hour)
	both, _ := h.scopedPerson("restore-and-run", grant("restore", "dev", ""), grant("run", "prod", ""))
	err := h.eng.CheckAgain(context.Background(), both, run.ID, unknown.ID)
	var refusal *ForeignChangeError
	if !errors.Is(err, ErrForbidden) || !errors.As(err, &refusal) {
		t.Fatalf("CheckAgain under a foreign freeze = %v, want a foreign-change refusal", err)
	}
	want := "this run changes AWS account " + foreignAccount + ", and a freeze holds it: prod change freeze, until " + f.ExpiresAt.UTC().Format("2006-01-02 15:04 UTC") + " (environment prod-2, account " + foreignAccount + ")"
	if refusal.Message != want {
		t.Errorf("message = %q, want %q", refusal.Message, want)
	}
	if got := h.stepLeg(run.ID, "deploy", "s1").State; got != "unknown" {
		t.Errorf("a refused check again changed the leg to %s", got)
	}
}
