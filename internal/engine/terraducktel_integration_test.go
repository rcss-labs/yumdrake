//go:build integration

package engine

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

func terraDuckTelSteps() []spec.Step {
	return []spec.Step{
		{Name: "tf", Use: spec.UseTerraDuckTelApply, Group: "g",
			TerraDuckTel: &spec.TerraDuckTelStep{Connection: "main", Workspace: spec.TerraDuckTelWorkspace{Name: "net-prod"}}},
		{Name: "config", Use: "copy-config", Group: "g"},
		{Name: "deploy", Use: "ecs-deploy", Group: "g", Needs: []spec.Need{{Step: "config", Scope: "service"}}},
	}
}

// terraDuckTelRun starts a run of s1 whose plan holds one terraducktel-apply
// step, and gets it past revalidation with the step's leg still to run.
func terraDuckTelRun(t *testing.T, h *harness) store.Run {
	t.Helper()
	run := h.create(h.starter, false, "s1")
	h.advance(run.ID)
	m := sampleManifest(run.ID)
	m.Services[0].Steps = []manifest.StepPlan{{Name: "tf", Use: spec.UseTerraDuckTelApply,
		TerraDuckTel: &manifest.TerraDuckTelPlan{Connection: "main", WorkspaceName: "net-prod", ConnectionURL: "https://tdt.example"}}}
	m.ID = manifest.Identity(m)
	h.settleResolve(run.ID, "succeeded", m)
	h.advance(run.ID)
	h.expectState(run.ID, "planned")
	if err := h.eng.Start(context.Background(), h.starter, run.ID); err != nil {
		t.Fatalf("Start: %v", err)
	}
	h.pastRevalidation(run.ID)
	return run
}

func (h *harness) settleTerraDuckTelLeg(runID int64, result map[string]any) {
	h.t.Helper()
	leg := h.stepLeg(runID, "tf", "s1")
	raw, _ := json.Marshal(result)
	h.setLeg(leg.ID, "succeeded")
	if _, err := h.pool.Exec(context.Background(), `UPDATE legs SET result = $2 WHERE id = $1`, leg.ID, raw); err != nil {
		h.t.Fatal(err)
	}
}

func terraDuckTelAlerts(h *harness, runID int64) []queuedMessage {
	var out []queuedMessage
	for _, m := range h.notifications(runID) {
		if strings.HasPrefix(m.Kind, "terraducktel_approved_outside:") {
			out = append(out, m)
		}
	}
	return out
}

func TestApplyApprovedInTerraDuckTelQueuesOneAlertToTheJobsChannel(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: terraDuckTelSteps(), slackChannel: testSlackChannel})
	run := terraDuckTelRun(t, h)
	h.settleTerraDuckTelLeg(run.ID, map[string]any{"approved_outside": "carol", "run_url": "https://tdt.example/runs/r1"})
	h.advance(run.ID)
	h.advance(run.ID)

	alerts := terraDuckTelAlerts(h, run.ID)
	if len(alerts) != 1 {
		t.Fatalf("%d alerts queued, want 1: %+v", len(alerts), alerts)
	}
	want := "Run #" + strconv.FormatInt(run.ID, 10) + ", step tf: the TerraDuckTel run was approved in TerraDuckTel by carol, not through Yumdrake."
	if alerts[0].Channel != testSlackChannel || !strings.HasPrefix(alerts[0].Text, want) {
		t.Errorf("alert = %+v, want channel %s and text starting %q", alerts[0], testSlackChannel, want)
	}
}

func TestApplyApprovedThroughYumdrakeQueuesNoAlert(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: terraDuckTelSteps(), slackChannel: testSlackChannel})
	run := terraDuckTelRun(t, h)
	h.settleTerraDuckTelLeg(run.ID, map[string]any{"approved_by": "bob"})
	h.advance(run.ID)
	h.advance(run.ID)
	if alerts := terraDuckTelAlerts(h, run.ID); len(alerts) != 0 {
		t.Fatalf("alerts = %+v, want none", alerts)
	}
}

