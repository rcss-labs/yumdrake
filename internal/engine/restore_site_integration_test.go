//go:build integration

package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/testutil/awsseed"
)

// newSiteHarness is the harness with a job that deploys api (group g), publishes
// the site web into another account (group p), publishes the site docs into
// the environment's own account (group q) and only copies S3 objects for misc
// (group r). The other account holds the environments prod-1 and prod-2.
func newSiteHarness(t *testing.T, opts harnessOptions) *harness {
	t.Helper()
	h := newHarness(t, opts)
	ctx := context.Background()
	inv := spec.Inventory{
		Environments: []spec.Environment{
			{Name: testEnvironment, Label: testLabel, AWSAccount: testAWSAccount},
			{Name: "prod-1", Label: "prod", AWSAccount: foreignAccount},
			{Name: "prod-2", Label: "prod", AWSAccount: foreignAccount},
		},
		Services: map[string]spec.Service{},
	}
	for _, name := range []string{"api", "web", "docs", "misc"} {
		envs := map[string]spec.ServiceEnv{}
		for _, env := range inv.Environments {
			entry := spec.ServiceEnv{Vars: map[string]string{"bucket": name + "-bucket"}}
			if name == "api" {
				entry.ECSService = fmt.Sprintf("arn:aws:ecs:eu-west-1:%s:service/cluster/api-%s", env.AWSAccount, env.Name)
				entry.Tomls = []spec.Toml{{Name: "app", Destination: "s3://cfg/" + env.Name + "/api.toml"}}
			}
			envs[env.Name] = entry
		}
		inv.Services[name] = spec.Service{Name: name, Versions: testVersions, Environments: envs}
	}
	job := spec.Job{
		ID: testJobID, Title: "Release", Labels: []string{testLabel, "prod"},
		Groups: []spec.Group{{ID: "g", Services: []string{"api"}}, {ID: "p", Services: []string{"web"}}, {ID: "q", Services: []string{"docs"}}, {ID: "r", Services: []string{"misc"}}},
		Steps: []spec.Step{
			{Name: "config", Use: "copy-config", Group: "g"},
			{Name: "deploy", Use: "ecs-deploy", Group: "g", Needs: []spec.Need{{Step: "config", Scope: "service"}}},
			{Name: "build-web", Use: "run-code", Group: "p", Keep: []string{"dist"}},
			{Name: "publish", Use: "s3-publish", Group: "p", From: "dist", To: "s3://{bucket}/live/", ToAccount: foreignAccount, Needs: []spec.Need{{Step: "build-web", Scope: "service"}}},
			{Name: "build-docs", Use: "run-code", Group: "q", Keep: []string{"dist"}},
			{Name: "publish-own", Use: "s3-publish", Group: "q", From: "dist", To: "s3://{bucket}/live/", Needs: []spec.Need{{Step: "build-docs", Scope: "service"}}},
			{Name: "copy", Use: "s3-action", Do: "delete", Group: "r", Target: "s3://{bucket}/old/", MaxObjects: 5},
		},
	}
	if len(opts.approvalFor) > 0 {
		job.Approval = &spec.Approval{Labels: opts.approvalFor}
	}
	h.job = job
	if err := store.SaveJobGood(ctx, h.pool, h.sourceID, mustJSON(t, job), "", job.ID, job.Title, "jobcommit2", h.clock.Now()); err != nil {
		t.Fatalf("SaveJobGood: %v", err)
	}
	snapshot, err := store.ActivateSnapshot(ctx, h.pool, "invcommit2", mustJSON(t, inv), nil, h.clock.Now())
	if err != nil {
		t.Fatalf("ActivateSnapshot: %v", err)
	}
	h.snapshot = snapshot
	awsseed.Connect(t, h.pool, foreignAccount)
	return h
}

// siteDone says which operation a step of a service recorded as done.
type siteDone struct{ service, step, op string }

// archiveRecord is what a publish leg left: its result with the saved copy.
func archiveRecord(run int64, service, step string) string {
	return fmt.Sprintf(`{"bucket":"%s-bucket","prefix":"live/","archive":{"key":"manifests/%d/%s/previous/publish/%s.tgz","sha256":"%s","plan_key":"manifests/%d/%s/publish/%s.plan.json","plan_sha256":"%s"}}`,
		service, run, service, step, strings.Repeat("a", 64), run, service, step, strings.Repeat("b", 64))
}

