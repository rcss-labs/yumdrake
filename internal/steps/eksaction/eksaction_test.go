package eksaction

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ekstypes "github.com/aws/aws-sdk-go-v2/service/eks/types"

	"github.com/rcss-labs/yumdrake/internal/approval"
	"github.com/rcss-labs/yumdrake/internal/approval/approvaltest"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	runID = 1042
	legID = 5001
)

func size(n int32) *int32 { return &n }

// fixture runs an executor against the in-memory node group and add-on.
type fixture struct {
	t     *testing.T
	eks   *fakeEKS
	env   *runnertest.Env
	clock *fakeClock
	plan  manifest.PlannedEKS
	// approvers makes the step ask for an approval; waiter decides it.
	approvers *spec.Approvers
	waiter    *approvaltest.Fake
	noWaiter  bool
	timeout   time.Duration
	noPlan    bool
	awsAsked  int
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	clock := &fakeClock{t: t0}
	return &fixture{t: t, eks: newFakeEKS(clock), env: &runnertest.Env{Attempt: 1}, clock: clock, waiter: &approvaltest.Fake{}}
}

// nodegroup sets a node group step of the given do.
func (f *fixture) nodegroup(do string) *fixture {
	f.plan = manifest.PlannedEKS{RunIn: "prod-eu", Region: region, Cluster: cluster, Nodegroup: "workers", Do: do, ClusterVersion: "1.30"}
	return f
}

func (f *fixture) addon(resolveConflicts string) *fixture {
	f.plan = manifest.PlannedEKS{RunIn: "prod-eu", Region: region, Cluster: cluster, Addon: "vpc-cni", Version: "v1.18.3-eksbuild.1", ResolveConflicts: resolveConflicts}
	return f
}

func (f *fixture) use() string {
	if f.plan.Addon != "" {
		return spec.ActionEKSAddon
	}
	return spec.ActionEKSNodegroup
}

func (f *fixture) run() queue.Outcome {
	f.t.Helper()
	use := f.use()
	stepPlan := manifest.StepPlan{Name: "the-step", Use: use, EKS: &f.plan}
	if f.noPlan {
		stepPlan.EKS = nil
	}
	raw, err := json.Marshal(manifest.Manifest{ID: "manifest-1", RunID: runID, AWSAccount: account,
		Services: []manifest.Service{{Name: "jump", Steps: []manifest.StepPlan{stepPlan}}}})
	if err != nil {
		f.t.Fatal(err)
	}
	snapshot, err := json.Marshal(spec.Job{Steps: []spec.Step{{Name: "the-step", Use: use, Approvers: f.approvers}}})
	if err != nil {
		f.t.Fatal(err)
	}
	task := queue.Claimed{
		Leg:  store.Leg{ID: legID, RunID: runID, Kind: "step", Service: "jump", Attempt: f.env.Attempt},
		Run:  store.Run{ID: runID, AWSAccount: account, Manifest: raw, JobSnapshot: snapshot},
		Step: &store.RunStep{Name: "the-step", Use: use, Timeout: f.timeout},
	}
	d := Deps{
		AWS: func(_ context.Context, acct, r, session string) (aws.Config, error) {
			f.awsAsked++
			if acct != account || r != region || session != "yumdrake-runner-run-1042" {
				f.t.Errorf("credentials asked for %s in %s as %s", acct, r, session)
			}
			return aws.Config{}, nil
		},
		Clients:   func(aws.Config) Clients { return Clients{EKS: f.eks} },
		PollEvery: 5 * time.Second, Clock: f.clock,
	}
	if !f.noWaiter {
		d.Approvals = f.waiter
	}
	if use == spec.ActionEKSAddon {
		return NewAddon(d).Execute(context.Background(), f.env, task)
	}
	return NewNodegroup(d).Execute(context.Background(), f.env, task)
}

func (f *fixture) want(out queue.Outcome, state string) {
	f.t.Helper()
	if out.State != state {
		f.t.Fatalf("outcome = %q %q (%s), want %q\nlog:\n%s\ncalls: %v", out.State, out.FailureShort, out.FailureDetail, state, f.log(), f.eks.calls)
	}
}

func (f *fixture) log() string {
	var b strings.Builder
	for _, l := range f.env.Lines() {
		b.WriteString(l.Level + ": " + l.Text + "\n")
	}
	return b.String()
}

func (f *fixture) noRawAWSText(out queue.Outcome) {
	f.t.Helper()
	if all := out.FailureShort + out.FailureDetail + f.log(); strings.Contains(all, "secret detail") {
		f.t.Errorf("an AWS error message leaked:\n%s %s\n%s", out.FailureShort, out.FailureDetail, f.log())
	}
}

func (f *fixture) changeCalls() int {
	return f.eks.called("eks:UpdateNodegroupVersion") + f.eks.called("eks:UpdateNodegroupConfig") + f.eks.called("eks:UpdateAddon")
}