func TestApplyApprovedInTerraDuckTelOfAJobWithoutSlackQueuesNothing(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: terraDuckTelSteps()})
	run := terraDuckTelRun(t, h)
	h.settleTerraDuckTelLeg(run.ID, map[string]any{"approved_outside": "carol"})
	h.advance(run.ID)
	h.advance(run.ID)
	if alerts := terraDuckTelAlerts(h, run.ID); len(alerts) != 0 {
		t.Fatalf("alerts = %+v, want none", alerts)
	}
}

func TestRestoreScopeListsEachSucceededTerraDuckTelApplyAsNotUndone(t *testing.T) {
	h := newSiteHarness(t, harnessOptions{})
	source := h.finishedRecordRun(testAWSAccount, recordStep{"publish", 100, 0})
	h.setUse(source.ID, "build-web", spec.UseTerraDuckTelApply)
	leg := h.stepLeg(source.ID, "build-web", "web")
	h.setLeg(leg.ID, "succeeded")
	if _, err := h.pool.Exec(context.Background(), `UPDATE legs SET result = $2 WHERE id = $1`, leg.ID, `{"run_url":"https://tdt.example/runs/r1","not_undone":true}`); err != nil {
		t.Fatal(err)
	}

	scopes, err := LoadRestoreScopes(context.Background(), h.pool, source.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := scopes["web"].TerraDuckTel
	if len(got) != 1 || got[0].Step != "build-web" || got[0].RunURL != "https://tdt.example/runs/r1" {
		t.Fatalf("terraducktel sources = %+v", got)
	}
}

// An apply that failed or was cut off after TerraDuckTel began applying may
// have changed things, and says so with not_undone; one that never reached the
// apply says nothing and is not listed.
func TestRestoreScopeListsAnApplyThatMayHaveChangedThingsWhateverItsState(t *testing.T) {
	h := newSiteHarness(t, harnessOptions{})
	source := h.finishedRecordRun(testAWSAccount, recordStep{"publish", 100, 0})
	h.setUse(source.ID, "build-web", spec.UseTerraDuckTelApply)
	leg := h.stepLeg(source.ID, "build-web", "web")
	h.setLeg(leg.ID, "failed")
	if _, err := h.pool.Exec(context.Background(), `UPDATE legs SET result = $2 WHERE id = $1`, leg.ID, `{"run_url":"https://tdt.example/runs/r2","not_undone":true}`); err != nil {
		t.Fatal(err)
	}
	scopes, err := LoadRestoreScopes(context.Background(), h.pool, source.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := scopes["web"].TerraDuckTel; len(got) != 1 || got[0].Step != "build-web" || got[0].RunURL != "https://tdt.example/runs/r2" {
		t.Fatalf("terraducktel sources = %+v, want the failed apply that set not_undone", got)
	}

	if _, err := h.pool.Exec(context.Background(), `UPDATE legs SET result = $2 WHERE id = $1`, leg.ID, `{"run_url":"https://tdt.example/runs/r2"}`); err != nil {
		t.Fatal(err)
	}
	scopes, err = LoadRestoreScopes(context.Background(), h.pool, source.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := scopes["web"].TerraDuckTel; len(got) != 0 {
		t.Fatalf("terraducktel sources = %+v, want none for an apply that never changed anything", got)
	}
}

func TestARunThatOnlyAppliedTerraformHasNothingToRestore(t *testing.T) {
	h := newSiteHarness(t, harnessOptions{})
	source := h.finishedRecordRun(testAWSAccount, recordStep{"publish", 100, 0})
	h.setUse(source.ID, "publish", spec.UseTerraDuckTelApply)
	leg := h.stepLeg(source.ID, "publish", "web")
	h.setLeg(leg.ID, "succeeded")
	if _, err := h.pool.Exec(context.Background(), `UPDATE legs SET result = '{"not_undone":true}' WHERE id = $1`, leg.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.pool.Exec(context.Background(), `DELETE FROM operations WHERE leg_id = $1`, leg.ID); err != nil {
		t.Fatal(err)
	}
	scopes, err := LoadRestoreScopes(context.Background(), h.pool, source.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(scopes) != 0 {
		t.Fatalf("scopes = %+v, want none: Terraform cannot be restored, so it alone makes nothing restorable", scopes)
	}
}