// finishedSiteRun creates a run, plans it with the services' manifest, ends it
// succeeded and records the operations as done; a publish leg also gets its result.
func (h *harness) finishedSiteRun(p auth.Principal, sel Selection, services []manifest.Service, done []siteDone) store.Run {
	h.t.Helper()
	run := h.plannedSite(p, sel, services)
	h.endRun(run.ID, "succeeded")
	for _, d := range done {
		leg := h.stepLeg(run.ID, d.step, d.service)
		h.recordOp(leg.ID, d.op, "done")
		if d.op == "publish-objects" {
			if _, err := h.pool.Exec(context.Background(), `UPDATE legs SET result = $2::jsonb WHERE id = $1`, leg.ID, archiveRecord(run.ID, d.service, d.step)); err != nil {
				h.t.Fatalf("leg result: %v", err)
			}
		}
	}
	return h.run(run.ID)
}

func (h *harness) plannedSite(p auth.Principal, sel Selection, services []manifest.Service) store.Run {
	h.t.Helper()
	run, err := h.createIn(p, sel)
	if err != nil {
		h.t.Fatalf("Create: %v", err)
	}
	h.advance(run.ID)
	m := manifest.Manifest{
		RunID: run.ID, Environment: testEnvironment, Label: testLabel, AWSAccount: testAWSAccount,
		InventoryCommit: "inv-commit", JobCommit: "job-commit", Services: services, Checks: []manifest.Check{},
	}
	m.ID = manifest.Identity(m)
	h.settleResolve(run.ID, "succeeded", m)
	h.advance(run.ID)
	return h.expectState(run.ID, "planned")
}

func webSite() manifest.Service {
	return manifest.Service{Name: "web", Group: "p", Steps: []manifest.StepPlan{
		{Name: "publish", Use: "s3-publish", From: "dist", To: "s3://web-bucket/live/", ToAccount: foreignAccount},
	}}
}

func docsSite() manifest.Service {
	return manifest.Service{Name: "docs", Group: "q", Steps: []manifest.StepPlan{
		{Name: "publish-own", Use: "s3-publish", From: "dist", To: "s3://docs-bucket/live/", ToAccount: testAWSAccount},
	}}
}

func apiService() manifest.Service {
	s := restoreService("api")
	s.Group = "g"
	return s
}

// everything is a person who may do anything anywhere.
func (h *harness) everything() auth.Principal {
	p, _ := h.scopedPerson("everything", grant("run", "", ""), grant("restore", "", ""), grant("approve", "", ""))
	return p
}

func stepNames(steps []store.RunStep) []string {
	names := make([]string, len(steps))
	for i, s := range steps {
		names[i] = s.Name
	}
	return names
}

func TestARunThatOnlyPublishedAnOwnAccountSiteIsRestorable(t *testing.T) {
	h := newSiteHarness(t, harnessOptions{})
	source := h.finishedSiteRun(h.starter, Selection{"q": {Services: map[string]string{"docs": ""}}}, []manifest.Service{docsSite()},
		[]siteDone{{"docs", "publish-own", "publish-objects"}, {"docs", "publish-own", "prune-objects"}})

	restore, err := h.eng.CreateRestore(context.Background(), h.starter, source.ID, nil, "cli", false)
	if err != nil {
		t.Fatalf("CreateRestore: %v", err)
	}
	steps := h.stepsOf(restore.ID)
	if got := stepNames(steps); !slices.Equal(got, []string{"restore-publish-publish-own"}) || steps[0].Use != "restore-publish" || steps[0].GroupID != "restore" {
		t.Fatalf("steps = %+v", steps)
	}
	var legsOfDocs int
	for _, l := range h.legs(restore.ID) {
		if l.Kind == "step" && l.Service == "docs" && l.Version == "" {
			legsOfDocs++
		}
	}
	if legsOfDocs != 1 {
		t.Errorf("legs = %+v, want one version-less step leg for docs", h.legs(restore.ID))
	}
	// The run locks the destination prefix, as the publish did.
	if got := h.run(restore.ID).LockResources; !slices.Equal(got, []string{"s3://docs-bucket/live/"}) {
		t.Errorf("lock resources = %v", got)
	}
}

