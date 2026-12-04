//go:build integration

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

func originIntent(distribution, behaviour, from, to string) string {
	return fmt.Sprintf(`{"distribution":%q,"behaviour":%q,"from":%q,"to":%q,"if_match":"ETAG-E1-1"}`, distribution, behaviour, from, to)
}

func originARN(account string) string {
	return "arn:aws:cloudfront::" + account + ":distribution/E1"
}

// finishedOriginRun is a succeeded run of the service web in which the steps
// named in switched were cf-origin steps on the distribution (the harness job
// has no such step; the use is changed after planning, which is all a restore
// reads). Each step switched /app/* from blue to green.
func (h *harness) finishedOriginRun(distribution string, switched ...string) store.Run {
	h.t.Helper()
	var plans []manifest.StepPlan
	for _, name := range switched {
		plans = append(plans, manifest.StepPlan{Name: name, Use: "cf-origin", Distribution: distribution,
			CFOrigin: &manifest.PlannedOrigin{Behaviour: "/app/*", Now: "blue", Target: "green", ETag: "ETAG-E1-1"}})
	}
	run := h.plannedSite(h.everything(), Selection{"p": {Services: map[string]string{"web": ""}}}, []manifest.Service{{Name: "web", Group: "p", Steps: plans}})
	h.endRun(run.ID, "succeeded")
	for _, name := range switched {
		if _, err := h.pool.Exec(context.Background(), `UPDATE run_steps SET use = 'cf-origin' WHERE run_id = $1 AND name = $2`, run.ID, name); err != nil {
			h.t.Fatal(err)
		}
		leg := h.stepLeg(run.ID, name, "web")
		h.recordOpWithIntent(leg.ID, "update-origin", "done", originIntent(distribution, "/app/*", "blue", "green"))
	}
	return h.run(run.ID)
}

func TestABehaviourWhoseOriginWasSwitchedIsRestorableByAStepOfItsOwnAndLocksTheDistribution(t *testing.T) {
	h := newSiteHarness(t, harnessOptions{})
	source := h.finishedOriginRun(originARN(testAWSAccount), "publish")
	restore, err := h.eng.CreateRestore(context.Background(), h.starter, source.ID, nil, "cli", false)
	if err != nil {
		t.Fatalf("CreateRestore: %v", err)
	}
	steps := h.stepsOf(restore.ID)
	if got := stepNames(steps); !slices.Equal(got, []string{"restore-cf-origin-publish"}) || steps[0].Use != "restore-cf-origin" || steps[0].GroupID != "restore" {
		t.Fatalf("steps = %+v", steps)
	}
	if got := h.run(restore.ID).LockResources; !slices.Equal(got, []string{"cloudfront:" + testAWSAccount + ":E1"}) {
		t.Errorf("lock resources = %v", got)
	}
}

func TestARunThatSwitchedNothingIsNotRestorableAsAnOriginSwitch(t *testing.T) {
	h := newSiteHarness(t, harnessOptions{})
	source := h.finishedOriginRun(originARN(testAWSAccount))
	if _, err := h.eng.CreateRestore(context.Background(), h.starter, source.ID, nil, "cli", false); !errors.Is(err, ErrWrongState) {
		t.Fatalf("CreateRestore = %v, want ErrWrongState", err)
	}
}

// A takeover that confirmed the switch by reading the configuration leaves the
// operation intended on a leg that succeeded: the run is still restorable.
func TestAnOriginSwitchConfirmedByReadingIsRestorable(t *testing.T) {
	h := newSiteHarness(t, harnessOptions{})
	source := h.finishedOriginRun(originARN(testAWSAccount))
	h.setUse(source.ID, "publish", "cf-origin")
	leg := h.stepLeg(source.ID, "publish", "web")
	if _, err := h.pool.Exec(context.Background(), `UPDATE legs SET state = 'succeeded' WHERE id = $1`, leg.ID); err != nil {
		t.Fatal(err)
	}
	h.recordOpWithIntent(leg.ID, "update-origin", "intended", originIntent(originARN(testAWSAccount), "/app/*", "blue", "green"))
	restore, err := h.eng.CreateRestore(context.Background(), h.starter, source.ID, nil, "cli", false)
	if err != nil {
		t.Fatalf("CreateRestore: %v", err)
	}
	if got := stepNames(h.stepsOf(restore.ID)); !slices.Equal(got, []string{"restore-cf-origin-publish"}) {
		t.Fatalf("steps = %v", got)
	}
}

func (h *harness) setUse(runID int64, step, use string) {
	h.t.Helper()
	if _, err := h.pool.Exec(context.Background(), `UPDATE run_steps SET use = $3 WHERE run_id = $1 AND name = $2`, runID, step, use); err != nil {
		h.t.Fatal(err)
	}
}

