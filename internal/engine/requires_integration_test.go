//go:build integration

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// The harness job "release" runs in the environment "staging" whose label is
// "dev". Its requires entry asks for the job "deploy-backends" to have
// succeeded, with the same version, in an environment labelled "qa" (qa-01 and
// qa-02 of the inventory), within 7 days.

const (
	qaHeader  = "This run needs deploy-backends to have succeeded in qa first (requires):"
	qaOne     = "qa-01"
	qaTwo     = "qa-02"
	qaVersion = "1.0"
)

type requiresHarness struct {
	*harness
	requiredSourceID int64
	requiredJob      spec.Job
}

func newRequiresHarness(t *testing.T, opts harnessOptions) *requiresHarness {
	t.Helper()
	return newRequiresHarnessOn(t, newHarness(t, opts))
}

// newRequiresHarnessOn adds the qa environments and the required job to a harness that exists.
func newRequiresHarnessOn(t *testing.T, h *harness) *requiresHarness {
	t.Helper()
	var inv spec.Inventory
	if err := json.Unmarshal(h.snapshot.Inventory, &inv); err != nil {
		t.Fatalf("decode inventory: %v", err)
	}
	for _, name := range []string{qaOne, qaTwo} {
		inv.Environments = append(inv.Environments, spec.Environment{Name: name, Label: "qa", AWSAccount: testAWSAccount})
	}
	snapshot, err := store.ActivateSnapshot(context.Background(), h.pool, "invcommit-qa", mustJSON(t, inv), nil, h.clock.Now())
	if err != nil {
		t.Fatalf("ActivateSnapshot: %v", err)
	}
	h.snapshot = snapshot
	required := childJob("deploy-backends", "s1", "s2", "s3", "s4", "s5", "s6", "s7", "s8")
	required.Labels = []string{"qa"}
	return &requiresHarness{harness: h, requiredSourceID: h.addJob(required, h.folderID), requiredJob: required}
}

func qaEntry() spec.Requirement {
	return spec.Requirement{Job: "deploy-backends", Label: "qa", WhenLabels: []string{testLabel}, SameVersion: true, Within: 7 * 24 * time.Hour, WithinText: "7d"}
}

// require makes the harness job ask for the entries (qaEntry when none is given).
func (r *requiresHarness) require(entries ...spec.Requirement) {
	r.t.Helper()
	if len(entries) == 0 {
		entries = []spec.Requirement{qaEntry()}
	}
	r.job.Requires = entries
	r.saveJobOf(r.sourceID, r.job, "jobcommit-requires")
}

// seed stores a finished deploy run of the required job in env, finished ago
// ago, with the legs of one ecs-deploy step.
func (r *requiresHarness) seed(env, state string, ago time.Duration, legs ...store.Leg) store.Run {
	r.t.Helper()
	ctx := context.Background()
	snapshot, err := json.Marshal(r.requiredJob)
	if err != nil {
		r.t.Fatal(err)
	}
	run, err := store.InsertRun(ctx, r.pool, store.Run{
		Kind: "deploy", JobSourceID: r.requiredSourceID, JobID: r.requiredJob.ID, JobSnapshot: snapshot,
		InventorySnapshotID: r.snapshot.ID, Environment: env, Label: "qa", AWSAccount: testAWSAccount, FolderID: r.folderID,
		Selection: []byte(`{}`), State: state, RequestedBy: r.starter.UserID, Via: "web",
	}, []store.RunStep{{Name: "deploy", Use: "ecs-deploy", GroupID: "g", Phase: store.PhaseRun}}, legsOfStepZero(legs))
	if err != nil {
		r.t.Fatalf("seed run: %v", err)
	}
	r.finish(run.ID, ago)
	return run
}

func legsOfStepZero(legs []store.Leg) []store.Leg {
	out := make([]store.Leg, len(legs))
	for i, l := range legs {
		zero := int64(0)
		l.StepID, l.Kind = &zero, "step"
		out[i] = l
	}
	return out
}

func (r *requiresHarness) finish(runID int64, ago time.Duration) {
	r.t.Helper()
	if _, err := r.pool.Exec(context.Background(), `UPDATE runs SET finished_at = $2, started_at = $2 WHERE id = $1`, runID, r.clock.Now().Add(-ago)); err != nil {
		r.t.Fatalf("set the finish time: %v", err)
	}
}

func qaLeg(service, state string) store.Leg {
	return store.Leg{Service: service, Version: qaVersion, State: state}
}

// seedQA is a succeeded run of qa in qa-01 an hour ago for the services.
func (r *requiresHarness) seedQA(services ...string) store.Run {
	r.t.Helper()
	legs := make([]store.Leg, len(services))
	for i, s := range services {
		legs[i] = qaLeg(s, "succeeded")
	}
	return r.seed(qaOne, "succeeded", time.Hour, legs...)
}