func TestAMixedRunIsRestoredServiceByServiceByWhatItDid(t *testing.T) {
	h := newSiteHarness(t, harnessOptions{})
	all := h.everything()
	source := h.finishedSiteRun(all, Selection{
		"g": {Version: "1.0", Services: map[string]string{"api": ""}},
		"p": {Services: map[string]string{"web": ""}},
	}, []manifest.Service{apiService(), webSite()}, []siteDone{{"api", "deploy", "update-service"}, {"web", "publish", "publish-objects"}})

	restore, err := h.eng.CreateRestore(context.Background(), all, source.ID, nil, "web", false)
	if err != nil {
		t.Fatalf("CreateRestore: %v", err)
	}
	steps := h.stepsOf(restore.ID)
	if got := stepNames(steps); !slices.Equal(got, []string{"restore-config", "restore-deploy", "restore-publish-publish"}) {
		t.Fatalf("steps = %v", got)
	}
	legsOf := map[string][]string{}
	for _, l := range h.legs(restore.ID) {
		if l.Kind != "step" {
			continue
		}
		for _, s := range steps {
			if s.ID == *l.StepID {
				legsOf[s.Name] = append(legsOf[s.Name], l.Service+"@"+l.Version)
			}
		}
	}
	if !slices.Equal(legsOf["restore-config"], []string{"api@0.9"}) || !slices.Equal(legsOf["restore-deploy"], []string{"api@0.9"}) || !slices.Equal(legsOf["restore-publish-publish"], []string{"web@"}) {
		t.Errorf("legs per step = %v", legsOf)
	}
	locks := h.run(restore.ID).LockResources
	if !slices.Contains(locks, "s3://web-bucket/live/") || !slices.Contains(locks, "s3://cfg/staging/api.toml") {
		t.Errorf("lock resources = %v", locks)
	}
}

func TestARunThatChangedNothingItCanPutBackIsNotRestorable(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, h *harness) store.Run
	}{
		{"only did other things", func(t *testing.T, h *harness) store.Run {
			return h.finishedSiteRun(h.starter, Selection{"r": {Services: map[string]string{"misc": ""}}}, []manifest.Service{{Name: "misc", Group: "r"}},
				[]siteDone{{"misc", "copy", "delete-objects"}})
		}},
		{"switched no origin", func(t *testing.T, h *harness) store.Run {
			return h.finishedOriginRun(originARN(testAWSAccount))
		}},
		{"deployed a function without an alias", func(t *testing.T, h *harness) store.Run {
			return h.finishedLambdaRun("update-code")
		}},
		{"record change only intended on a failed leg", func(t *testing.T, h *harness) store.Run {
			source := h.finishedRecordRun(testAWSAccount, recordStep{"publish", 100, 0})
			h.endRun(source.ID, "failed")
			leg := h.stepLeg(source.ID, "publish", "web")
			for _, q := range []string{`UPDATE legs SET state = 'failed' WHERE id = $1`, `UPDATE operations SET state = 'intended' WHERE leg_id = $1`} {
				if _, err := h.pool.Exec(context.Background(), q, leg.ID); err != nil {
					t.Fatal(err)
				}
			}
			return source
		}},
		{"publish that saved no archive", func(t *testing.T, h *harness) store.Run {
			return h.stoppedPublish("failed", false)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newSiteHarness(t, harnessOptions{})
			source := tc.setup(t, h)
			if _, err := h.eng.CreateRestore(context.Background(), h.starter, source.ID, nil, "cli", false); !errors.Is(err, ErrWrongState) {
				t.Fatalf("CreateRestore of a run that changed nothing it can put back = %v, want ErrWrongState", err)
			}
		})
	}
}