func (f *fixture) presetOp(name, key, state string, result string) {
	op := store.Op{ID: int64(len(f.env.PresetOps) + 1), Seq: len(f.env.PresetOps) + 1, Name: name, Key: key, State: state, At: t0}
	if result != "" {
		op.Result = json.RawMessage(result)
	}
	f.env.PresetOps = append(f.env.PresetOps, op)
}

func wantOutputs(t *testing.T, out queue.Outcome, want map[string]string) {
	t.Helper()
	if len(out.Outputs) != len(want) {
		t.Errorf("outputs = %v, want %v", out.Outputs, want)
	}
	for k, v := range want {
		if out.Outputs[k] != v {
			t.Errorf("output %s = %q, want %q (all: %v)", k, out.Outputs[k], v, out.Outputs)
		}
	}
}

const versionKey = "update-nodegroup-version:5001:prod-1/workers"

func TestNodegroupUpdateVersionWaitsForTheUpdateAndGivesItsOutputs(t *testing.T) {
	f := newFixture(t).nodegroup(spec.EKSUpdateVersion)
	f.plan.KubernetesVersion, f.plan.ReleaseVersion = "1.30", "1.30.4-20241109"
	out := f.run()
	f.want(out, "succeeded")
	in := f.eks.versionIn
	if in == nil || aws.ToString(in.Version) != "1.30" || aws.ToString(in.ReleaseVersion) != "1.30.4-20241109" || aws.ToString(in.ClusterName) != cluster || aws.ToString(in.NodegroupName) != "workers" {
		t.Errorf("UpdateNodegroupVersion input = %+v", in)
	}
	wantOutputs(t, out, map[string]string{"update_id": "update-1", "status": "Successful", "changed": "true"})
	if string(out.Result) != `{"update_id":"update-1","status":"Successful"}` {
		t.Errorf("Result = %s", out.Result)
	}
	if f.eks.called("eks:DescribeUpdate") != 2 {
		t.Errorf("the update was read %d times, want 2 (InProgress, Successful): %v", f.eks.called("eks:DescribeUpdate"), f.eks.calls)
	}
	if got := f.clock.Now().Sub(t0); got != 5*time.Second {
		t.Errorf("waited %s, want one poll of 5s", got)
	}
	if keys := f.env.DoKeys(); len(keys) != 1 || keys[0] != versionKey {
		t.Errorf("Do keys = %v", keys)
	}
	if ops := f.env.OpsSnapshot(); len(ops) != 1 || ops[0].Name != "update-nodegroup-version" {
		t.Errorf("operations = %+v", ops)
	}
}

func TestNodegroupUpdateVersionSendsOnlyTheGivenVersion(t *testing.T) {
	f := newFixture(t).nodegroup(spec.EKSUpdateVersion)
	f.plan.KubernetesVersion = "1.30"
	f.want(f.run(), "succeeded")
	if in := f.eks.versionIn; in.ReleaseVersion != nil || aws.ToString(in.Version) != "1.30" {
		t.Errorf("input = %+v", in)
	}
	f = newFixture(t).nodegroup(spec.EKSUpdateVersion)
	f.plan.ReleaseVersion = "1.29.9-20241201"
	f.want(f.run(), "succeeded")
	if in := f.eks.versionIn; in.Version != nil || aws.ToString(in.ReleaseVersion) != "1.29.9-20241201" {
		t.Errorf("input = %+v", in)
	}
}

func TestNodegroupScaleSendsOnlyTheGivenSizes(t *testing.T) {
	f := newFixture(t).nodegroup(spec.EKSScale)
	f.plan.Min, f.plan.Desired = size(3), size(3)
	out := f.run()
	f.want(out, "succeeded")
	config := f.eks.configIn.ScalingConfig
	if aws.ToInt32(config.MinSize) != 3 || aws.ToInt32(config.DesiredSize) != 3 || config.MaxSize != nil {
		t.Errorf("scaling config = %+v", config)
	}
	wantOutputs(t, out, map[string]string{"update_id": "update-1", "status": "Successful", "changed": "true"})
	if ops := f.env.OpsSnapshot(); len(ops) != 1 || ops[0].Name != "update-nodegroup-config" {
		t.Errorf("operations = %+v", ops)
	}
}