// restoreOf stores a restore of the run for the services, in the state; a
// restore that is not final counts as open, a final one as started when it ran.
func (r *requiresHarness) restoreOf(of store.Run, state string, started bool, services ...string) store.Run {
	r.t.Helper()
	legs := make([]store.Leg, len(services))
	for i, s := range services {
		legs[i] = store.Leg{Service: s, State: "succeeded"}
	}
	parent := of.ID
	run, err := store.InsertRun(context.Background(), r.pool, store.Run{
		Kind: "restore", ParentRunID: &parent, JobSourceID: r.requiredSourceID, JobID: r.requiredJob.ID, JobSnapshot: of.JobSnapshot,
		InventorySnapshotID: r.snapshot.ID, Environment: of.Environment, Label: "qa", AWSAccount: testAWSAccount, FolderID: r.folderID,
		Selection: []byte(`{}`), State: state, RequestedBy: r.starter.UserID, Via: "web",
	}, []store.RunStep{{Name: "restore", Use: "restore-service", GroupID: "restore", Phase: store.PhaseRun}}, legsOfStepZero(legs))
	if err != nil {
		r.t.Fatalf("seed restore: %v", err)
	}
	if started {
		if _, err := r.pool.Exec(context.Background(), `UPDATE runs SET started_at = now() WHERE id = $1`, run.ID); err != nil {
			r.t.Fatal(err)
		}
	}
	return run
}

// wantRefusal checks err is a *RequiresError with exactly the lines.
func wantRefusal(t *testing.T, err error, lines ...string) {
	t.Helper()
	var refusal *RequiresError
	if !errors.As(err, &refusal) {
		t.Fatalf("err = %v, want a *RequiresError", err)
	}
	if got := refusal.Lines(); strings.Join(got, "\n") != strings.Join(lines, "\n") {
		t.Fatalf("lines = %q\nwant    %q", got, lines)
	}
}

func (r *requiresHarness) createRelease(services ...string) (store.Run, error) {
	return r.eng.Create(context.Background(), r.starter, r.sourceID, testEnvironment, selection(services...), "web", false)
}

