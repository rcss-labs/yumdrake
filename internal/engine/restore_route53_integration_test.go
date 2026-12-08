//go:build integration

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const testZone = "Z0123456789"

func weighted(identifier string, weight int64) manifest.Route53Record {
	return manifest.Route53Record{SetIdentifier: identifier, Weight: &weight, Values: []string{identifier + ".example.net"}}
}

// recordIntent is the intent of a change-record operation that moved the weights
// of the record app.example.com from (blue, green) = before to after.
func recordIntent(t *testing.T, account string, blueBefore, blueAfter int64) string {
	t.Helper()
	raw, err := json.Marshal(manifest.RecordChangeIntent{
		Zone: testZone, Account: account, Name: "app.example.com", Type: "A", Mode: "weighted",
		Changes: []manifest.RecordChange{
			{Before: weighted("blue", blueBefore), After: weighted("blue", blueAfter)},
			{Before: weighted("green", 100-blueBefore), After: weighted("green", 100-blueAfter)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// recordStep is one step of a finishedRecordRun: the weight of blue it found and
// the one it set.
type recordStep struct {
	name                  string
	blueBefore, blueAfter int64
}

// finishedRecordRun is a succeeded run of the service web in which the given
// steps changed the record app.example.com in the order given (the harness job
// has no route53-record steps; the use is changed after planning, which is all a
// restore reads). The steps are chained through needs in that order, whatever
// their names and positions are: the first one applied has the later position of
// the two harness steps, so neither the position nor the name tells the order.
func (h *harness) finishedRecordRun(account string, steps ...recordStep) store.Run {
	h.t.Helper()
	var plans []manifest.StepPlan
	for _, s := range steps {
		plans = append(plans, manifest.StepPlan{Name: s.name, Use: "route53-record",
			Route53: &manifest.PlannedRecord{Zone: testZone, Account: account, Name: "app.example.com", Type: "A", Mode: "weighted"}})
	}
	run := h.plannedSite(h.everything(), Selection{"p": {Services: map[string]string{"web": ""}}}, []manifest.Service{{Name: "web", Group: "p", Steps: plans}})
	h.endRun(run.ID, "succeeded")
	for i, s := range steps {
		h.setUse(run.ID, s.name, "route53-record")
		needs := []spec.Need{}
		if i > 0 {
			needs = append(needs, spec.Need{Step: steps[i-1].name, Scope: "service"})
		}
		raw, _ := json.Marshal(needs)
		if _, err := h.pool.Exec(context.Background(), `UPDATE run_steps SET needs = $3::jsonb WHERE run_id = $1 AND name = $2`, run.ID, s.name, string(raw)); err != nil {
			h.t.Fatal(err)
		}
		leg := h.stepLeg(run.ID, s.name, "web")
		h.recordOpWithIntent(leg.ID, "change-record", "done", recordIntent(h.t, account, s.blueBefore, s.blueAfter))
	}
	return h.run(run.ID)
}

func TestARecordChangedByARunIsRestorableByAStepOfItsOwnAndLocksTheRecord(t *testing.T) {
	h := newSiteHarness(t, harnessOptions{})
	source := h.finishedRecordRun(testAWSAccount, recordStep{"publish", 100, 0})
	restore, err := h.eng.CreateRestore(context.Background(), h.starter, source.ID, nil, "cli", false)
	if err != nil {
		t.Fatalf("CreateRestore: %v", err)
	}
	steps := h.stepsOf(restore.ID)
	if got := stepNames(steps); !slices.Equal(got, []string{"restore-route53-record-publish"}) || steps[0].Use != "restore-route53-record" || steps[0].GroupID != "restore" {
		t.Fatalf("steps = %+v", steps)
	}
	if got := h.run(restore.ID).LockResources; !slices.Equal(got, []string{"route53:" + testAWSAccount + ":" + testZone + ":app.example.com:A"}) {
		t.Errorf("lock resources = %v", got)
	}
}

// A change that went through and then failed its wait (the leg failed) is still
// a change a restore must undo; one that was only intended on a failed leg is not.
func TestARecordChangedByALegThatFailedAfterwardsIsRestorable(t *testing.T) {
	h := newSiteHarness(t, harnessOptions{})
	source := h.finishedRecordRun(testAWSAccount, recordStep{"publish", 100, 0})
	h.endRun(source.ID, "failed")
	leg := h.stepLeg(source.ID, "publish", "web")
	if _, err := h.pool.Exec(context.Background(), `UPDATE legs SET state = 'failed' WHERE id = $1`, leg.ID); err != nil {
		t.Fatal(err)
	}
	restore, err := h.eng.CreateRestore(context.Background(), h.starter, source.ID, nil, "cli", false)
	if err != nil {
		t.Fatalf("CreateRestore of a run whose leg failed after the change: %v", err)
	}
	if got := stepNames(h.stepsOf(restore.ID)); !slices.Equal(got, []string{"restore-route53-record-publish"}) {
		t.Errorf("steps = %v", got)
	}
}

func TestARecordChangeThatIsOnlyIntendedOnAFailedLegIsNotRestorable(t *testing.T) {
	h := newSiteHarness(t, harnessOptions{})
	source := h.finishedRecordRun(testAWSAccount, recordStep{"publish", 100, 0})
	h.endRun(source.ID, "failed")
	leg := h.stepLeg(source.ID, "publish", "web")
	for _, q := range []string{`UPDATE legs SET state = 'failed' WHERE id = $1`, `UPDATE operations SET state = 'intended' WHERE leg_id = $1`} {
		if _, err := h.pool.Exec(context.Background(), q, leg.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.eng.CreateRestore(context.Background(), h.starter, source.ID, nil, "cli", false); !errors.Is(err, ErrWrongState) {
		t.Fatalf("CreateRestore = %v, want ErrWrongState", err)
	}
}

// Two steps changed one record. The run applied "publish" first and "build-web"
// after it (needs), though "build-web" sorts first and has the earlier position.
// The restore is one step that expects what build-web left and puts back what
// publish found.
func TestTwoStepsThatChangedOneRecordAreOneRestoreStepFromTheLastAfterToTheFirstBefore(t *testing.T) {
	h := newSiteHarness(t, harnessOptions{})
	source := h.finishedRecordRun(testAWSAccount, recordStep{"publish", 100, 50}, recordStep{"build-web", 50, 0})
	ctx := context.Background()

	scopes, err := LoadRestoreScopes(ctx, h.pool, source.ID)
	if err != nil {
		t.Fatal(err)
	}
	if scopes["web"] == nil {
		t.Fatalf("scopes = %v, want one for the service web", scopes)
	}
	var applied []string
	for _, r := range scopes["web"].Records {
		applied = append(applied, r.Step)
	}
	if !slices.Equal(applied, []string{"publish", "build-web"}) {
		t.Fatalf("records in the order the run applied them = %v", applied)
	}
	restores := RecordRestores(scopes["web"].Records)
	if len(restores) != 1 || restores[0].FirstStep != "publish" || len(restores[0].Changes) != 2 {
		t.Fatalf("RecordRestores = %+v", restores)
	}
	blue := restores[0].Changes[0]
	if blue.Before.SetIdentifier != "blue" || *blue.Before.Weight != 0 || *blue.After.Weight != 100 {
		t.Errorf("blue: expects %d, puts back %d; want 0 and 100", *blue.Before.Weight, *blue.After.Weight)
	}

	restore, err := h.eng.CreateRestore(ctx, h.starter, source.ID, nil, "cli", false)
	if err != nil {
		t.Fatalf("CreateRestore: %v", err)
	}
	if got := stepNames(h.stepsOf(restore.ID)); !slices.Equal(got, []string{"restore-route53-record-publish"}) {
		t.Errorf("steps = %v", got)
	}
	if got := h.run(restore.ID).LockResources; !slices.Equal(got, []string{"route53:" + testAWSAccount + ":" + testZone + ":app.example.com:A"}) {
		t.Errorf("lock resources = %v", got)
	}
}

func TestARestoreOfAZoneInAnotherAccountNeedsRestoreInEveryEnvironmentOfItAndLocksTheRecordThere(t *testing.T) {
	h := newSiteHarness(t, harnessOptions{})
	source := h.finishedRecordRun(foreignAccount, recordStep{"publish", 100, 0})
	ctx := context.Background()

	devOnly, _ := h.scopedPerson("dev-only", grant("restore", "dev", ""))
	_, err := h.eng.CreateRestore(ctx, devOnly, source.ID, nil, "cli", false)
	var refusal *ForeignChangeError
	if !errors.Is(err, ErrForbidden) || !errors.As(err, &refusal) {
		t.Fatalf("restore by a person with restore only in dev = %v, want a forbidden foreign-change refusal", err)
	}
	want := `this restore changes AWS account ` + foreignAccount + ` (step "restore-route53-record-publish"), and you may not restore in prod-1, prod-2 there`
	if refusal.Message != want {
		t.Errorf("message = %q, want %q", refusal.Message, want)
	}
	both, _ := h.scopedPerson("both", grant("restore", "dev", ""), grant("restore", "prod", ""))
	run, err := h.eng.CreateRestore(ctx, both, source.ID, nil, "cli", false)
	if err != nil {
		t.Fatalf("restore with restore in every environment: %v", err)
	}
	if got := h.run(run.ID).LockResources; !slices.Equal(got, []string{"route53:" + foreignAccount + ":" + testZone + ":app.example.com:A"}) {
		t.Errorf("lock resources = %v", got)
	}
	// What the run pinned says the same afterwards (the check at start and at approval).
	changes, _, err := RunForeignChanges(ctx, h.pool, run)
	if err != nil || len(changes) != 1 || changes[0].Account != foreignAccount || !slices.Equal(changes[0].Steps, []string{"restore-route53-record-publish"}) {
		t.Errorf("RunForeignChanges = %+v, %v", changes, err)
	}
}

func TestAnOwnAccountRecordRestoreNeedsNoForeignPermission(t *testing.T) {
	h := newSiteHarness(t, harnessOptions{})
	source := h.finishedRecordRun(testAWSAccount, recordStep{"publish", 100, 0})
	devOnly, _ := h.scopedPerson("dev-only", grant("restore", "dev", ""))
	run, err := h.eng.CreateRestore(context.Background(), devOnly, source.ID, nil, "cli", false)
	if err != nil {
		t.Fatalf("CreateRestore: %v", err)
	}
	if changes, _, err := RunForeignChanges(context.Background(), h.pool, run); err != nil || len(changes) != 0 {
		t.Errorf("RunForeignChanges = %+v, %v; want none", changes, err)
	}
}

func TestARecordRestoreIsItselfRestorable(t *testing.T) {
	h := newSiteHarness(t, harnessOptions{})
	source := h.finishedRecordRun(testAWSAccount, recordStep{"publish", 100, 0})
	ctx := context.Background()
	first, err := h.eng.CreateRestore(ctx, h.starter, source.ID, nil, "cli", false)
	if err != nil {
		t.Fatal(err)
	}
	h.advance(first.ID)
	m := manifest.Manifest{RunID: first.ID, Environment: testEnvironment, Label: testLabel, AWSAccount: testAWSAccount, RestoreOf: source.ID, Checks: []manifest.Check{},
		Services: []manifest.Service{{Name: "web", Group: "p", Steps: []manifest.StepPlan{{Name: "restore-route53-record-publish", Use: "restore-route53-record",
			Route53: &manifest.PlannedRecord{Zone: testZone, Account: testAWSAccount, Name: "app.example.com", Type: "A", Mode: "weighted"}}}}}}
	m.ID = manifest.Identity(m)
	h.settleResolve(first.ID, "succeeded", m)
	h.advance(first.ID)
	h.endRun(first.ID, "succeeded")
	leg := h.stepLeg(first.ID, "restore-route53-record-publish", "web")
	h.recordOpWithIntent(leg.ID, "change-record", "done", recordIntent(t, testAWSAccount, 0, 100))

	second, err := h.eng.CreateRestore(ctx, h.starter, first.ID, nil, "cli", false)
	if err != nil {
		t.Fatalf("restore of a restore: %v", err)
	}
	if got := stepNames(h.stepsOf(second.ID)); !slices.Equal(got, []string{"restore-route53-record-restore-route53-record-publish"}) {
		t.Errorf("steps = %v", got)
	}
}