func TestAddonUpdateMapsResolveConflictsAndWaitsForActiveAtTheVersion(t *testing.T) {
	for name, want := range map[string]ekstypes.ResolveConflicts{
		"": ekstypes.ResolveConflictsNone, spec.EKSConflictsNone: ekstypes.ResolveConflictsNone,
		spec.EKSConflictsPreserve: ekstypes.ResolveConflictsPreserve, spec.EKSConflictsOverwrite: ekstypes.ResolveConflictsOverwrite,
	} {
		t.Run("resolve_conflicts "+name, func(t *testing.T) {
			f := newFixture(t).addon(name)
			f.eks.addonSettle = 2 // the add-on shows UPDATING for two reads after the update succeeded
			out := f.run()
			f.want(out, "succeeded")
			in := f.eks.addonIn
			if in.ResolveConflicts != want || aws.ToString(in.AddonVersion) != "v1.18.3-eksbuild.1" || aws.ToString(in.AddonName) != "vpc-cni" {
				t.Errorf("UpdateAddon input = %+v", in)
			}
			wantOutputs(t, out, map[string]string{"update_id": "update-1", "version": "v1.18.3-eksbuild.1", "changed": "true"})
			// 2 reads of the update (InProgress, Successful), then the add-on until ACTIVE.
			if reads := f.eks.called("eks:DescribeAddon"); reads < 4 {
				t.Errorf("the add-on was read %d times; it should be waited on until ACTIVE: %v", reads, f.eks.calls)
			}
			if string(out.Result) != `{"update_id":"update-1","status":"Successful"}` {
				t.Errorf("Result = %s", out.Result)
			}
		})
	}
}

func TestAlreadyInPlaceSucceedsWithoutACallOrAnApproval(t *testing.T) {
	approvers := &spec.Approvers{Groups: []string{"platform"}}
	t.Run("node group version", func(t *testing.T) {
		f := newFixture(t).nodegroup(spec.EKSUpdateVersion)
		f.plan.KubernetesVersion, f.approvers = "1.29", approvers
		out := f.run()
		f.want(out, "succeeded")
		wantOutputs(t, out, map[string]string{"update_id": "", "status": "Successful", "changed": "false"})
		if f.changeCalls() != 0 || len(f.waiter.Opened()) != 0 {
			t.Errorf("a change was made or an approval asked: %v %v", f.eks.calls, f.waiter.Opened())
		}
	})
	t.Run("node group sizes", func(t *testing.T) {
		f := newFixture(t).nodegroup(spec.EKSScale)
		f.plan.Min, f.plan.Max, f.approvers = size(1), size(4), approvers
		out := f.run()
		f.want(out, "succeeded")
		if out.Outputs["changed"] != "false" || f.changeCalls() != 0 || len(f.waiter.Opened()) != 0 {
			t.Errorf("outputs %v calls %v", out.Outputs, f.eks.calls)
		}
	})
	t.Run("add-on", func(t *testing.T) {
		f := newFixture(t).addon("")
		f.eks.addonVersion, f.approvers = "v1.18.3-eksbuild.1", approvers
		out := f.run()
		f.want(out, "succeeded")
		wantOutputs(t, out, map[string]string{"update_id": "", "version": "v1.18.3-eksbuild.1", "changed": "false"})
		if f.changeCalls() != 0 || len(f.waiter.Opened()) != 0 {
			t.Errorf("a change was made or an approval asked: %v %v", f.eks.calls, f.waiter.Opened())
		}
	})
}

func TestAResourceThatIsNotActiveFailsBeforeAnyChange(t *testing.T) {
	f := newFixture(t).nodegroup(spec.EKSUpdateVersion)
	f.plan.KubernetesVersion, f.eks.ngStatus = "1.30", ekstypes.NodegroupStatusUpdating
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "UPDATING") || out.FailureDetail != "nothing was changed" || f.changeCalls() != 0 {
		t.Errorf("outcome = %q %q, calls %v", out.FailureShort, out.FailureDetail, f.eks.calls)
	}
	f = newFixture(t).addon("")
	f.eks.addonStatus = ekstypes.AddonStatusCreateFailed
	f.want(f.run(), "failed")
	if f.changeCalls() != 0 {
		t.Errorf("a change was made: %v", f.eks.calls)
	}
}

func TestDegradedAndUpdateFailedStartFromTheirState(t *testing.T) {
	f := newFixture(t).nodegroup(spec.EKSUpdateVersion)
	f.plan.KubernetesVersion, f.eks.ngStatus = "1.30", ekstypes.NodegroupStatusDegraded
	f.want(f.run(), "succeeded")
	f = newFixture(t).addon("")
	f.eks.addonStatus = ekstypes.AddonStatusUpdateFailed
	f.want(f.run(), "succeeded")
}

func TestACancelBeforeTheChangeCancelsTheLeg(t *testing.T) {
	f := newFixture(t).nodegroup(spec.EKSUpdateVersion)
	f.plan.KubernetesVersion, f.env.Cancel = "1.30", true
	f.want(f.run(), "cancelled")
	if f.changeCalls() != 0 {
		t.Errorf("a change was made: %v", f.eks.calls)
	}
}

