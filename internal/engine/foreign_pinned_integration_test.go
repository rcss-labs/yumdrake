//go:build integration

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// changeActiveInventory activates a new inventory snapshot made from the
// current one by change, as a later inventory commit would.
func (h *harness) changeActiveInventory(change func(inv *spec.Inventory)) {
	h.t.Helper()
	var inv spec.Inventory
	if err := json.Unmarshal(h.snapshot.Inventory, &inv); err != nil {
		h.t.Fatalf("decode inventory: %v", err)
	}
	change(&inv)
	snapshot, err := store.ActivateSnapshot(context.Background(), h.pool, "invcommit-later", mustJSON(h.t, inv), nil, h.clock.Now())
	if err != nil {
		h.t.Fatalf("ActivateSnapshot: %v", err)
	}
	h.snapshot = snapshot
}

func relabel(inv *spec.Inventory, environment, label string) {
	for i := range inv.Environments {
		if inv.Environments[i].Name == environment {
			inv.Environments[i].Label = label
		}
	}
}

// The foreign set comes from the inventory the run pinned, not from the active one.

func TestStartUsesThePinnedInventoryWhenAnEnvironmentIsAddedToTheAccountLater(t *testing.T) {
	h := newForeignHarness(t, harnessOptions{})
	p, _ := h.scopedPerson("env-runner", grant("run", "dev", ""), grant("run", "", "prod-1"), grant("run", "", "prod-2"))
	run := h.plannedFor(p, selectionOf("g", "s1"))
	h.changeActiveInventory(func(inv *spec.Inventory) {
		inv.Environments = append(inv.Environments, spec.Environment{Name: "prod-3", Label: "prod", AWSAccount: foreignAccount})
	})
	if err := h.eng.Start(context.Background(), p, run.ID); err != nil {
		t.Fatalf("Start after an environment was added to the account in a later inventory: %v (the run's own set is prod-1, prod-2)", err)
	}
}

func TestStartUsesThePinnedInventoryWhenAnEnvironmentIsRelabelledLater(t *testing.T) {
	h := newForeignHarness(t, harnessOptions{})
	p, _ := h.scopedPerson("env-runner", grant("run", "dev", ""), grant("run", "", "prod-1"))
	_, err := h.createIn(p, selectionOf("g", "s1"))
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("Create with run in only one of two environments = %v, want ErrForbidden", err)
	}
	both, _ := h.scopedPerson("both", grant("run", "dev", ""), grant("run", "prod", ""))
	run := h.plannedFor(both, selectionOf("g", "s1"))
	narrowed := both
	narrowed.Grants = p.Grants // run in prod-1 only, as if the grant on prod-2 were gone
	h.changeActiveInventory(func(inv *spec.Inventory) { relabel(inv, "prod-2", "qa") })
	err = h.eng.Start(context.Background(), narrowed, run.ID)
	var refusal *ForeignChangeError
	if !errors.As(err, &refusal) || !strings.Contains(refusal.Message, "prod-2") {
		t.Fatalf("Start without run in prod-2 after prod-2 was relabelled later = %v, want a refusal naming prod-2 (the run pinned it)", err)
	}
}

func TestApproveUsesThePinnedInventoryWhenTheLabelsChangeLater(t *testing.T) {
	h := newForeignHarness(t, harnessOptions{approvalFor: []string{"prod"}})
	both, _ := h.scopedPerson("both", grant("run", "dev", ""), grant("run", "prod", ""))
	run := h.plannedFor(both, selectionOf("g", "s1"))
	if err := h.eng.Start(context.Background(), both, run.ID); err != nil {
		t.Fatal(err)
	}
	run = h.expectState(run.ID, "waiting_approval")
	h.changeActiveInventory(func(inv *spec.Inventory) {
		relabel(inv, "prod-1", "qa")
		relabel(inv, "prod-2", "qa")
	})
	devApprover, _ := h.scopedPerson("dev-approver", grant("approve", "dev", ""))
	if err := h.eng.Approve(context.Background(), devApprover, run.ID, run.ManifestID, ""); !errors.Is(err, ErrForbidden) {
		t.Fatalf("Approve by an approver for dev only after the account's environments were relabelled later = %v, want ErrForbidden", err)
	}
	h.expectState(run.ID, "waiting_approval")
}

func TestQueuedRecheckUsesThePinnedInventoryForFreezes(t *testing.T) {
	h := newForeignHarness(t, harnessOptions{})
	both, _ := h.scopedPerson("both", grant("run", "dev", ""), grant("run", "prod", ""))
	run := h.plannedFor(both, selectionOf("g", "s1"))
	h.changeActiveInventory(func(inv *spec.Inventory) { relabel(inv, "prod-2", "qa") })
	h.freeze("prod-2", nil, "prod change freeze", 2*time.Hour)
	if err := h.eng.Start(context.Background(), both, run.ID); err != nil {
		t.Fatal(err)
	}
	h.advance(run.ID)
	got := h.expectState(run.ID, "queued")
	if !strings.Contains(got.WaitReason, "environment prod-2") {
		t.Errorf("wait reason %q, want the freeze of prod-2 (the run pinned it as part of the account)", got.WaitReason)
	}
}

