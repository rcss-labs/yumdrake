//go:build integration

package api

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// addForeignJob registers a job whose step deletes in the prod account
// (444455556666) and that needs approval for prod.
func (f *runFixture) addForeignJob() int64 {
	f.t.Helper()
	ctx := context.Background()
	job := spec.Job{
		ID: "wipe-prod", Title: "wipe-prod", Labels: []string{"dev", "prod"},
		Groups:   []spec.Group{{ID: "g", Services: []string{"s1", "s2", "s3", "s4"}}},
		Steps:    []spec.Step{{Name: "deploy", Use: "ecs-deploy", Group: "g"}, {Name: "wipe", Use: "s3-action", Do: "delete", Group: "g", Target: "s3://bucket/old/", Account: "444455556666", MaxObjects: 5}},
		Approval: &spec.Approval{Labels: []string{"prod"}},
	}
	source, err := store.CreateJobSource(ctx, f.pool, store.JobSource{FolderID: f.folderID, Repo: "acme/jobs", Branch: "main", Path: "wipe.yaml"})
	if err != nil {
		f.t.Fatalf("CreateJobSource: %v", err)
	}
	if err := store.SaveJobGood(ctx, f.pool, source.ID, mustMarshal(f.t, job), "", job.ID, job.Title, "jc1", time.Now()); err != nil {
		f.t.Fatalf("SaveJobGood: %v", err)
	}
	if err := store.SaveJobProblems(ctx, f.pool, source.ID, nil, "jc1", true, time.Now()); err != nil {
		f.t.Fatalf("SaveJobProblems: %v", err)
	}
	return source.ID
}

func TestCreatingARunThatChangesAnotherAccountNeedsRunThereAndShowsItInTheRunView(t *testing.T) {
	f := newRunFixture(t)
	jobID := f.addForeignJob()
	devOnly := f.userWith("devrunner", store.Grant{Action: "run", Label: "dev"})
	path := fmt.Sprintf("/api/v1/jobs/%d/runs", jobID)

	code, body := f.post(devOnly, path, selectionBody(devEnvironment, false, "s1"))
	want := `this job changes AWS account 444455556666 (step "wipe"), and you may not run jobs in ` + prodEnvironment + ` there`
	if code != http.StatusForbidden || !strings.Contains(fmt.Sprint(body), want) {
		t.Fatalf("create by a dev-only runner = %d %v, want 403 saying %q", code, body, want)
	}

	both := f.userWith("bothrunner", store.Grant{Action: "run", Label: "dev"}, store.Grant{Action: "run", Label: "prod"})
	code, body = f.post(both, path, selectionBody(devEnvironment, false, "s1"))
	if code != http.StatusCreated {
		t.Fatalf("create by a runner of both = %d %v", code, body)
	}
	if body["approval_required"] != true {
		t.Errorf("approval_required = %v, want true because the run changes a prod account", body["approval_required"])
	}
	wantChanges := []any{map[string]any{
		"account": "444455556666", "steps": []any{"wipe"},
		"environments":          []any{map[string]any{"name": prodEnvironment, "label": "prod"}},
		"approval_environments": []any{prodEnvironment},
		"approval_reason":       "needs approval because it changes account 444455556666 (" + prodEnvironment + ")",
	}}
	if !reflect.DeepEqual(body["foreign_changes"], wantChanges) {
		t.Errorf("foreign_changes = %v, want %v", body["foreign_changes"], wantChanges)
	}
}