func TestAnApprovedStepChangesAfterTheApproval(t *testing.T) {
	f := newFixture(t).nodegroup(spec.EKSScale)
	f.plan.Min, f.plan.Max, f.plan.Desired, f.plan.ApprovalTimeout = size(2), size(10), size(4), 6*time.Hour
	f.approvers = &spec.Approvers{Groups: []string{"platform"}}
	f.want(f.run(), "succeeded")
	opened := f.waiter.Opened()
	if len(opened) != 1 {
		t.Fatalf("approvals opened = %d", len(opened))
	}
	req := opened[0].Request
	if req.Key != "update" || opened[0].Leg != (approval.Leg{RunID: runID, LegID: legID}) || req.Expires != 6*time.Hour || len(req.From.Groups) != 1 {
		t.Errorf("request = %+v leg %+v", req, opened[0].Leg)
	}
	if req.Title != "Scale node group workers of cluster prod-1 to min 2, max 10, desired 4" {
		t.Errorf("title = %q", req.Title)
	}
	for _, line := range []string{"min: 1 -> 2", "max: 4 -> 10", "desired: 2 -> 4"} {
		if !strings.Contains(req.Summary, line) {
			t.Errorf("summary %q lacks %q", req.Summary, line)
		}
	}
	if f.changeCalls() != 1 {
		t.Errorf("change calls = %d", f.changeCalls())
	}
}

func TestApprovalTitlesForTheOtherChanges(t *testing.T) {
	f := newFixture(t).nodegroup(spec.EKSUpdateVersion)
	f.plan.KubernetesVersion, f.approvers = "1.30", &spec.Approvers{Users: []string{"alice@example.org"}}
	f.want(f.run(), "succeeded")
	if title := f.waiter.Opened()[0].Request.Title; title != "Update node group workers of cluster prod-1 to Kubernetes 1.30" {
		t.Errorf("title = %q", title)
	}
	f = newFixture(t).addon(spec.EKSConflictsPreserve)
	f.approvers = &spec.Approvers{Users: []string{"alice@example.org"}}
	f.want(f.run(), "succeeded")
	req := f.waiter.Opened()[0].Request
	if req.Title != "Update add-on vpc-cni of cluster prod-1 to v1.18.3-eksbuild.1" || !strings.Contains(req.Summary, "v1.17.1-eksbuild.1 -> v1.18.3-eksbuild.1") {
		t.Errorf("request = %+v", req)
	}
}

func TestARejectedApprovalFailsWithoutAChange(t *testing.T) {
	f := newFixture(t).nodegroup(spec.EKSUpdateVersion)
	f.plan.KubernetesVersion, f.approvers = "1.30", &spec.Approvers{Groups: []string{"platform"}}
	f.waiter.Decide = func(approval.Request) approval.Decision {
		return approval.Decision{Outcome: approval.Rejected, By: []approval.Person{approvaltest.Approver}, Comment: "not now"}
	}
	out := f.run()
	f.want(out, "failed")
	if f.changeCalls() != 0 {
		t.Errorf("a change was made: %v", f.eks.calls)
	}
}

func TestAStepWithApproveButNoApprovalEngineFailsBeforeAnyCall(t *testing.T) {
	f := newFixture(t).nodegroup(spec.EKSUpdateVersion)
	f.plan.KubernetesVersion, f.approvers, f.noWaiter = "1.30", &spec.Approvers{Groups: []string{"platform"}}, true
	f.want(f.run(), "failed")
	if len(f.eks.calls) != 0 || f.awsAsked != 0 {
		t.Errorf("AWS was used: %v", f.eks.calls)
	}
}

func TestAPlanWithoutEKSFails(t *testing.T) {
	f := newFixture(t).nodegroup(spec.EKSUpdateVersion)
	f.noPlan = true
	f.want(f.run(), "failed")
	if len(f.eks.calls) != 0 {
		t.Errorf("AWS was used: %v", f.eks.calls)
	}
}

func TestAFailedUpdateFailsWithItsErrorCodesOnly(t *testing.T) {
	f := newFixture(t).nodegroup(spec.EKSUpdateVersion)
	f.plan.KubernetesVersion = "1.30"
	f.eks.script = []ekstypes.UpdateStatus{ekstypes.UpdateStatusInProgress, ekstypes.UpdateStatusFailed}
	f.eks.failCodes = []ekstypes.ErrorCode{ekstypes.ErrorCodeNodeCreationFailure, ekstypes.ErrorCodeAccessDenied}
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureDetail, "NodeCreationFailure") || !strings.Contains(out.FailureDetail, "AccessDenied") || !strings.Contains(out.FailureShort, "update-1") {
		t.Errorf("outcome = %q %q", out.FailureShort, out.FailureDetail)
	}
	f.noRawAWSText(out)
}