func TestARestoreOfASiteInAnotherAccountNeedsRestoreInEveryEnvironmentOfIt(t *testing.T) {
	h := newSiteHarness(t, harnessOptions{})
	all := h.everything()
	source := h.finishedSiteRun(all, Selection{"p": {Services: map[string]string{"web": ""}}}, []manifest.Service{webSite()},
		[]siteDone{{"web", "publish", "publish-objects"}})
	ctx := context.Background()

	devOnly, _ := h.scopedPerson("dev-only", grant("restore", "dev", ""))
	_, err := h.eng.CreateRestore(ctx, devOnly, source.ID, nil, "cli", false)
	var refusal *ForeignChangeError
	if !errors.Is(err, ErrForbidden) || !errors.As(err, &refusal) {
		t.Fatalf("restore by a person with restore only in dev = %v, want a forbidden foreign-change refusal", err)
	}
	want := `this restore changes AWS account ` + foreignAccount + ` (step "restore-publish-publish"), and you may not restore in prod-1, prod-2 there`
	if refusal.Message != want {
		t.Errorf("message = %q, want %q", refusal.Message, want)
	}

	one, _ := h.scopedPerson("one", grant("restore", "dev", ""), grant("restore", "", "prod-1"))
	if _, err := h.eng.CreateRestore(ctx, one, source.ID, nil, "cli", false); !errors.Is(err, ErrForbidden) {
		t.Errorf("restore with restore in only one of the two environments = %v, want ErrForbidden", err)
	}
	// run is not restore: the same rule, with the restore permission.
	runOnly, _ := h.scopedPerson("run-only", grant("restore", "dev", ""), grant("run", "prod", ""))
	if _, err := h.eng.CreateRestore(ctx, runOnly, source.ID, nil, "cli", false); !errors.Is(err, ErrForbidden) {
		t.Errorf("restore with only run in the foreign account = %v, want ErrForbidden", err)
	}
	both, _ := h.scopedPerson("both", grant("restore", "dev", ""), grant("restore", "prod", ""))
	if _, err := h.eng.CreateRestore(ctx, both, source.ID, nil, "cli", false); err != nil {
		t.Errorf("restore with restore in every environment: %v", err)
	}
}

func TestAnOwnAccountSiteRestoreNeedsNoForeignPermission(t *testing.T) {
	h := newSiteHarness(t, harnessOptions{})
	source := h.finishedSiteRun(h.starter, Selection{"q": {Services: map[string]string{"docs": ""}}}, []manifest.Service{docsSite()},
		[]siteDone{{"docs", "publish-own", "publish-objects"}})
	devOnly, _ := h.scopedPerson("dev-only", grant("restore", "dev", ""))
	run, err := h.eng.CreateRestore(context.Background(), devOnly, source.ID, nil, "cli", false)
	if err != nil {
		t.Fatalf("CreateRestore: %v", err)
	}
	changes, _, err := RunForeignChanges(context.Background(), h.pool, run)
	if err != nil || len(changes) != 0 {
		t.Errorf("RunForeignChanges = %+v, %v; want none", changes, err)
	}
}