func TestApprovalsListSaysWhyAForeignAccountNeedsApprovalAndWhoMayApprove(t *testing.T) {
	f := newRunFixture(t)
	jobID := f.addForeignJob()
	starter := f.newUser("starter")
	id := f.newRun(jobID, devEnvironment, "s1")
	f.exec(`UPDATE runs SET state = 'waiting_approval', manifest_id = 'm1', requested_by = $2 WHERE id = $1`, id, starter.ID)
	now := time.Now()
	if _, err := store.RequestApproval(context.Background(), f.pool, store.Approval{RunID: id, ManifestID: "m1", RequestedBy: starter.ID, RequestedAt: now, ExpiresAt: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	devApprover := f.userWith("devapprover", store.Grant{Action: "approve", Label: "dev"})
	bothApprover := f.userWith("bothapprover", store.Grant{Action: "approve", Label: "dev"}, store.Grant{Action: "approve", Label: "prod"})

	item := func(token string) map[string]any {
		t.Helper()
		_, body := f.get(token, "/api/v1/approvals")
		items, _ := body["approvals"].([]any)
		if len(items) != 1 {
			t.Fatalf("approvals = %v, want the one waiting run", body)
		}
		return items[0].(map[string]any)
	}
	reasons := []any{"needs approval because it changes account 444455556666 (" + prodEnvironment + ")"}
	got := item(devApprover)
	if !reflect.DeepEqual(got["foreign_reasons"], reasons) {
		t.Errorf("foreign_reasons = %v, want %v", got["foreign_reasons"], reasons)
	}
	if got["can_approve"] != false || got["reason"] != "You do not have approve permission in "+prodEnvironment+", which this run changes." {
		t.Errorf("approver for dev only: can_approve %v reason %q", got["can_approve"], got["reason"])
	}
	if got := item(bothApprover); got["can_approve"] != true {
		t.Errorf("approver for both: can_approve = %v, want true (%v)", got["can_approve"], got["reason"])
	}

	// When the accounts the run changes cannot be worked out, nobody is shown as able to approve.
	f.exec(`UPDATE runs SET job_snapshot = '"unreadable"'::jsonb WHERE id = $1`, id)
	got = item(bothApprover)
	if got["can_approve"] != false || got["reason"] != "could not work out which AWS accounts this run changes" {
		t.Errorf("unreadable run: can_approve %v reason %q, want false and the could-not-work-out reason", got["can_approve"], got["reason"])
	}
}

// A job the waiting run starts that changes another account makes the approvals
// list ask for approval there too, and name the job that does.
func TestApprovalsListChecksTheForeignAccountOfAJobTheRunStarts(t *testing.T) {
	f := newRunFixture(t)
	starter := f.newUser("starter")
	id := f.newRun(f.jobID, devEnvironment, "s1")
	child := spec.Job{
		ID: "wipe-prod", Title: "wipe-prod", Labels: []string{"dev", "prod"},
		Groups:   []spec.Group{{ID: "g", Services: []string{"s2"}}},
		Steps:    []spec.Step{{Name: "deploy", Use: "ecs-deploy", Group: "g"}, {Name: "wipe", Use: "s3-action", Do: "delete", Group: "g", Target: "s3://bucket/old/", Account: "444455556666", MaxObjects: 5}},
		Approval: &spec.Approval{Labels: []string{"prod"}},
	}
	tree := []map[string]any{{"step": "go", "job": "wipe-prod", "folder_id": f.folderID, "job_snapshot": child,
		"selection": map[string]any{"g": map[string]any{"version": "1.0", "services": map[string]string{"s2": ""}}}}}
	f.exec(`UPDATE runs SET tree = $2, state = 'waiting_approval', manifest_id = 'm1', requested_by = $3 WHERE id = $1`, id, mustMarshal(f.t, tree), starter.ID)
	now := time.Now()
	if _, err := store.RequestApproval(context.Background(), f.pool, store.Approval{RunID: id, ManifestID: "m1", RequestedBy: starter.ID, RequestedAt: now, ExpiresAt: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	devApprover := f.userWith("devapprover", store.Grant{Action: "approve", Label: "dev"})
	bothApprover := f.userWith("bothapprover", store.Grant{Action: "approve", Label: "dev"}, store.Grant{Action: "approve", Label: "prod"})
	item := func(token string) map[string]any {
		t.Helper()
		_, body := f.get(token, "/api/v1/approvals")
		items, _ := body["approvals"].([]any)
		if len(items) != 1 {
			t.Fatalf("approvals = %v, want the one waiting run", body)
		}
		return items[0].(map[string]any)
	}
	got := item(devApprover)
	if got["can_approve"] != false || !strings.Contains(fmt.Sprint(got["reason"]), "wipe-prod") || !strings.Contains(fmt.Sprint(got["reason"]), prodEnvironment) {
		t.Errorf("an approver for dev only: can_approve %v reason %q, want a refusal naming job wipe-prod and %s", got["can_approve"], got["reason"], prodEnvironment)
	}
	if got := item(bothApprover); got["can_approve"] != true {
		t.Errorf("approver for both: can_approve = %v (%v)", got["can_approve"], got["reason"])
	}
}

func TestRunDetailSaysWhyTheStartIsRefusedForAnotherAccount(t *testing.T) {
	f := newRunFixture(t)
	jobID := f.addForeignJob()
	id := f.newRun(jobID, devEnvironment, "s1")
	f.exec(`UPDATE runs SET state = 'planned' WHERE id = $1`, id)
	devOnly := f.userWith("devrunner", store.Grant{Action: "run", Label: "dev"})
	both := f.userWith("bothrunner", store.Grant{Action: "run", Label: "dev"}, store.Grant{Action: "run", Label: "prod"})

	want := `this job changes AWS account 444455556666 (step "wipe"), and you may not run jobs in ` + prodEnvironment + ` there`
	body := f.getJSON(devOnly, runPath(id, ""), http.StatusOK)
	refusals := asMap(t, body["foreign_refusals"], "foreign_refusals")
	if refusals["start"] != want || refusals["rerun"] != "" || refusals["run_again"] != "" || refusals["restore"] != "" {
		t.Errorf("foreign_refusals for a dev-only runner = %v, want only start = %q", refusals, want)
	}
	body = f.getJSON(both, runPath(id, ""), http.StatusOK)
	if refusals := asMap(t, body["foreign_refusals"], "foreign_refusals"); refusals["start"] != "" {
		t.Errorf("foreign_refusals.start for a runner of both = %v, want empty", refusals["start"])
	}
}