func TestAnUpdateThatStaysInProgressFailsAtTheTimeout(t *testing.T) {
	f := newFixture(t).nodegroup(spec.EKSScale)
	f.plan.Max = size(8)
	f.eks.script = []ekstypes.UpdateStatus{ekstypes.UpdateStatusInProgress}
	f.timeout = time.Minute
	out := f.run()
	f.want(out, "failed")
	if out.FailureShort != "the update update-1 was still InProgress after 1m0s" {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
}

func TestTheDefaultTimeoutsAreOneHourAndTwentyMinutes(t *testing.T) {
	f := newFixture(t).nodegroup(spec.EKSScale)
	f.plan.Max = size(8)
	f.eks.script = []ekstypes.UpdateStatus{ekstypes.UpdateStatusInProgress}
	if out := f.run(); out.FailureShort != "the update update-1 was still InProgress after 1h0m0s" {
		t.Errorf("node group: %q", out.FailureShort)
	}
	a := newFixture(t).addon("")
	a.eks.script = []ekstypes.UpdateStatus{ekstypes.UpdateStatusInProgress}
	if out := a.run(); out.FailureShort != "the update update-1 was still InProgress after 20m0s" {
		t.Errorf("add-on: %q", out.FailureShort)
	}
}

func TestAnAddonThatNeverBecomesActiveFailsAtTheTimeout(t *testing.T) {
	f := newFixture(t).addon("")
	f.eks.addonSettle = 1 << 20
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "UPDATING at v1.18.3-eksbuild.1") || !strings.Contains(out.FailureShort, "after 20m0s") {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
}

func TestARefusalFailsWithTheCodeAndNoAWSText(t *testing.T) {
	f := newFixture(t).nodegroup(spec.EKSUpdateVersion)
	f.plan.KubernetesVersion = "1.30"
	f.eks.failAlways["eks:UpdateNodegroupVersion"] = refusal(403, "AccessDeniedException")
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "AccessDeniedException") || !strings.Contains(out.FailureShort, "eks:UpdateNodegroupVersion") || !strings.Contains(out.FailureDetail, "req-AccessDeniedException") {
		t.Errorf("outcome = %q %q", out.FailureShort, out.FailureDetail)
	}
	f.noRawAWSText(out)
	if ops := f.env.OpsSnapshot(); len(ops) != 1 || ops[0].State != "failed" {
		t.Errorf("operations = %+v", ops)
	}
}

func TestACallWithoutAnAnswerEndsUnknown(t *testing.T) {
	for name, err := range map[string]error{"server error": refusal(500, "InternalServerError"), "dropped connection": errDropped} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t).addon("")
			f.eks.failAlways["eks:UpdateAddon"] = err
			out := f.run()
			f.want(out, "unknown")
			f.noRawAWSText(out)
			if ops := f.env.OpsSnapshot(); len(ops) != 1 || ops[0].State != "intended" {
				t.Errorf("operations = %+v", ops)
			}
		})
	}
}

func TestAThrottledCallIsAskedAgainUnderANewKey(t *testing.T) {
	f := newFixture(t).nodegroup(spec.EKSUpdateVersion)
	f.plan.KubernetesVersion = "1.30"
	f.eks.failNext["eks:UpdateNodegroupVersion"] = []error{refusal(400, "ThrottlingException")}
	out := f.run()
	f.want(out, "succeeded")
	if keys := f.env.DoKeys(); len(keys) != 2 || keys[0] != versionKey || keys[1] != versionKey+":throttle-2" {
		t.Errorf("Do keys = %v", keys)
	}
}

func TestAnInterruptedAttemptsUpdateIsAdoptedNotRepeated(t *testing.T) {
	f := newFixture(t).nodegroup(spec.EKSUpdateVersion)
	f.plan.KubernetesVersion = "1.30"
	f.env.Attempt = 2
	f.presetOp("update-nodegroup-version", versionKey, "intended", "")
	// The earlier attempt's call reached AWS: its update exists, created 30s after the operation was recorded.
	f.eks.ngVersion = "1.29"
	f.eks.updates = []*fakeUpdate{
		{id: "old-config", typ: ekstypes.UpdateTypeConfigUpdate, statuses: []ekstypes.UpdateStatus{ekstypes.UpdateStatusSuccessful}, created: t0.Add(30 * time.Second)},
		{id: "old-version", typ: ekstypes.UpdateTypeVersionUpdate, statuses: []ekstypes.UpdateStatus{ekstypes.UpdateStatusSuccessful}, created: t0.Add(-2 * time.Hour)},
		{id: "mine", typ: ekstypes.UpdateTypeVersionUpdate, statuses: []ekstypes.UpdateStatus{ekstypes.UpdateStatusInProgress, ekstypes.UpdateStatusSuccessful}, created: t0.Add(30 * time.Second)},
	}
	out := f.run()
	f.want(out, "succeeded")
	if f.changeCalls() != 0 {
		t.Errorf("the change was made again: %v", f.eks.calls)
	}
	wantOutputs(t, out, map[string]string{"update_id": "mine", "status": "Successful", "changed": "true"})
	if len(f.waiter.Opened()) != 0 {
		t.Errorf("an approval was asked again")
	}
}

