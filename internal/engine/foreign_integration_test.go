//go:build integration

package engine

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/testutil/awsseed"
)

const foreignAccount = "222233334444"

// foreignHarness is the harness with a second account holding the environments
// prod-1 and prod-2 (label prod). The job may run in dev and prod; group g's
// service s1..s4 have a step that deletes in the prod account, group h's
// services s5..s8 only deploy.
func newForeignHarness(t *testing.T, opts harnessOptions) *harness {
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
	var g, hh, k []string
	for _, name := range []string{"s1", "s2", "s3", "s4", "s5", "s6", "s7", "s8"} {
		switch {
		case name <= "s4":
			g = append(g, name)
		case name <= "s6":
			hh = append(hh, name)
		default:
			k = append(k, name)
		}
		envs := map[string]spec.ServiceEnv{}
		for _, env := range inv.Environments {
			target := env.AWSAccount // the account a "k" step changes: the environment's own, except s8 in staging
			if name == "s8" && env.Name == testEnvironment {
				target = foreignAccount
			}
			envs[env.Name] = spec.ServiceEnv{
				ECSService: "arn:aws:ecs:eu-west-1:" + env.AWSAccount + ":service/cluster/" + name + "-" + env.Name,
				Vars:       map[string]string{"bucket": name + "-" + env.Name, "target": target},
			}
		}
		inv.Services[name] = spec.Service{Name: name, Versions: testVersions, Environments: envs}
	}
	job := spec.Job{
		ID: testJobID, Title: "Release", Labels: []string{testLabel, "prod"},
		Groups: []spec.Group{{ID: "g", Services: g}, {ID: "h", Services: hh}, {ID: "k", Services: k}},
		Steps: []spec.Step{
			{Name: "deploy", Use: "ecs-deploy", Group: "g"},
			{Name: "wipe", Use: "s3-action", Do: "delete", Group: "g", Target: "s3://{bucket}/old/", Account: foreignAccount, MaxObjects: 5},
			{Name: "deploy-h", Use: "ecs-deploy", Group: "h"},
			{Name: "deploy-k", Use: "ecs-deploy", Group: "k"},
			{Name: "wipe-k", Use: "s3-action", Do: "delete", Group: "k", Target: "s3://{bucket}/k/", Account: "{target}", MaxObjects: 5},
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

// scopedPerson is a person whose grants are exactly the given ones, stored for
// the engine's re-checks as well as held in memory.
func (h *harness) scopedPerson(name string, grants ...store.Grant) (auth.Principal, []int64) {
	h.t.Helper()
	ctx := context.Background()
	user, err := store.CreateLocalUser(ctx, h.pool, name+"@example.com", name, "local", "")
	if err != nil {
		h.t.Fatalf("CreateLocalUser %s: %v", name, err)
	}
	group, err := store.CreateGroup(ctx, h.pool, name+"-group", false)
	if err != nil {
		h.t.Fatalf("CreateGroup %s: %v", name, err)
	}
	if err := store.SetManualMembership(ctx, h.pool, user.ID, group.ID, true); err != nil {
		h.t.Fatalf("SetManualMembership %s: %v", name, err)
	}
	p := auth.Principal{UserID: user.ID, Email: user.Email, Name: name}
	var ids []int64
	for _, g := range grants {
		g.GroupID = group.ID
		created, err := store.CreateGrant(ctx, h.pool, g)
		if err != nil {
			h.t.Fatalf("CreateGrant %s: %v", name, err)
		}
		p.Grants = append(p.Grants, created)
		ids = append(ids, created.ID)
	}
	return p, ids
}

func grant(action, label, environment string) store.Grant {
	return store.Grant{Action: action, Label: label, Environment: environment}
}

func selectionOf(group string, services ...string) Selection {
	chosen := map[string]string{}
	for _, name := range services {
		chosen[name] = ""
	}
	return Selection{group: {Version: "1.0", Services: chosen}}
}

func (h *harness) createIn(p auth.Principal, sel Selection) (store.Run, error) {
	return h.eng.Create(context.Background(), p, h.sourceID, testEnvironment, sel, "web", false)
}

// plannedFor creates a run and lets it resolve, leaving it planned.
func (h *harness) plannedFor(p auth.Principal, sel Selection) store.Run {
	h.t.Helper()
	run, err := h.createIn(p, sel)
	if err != nil {
		h.t.Fatalf("Create: %v", err)
	}
	h.advance(run.ID)
	h.resolved(run.ID)
	h.advance(run.ID)
	return h.expectState(run.ID, "planned")
}

func TestCreateNeedsRunInEveryEnvironmentOfAChangedAccount(t *testing.T) {
	cases := []struct {
		name        string
		grants      []store.Grant
		wantMessage string // exact text, when set
		wantSuffix  string // message ending, when set
	}{
		{
			name:        "run only in dev is refused",
			grants:      []store.Grant{grant("run", "dev", "")},
			wantMessage: `this job changes AWS account ` + foreignAccount + ` (step "wipe"), and you may not run jobs in prod-1, prod-2 there`,
		},
		{
			name:       "run in only one of two environments of the account is refused",
			grants:     []store.Grant{grant("run", "dev", ""), grant("run", "", "prod-1")},
			wantSuffix: "you may not run jobs in prod-2 there",
		},
		{
			name:   "run in every environment of the account is allowed",
			grants: []store.Grant{grant("run", "dev", ""), grant("run", "prod", "")},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newForeignHarness(t, harnessOptions{})
			person, _ := h.scopedPerson("creator", tc.grants...)
			_, err := h.createIn(person, selectionOf("g", "s1"))
			if tc.wantMessage == "" && tc.wantSuffix == "" {
				if err != nil {
					t.Errorf("Create by a person with run in every environment of the account: %v", err)
				}
				return
			}
			var refusal *ForeignChangeError
			if !errors.Is(err, ErrForbidden) || !errors.As(err, &refusal) {
				t.Fatalf("Create = %v, want a forbidden foreign-change refusal", err)
			}
			if tc.wantMessage != "" && refusal.Message != tc.wantMessage {
				t.Errorf("message = %q, want %q", refusal.Message, tc.wantMessage)
			}
			if tc.wantSuffix != "" && !strings.HasSuffix(refusal.Message, tc.wantSuffix) {
				t.Errorf("message = %q, want it to end with %q", refusal.Message, tc.wantSuffix)
			}
		})
	}
}

func TestOnlySelectedServicesCountForTheForeignAccount(t *testing.T) {
	cases := []struct {
		name        string
		approvalFor []string
		selection   Selection
		wantErr     bool
	}{
		{"a run of group h is not blocked by the account only group g's step changes", []string{"prod"}, selectionOf("h", "s5"), false},
		// s7's step changes the environment's own account; only s8's changes the prod account.
		{"selecting only s7 of group k", nil, selectionOf("k", "s7"), false},
		{"selecting s8 too", nil, selectionOf("k", "s7", "s8"), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newForeignHarness(t, harnessOptions{approvalFor: tc.approvalFor})
			devOnly, _ := h.scopedPerson("dev-only", grant("run", "dev", ""))
			run, err := h.createIn(devOnly, tc.selection)
			if tc.wantErr {
				if !errors.Is(err, ErrForbidden) {
					t.Errorf("Create = %v, want ErrForbidden", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Create must not be blocked by a step the selection leaves out: %v", err)
			}
			if run.ApprovalRequired {
				t.Error("a run that changes no foreign account must not need approval because of one")
			}
		})
	}
}

func TestStartRechecksThePermissionToChangeTheAccount(t *testing.T) {
	h := newForeignHarness(t, harnessOptions{})
	both, _ := h.scopedPerson("both", grant("run", "dev", ""), grant("run", "prod", ""))
	run := h.plannedFor(both, selectionOf("g", "s1"))

	stale := both
	stale.Grants = []store.Grant{grant("run", "dev", "")} // the person lost prod after creating the run
	err := h.eng.Start(context.Background(), stale, run.ID)
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("Start after losing run in prod = %v, want ErrForbidden", err)
	}
	h.expectState(run.ID, "planned")
}

func TestQueuedRunFailsWhenThePermissionToChangeTheAccountIsRemoved(t *testing.T) {
	h := newForeignHarness(t, harnessOptions{})
	both, ids := h.scopedPerson("both", grant("run", "dev", ""), grant("run", "prod", ""))
	h.freeze(testEnvironment, nil, "hold the run in the queue", time.Hour)
	run := h.plannedFor(both, selectionOf("g", "s1"))
	if err := h.eng.Start(context.Background(), both, run.ID); err != nil {
		t.Fatal(err)
	}
	h.expectState(run.ID, "queued")
	if err := store.DeleteGrant(context.Background(), h.pool, ids[1]); err != nil { // the prod grant
		t.Fatal(err)
	}
	h.advance(run.ID)
	failed := h.expectState(run.ID, "failed")
	if !strings.Contains(failed.EndReason, "no longer has permission") || !strings.Contains(failed.EndReason, "prod-1, prod-2") {
		t.Errorf("end reason = %q, want the lost permission naming prod-1, prod-2", failed.EndReason)
	}
	if locks := h.locks(run.ID); len(locks) != 0 {
		t.Errorf("a refused run holds locks %v", locks)
	}
}

func TestApprovalFollowsTheChangedAccount(t *testing.T) {
	h := newForeignHarness(t, harnessOptions{approvalFor: []string{"prod"}})
	both, _ := h.scopedPerson("both", grant("run", "dev", ""), grant("run", "prod", ""))
	run := h.plannedFor(both, selectionOf("g", "s1"))
	if !run.ApprovalRequired {
		t.Fatal("the run changes a prod account, so it needs approval although its own label (dev) needs none")
	}
	if err := h.eng.Start(context.Background(), both, run.ID); err != nil {
		t.Fatal(err)
	}
	run = h.expectState(run.ID, "waiting_approval")

	ctx := context.Background()
	devApprover, _ := h.scopedPerson("dev-approver", grant("approve", "dev", ""))
	if err := h.eng.Approve(ctx, devApprover, run.ID, run.ManifestID, ""); !errors.Is(err, ErrForbidden) {
		t.Errorf("Approve with approve only for the run's own label = %v, want ErrForbidden", err)
	}
	prodApprover, _ := h.scopedPerson("prod-approver", grant("approve", "prod", ""))
	if err := h.eng.Approve(ctx, prodApprover, run.ID, run.ManifestID, ""); !errors.Is(err, ErrForbidden) {
		t.Errorf("Approve with approve only for the foreign account = %v, want ErrForbidden (the run's own target needs it too)", err)
	}
	oneProd, _ := h.scopedPerson("one-prod-approver", grant("approve", "dev", ""), grant("approve", "", "prod-1"))
	if err := h.eng.Approve(ctx, oneProd, run.ID, run.ManifestID, ""); !errors.Is(err, ErrForbidden) {
		t.Errorf("Approve for only one of two environments of the account = %v, want ErrForbidden", err)
	}
	h.expectState(run.ID, "waiting_approval")

	full, _ := h.scopedPerson("full-approver", grant("approve", "dev", ""), grant("approve", "prod", ""))
	if err := h.eng.Approve(ctx, full, run.ID, run.ManifestID, ""); err != nil {
		t.Fatalf("Approve with both: %v", err)
	}
	h.expectState(run.ID, "queued")
}

func TestAnApproverWhoStartedTheRunStillCannotApproveIt(t *testing.T) {
	h := newForeignHarness(t, harnessOptions{approvalFor: []string{"prod"}})
	all, _ := h.scopedPerson("everything", grant("run", "", ""), grant("approve", "", ""))
	run := h.plannedFor(all, selectionOf("g", "s1"))
	if err := h.eng.Start(context.Background(), all, run.ID); err != nil {
		t.Fatal(err)
	}
	if err := h.eng.Approve(context.Background(), all, run.ID, h.run(run.ID).ManifestID, ""); !errors.Is(err, ErrForbidden) {
		t.Errorf("approving one's own run = %v, want ErrForbidden", err)
	}
}

func TestFreezeOnAnEnvironmentOfTheChangedAccountHoldsTheRun(t *testing.T) {
	h := newForeignHarness(t, harnessOptions{})
	both, _ := h.scopedPerson("both", grant("run", "dev", ""), grant("run", "prod", ""))
	f := h.freeze("prod-2", nil, "prod change freeze", 2*time.Hour)
	run := h.plannedFor(both, selectionOf("g", "s1"))
	if err := h.eng.Start(context.Background(), both, run.ID); err != nil {
		t.Fatal(err)
	}
	h.advance(run.ID)
	got := h.expectState(run.ID, "queued")
	want := "frozen: prod change freeze, until " + f.ExpiresAt.UTC().Format("2006-01-02 15:04 UTC") + " (environment prod-2, account " + foreignAccount + ")"
	if got.WaitReason != want {
		t.Fatalf("wait reason %q, want %q", got.WaitReason, want)
	}
	if locks := h.locks(run.ID); len(locks) != 0 {
		t.Errorf("a frozen run holds locks %v", locks)
	}

	if err := store.LiftFreeze(context.Background(), h.pool, f.ID, h.admin.UserID, h.clock.Now()); err != nil {
		t.Fatal(err)
	}
	h.advance(run.ID)
	h.expectState(run.ID, "running")
}

func TestAFreezeOnTheForeignAccountDoesNotHoldARunThatDoesNotChangeIt(t *testing.T) {
	h := newForeignHarness(t, harnessOptions{})
	h.freeze("prod-1", nil, "prod change freeze", 2*time.Hour)
	devOnly, _ := h.scopedPerson("dev-only", grant("run", "dev", ""))
	run := h.plannedFor(devOnly, selectionOf("h", "s5"))
	if err := h.eng.Start(context.Background(), devOnly, run.ID); err != nil {
		t.Fatal(err)
	}
	h.advance(run.ID)
	h.expectState(run.ID, "running")
}

func TestARunWithoutAForeignAccountKeepsItsOldBehaviour(t *testing.T) {
	// Approval for the run's own label still applies, and nothing else changes.
	h := newForeignHarness(t, harnessOptions{approvalFor: []string{testLabel}})
	devOnly, _ := h.scopedPerson("dev-only", grant("run", "dev", ""))
	run := h.plannedFor(devOnly, selectionOf("h", "s5"))
	if !run.ApprovalRequired {
		t.Error("the run's own label requires approval")
	}
	if err := h.eng.Start(context.Background(), devOnly, run.ID); err != nil {
		t.Fatal(err)
	}
	h.expectState(run.ID, "waiting_approval")
	changes, _, err := RunForeignChanges(context.Background(), h.pool, run)
	if err != nil || len(changes) != 0 {
		t.Errorf("RunForeignChanges = %+v, %v; want none", changes, err)
	}
}

// The steps of a run that change another account say so when the run is
// created, so the scheduler counts their legs against that account's limit.
func TestCreatedRunStepsRecordTheAccountsTheyChange(t *testing.T) {
	h := newForeignHarness(t, harnessOptions{})
	both, _ := h.scopedPerson("both", grant("run", "dev", ""), grant("run", "prod", ""))
	run := h.plannedFor(both, selectionOf("g", "s1"))
	steps, err := store.StepsOfRun(context.Background(), h.pool, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range steps {
		want := []string(nil)
		if step.Name == "wipe" {
			want = []string{foreignAccount}
		}
		if !reflect.DeepEqual(append([]string(nil), step.ChangedAccounts...), want) {
			t.Errorf("step %q changes %v, want %v", step.Name, step.ChangedAccounts, want)
		}
	}
}