func TestARestoreOfASiteInAnotherAccountFollowsApprovalAndFreezes(t *testing.T) {
	h := newSiteHarness(t, harnessOptions{approvalFor: []string{"prod"}})
	all := h.everything()
	source := h.finishedSiteRun(all, Selection{"p": {Services: map[string]string{"web": ""}}}, []manifest.Service{webSite()},
		[]siteDone{{"web", "publish", "publish-objects"}})
	ctx := context.Background()
	both, _ := h.scopedPerson("both", grant("restore", "dev", ""), grant("restore", "prod", ""))
	run, err := h.eng.CreateRestore(ctx, both, source.ID, nil, "cli", false)
	if err != nil {
		t.Fatal(err)
	}
	if !run.ApprovalRequired == false && run.ApprovalRequired {
		t.Log("approval is also required by the run's own label")
	}
	changes, job, err := RunForeignChanges(ctx, h.pool, run)
	if err != nil || len(changes) != 1 || changes[0].Account != foreignAccount || len(changes[0].Environments) != 2 {
		t.Fatalf("RunForeignChanges = %+v, %v", changes, err)
	}
	if len(ForeignApprovalEnvironments(job, changes)) == 0 {
		t.Error("the prod account's environments need approval for this job")
	}

	// Plan it by hand (the resolve of a restore is the runner's), then start it.
	h.advance(run.ID)
	m := manifest.Manifest{RunID: run.ID, Environment: testEnvironment, Label: testLabel, AWSAccount: testAWSAccount, RestoreOf: source.ID, Checks: []manifest.Check{},
		Services: []manifest.Service{{Name: "web", Group: "p", Steps: []manifest.StepPlan{{Name: "restore-publish-publish", Use: "restore-publish", To: "s3://web-bucket/live/", ToAccount: foreignAccount}}}}}
	m.ID = manifest.Identity(m)
	h.settleResolve(run.ID, "succeeded", m)
	h.advance(run.ID)
	h.expectState(run.ID, "planned")
	stale := both
	stale.Grants = []store.Grant{grant("restore", "dev", "")} // lost restore in prod after creating the run
	if err := h.eng.Start(ctx, stale, run.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("Start after losing restore in prod = %v, want ErrForbidden", err)
	}
	if err := h.eng.Start(ctx, both, run.ID); err != nil {
		t.Fatal(err)
	}
	waiting := h.expectState(run.ID, "waiting_approval")
	devApprover, _ := h.scopedPerson("dev-approver", grant("approve", "dev", ""))
	if err := h.eng.Approve(ctx, devApprover, run.ID, waiting.ManifestID, ""); !errors.Is(err, ErrForbidden) {
		t.Errorf("Approve with approve only for the run's own label = %v, want ErrForbidden", err)
	}
	full, _ := h.scopedPerson("full-approver", grant("approve", "dev", ""), grant("approve", "prod", ""))
	if err := h.eng.Approve(ctx, full, run.ID, waiting.ManifestID, ""); err != nil {
		t.Fatalf("Approve with both: %v", err)
	}
	h.expectState(run.ID, "queued")

	// A freeze on an environment of the account holds a restore run too.
	frozen := h.freeze("prod-2", nil, "prod change freeze", 2*time.Hour)
	h.advance(run.ID)
	got := h.expectState(run.ID, "queued")
	want := "frozen: prod change freeze, until " + frozen.ExpiresAt.UTC().Format("2006-01-02 15:04 UTC") + " (environment prod-2, account " + foreignAccount + ")"
	if got.WaitReason != want {
		t.Errorf("wait reason %q, want %q", got.WaitReason, want)
	}
}

func TestASiteRestoreIsItselfRestorable(t *testing.T) {
	h := newSiteHarness(t, harnessOptions{})
	all := h.everything()
	source := h.finishedSiteRun(all, Selection{"p": {Services: map[string]string{"web": ""}}}, []manifest.Service{webSite()},
		[]siteDone{{"web", "publish", "publish-objects"}})
	ctx := context.Background()
	first, err := h.eng.CreateRestore(ctx, all, source.ID, nil, "cli", false)
	if err != nil {
		t.Fatal(err)
	}
	h.advance(first.ID)
	m := manifest.Manifest{RunID: first.ID, Environment: testEnvironment, Label: testLabel, AWSAccount: testAWSAccount, RestoreOf: source.ID, Checks: []manifest.Check{},
		Services: []manifest.Service{{Name: "web", Group: "p", Steps: []manifest.StepPlan{{Name: "restore-publish-publish", Use: "restore-publish", To: "s3://web-bucket/live/", ToAccount: foreignAccount}}}}}
	m.ID = manifest.Identity(m)
	h.settleResolve(first.ID, "succeeded", m)
	h.advance(first.ID)
	h.endRun(first.ID, "succeeded")
	leg := h.stepLeg(first.ID, "restore-publish-publish", "web")
	h.recordOp(leg.ID, "publish-objects", "done")
	if _, err := h.pool.Exec(ctx, `UPDATE legs SET result = $2::jsonb WHERE id = $1`, leg.ID, archiveRecord(first.ID, "web", "restore-publish-publish")); err != nil {
		t.Fatal(err)
	}

	second, err := h.eng.CreateRestore(ctx, all, first.ID, nil, "cli", false)
	if err != nil {
		t.Fatalf("restore of a restore: %v", err)
	}
	if got := stepNames(h.stepsOf(second.ID)); !slices.Equal(got, []string{"restore-publish-restore-publish-publish"}) {
		t.Errorf("steps = %v", got)
	}
	// A restore is not re-run: the existing rule stands.
	if _, _, _, err := h.eng.RerunSelection(ctx, all, first.ID); !errors.Is(err, ErrWrongState) {
		t.Errorf("RerunSelection of a restore = %v, want ErrWrongState", err)
	}
}