func TestAnUpdateCreatedJustBeforeTheOperationIsStillAdopted(t *testing.T) {
	f := newFixture(t).addon("")
	f.env.Attempt = 2
	f.presetOp("update-addon", "update-addon:5001:prod-1/vpc-cni", "intended", "")
	f.eks.updates = []*fakeUpdate{{id: "skewed", typ: ekstypes.UpdateTypeAddonUpdate, statuses: []ekstypes.UpdateStatus{ekstypes.UpdateStatusSuccessful}, created: t0.Add(-30 * time.Second)}}
	f.eks.addonVersion = "v1.18.3-eksbuild.1"
	out := f.run()
	f.want(out, "succeeded")
	if f.changeCalls() != 0 || out.Outputs["update_id"] != "skewed" {
		t.Errorf("calls %v outputs %v", f.eks.calls, out.Outputs)
	}
}

func TestAnInterruptedCallThatNeverReachedAWSIsMadeAgainUnderARetryKey(t *testing.T) {
	f := newFixture(t).nodegroup(spec.EKSUpdateVersion)
	f.plan.KubernetesVersion = "1.30"
	f.env.Attempt = 2
	f.presetOp("update-nodegroup-version", versionKey, "intended", "")
	out := f.run()
	f.want(out, "succeeded")
	if f.changeCalls() != 1 {
		t.Errorf("change calls = %d, want 1", f.changeCalls())
	}
	if keys := f.env.DoKeys(); keys[len(keys)-1] != versionKey+":retry-2" {
		t.Errorf("Do keys = %v", keys)
	}
}

func TestAnEarlierRecordedUpdateIsWaitedOnWithoutACall(t *testing.T) {
	f := newFixture(t).nodegroup(spec.EKSUpdateVersion)
	f.plan.KubernetesVersion = "1.30"
	f.env.Attempt = 2
	f.eks.ngStatus = ekstypes.NodegroupStatusUpdating // the earlier attempt's own update is running
	f.presetOp("update-nodegroup-version", versionKey, "done", `{"update_id":"update-9"}`)
	f.eks.updates = []*fakeUpdate{{id: "update-9", typ: ekstypes.UpdateTypeVersionUpdate, statuses: []ekstypes.UpdateStatus{ekstypes.UpdateStatusInProgress, ekstypes.UpdateStatusSuccessful}, created: t0}}
	out := f.run()
	f.want(out, "succeeded")
	if f.changeCalls() != 0 || out.Outputs["update_id"] != "update-9" {
		t.Errorf("calls %v outputs %v", f.eks.calls, out.Outputs)
	}
}

func TestAnEarlierRefusalIsNotRepeated(t *testing.T) {
	f := newFixture(t).nodegroup(spec.EKSUpdateVersion)
	f.plan.KubernetesVersion = "1.30"
	f.env.Attempt = 2
	f.presetOp("update-nodegroup-version", versionKey, "failed", `{"error":"refused"}`)
	f.want(f.run(), "failed")
	if f.changeCalls() != 0 {
		t.Errorf("a change was made: %v", f.eks.calls)
	}
}

func TestAFailureWhileAnEarlierChangeIsUnresolvedEndsUnknown(t *testing.T) {
	f := newFixture(t).nodegroup(spec.EKSUpdateVersion)
	f.plan.KubernetesVersion = "1.30"
	f.env.Attempt = 2
	f.presetOp("update-nodegroup-version", versionKey, "intended", "")
	f.eks.failAlways["eks:ListUpdates"] = refusal(403, "AccessDeniedException")
	out := f.run()
	f.want(out, "unknown")
	f.noRawAWSText(out)
}

func TestReadsFailingBeyondTwoMinutesEndUnknown(t *testing.T) {
	f := newFixture(t).nodegroup(spec.EKSUpdateVersion)
	f.plan.KubernetesVersion = "1.30"
	f.eks.failAlways["eks:DescribeUpdate"] = refusal(503, "ServiceUnavailable")
	out := f.run()
	f.want(out, "unknown")
	if got := f.clock.Now().Sub(t0); got < 2*time.Minute || got > 2*time.Minute+10*time.Second {
		t.Errorf("gave up after %s", got)
	}
	if !strings.Contains(out.FailureDetail, "ServiceUnavailable") {
		t.Errorf("detail = %q", out.FailureDetail)
	}
	f.noRawAWSText(out)
}

func TestAReadThatRecoversDoesNotEndTheLeg(t *testing.T) {
	f := newFixture(t).nodegroup(spec.EKSUpdateVersion)
	f.plan.KubernetesVersion = "1.30"
	f.eks.failNext["eks:DescribeUpdate"] = []error{errDropped, errDropped}
	f.want(f.run(), "succeeded")
}