// releaseRuns counts the runs of the harness job, whoever made them.
func (r *requiresHarness) releaseRuns() int {
	r.t.Helper()
	var n int
	if err := r.pool.QueryRow(context.Background(), "SELECT count(*) FROM runs WHERE job_source_id = $1", r.sourceID).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

func (r *requiresHarness) metOf(runID int64) []store.RequiresMet {
	r.t.Helper()
	var met []store.RequiresMet
	if err := json.Unmarshal(r.run(runID).RequiresMet, &met); err != nil {
		r.t.Fatalf("decode requires_met: %v", err)
	}
	return met
}

func noQA(service string) string {
	return service + " 1.0: no run of deploy-backends in qa has deployed it"
}

// ---- creation ------------------------------------------------------------------

func TestRequiresRefusesACreateThatNoRequiredRunSatisfies(t *testing.T) {
	r := newRequiresHarness(t, harnessOptions{})
	r.require()
	_, err := r.createRelease("s1", "s2")
	wantRefusal(t, err, qaHeader, noQA("s1"), noQA("s2"))
	if n := r.releaseRuns(); n != 0 {
		t.Errorf("%d runs were created, want none", n)
	}
}

func TestRequiresEachServiceHasItsOwnReasonAndOtherRunsMaySatisfyOthers(t *testing.T) {
	r := newRequiresHarness(t, harnessOptions{})
	r.require()
	ok := r.seedQA("s3")
	partial := r.seed(qaOne, "partially_succeeded", 2*time.Hour, qaLeg("s2", "failed"), qaLeg("s4", "succeeded"))
	restored := r.seed(qaTwo, "succeeded", 3*time.Hour, qaLeg("s5", "succeeded"))
	restore := r.restoreOf(restored, "succeeded", true, "s5")
	old := r.seed(qaTwo, "succeeded", 9*24*time.Hour, qaLeg("s6", "succeeded"))

	_, err := r.createRelease("s1", "s2", "s3", "s4", "s5", "s6")
	wantRefusal(t, err, qaHeader,
		noQA("s1"),
		fmt.Sprintf("s2 1.0: run #%d in qa-01 did not succeed for it (partially succeeded)", partial.ID),
		fmt.Sprintf("s5 1.0: run #%d in qa-02 was restored by run #%d", restored.ID, restore.ID),
		fmt.Sprintf("s6 1.0: run #%d in qa-02 succeeded 9 days ago; the limit is 7d", old.ID),
	)
	// The same selection without the failing services is allowed, each service by its own run.
	run, err := r.createRelease("s3", "s4")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	got := r.metOf(run.ID)
	if len(got) != 2 || got[0].Service != "s3" || got[0].RunID != ok.ID || got[1].Service != "s4" || got[1].RunID != partial.ID {
		t.Errorf("requires_met = %+v, want s3 by run %d and s4 by run %d", got, ok.ID, partial.ID)
	}
}

func TestRequiresAllowsACreateAndPinsWhatSatisfiedIt(t *testing.T) {
	r := newRequiresHarness(t, harnessOptions{})
	r.require()
	qa := r.seedQA("s1", "s2")

	run, err := r.createRelease("s1", "s2")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	got := r.metOf(run.ID)
	if len(got) != 2 || got[0].RunID != qa.ID || got[0].Environment != qaOne || got[0].Job != "deploy-backends" || got[0].Version != "1.0" || got[1].Service != "s2" {
		t.Errorf("requires_met = %+v", got)
	}
	want := fmt.Sprintf("Allowed by requires: run #%d of deploy-backends in qa-01 (s1 1.0, s2 1.0).", qa.ID)
	found := false
	for _, line := range r.runLines(run.ID) {
		found = found || line == want
	}
	if !found {
		t.Errorf("run lines %q lack %q", r.runLines(run.ID), want)
	}
	entries := r.audits("run.create")
	if len(entries) == 0 || !strings.Contains(fmt.Sprint(entries[len(entries)-1].Detail), fmt.Sprintf(`"requires_met": [%d]`, qa.ID)) {
		t.Errorf("run.create audit detail = %v, want requires_met run ids", entries)
	}
}

func TestRequiresAJobWithoutRulesForTheLabelIsUnchanged(t *testing.T) {
	r := newRequiresHarness(t, harnessOptions{})
	entry := qaEntry()
	entry.WhenLabels = []string{"prod"}
	r.require(entry)
	run, err := r.createRelease("s1")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if string(run.RequiresMet) != "[]" {
		t.Errorf("requires_met = %s, want []", run.RequiresMet)
	}
	for _, line := range r.runLines(run.ID) {
		if strings.Contains(line, "requires") {
			t.Errorf("unexpected line %q", line)
		}
	}
}

func TestRequiresIsCheckedBeforeTheOpenRunQuota(t *testing.T) {
	r := newRequiresHarness(t, harnessOptions{quotas: RunQuotas{PerUser: 1, PerEnvironment: 1}})
	r.require()
	r.seedQA("s1")
	if _, err := r.createRelease("s1"); err != nil {
		t.Fatalf("first: %v", err)
	}
	_, err := r.createRelease("s1")
	var tooMany *TooManyRunsError
	if !errors.As(err, &tooMany) {
		t.Fatalf("second = %v, want the quota", err)
	}
	_, err = r.createRelease("s2")
	wantRefusal(t, err, qaHeader, noQA("s2")) // the rule is answered first, not the quota
}

// ---- the doors -----------------------------------------------------------------

func TestRequiresScheduleFiringIsRefusedWithTheLines(t *testing.T) {
	r := newRequiresHarness(t, harnessOptions{})
	r.require()
	s := r.saveSchedule(r.starter, "Nightly", time.Minute)
	if err := r.eng.CheckSchedulable(context.Background(), r.starter, r.sourceID, testEnvironment, selection("s1")); err != nil {
		t.Fatalf("saving a schedule is not checked against requires: %v", err)
	}
	r.fire()
	f := r.firings(s.ID)
	want := "the job's requires rule is not met: " + qaHeader + "; " + noQA("s1")
	if len(f) != 1 || f[0].Outcome != "refused" || f[0].RunID != nil || f[0].Reason != want {
		t.Fatalf("firings = %+v, want one refusal %q", f, want)
	}
	if n := r.releaseRuns(); n != 0 {
		t.Errorf("%d runs created", n)
	}
	if got := r.refusalNotifications(); len(got) != 0 {
		t.Logf("slack: %v", got) // only a job with a channel is told
	}
	// Once qa has run, the next firing starts a run.
	r.seedQA("s1")
	r.clock.Advance(r.schedule(s.ID).NextFireAt.Sub(r.clock.Now()) + time.Minute)
	r.fire()
	if n := r.releaseRuns(); n != 1 {
		t.Errorf("runs = %d after qa ran, want 1; firings %+v", n, r.firings(s.ID))
	}
}

func TestRequiresTriggerFiringsAreRefusedWithTheLines(t *testing.T) {
	h := newTriggerHarness(t, harnessOptions{})
	r := newRequiresHarnessOn(t, h.harness)
	r.job.Requires = []spec.Requirement{qaEntry()}
	h.saveJob()

	hook := h.switchOn(h.starter, "from-pipeline")
	_, err := h.eng.FireWebhook(context.Background(), hook.ID, WebhookFire{Versions: map[string]string{"g": "1.0"}})
	var refused *TriggerRefusedError
	want := "the job's requires rule is not met: " + qaHeader + "; s1 1.0: no run of deploy-backends in qa has deployed it"
	if !errors.As(err, &refused) || !strings.Contains(refused.Reason, qaHeader) {
		t.Fatalf("webhook err = %v, want a refusal that carries the lines", err)
	}
	if !strings.HasPrefix(refused.Reason, "the job's requires rule is not met: "+qaHeader+"; ") {
		t.Errorf("reason = %q, want it to start as %q", refused.Reason, want[:60])
	}
	if f := h.firings(hook.ID); len(f) != 1 || f[0].Outcome != "refused" || f[0].Reason != refused.Reason {
		t.Errorf("firings = %+v", f)
	}
	if n := r.releaseRuns(); n != 0 {
		t.Errorf("%d runs created", n)
	}

	trig := h.switchOn(h.starter, "new-backend")
	h.poll() // the baseline
	h.lister.set("1.0.2", "1.0.1")
	h.pollLater()
	f := h.firings(trig.ID)
	if len(f) == 0 || f[0].Outcome != "refused" || !strings.HasPrefix(f[0].Reason, "the job's requires rule is not met: "+qaHeader) {
		t.Fatalf("a new version nobody ran in qa is refused: %+v", f)
	}
	if n := r.releaseRuns(); n != 0 {
		t.Errorf("%d runs created", n)
	}
}

func TestRequiresRerunOfFailedServicesIsCheckedLikeAnyRun(t *testing.T) {
	r := newRequiresHarness(t, harnessOptions{})
	r.require()
	qa := r.seedQA("s1")
	run, err := r.createRelease("s1")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	r.advance(run.ID)
	r.endRun(run.ID, "failed")
	r.setLeg(r.stepLeg(run.ID, "deploy", "s1").ID, "failed")
	if _, err := r.eng.CreateRerun(context.Background(), r.starter, run.ID, "web", false); err != nil {
		t.Fatalf("the rerun while qa stands: %v", err)
	}
	// qa's run is restored meanwhile: the re-run is refused with the same lines as any run.
	restore := r.restoreOf(qa, "running", true, "s1")
	_, err = r.eng.CreateRerun(context.Background(), r.starter, run.ID, "web", false)
	wantRefusal(t, err, qaHeader, fmt.Sprintf("s1 1.0: run #%d in qa-01 was restored by run #%d", qa.ID, restore.ID))
}

func TestRequiresRunJobChildIsCheckedWhenTheTreeIsPlanned(t *testing.T) {
	r := newRequiresHarness(t, harnessOptions{steps: runJobParentSteps()})
	child := childJob("child", "s5", "s6")
	child.Requires = []spec.Requirement{qaEntry()}
	r.addJob(child, r.folderID)
	r.seedQA("s1") // the parent's own services are not under a rule

	_, err := r.createRelease("s1")
	prefix := "job child (step child): "
	wantRefusal(t, err, prefix+qaHeader, prefix+noQA("s5"), prefix+noQA("s6"))
	if n := r.releaseRuns(); n != 0 {
		t.Errorf("%d runs were created", n)
	}

	r.seedQA("s5", "s6")
	if _, err := r.createRelease("s1"); err != nil {
		t.Fatalf("Create with qa run for the child's services: %v", err)
	}
}

func TestRequiresTheParentsQueueCheckRepeatsTheChildsRule(t *testing.T) {
	r := newRequiresHarness(t, harnessOptions{steps: runJobParentSteps()})
	child := childJob("child", "s5")
	child.Requires = []spec.Requirement{qaEntry()}
	r.addJob(child, r.folderID)
	qa := r.seedQA("s5")
	run := r.planned(r.starter, "s1")
	restore := r.restoreOf(qa, "planned", false, "s5")

	if err := r.eng.Start(context.Background(), r.starter, run.ID); err != nil {
		t.Fatalf("Start: %v", err)
	}
	ended := r.expectState(run.ID, "failed")
	want := fmt.Sprintf("No longer allowed by requires: job child (step child): s5 1.0: run #%d in qa-01 was restored by run #%d", qa.ID, restore.ID)
	if ended.EndReason != want {
		t.Errorf("end reason = %q, want %q", ended.EndReason, want)
	}
}

func TestRequiresAPlannedRunStartedLaterIsCheckedAgainAndEndsFailed(t *testing.T) {
	r := newRequiresHarness(t, harnessOptions{})
	r.require()
	qa := r.seedQA("s1", "s2")
	run := r.planned(r.starter, "s1", "s2")
	// An hour later a restore of qa's run exists for s2 only.
	r.clock.Advance(time.Hour)
	restore := r.restoreOf(qa, "queued", false, "s2")

	if err := r.eng.Start(context.Background(), r.starter, run.ID); err != nil {
		t.Fatalf("Start: %v", err)
	}
	ended := r.expectState(run.ID, "failed")
	want := fmt.Sprintf("No longer allowed by requires: s2 1.0: run #%d in qa-01 was restored by run #%d", qa.ID, restore.ID)
	if ended.EndReason != want {
		t.Errorf("end reason = %q, want %q", ended.EndReason, want)
	}
	if locks := r.locks(run.ID); len(locks) != 0 {
		t.Errorf("locks held after the end: %v", locks)
	}
	for _, l := range r.legs(run.ID) {
		if l.Kind == "revalidate" || l.State == "queued" && l.Kind == "step" {
			t.Errorf("leg %+v was started", l)
		}
	}
	entries := r.audits("run.fail_requires")
	if len(entries) != 1 || entries[0].TargetID != fmt.Sprint(run.ID) || entries[0].ActorID != nil {
		t.Errorf("audit run.fail_requires = %+v, want one system entry for the run", entries)
	}
	if !strings.Contains(strings.Join(r.runLines(run.ID), "\n"), "No longer allowed by requires") {
		t.Errorf("run lines %q do not say why", r.runLines(run.ID))
	}
}

func TestRequiresAnApprovedRunWhoseRequiredRunWasRestoredEndsAtApproval(t *testing.T) {
	r := newRequiresHarness(t, harnessOptions{approvalFor: []string{testLabel}})
	r.require()
	qa := r.seedQA("s1")
	run := r.waitingRun(r.starter, "s1")
	// The restore is created between the run's creation and its approval.
	restore := r.restoreOf(qa, "planned", false, "s1")

	if err := r.eng.Approve(context.Background(), r.approver, run.ID, r.run(run.ID).ManifestID, ""); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	r.advance(run.ID) // the approved run is queued; the orchestrator advances it
	ended := r.expectState(run.ID, "failed")
	want := fmt.Sprintf("No longer allowed by requires: s1 1.0: run #%d in qa-01 was restored by run #%d", qa.ID, restore.ID)
	if ended.EndReason != want {
		t.Errorf("end reason = %q, want %q", ended.EndReason, want)
	}
}

func TestRequiresANewerFailedAttemptThatIsAlreadyFinalBlocksAtTheQueue(t *testing.T) {
	r := newRequiresHarness(t, harnessOptions{})
	r.require()
	r.seedQA("s1")
	run := r.planned(r.starter, "s1")
	later := r.seed(qaOne, "failed", 0, qaLeg("s1", "failed"))

	if err := r.eng.Start(context.Background(), r.starter, run.ID); err != nil {
		t.Fatalf("Start: %v", err)
	}
	ended := r.expectState(run.ID, "failed")
	if want := fmt.Sprintf("No longer allowed by requires: s1 1.0: run #%d in qa-01 did not succeed for it (failed)", later.ID); ended.EndReason != want {
		t.Errorf("end reason = %q, want %q", ended.EndReason, want)
	}
}

func TestRequiresStillMetAtTheQueueRewritesRequiresMetAndRuns(t *testing.T) {
	r := newRequiresHarness(t, harnessOptions{})
	r.require()
	first := r.seedQA("s1")
	run := r.planned(r.starter, "s1")
	// qa ran again, in the other environment, before the run started: the newest qualifying run is pinned.
	second := r.seed(qaTwo, "succeeded", time.Minute, qaLeg("s1", "succeeded"))

	if err := r.eng.Start(context.Background(), r.starter, run.ID); err != nil {
		t.Fatalf("Start: %v", err)
	}
	r.expectState(run.ID, "running")
	got := r.metOf(run.ID)
	if len(got) != 1 || got[0].RunID != second.ID || got[0].Environment != qaTwo {
		t.Errorf("requires_met = %+v, want run %d (first was %d)", got, second.ID, first.ID)
	}
}

func TestRequiresTheQueueCheckReadsThePinnedJobNotTheCurrentFile(t *testing.T) {
	t.Run("removing requires does not release a queued run", func(t *testing.T) {
		r := newRequiresHarness(t, harnessOptions{})
		r.require()
		qa := r.seedQA("s1")
		run := r.planned(r.starter, "s1")
		r.restoreOf(qa, "running", true, "s1")
		r.job.Requires = nil
		r.saveJobOf(r.sourceID, r.job, "jobcommit-lifted")

		if err := r.eng.Start(context.Background(), r.starter, run.ID); err != nil {
			t.Fatalf("Start: %v", err)
		}
		r.expectState(run.ID, "failed")
	})
	t.Run("adding requires does not catch a run that was created without", func(t *testing.T) {
		r := newRequiresHarness(t, harnessOptions{})
		run := r.planned(r.starter, "s1")
		r.require()

		if err := r.eng.Start(context.Background(), r.starter, run.ID); err != nil {
			t.Fatalf("Start: %v", err)
		}
		r.expectState(run.ID, "running")
	})
}

// ---- restore is never blocked --------------------------------------------------

func TestRequiresNeverBlocksARestore(t *testing.T) {
	r := newRequiresHarness(t, harnessOptions{})
	r.require()
	qa := r.seedQA("s1")
	source := r.finishedRun("succeeded", []manifest.Service{restoreService("s1")}, map[string]string{"s1": "update-service"})
	// qa's run is restored since: a run of this job could not start today, and the
	// source run pinned the job with its requires entry.
	r.restoreOf(qa, "running", true, "s1")
	if _, err := r.createRelease("s1"); err == nil {
		t.Fatal("a deploy is refused, or the test proves nothing")
	}

	restore, err := r.eng.CreateRestore(context.Background(), r.starter, source.ID, nil, "web", false)
	if err != nil {
		t.Fatalf("CreateRestore: %v", err)
	}
	r.advance(restore.ID)
	restored := restoreService("s1")
	restored.TargetTaskDefinition = restored.PreviousTaskDefinition
	m := manifest.Manifest{
		RunID: restore.ID, RestoreOf: source.ID, Environment: testEnvironment, Label: testLabel, AWSAccount: testAWSAccount,
		InventoryCommit: "inv-commit", JobCommit: "job-commit", Services: []manifest.Service{restored}, Checks: []manifest.Check{},
	}
	m.ID = manifest.Identity(m)
	r.settleResolve(restore.ID, "succeeded", m)
	r.advance(restore.ID)
	r.expectState(restore.ID, "planned")
	if err := r.eng.Start(context.Background(), r.starter, restore.ID); err != nil {
		t.Fatalf("Start of the restore: %v", err)
	}
	got := r.run(restore.ID)
	if got.State != "running" || strings.Contains(got.EndReason, "requires") || string(got.RequiresMet) != "[]" {
		t.Errorf("restore = %q (%s), want it running, never checked by requires", got.State, got.EndReason)
	}
	if n := len(r.audits("run.fail_requires")); n != 0 {
		t.Errorf("%d run.fail_requires entries", n)
	}
}

func TestRequiresNeverBlocksTheAutomaticRestoreOfAFailedRun(t *testing.T) {
	opts := harnessOptions{steps: onFailureOrdinarySteps(), onFailure: &spec.OnFailure{Restore: true}}
	r := newRequiresHarness(t, opts)
	r.require()
	qa := r.seedQA("s1")
	run := r.runningWithPlan("s1")
	// qa's run is restored while the run runs: a new run of the job could not start now.
	r.restoreOf(qa, "running", true, "s1")
	r.failDeploy(run.ID, "s1")
	r.expectState(run.ID, "failed")

	restores := r.restoresOf(run.ID)
	if len(restores) != 1 {
		t.Fatalf("%d restore runs, want 1", len(restores))
	}
	restore := restores[0]
	r.advance(restore.ID)
	restored := restoreService("s1")
	restored.TargetTaskDefinition = restored.PreviousTaskDefinition
	m := manifest.Manifest{
		RunID: restore.ID, RestoreOf: run.ID, Environment: testEnvironment, Label: testLabel, AWSAccount: testAWSAccount,
		InventoryCommit: "inv-commit", JobCommit: "job-commit", Services: []manifest.Service{restored}, Checks: []manifest.Check{},
	}
	m.ID = manifest.Identity(m)
	r.settleResolve(restore.ID, "succeeded", m)
	r.advance(restore.ID)
	r.advance(restore.ID)
	got := r.run(restore.ID)
	if got.State != "running" {
		t.Errorf("automatic restore is %q (%s, wait %q), want running: it is never checked by requires", got.State, got.EndReason, got.WaitReason)
	}
}

// ---- who counts as satisfying --------------------------------------------------

func TestRequiresHonoursPerServiceVersionOverrides(t *testing.T) {
	r := newRequiresHarness(t, harnessOptions{})
	r.require()
	r.seedQA("s1")
	r.seed(qaOne, "succeeded", time.Hour, store.Leg{Service: "s2", Version: "2.0", State: "succeeded"})
	sel := Selection{"g": {Version: "1.0", Services: map[string]string{"s1": "", "s2": "2.0"}}}
	if _, err := r.eng.Create(context.Background(), r.starter, r.sourceID, testEnvironment, sel, "web", false); err != nil {
		t.Fatalf("s1 at the group's version and s2 at its override are both in qa: %v", err)
	}
	sel = Selection{"g": {Version: "1.0", Services: map[string]string{"s1": "", "s2": ""}}}
	_, err := r.eng.Create(context.Background(), r.starter, r.sourceID, testEnvironment, sel, "web", false)
	wantRefusal(t, err, qaHeader, noQA("s2"))
}

func TestRequiresAServiceInTwoGroupsNeedsEachVersion(t *testing.T) {
	r := newRequiresHarness(t, harnessOptions{steps: []spec.Step{
		{Name: "deploy", Use: "ecs-deploy", Group: "g"},
		{Name: "again", Use: "ecs-deploy", Group: "h", Needs: []spec.Need{{Step: "deploy", Scope: "service"}}},
	}})
	r.job.Groups = append(r.job.Groups, spec.Group{ID: "h", Services: []string{"s1"}})
	r.require()
	r.seedQA("s1")
	sel := Selection{"g": {Version: "1.0", Services: map[string]string{"s1": ""}}, "h": {Version: "1.1", Services: map[string]string{"s1": ""}}}
	_, err := r.eng.Create(context.Background(), r.starter, r.sourceID, testEnvironment, sel, "web", false)
	wantRefusal(t, err, qaHeader, "s1 1.1: no run of deploy-backends in qa has deployed it")
}

func TestRequiresARunWhereTheServiceHadLegsAtTwoVersionsOnlyQualifiesIfAllSucceeded(t *testing.T) {
	r := newRequiresHarness(t, harnessOptions{})
	r.require()
	mixed := r.seed(qaOne, "partially_succeeded", time.Hour, qaLeg("s1", "succeeded"), store.Leg{Service: "s1", Version: "1.1", State: "failed"})
	_, err := r.createRelease("s1")
	wantRefusal(t, err, qaHeader, fmt.Sprintf("s1 1.0: run #%d in qa-01 did not succeed for it (partially succeeded)", mixed.ID))
}

func TestRequiresReadsTheLabelOfAnEnvironmentFromTodaysInventory(t *testing.T) {
	r := newRequiresHarness(t, harnessOptions{})
	r.require()
	qa := r.seedQA("s1")
	if _, err := r.createRelease("s1"); err != nil {
		t.Fatalf("while qa-01 is labelled qa: %v", err)
	}
	var inv spec.Inventory
	if err := json.Unmarshal(r.snapshot.Inventory, &inv); err != nil {
		t.Fatal(err)
	}
	for i := range inv.Environments {
		if inv.Environments[i].Name == qaOne {
			inv.Environments[i].Label = "dev"
		}
	}
	if _, err := store.ActivateSnapshot(context.Background(), r.pool, "invcommit-relabel", mustJSON(t, inv), nil, r.clock.Now()); err != nil {
		t.Fatalf("ActivateSnapshot: %v", err)
	}
	_, err := r.createRelease("s1")
	wantRefusal(t, err, qaHeader, noQA("s1"))
	_ = qa
}

func TestRequiresMatchesTheRequiredJobBySourceNotByIDText(t *testing.T) {
	r := newRequiresHarness(t, harnessOptions{})
	qa := r.seedQA("s1")
	// The job is renamed: its source keeps the runs, which still say the old id.
	renamed := r.requiredJob
	renamed.ID = "deploy-services"
	r.saveJobOf(r.requiredSourceID, renamed, "jobcommit-renamed")
	entry := qaEntry()
	entry.Job = "deploy-services"
	r.require(entry)
	run, err := r.createRelease("s1")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if got := r.metOf(run.ID); len(got) != 1 || got[0].RunID != qa.ID || got[0].Job != "deploy-services" {
		t.Errorf("requires_met = %+v", got)
	}
}

func TestRequiresEntryNamingAnEnvironmentIgnoresOthersOfTheLabel(t *testing.T) {
	r := newRequiresHarness(t, harnessOptions{})
	entry := qaEntry()
	entry.Label, entry.Environment = "", qaTwo
	r.require(entry)
	r.seedQA("s1") // in qa-01
	_, err := r.createRelease("s1")
	wantRefusal(t, err, "This run needs deploy-backends to have succeeded in qa-02 first (requires):", "s1 1.0: no run of deploy-backends in qa-02 has deployed it")
}

func TestRequiresWithoutAVersionWantsTheNewestRunToHaveSucceededInTime(t *testing.T) {
	r := newRequiresHarness(t, harnessOptions{})
	entry := spec.Requirement{Job: "deploy-backends", Label: "qa", WhenLabels: []string{testLabel}, Within: time.Hour, WithinText: "1h"}
	r.require(entry)
	head := "This run needs a run of deploy-backends in qa that succeeded in the last 1h (requires): "
	_, err := r.createRelease("s1")
	wantRefusal(t, err, head+"there is none.")

	old := r.seed(qaOne, "succeeded", 3*time.Hour, qaLeg("s1", "succeeded"))
	_, err = r.createRelease("s1")
	wantRefusal(t, err, head+fmt.Sprintf("the newest, run #%d, finished 3h ago.", old.ID))

	fresh := r.seed(qaOne, "succeeded", 10*time.Minute)
	run, err := r.createRelease("s1")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if got := r.metOf(run.ID); len(got) != 1 || got[0].RunID != fresh.ID || got[0].Service != "" {
		t.Errorf("requires_met = %+v", got)
	}
	if line := fmt.Sprintf("Allowed by requires: run #%d of deploy-backends in qa-01.", fresh.ID); !strings.Contains(strings.Join(r.runLines(run.ID), "\n"), line) {
		t.Errorf("run lines %q lack %q", r.runLines(run.ID), line)
	}
}

func TestRequiresSeveralEntriesMustAllBeMet(t *testing.T) {
	r := newRequiresHarness(t, harnessOptions{})
	other := qaEntry()
	other.Job, other.Within, other.WithinText, other.SameVersion = "backup", 0, "", false
	other.Label = "qa"
	r.addJob(childJob("backup", "s1"), r.folderID)
	r.require(qaEntry(), other)
	r.seedQA("s1")
	_, err := r.createRelease("s1")
	// The second entry needs a run of the backup job, which never ran.
	wantRefusal(t, err, "This run needs a run of backup in qa that succeeded (requires): there is none.")
}

// ---- the versions listing -----------------------------------------------------

func TestRequiresVerdictsAnswerWithOneVerdictPerServiceAndTag(t *testing.T) {
	r := newRequiresHarness(t, harnessOptions{})
	r.require()
	ok := r.seedQA("s1")
	old := r.seed(qaTwo, "succeeded", 9*24*time.Hour, store.Leg{Service: "s1", Version: "0.9", State: "succeeded"})
	var inv spec.Inventory
	if err := json.Unmarshal(r.snapshot.Inventory, &inv); err != nil {
		t.Fatal(err)
	}

	got, err := r.eng.RequiresVerdicts(context.Background(), r.pool, r.job, r.sourceID, testEnvironment, inv,
		map[string][]string{"s1": {"1.0", "0.9", "0.8"}, "s2": {"1.0"}})
	if err != nil {
		t.Fatalf("RequiresVerdicts: %v", err)
	}
	if want := []string{"Only versions that deploy-backends finished in qa can run here."}; strings.Join(got.Notes, "|") != strings.Join(want, "|") {
		t.Errorf("notes = %q", got.Notes)
	}
	s1 := got.Verdicts["s1"]
	if !s1["1.0"].OK || s1["1.0"].Reason != "" {
		t.Errorf("s1 1.0 = %+v, want ok (run %d)", s1["1.0"], ok.ID)
	}
	if want := fmt.Sprintf("run #%d in qa-02 succeeded 9 days ago; the limit is 7d", old.ID); s1["0.9"].OK || s1["0.9"].Reason != want {
		t.Errorf("s1 0.9 = %+v, want %q", s1["0.9"], want)
	}
	if want := "no run of deploy-backends in qa has deployed it"; s1["0.8"].OK || s1["0.8"].Reason != want {
		t.Errorf("s1 0.8 = %+v", s1["0.8"])
	}
	if v := got.Verdicts["s2"]["1.0"]; v.OK || v.Reason == "" {
		t.Errorf("s2 1.0 = %+v", v)
	}
}

func TestRequiresVerdictsAreEmptyWhenNoSameVersionEntryApplies(t *testing.T) {
	r := newRequiresHarness(t, harnessOptions{})
	var inv spec.Inventory
	if err := json.Unmarshal(r.snapshot.Inventory, &inv); err != nil {
		t.Fatal(err)
	}
	for name, job := range map[string]func(){
		"no entries":    func() { r.require() },
		"another label": func() { e := qaEntry(); e.WhenLabels = []string{"prod"}; r.require(e) },
		"without a version": func() {
			r.require(spec.Requirement{Job: "deploy-backends", Label: "qa", WhenLabels: []string{testLabel}, Within: time.Hour, WithinText: "1h"})
		},
	} {
		r.job.Requires = nil
		if name != "no entries" {
			job()
		}
		got, err := r.eng.RequiresVerdicts(context.Background(), r.pool, r.job, r.sourceID, testEnvironment, inv, map[string][]string{"s1": {"1.0"}})
		if err != nil || got.Verdicts != nil || len(got.Notes) != 0 {
			t.Errorf("%s: annotation = %+v, %v; want none", name, got, err)
		}
	}
}

func TestRequiresRerunDoesNotCheckAChildItLeavesOut(t *testing.T) {
	r := newRequiresHarness(t, harnessOptions{steps: runJobParentSteps()})
	child := childJob("child", "s5")
	child.Requires = []spec.Requirement{qaEntry()}
	qa := r.seedQA("s5")
	parent, started := r.childStarted(child)
	r.finishChild(started.ID, "succeeded")
	r.advance(parent.ID)
	r.setLeg(r.stepLeg(parent.ID, "deploy", "s1").ID, "failed")
	r.endRun(parent.ID, "failed")
	// The child's window lapses (its required run is restored): the re-run does not start the child again.
	r.restoreOf(qa, "running", true, "s5")
	again, err := r.eng.CreateRerun(context.Background(), r.starter, parent.ID, "web", false)
	if err != nil {
		t.Fatalf("a re-run that leaves the child out is not held by its rule: %v", err)
	}
	if tree := r.treeOf(again.ID); len(tree) != 0 {
		t.Errorf("tree = %+v, want the succeeded child left out", tree)
	}
}

func TestRequiresAChildThatNoLongerBuildsEndsTheRunAtTheQueue(t *testing.T) {
	r := newRequiresHarness(t, harnessOptions{steps: runJobParentSteps()})
	child := childJob("child", "s5")
	child.Requires = []spec.Requirement{qaEntry()}
	r.addJob(child, r.folderID)
	r.seedQA("s5")
	run := r.planned(r.starter, "s1")
	// The pinned selection of the child names a service that is not in its group.
	if _, err := r.pool.Exec(context.Background(), `UPDATE runs SET tree = replace(tree::text, '"s5"', '"nosuch"')::jsonb WHERE id = $1`, run.ID); err != nil {
		t.Fatal(err)
	}
	if err := r.eng.Start(context.Background(), r.starter, run.ID); err != nil {
		t.Fatalf("Start: %v", err)
	}
	ended := r.expectState(run.ID, "failed")
	if !strings.HasPrefix(ended.EndReason, "No longer allowed by requires: job child (step child): could not check the rule") {
		t.Errorf("end reason = %q", ended.EndReason)
	}
}