func TestARestoreWithoutASiteHasNoForeignAccounts(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	source := h.finishedRun("succeeded", []manifest.Service{restoreService("s1")}, map[string]string{"s1": "update-service"})
	restore, err := h.eng.CreateRestore(context.Background(), h.starter, source.ID, nil, "cli", false)
	if err != nil {
		t.Fatal(err)
	}
	changes, _, err := RunForeignChanges(context.Background(), h.pool, restore)
	if err != nil || len(changes) != 0 {
		t.Errorf("RunForeignChanges of a restore = %+v, %v; want none", changes, err)
	}
}

// stoppedPublish ends a run whose publish stopped part-way: the publish-objects
// operation stays intended and the archive is only in the leg's checkpoint.
func (h *harness) stoppedPublish(runState string, withArchive bool) store.Run {
	h.t.Helper()
	run := h.plannedSite(h.starter, Selection{"q": {Services: map[string]string{"docs": ""}}}, []manifest.Service{docsSite()})
	h.endRun(run.ID, runState)
	leg := h.stepLeg(run.ID, "publish-own", "docs")
	h.recordOp(leg.ID, "publish-objects", "intended")
	resume := `{"archive":{"key":"","sha256":"","bytes":0,"objects":0,"added":0,"plan_key":"","plan_sha256":""},"started":"2026-01-01T00:00:00Z"}`
	if withArchive {
		resume = strings.Replace(archiveRecord(run.ID, "docs", "publish-own"), `{"bucket":"docs-bucket","prefix":"live/",`, `{`, 1)
	}
	if _, err := h.pool.Exec(context.Background(), `UPDATE legs SET state = 'unknown', resume = $2::jsonb WHERE id = $1`, leg.ID, resume); err != nil {
		h.t.Fatalf("leg resume: %v", err)
	}
	return h.run(run.ID)
}

func TestAPublishThatStoppedPartWayIsRestorableOnceTheRunIsFinal(t *testing.T) {
	h := newSiteHarness(t, harnessOptions{})
	source := h.stoppedPublish("failed", true)

	scopes, err := LoadRestoreScopes(context.Background(), h.pool, source.ID)
	if err != nil || scopes["docs"] == nil || len(scopes["docs"].Publishes) != 1 || scopes["docs"].Publishes[0].ArchiveKey == "" {
		t.Fatalf("LoadRestoreScopes = %+v (%v), want the docs site with the checkpoint's archive", scopes, err)
	}
	restore, err := h.eng.CreateRestore(context.Background(), h.starter, source.ID, nil, "cli", false)
	if err != nil {
		t.Fatalf("CreateRestore: %v", err)
	}
	if got := stepNames(h.stepsOf(restore.ID)); !slices.Equal(got, []string{"restore-publish-publish-own"}) {
		t.Errorf("steps = %v", got)
	}
}

func TestARunWaitingForReconciliationIsNotRestorableUntilAPersonSettlesIt(t *testing.T) {
	h := newSiteHarness(t, harnessOptions{})
	source := h.stoppedPublish("needs_reconciliation", true)
	if _, err := h.eng.CreateRestore(context.Background(), h.starter, source.ID, nil, "cli", false); !errors.Is(err, ErrWrongState) {
		t.Fatalf("CreateRestore while needs_reconciliation = %v, want ErrWrongState", err)
	}
	h.endRun(source.ID, "failed") // what reconciling the leg as failed leaves behind
	if _, err := h.eng.CreateRestore(context.Background(), h.starter, source.ID, nil, "cli", false); err != nil {
		t.Fatalf("CreateRestore after the run was settled: %v", err)
	}
}