func TestACancelAfterTheCallIsOnlyNoted(t *testing.T) {
	f := newFixture(t).nodegroup(spec.EKSUpdateVersion)
	f.plan.KubernetesVersion = "1.30"
	f.env.AfterDo = func(e *runnertest.Env) { e.SetCancel(true) }
	out := f.run()
	f.want(out, "succeeded")
	if !strings.Contains(f.log(), "EKS updates cannot be cancelled") {
		t.Errorf("the cancel was not noted:\n%s", f.log())
	}
	if f.eks.called("eks:DescribeUpdate") != 2 {
		t.Errorf("the update was not waited on: %v", f.eks.calls)
	}
}

// approvedAfter makes the approval take d of (fake) time and run before, then approve.
func approvedAfter(f *fixture, d time.Duration, before func()) {
	f.approvers = &spec.Approvers{Groups: []string{"platform"}}
	f.waiter.Decide = func(approval.Request) approval.Decision {
		if before != nil {
			before()
		}
		_ = f.clock.Sleep(context.Background(), d)
		return approval.Decision{Outcome: approval.Approved, By: []approval.Person{approvaltest.Approver}}
	}
}

func TestTheTimeoutCountsFromTheChangeNotFromTheApprovalWait(t *testing.T) {
	f := newFixture(t).nodegroup(spec.EKSUpdateVersion)
	f.plan.KubernetesVersion, f.timeout = "1.30", time.Minute
	approvedAfter(f, 10*time.Minute, nil)
	f.want(f.run(), "succeeded")
}

func TestAThrottleAfterALongApprovalIsStillRetried(t *testing.T) {
	f := newFixture(t).nodegroup(spec.EKSUpdateVersion)
	f.plan.KubernetesVersion, f.timeout = "1.30", time.Minute
	approvedAfter(f, 10*time.Minute, nil)
	f.eks.failNext["eks:UpdateNodegroupVersion"] = []error{refusal(400, "ThrottlingException")}
	f.want(f.run(), "succeeded")
	if f.changeCalls() != 2 {
		t.Errorf("change calls = %d, want 2 (throttled, then made): %v", f.changeCalls(), f.eks.calls)
	}
}

func TestATargetThatIsInPlaceAfterTheApprovalIsNotChanged(t *testing.T) {
	f := newFixture(t).nodegroup(spec.EKSUpdateVersion)
	f.plan.KubernetesVersion = "1.30"
	approvedAfter(f, 0, func() { f.eks.ngVersion = "1.30" }) // somebody else made the change meanwhile
	out := f.run()
	f.want(out, "succeeded")
	wantOutputs(t, out, map[string]string{"update_id": "", "status": "Successful", "changed": "false"})
	if f.changeCalls() != 0 {
		t.Errorf("a change was made: %v", f.eks.calls)
	}
}

func TestAResourceThatIsNotUsableAfterTheApprovalIsNotChanged(t *testing.T) {
	f := newFixture(t).addon("")
	approvedAfter(f, 0, func() { f.eks.addonStatus, f.eks.addonCounter = ekstypes.AddonStatusUpdating, 1<<20 })
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "UPDATING") || out.FailureDetail != "nothing was changed" || f.changeCalls() != 0 {
		t.Errorf("outcome = %q %q, calls %v", out.FailureShort, out.FailureDetail, f.eks.calls)
	}
}

func TestEachChangeCarriesAStableClientRequestToken(t *testing.T) {
	tokenOf := func(f *fixture) string {
		f.want(f.run(), "succeeded")
		if len(f.eks.tokens) != 1 || f.eks.tokens[0] == "" || len(f.eks.tokens[0]) > 64 {
			t.Fatalf("tokens = %q", f.eks.tokens)
		}
		return f.eks.tokens[0]
	}
	version := func() *fixture {
		f := newFixture(t).nodegroup(spec.EKSUpdateVersion)
		f.plan.KubernetesVersion = "1.30"
		return f
	}
	scale := func() *fixture {
		f := newFixture(t).nodegroup(spec.EKSScale)
		f.plan.Max = size(8)
		return f
	}
	addon := func() *fixture { return newFixture(t).addon("") }
	seen := map[string]bool{}
	for name, build := range map[string]func() *fixture{"version": version, "scale": scale, "addon": addon} {
		first, second := tokenOf(build()), tokenOf(build())
		if first != second {
			t.Errorf("%s: the token changed between two runs of the same leg: %q %q", name, first, second)
		}
		seen[first] = true
	}
	if len(seen) != 3 {
		t.Errorf("the three changes share tokens: %v", seen)
	}
}

func TestARetryKeyAsksUnderANewClientRequestToken(t *testing.T) {
	f := newFixture(t).nodegroup(spec.EKSUpdateVersion)
	f.plan.KubernetesVersion = "1.30"
	f.eks.failNext["eks:UpdateNodegroupVersion"] = []error{refusal(400, "ThrottlingException")}
	f.want(f.run(), "succeeded")
	if len(f.eks.tokens) != 2 || f.eks.tokens[0] == f.eks.tokens[1] {
		t.Errorf("tokens = %q: a request under a new key must be a new request", f.eks.tokens)
	}
}