// The create check is the same with auto-start.

func TestAutoStartCreateNeedsRunInTheForeignAccountToo(t *testing.T) {
	h := newForeignHarness(t, harnessOptions{})
	devOnly, _ := h.scopedPerson("dev-only", grant("run", "dev", ""))
	_, err := h.eng.Create(context.Background(), devOnly, h.sourceID, testEnvironment, selectionOf("g", "s1"), "web", true)
	var refusal *ForeignChangeError
	if !errors.Is(err, ErrForbidden) || !errors.As(err, &refusal) {
		t.Fatalf("Create with auto-start by a person with run only in the run's own environment = %v, want a foreign-change refusal", err)
	}
}

// The job's last good version, together with a newer active inventory.

func TestCreateIsRefusedWhenTheNewestInventoryLeavesTheJobNoEnvironmentOfTheAccount(t *testing.T) {
	h := newForeignHarness(t, harnessOptions{})
	h.changeActiveInventory(func(inv *spec.Inventory) {
		relabel(inv, "prod-1", "qa")
		relabel(inv, "prod-2", "qa")
	})
	everything, _ := h.scopedPerson("everything", grant("run", "", ""))
	_, err := h.createIn(everything, selectionOf("g", "s1"))
	var refusal *ForeignChangeError
	if !errors.Is(err, ErrForbidden) || !errors.As(err, &refusal) || !strings.Contains(refusal.Message, "may not run in any environment of that account") {
		t.Fatalf("Create = %v, want a refusal saying the job may not run in any environment of that account", err)
	}
}

// s3-publish and cf-invalidation trigger the rule in the engine, not just in validation.

func TestPublishAndInvalidationToAForeignAccountTriggerTheRule(t *testing.T) {
	steps := map[string]spec.Step{
		"s3-publish":      {Name: "publish", Use: "s3-publish", Group: "h", From: "dist", To: "s3://site-{service}/web/", ToAccount: foreignAccount},
		"cf-invalidation": {Name: "invalidate", Use: "cf-invalidation", Group: "h", Distribution: "arn:aws:cloudfront::" + foreignAccount + ":distribution/E1", Paths: []string{"/*"}},
	}
	for name, step := range steps {
		t.Run(name, func(t *testing.T) {
			h := newForeignHarness(t, harnessOptions{approvalFor: []string{"prod"}})
			job := h.job
			job.Steps = append(append([]spec.Step{}, job.Steps...), step)
			if err := store.SaveJobGood(context.Background(), h.pool, h.sourceID, mustJSON(t, job), "", job.ID, job.Title, "jobcommit3", h.clock.Now()); err != nil {
				t.Fatal(err)
			}
			devOnly, _ := h.scopedPerson("dev-only", grant("run", "dev", ""))
			_, err := h.createIn(devOnly, selectionOf("h", "s5"))
			var refusal *ForeignChangeError
			if !errors.Is(err, ErrForbidden) || !errors.As(err, &refusal) || !strings.Contains(refusal.Message, `(step "`+step.Name+`")`) {
				t.Fatalf("Create by a person with run only in dev = %v, want a foreign-change refusal naming step %q", err, step.Name)
			}
			both, _ := h.scopedPerson("both", grant("run", "dev", ""), grant("run", "prod", ""))
			run, err := h.createIn(both, selectionOf("h", "s5"))
			if err != nil {
				t.Fatalf("Create by a person with run in both: %v", err)
			}
			if !run.ApprovalRequired {
				t.Error("a run that changes a prod account must need approval")
			}
		})
	}
}

// A job with an action nobody classified is refused by the engine.

func TestCreateIsRefusedForAnUnclassifiedAction(t *testing.T) {
	h := newForeignHarness(t, harnessOptions{})
	job := h.job
	job.Steps = append(append([]spec.Step{}, job.Steps...), spec.Step{Name: "future", Use: "future-action", Group: "h"})
	if err := store.SaveJobGood(context.Background(), h.pool, h.sourceID, mustJSON(t, job), "", job.ID, job.Title, "jobcommit3", h.clock.Now()); err != nil {
		t.Fatal(err)
	}
	everything, _ := h.scopedPerson("everything", grant("run", "", ""))
	_, err := h.createIn(everything, selectionOf("h", "s5"))
	if !errors.Is(err, ErrNotRunnable) || !strings.Contains(err.Error(), `action "future-action" is not classified for the cross-account rule`) {
		t.Fatalf("Create of a job with an unclassified action = %v, want ErrNotRunnable naming the action", err)
	}
}