func TestARestoreOfADistributionInAnotherAccountNeedsRestoreInEveryEnvironmentOfIt(t *testing.T) {
	h := newSiteHarness(t, harnessOptions{})
	source := h.finishedOriginRun(originARN(foreignAccount), "publish")
	ctx := context.Background()

	devOnly, _ := h.scopedPerson("dev-only", grant("restore", "dev", ""))
	_, err := h.eng.CreateRestore(ctx, devOnly, source.ID, nil, "cli", false)
	var refusal *ForeignChangeError
	if !errors.Is(err, ErrForbidden) || !errors.As(err, &refusal) {
		t.Fatalf("restore by a person with restore only in dev = %v, want a forbidden foreign-change refusal", err)
	}
	want := `this restore changes AWS account ` + foreignAccount + ` (step "restore-cf-origin-publish"), and you may not restore in prod-1, prod-2 there`
	if refusal.Message != want {
		t.Errorf("message = %q, want %q", refusal.Message, want)
	}
	both, _ := h.scopedPerson("both", grant("restore", "dev", ""), grant("restore", "prod", ""))
	run, err := h.eng.CreateRestore(ctx, both, source.ID, nil, "cli", false)
	if err != nil {
		t.Fatalf("restore with restore in every environment: %v", err)
	}
	// What the run pinned says the same afterwards (the check at start and at approval).
	changes, _, err := RunForeignChanges(ctx, h.pool, run)
	if err != nil || len(changes) != 1 || changes[0].Account != foreignAccount || !slices.Equal(changes[0].Steps, []string{"restore-cf-origin-publish"}) {
		t.Errorf("RunForeignChanges = %+v, %v", changes, err)
	}
}

func TestAnOwnAccountDistributionRestoreNeedsNoForeignPermission(t *testing.T) {
	h := newSiteHarness(t, harnessOptions{})
	source := h.finishedOriginRun(originARN(testAWSAccount), "publish")
	devOnly, _ := h.scopedPerson("dev-only", grant("restore", "dev", ""))
	run, err := h.eng.CreateRestore(context.Background(), devOnly, source.ID, nil, "cli", false)
	if err != nil {
		t.Fatalf("CreateRestore: %v", err)
	}
	if changes, _, err := RunForeignChanges(context.Background(), h.pool, run); err != nil || len(changes) != 0 {
		t.Errorf("RunForeignChanges = %+v, %v; want none", changes, err)
	}
}

// Two switches on one distribution are undone one after the other: their
// updates would otherwise race for the one version of its configuration.
func TestRestoresOfTwoSwitchesOnOneDistributionTakeTurnsAndLockItOnce(t *testing.T) {
	h := newSiteHarness(t, harnessOptions{})
	source := h.finishedOriginRun(originARN(testAWSAccount), "build-web", "publish")
	restore, err := h.eng.CreateRestore(context.Background(), h.starter, source.ID, nil, "cli", false)
	if err != nil {
		t.Fatalf("CreateRestore: %v", err)
	}
	steps := h.stepsOf(restore.ID)
	if got := stepNames(steps); !slices.Equal(got, []string{"restore-cf-origin-build-web", "restore-cf-origin-publish"}) {
		t.Fatalf("steps = %v", got)
	}
	var first, second []spec.Need
	if err := json.Unmarshal(steps[0].Needs, &first); err != nil || len(first) != 0 {
		t.Errorf("the first restore needs %s", steps[0].Needs)
	}
	if err := json.Unmarshal(steps[1].Needs, &second); err != nil || len(second) != 1 || second[0].Step != "restore-cf-origin-build-web" || second[0].Scope != "step" {
		t.Errorf("the second restore needs %s, want the first, whole step", steps[1].Needs)
	}
	if got := h.run(restore.ID).LockResources; !slices.Equal(got, []string{"cloudfront:" + testAWSAccount + ":E1"}) {
		t.Errorf("lock resources = %v", got)
	}
}

func TestAnOriginRestoreIsItselfRestorable(t *testing.T) {
	h := newSiteHarness(t, harnessOptions{})
	source := h.finishedOriginRun(originARN(testAWSAccount), "publish")
	ctx := context.Background()
	first, err := h.eng.CreateRestore(ctx, h.starter, source.ID, nil, "cli", false)
	if err != nil {
		t.Fatal(err)
	}
	h.advance(first.ID)
	m := manifest.Manifest{RunID: first.ID, Environment: testEnvironment, Label: testLabel, AWSAccount: testAWSAccount, RestoreOf: source.ID, Checks: []manifest.Check{},
		Services: []manifest.Service{{Name: "web", Group: "p", Steps: []manifest.StepPlan{{Name: "restore-cf-origin-publish", Use: "restore-cf-origin", Distribution: originARN(testAWSAccount)}}}}}
	m.ID = manifest.Identity(m)
	h.settleResolve(first.ID, "succeeded", m)
	h.advance(first.ID)
	h.endRun(first.ID, "succeeded")
	leg := h.stepLeg(first.ID, "restore-cf-origin-publish", "web")
	h.recordOpWithIntent(leg.ID, "update-origin", "done", originIntent(originARN(testAWSAccount), "/app/*", "green", "blue"))

	second, err := h.eng.CreateRestore(ctx, h.starter, first.ID, nil, "cli", false)
	if err != nil {
		t.Fatalf("restore of a restore: %v", err)
	}
	if got := stepNames(h.stepsOf(second.ID)); !slices.Equal(got, []string{"restore-cf-origin-restore-cf-origin-publish"}) {
		t.Errorf("steps = %v", got)
	}
}