func TestAnOldUpdateIsNotAdoptedAndTheChangeIsMadeUnderARetryKey(t *testing.T) {
	f := newFixture(t).nodegroup(spec.EKSUpdateVersion)
	f.plan.KubernetesVersion = "1.30"
	f.env.Attempt = 2
	f.presetOp("update-nodegroup-version", versionKey, "intended", "")
	f.eks.updates = []*fakeUpdate{{id: "old", typ: ekstypes.UpdateTypeVersionUpdate, statuses: []ekstypes.UpdateStatus{ekstypes.UpdateStatusSuccessful}, created: t0.Add(-90 * time.Second)}}
	out := f.run()
	f.want(out, "succeeded")
	if f.changeCalls() != 1 || out.Outputs["update_id"] != "update-2" {
		t.Errorf("calls %v outputs %v", f.eks.calls, out.Outputs)
	}
	if keys := f.env.DoKeys(); keys[len(keys)-1] != versionKey+":retry-2" {
		t.Errorf("Do keys = %v", keys)
	}
}

func TestAnEarlierThrottledOperationIsAskedAgainUnderTheNextKey(t *testing.T) {
	f := newFixture(t).nodegroup(spec.EKSUpdateVersion)
	f.plan.KubernetesVersion = "1.30"
	f.env.Attempt = 2
	f.presetOp("update-nodegroup-version", versionKey, "failed", `{"error":"`+throttleMarker+`ThrottlingException"}`)
	f.want(f.run(), "succeeded")
	if keys := f.env.DoKeys(); len(keys) != 2 || keys[1] != versionKey+":throttle-2" || f.changeCalls() != 1 {
		t.Errorf("Do keys = %v, calls %v", keys, f.eks.calls)
	}
}

func TestAnUpdateOnTheSecondPageOfUpdatesIsAdopted(t *testing.T) {
	f := newFixture(t).nodegroup(spec.EKSUpdateVersion)
	f.plan.KubernetesVersion = "1.30"
	f.env.Attempt = 2
	f.presetOp("update-nodegroup-version", versionKey, "intended", "")
	f.eks.pageSize = 1
	f.eks.updates = []*fakeUpdate{
		{id: "other", typ: ekstypes.UpdateTypeConfigUpdate, statuses: []ekstypes.UpdateStatus{ekstypes.UpdateStatusSuccessful}, created: t0},
		{id: "mine", typ: ekstypes.UpdateTypeVersionUpdate, statuses: []ekstypes.UpdateStatus{ekstypes.UpdateStatusSuccessful}, created: t0},
	}
	out := f.run()
	f.want(out, "succeeded")
	if f.changeCalls() != 0 || out.Outputs["update_id"] != "mine" {
		t.Errorf("calls %v outputs %v", f.eks.calls, out.Outputs)
	}
}

func TestAnEarlierChangeOnAResourceThatIsNotUsableIsMadeAgain(t *testing.T) {
	// No update of the earlier attempt exists and the node group is busy with
	// something else, so the change cannot be in place yet: it is asked for again.
	f := newFixture(t).nodegroup(spec.EKSUpdateVersion)
	f.plan.KubernetesVersion = "1.30"
	f.env.Attempt = 2
	f.presetOp("update-nodegroup-version", versionKey, "intended", "")
	f.eks.ngVersion, f.eks.ngStatus = "1.30", ekstypes.NodegroupStatusUpdating
	f.want(f.run(), "succeeded")
	if f.changeCalls() != 1 {
		t.Errorf("change calls = %d, want 1: %v", f.changeCalls(), f.eks.calls)
	}
}

func TestAThrottledReadWhileTakingOverAnEarlierAttemptIsAskedAgain(t *testing.T) {
	f := newFixture(t).nodegroup(spec.EKSUpdateVersion)
	f.plan.KubernetesVersion = "1.30"
	f.env.Attempt = 2
	f.presetOp("update-nodegroup-version", versionKey, "intended", "")
	f.eks.failNext["eks:ListUpdates"] = []error{refusal(400, "ThrottlingException")}
	f.want(f.run(), "succeeded")
}

func TestAThrottledStateReadWhileTakingOverAnEarlierAttemptIsAskedAgain(t *testing.T) {
	f := newFixture(t).nodegroup(spec.EKSUpdateVersion)
	f.plan.KubernetesVersion = "1.30"
	f.env.Attempt = 2
	f.presetOp("update-nodegroup-version", versionKey, "intended", "")
	f.eks.failNext["eks:DescribeNodegroup"] = []error{refusal(400, "ThrottlingException")}
	f.want(f.run(), "succeeded")
}
