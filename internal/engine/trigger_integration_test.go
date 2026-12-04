//go:build integration

package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/versions"
)

// fakeLister answers with the versions it holds for the job's one group, and
// counts the listings.
type fakeLister struct {
	mu       sync.Mutex
	versions []string // newest first
	err      error
	calls    int
	// onList runs while a listing is in progress, as a slow listing leaves time for others to act.
	onList func()
}

func (f *fakeLister) ForJob(_ context.Context, job spec.Job, _ spec.Inventory, _ string) (versions.JobVersions, error) {
	if f.onList != nil {
		f.onList()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return versions.JobVersions{}, f.err
	}
	out := versions.JobVersions{Groups: map[string]versions.GroupVersions{}}
	for _, group := range job.Groups {
		out.Groups[group.ID] = versions.GroupVersions{Common: append([]string{}, f.versions...), Services: map[string][]versions.Version{}, Unavailable: map[string]string{}}
	}
	return out, nil
}

func (f *fakeLister) set(v ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.versions = v
}

// triggerHarness is a harness whose job declares triggers and whose engine lists versions with a fake.
type triggerHarness struct {
	*harness
	lister *fakeLister
}

func newTriggerHarness(t *testing.T, opts harnessOptions) *triggerHarness {
	t.Helper()
	h := newHarness(t, opts)
	lister := &fakeLister{versions: []string{"1.0.1"}}
	h.eng.versions = lister
	h.job.Triggers = []spec.Trigger{
		{Name: "new-backend", On: spec.TriggerNewVersion, Group: "g", Environment: testEnvironment},
		{Name: "from-pipeline", On: spec.TriggerWebhook, Environment: testEnvironment, Secret: "k"},
	}
	th := &triggerHarness{harness: h, lister: lister}
	th.saveJob()
	return th
}

func (h *triggerHarness) saveJob() {
	h.t.Helper()
	if err := store.SaveJobGood(context.Background(), h.pool, h.sourceID, mustJSON(h.t, h.job), "", h.job.ID, h.job.Title, "jobcommit2", h.clock.Now()); err != nil {
		h.t.Fatalf("SaveJobGood: %v", err)
	}
}

func (h *triggerHarness) switchOn(owner auth.Principal, name string) store.Trigger {
	h.t.Helper()
	declared, ok := h.job.Trigger(name)
	if !ok {
		h.t.Fatalf("no trigger %s", name)
	}
	on, err := store.SwitchOnTrigger(context.Background(), h.pool, store.Trigger{
		JobSourceID: h.sourceID, Name: name, Kind: declared.On, Definition: declared.Definition(h.job), Environment: declared.Environment, OwnerID: owner.UserID,
	}, h.clock.Now())
	if err != nil {
		h.t.Fatalf("SwitchOnTrigger: %v", err)
	}
	return on
}

func (h *triggerHarness) poll() {
	h.t.Helper()
	if err := h.eng.PollTriggers(context.Background()); err != nil {
		h.t.Fatalf("PollTriggers: %v", err)
	}
}

// pollLater moves the clock past the poll interval and polls.
func (h *triggerHarness) pollLater() {
	h.clock.Advance(TriggerPollEvery + time.Second)
	h.poll()
}

func (h *triggerHarness) trigger(id int64) store.Trigger {
	h.t.Helper()
	got, err := store.GetTrigger(context.Background(), h.pool, id)
	if err != nil {
		h.t.Fatalf("GetTrigger: %v", err)
	}
	return got
}

func (h *triggerHarness) firings(id int64) []store.TriggerFiring {
	h.t.Helper()
	f, err := store.ListTriggerFirings(context.Background(), h.pool, id, 50)
	if err != nil {
		h.t.Fatalf("ListTriggerFirings: %v", err)
	}
	return f
}

func (h *triggerHarness) runs() int {
	h.t.Helper()
	var n int
	if err := h.pool.QueryRow(context.Background(), "SELECT count(*) FROM runs").Scan(&n); err != nil {
		h.t.Fatal(err)
	}
	return n
}

func TestSwitchingOnStartsNothingAndANewVersionStartsOneRunAsTheOwner(t *testing.T) {
	h := newTriggerHarness(t, harnessOptions{})
	trig := h.switchOn(h.starter, "new-backend")

	h.poll() // the first look records what exists
	if h.runs() != 0 || h.trigger(trig.ID).Baseline == nil {
		t.Fatalf("switching on must record the baseline and start nothing: runs=%d", h.runs())
	}
	h.pollLater()
	if h.runs() != 0 {
		t.Fatal("a look that finds nothing new starts nothing")
	}

	h.lister.set("1.0.2", "1.0.1")
	h.pollLater()
	f := h.firings(trig.ID)
	if len(f) != 1 || f[0].Outcome != "created" || f[0].RunID == nil || f[0].Detail != "version 1.0.2" {
		t.Fatalf("firings = %+v", f)
	}
	run := h.run(*f[0].RunID)
	if run.Via != "trigger" || run.RequestedBy != h.starter.UserID || run.TriggerID == nil || *run.TriggerID != trig.ID || !run.AutoStart {
		t.Errorf("run = via %q requested_by %d trigger %v", run.Via, run.RequestedBy, run.TriggerID)
	}
	if !strings.Contains(string(run.Selection), `"1.0.2"`) {
		t.Errorf("selection = %s, want version 1.0.2", run.Selection)
	}
	if h.trigger(trig.ID).LastRunID == nil {
		t.Error("the trigger keeps the run it started")
	}
}

func TestAFloodOfVersionsMakesOneRunAndSkipsTheRest(t *testing.T) {
	h := newTriggerHarness(t, harnessOptions{})
	trig := h.switchOn(h.starter, "new-backend")
	h.poll()
	h.lister.set("1.0.4", "1.0.3", "1.0.2", "1.0.1")
	h.pollLater()

	if h.runs() != 1 {
		t.Fatalf("runs = %d, want 1", h.runs())
	}
	created, skipped := 0, 0
	for _, f := range h.firings(trig.ID) {
		switch f.Outcome {
		case "created":
			created++
		case "skipped":
			skipped++
		}
	}
	if created != 1 || skipped != 2 {
		t.Errorf("created %d skipped %d, want 1 and 2", created, skipped)
	}
	h.pollLater()
	if h.runs() != 1 {
		t.Error("a version that was started or skipped is never started again")
	}
}

func TestNewVersionWaitsForTheUnfinishedRunAndNewerOnesReplaceIt(t *testing.T) {
	h := newTriggerHarness(t, harnessOptions{})
	trig := h.switchOn(h.starter, "new-backend")
	h.poll()
	h.lister.set("1.0.2", "1.0.1")
	h.pollLater()
	first := *h.firings(trig.ID)[0].RunID

	h.lister.set("1.0.4", "1.0.3", "1.0.2", "1.0.1")
	h.pollLater()
	if h.runs() != 1 || h.trigger(trig.ID).Pending != "1.0.4" {
		t.Fatalf("while the run is open the newest version waits: runs=%d pending=%q", h.runs(), h.trigger(trig.ID).Pending)
	}
	h.lister.set("1.0.5", "1.0.4", "1.0.3", "1.0.2", "1.0.1")
	h.pollLater()
	if got := h.trigger(trig.ID).Pending; got != "1.0.5" {
		t.Fatalf("a newer version replaces the waiting one, pending = %q", got)
	}

	if _, err := h.pool.Exec(context.Background(), "UPDATE runs SET state = 'failed' WHERE id = $1", first); err != nil {
		t.Fatal(err)
	}
	h.pollLater()
	if h.runs() != 2 || h.trigger(trig.ID).Pending != "" {
		t.Fatalf("once the run is final the waiting version starts: runs=%d pending=%q", h.runs(), h.trigger(trig.ID).Pending)
	}
	if run := h.run(*h.trigger(trig.ID).LastRunID); !strings.Contains(string(run.Selection), `"1.0.5"`) {
		t.Errorf("selection = %s", run.Selection)
	}
	// The failed first run does not bring its version back.
	h.pollLater()
	if h.runs() != 2 {
		t.Error("a failed run's version must not start again")
	}
}

func TestAFiringIsRefusedWhenTheOwnerMayNoLongerRunTheJob(t *testing.T) {
	h := newTriggerHarness(t, harnessOptions{})
	trig := h.switchOn(h.stranger, "new-backend") // holds no run permission
	h.poll()
	h.lister.set("1.0.2", "1.0.1")
	h.pollLater()

	f := h.firings(trig.ID)
	if h.runs() != 0 || len(f) != 1 || f[0].Outcome != "refused" || !strings.Contains(f[0].Reason, "no longer allowed") {
		t.Fatalf("runs=%d firings=%+v", h.runs(), f)
	}
	if got := h.trigger(trig.ID); got.Pending != "" {
		t.Errorf("a refused version is dropped, pending = %q", got.Pending)
	}
}

func TestApprovalIsNeverSkipped(t *testing.T) {
	h := newTriggerHarness(t, harnessOptions{approvalFor: []string{testLabel}})
	trig := h.switchOn(h.starter, "new-backend")
	h.poll()
	h.lister.set("1.0.2", "1.0.1")
	h.pollLater()
	if f := h.firings(trig.ID); h.runs() != 0 || len(f) != 1 || f[0].Outcome != "refused" || !strings.Contains(f[0].Reason, "needs approval") {
		t.Fatalf("without allow_approval a needs-approval job is refused: runs=%d %+v", h.runs(), f)
	}

	h.job.Triggers[0].AllowApproval = true
	h.saveJob()
	allowed := h.switchOn(h.starter, "new-backend")
	h.poll()
	h.lister.set("1.0.3", "1.0.2", "1.0.1")
	h.pollLater()
	f := h.firings(allowed.ID)
	if len(f) == 0 || f[0].Outcome != "created" {
		t.Fatalf("firings = %+v", f)
	}
	if run := h.run(*f[0].RunID); !run.ApprovalRequired {
		t.Error("the run created by a trigger that allows approval still waits for approval")
	}
}

func TestAChangedDefinitionStopsFiringUntilSwitchedOnAgain(t *testing.T) {
	h := newTriggerHarness(t, harnessOptions{})
	trig := h.switchOn(h.starter, "new-backend")
	h.poll()
	h.job.Triggers[0].Match = `^1\..*`
	h.saveJob()
	h.lister.set("1.0.2", "1.0.1")
	h.pollLater()
	got := h.trigger(trig.ID)
	if h.runs() != 0 || got.State != "off" || got.OffReason == "" {
		t.Fatalf("a changed trigger is switched off without firing: runs=%d %+v", h.runs(), got)
	}
}

func TestAGroupRenamedThroughAnIncludeSwitchesTheTriggerOffAtSync(t *testing.T) {
	h := newTriggerHarness(t, harnessOptions{})
	trig := h.switchOn(h.starter, "new-backend")
	before := h.job.Triggers[0].Definition(h.job)
	h.job.Groups[0].Services = h.job.Groups[0].Services[:3] // the group's services changed under the trigger
	if after := h.job.Triggers[0].Definition(h.job); after == before {
		t.Fatal("the definition must follow the group's services")
	}
	changed, err := store.ReconcileTriggers(context.Background(), h.pool, h.sourceID, []store.TriggerDefinition{{
		Name: "new-backend", Kind: spec.TriggerNewVersion, Fingerprint: h.job.Triggers[0].Definition(h.job)}})
	if err != nil || len(changed) != 1 || h.trigger(trig.ID).State != "off" {
		t.Fatalf("changed = %+v, %v, state %s", changed, err, h.trigger(trig.ID).State)
	}
}

func TestABrokenSourceBacksOffAndShowsItsError(t *testing.T) {
	h := newTriggerHarness(t, harnessOptions{})
	trig := h.switchOn(h.starter, "new-backend")
	h.lister.err = errors.New("AccessDenied")
	h.poll()
	first, firstAt := h.trigger(trig.ID), h.clock.Now()
	if first.PollError == "" || first.PollFailures != 1 || h.runs() != 0 {
		t.Fatalf("trigger = %+v", first)
	}
	h.clock.Advance(first.NextPollAt.Sub(h.clock.Now()) + time.Second)
	secondAt := h.clock.Now()
	h.poll()
	second := h.trigger(trig.ID)
	if second.PollFailures != 2 || second.NextPollAt.Sub(secondAt).Round(time.Second) <= first.NextPollAt.Sub(firstAt).Round(time.Second) {
		t.Errorf("the wait must grow: %v after one failure, %v after two", first.NextPollAt.Sub(firstAt), second.NextPollAt.Sub(secondAt))
	}
	h.lister.err = nil
	h.clock.Advance(time.Hour)
	h.poll()
	if got := h.trigger(trig.ID); got.PollError != "" || got.PollFailures != 0 {
		t.Errorf("a good look clears the error: %+v", got)
	}
}

func TestListingsAreSharedAndTwoOrchestratorsDoNotBothFire(t *testing.T) {
	h := newTriggerHarness(t, harnessOptions{})
	h.job.Triggers = append(h.job.Triggers, spec.Trigger{Name: "second", On: spec.TriggerNewVersion, Group: "g", Environment: testEnvironment})
	h.saveJob()
	a := h.switchOn(h.starter, "new-backend")
	b := h.switchOn(h.starter, "second")
	h.poll()
	if h.lister.calls != 1 {
		t.Errorf("two triggers on one job and environment list once, listed %d times", h.lister.calls)
	}
	h.lister.set("1.0.2", "1.0.1")
	h.clock.Advance(TriggerPollEvery + time.Second)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = h.eng.PollTriggers(context.Background())
		}()
	}
	wg.Wait()
	if len(h.firings(a.ID)) != 1 || len(h.firings(b.ID)) != 1 {
		t.Errorf("each trigger fires once however many orchestrators look: %d and %d firings", len(h.firings(a.ID)), len(h.firings(b.ID)))
	}
}

func TestWebhookFireCreatesARunAsTheOwnerAndCannotChangeWhatItRuns(t *testing.T) {
	h := newTriggerHarness(t, harnessOptions{})
	hook := h.switchOn(h.starter, "from-pipeline")

	run, err := h.eng.FireWebhook(context.Background(), hook.ID, WebhookFire{Versions: map[string]string{"g": "1.0.9"}})
	if err != nil {
		t.Fatalf("FireWebhook: %v", err)
	}
	if run.Via != "trigger" || run.RequestedBy != h.starter.UserID || run.Environment != testEnvironment || run.JobSourceID != h.sourceID {
		t.Errorf("run = %+v", run)
	}

	// A group the job lacks, a version that breaks the pattern, and an input the job lacks are all refused and recorded.
	for name, fire := range map[string]WebhookFire{
		"unknown group":   {Versions: map[string]string{"nope": "1.0.9"}},
		"bad version":     {Versions: map[string]string{"g": "latest"}},
		"unknown input":   {Versions: map[string]string{"g": "1.0.9"}, Inputs: map[string]string{"environment": "prod"}},
		"missing version": {},
	} {
		_, err := h.eng.FireWebhook(context.Background(), hook.ID, fire)
		var refused *TriggerRefusedError
		if !errors.As(err, &refused) {
			t.Errorf("%s: err = %v, want a refusal", name, err)
		}
	}
	if h.runs() != 1 {
		t.Errorf("only the first request may create a run, runs = %d", h.runs())
	}
	if f := h.firings(hook.ID); len(f) != 5 || f[0].Outcome != "refused" {
		t.Errorf("every refusal is recorded: %+v", f)
	}
}

func TestWebhookFireIsRefusedForAnOffTriggerAndAChangedDefinition(t *testing.T) {
	h := newTriggerHarness(t, harnessOptions{})
	hook := h.switchOn(h.starter, "from-pipeline")
	if err := store.SetTriggerState(context.Background(), h.pool, hook.ID, "paused", "owner disabled", ""); err != nil {
		t.Fatal(err)
	}
	_, err := h.eng.FireWebhook(context.Background(), hook.ID, WebhookFire{Versions: map[string]string{"g": "1.0.9"}})
	var refused *TriggerRefusedError
	if !errors.As(err, &refused) || !refused.Inactive {
		t.Fatalf("a paused trigger refuses: %v", err)
	}
	if err := store.ResumeTrigger(context.Background(), h.pool, hook.ID, h.clock.Now(), nil); err != nil {
		t.Fatal(err)
	}
	h.job.Triggers[1].Secret = "other"
	h.saveJob()
	if _, err := h.eng.FireWebhook(context.Background(), hook.ID, WebhookFire{Versions: map[string]string{"g": "1.0.9"}}); !errors.As(err, &refused) || h.runs() != 0 {
		t.Fatalf("a changed definition refuses: %v, runs %d", err, h.runs())
	}
}

// A listing can be slow; whoever pauses the trigger in the meantime must be obeyed.
func TestATriggerPausedDuringASlowListingStartsNothing(t *testing.T) {
	h := newTriggerHarness(t, harnessOptions{})
	trig := h.switchOn(h.starter, "new-backend")
	h.poll() // the baseline
	h.lister.set("1.0.2", "1.0.1")
	h.clock.Advance(TriggerPollEvery + time.Second)
	h.lister.onList = func() {
		if err := store.SetTriggerState(context.Background(), h.pool, trig.ID, "paused", "paused by a person", ""); err != nil {
			t.Error(err)
		}
	}
	h.poll()
	if h.runs() != 0 || len(h.firings(trig.ID)) != 0 {
		t.Errorf("a paused trigger started %d runs and recorded %d firings", h.runs(), len(h.firings(trig.ID)))
	}
}

// While one orchestrator is looking at a due trigger another leaves it alone
// (the claim is a lease), and takes it over once the lease has run out.
func TestATriggerBeingLookedAtIsLeftAloneByAnotherOrchestratorUntilTheLeaseRunsOut(t *testing.T) {
	h := newTriggerHarness(t, harnessOptions{})
	h.switchOn(h.starter, "new-backend")
	h.poll()
	h.clock.Advance(TriggerPollEvery + time.Second)
	nestedListings := -1
	h.lister.onList = func() {
		h.lister.onList = nil
		h.lister.mu.Lock()
		before := h.lister.calls
		h.lister.mu.Unlock()
		h.poll() // another orchestrator, while the first one's listing is slow
		h.lister.mu.Lock()
		nestedListings = h.lister.calls - before
		h.lister.mu.Unlock()
	}
	h.poll()
	if nestedListings != 0 {
		t.Fatalf("the second orchestrator listed %d times a trigger the first one holds", nestedListings)
	}
	// The first orchestrator died after claiming: once the lease is over the trigger is looked at again.
	if _, err := store.ClaimDueTriggers(context.Background(), h.pool, h.clock.Now().Add(TriggerPollEvery+time.Second), 10, triggerPollLease); err != nil {
		t.Fatal(err)
	}
	before := h.lister.calls
	h.clock.Advance(TriggerPollEvery + time.Second + 10)
	h.poll()
	if h.lister.calls != before {
		t.Fatalf("a claimed trigger was listed before its lease ran out")
	}
	h.clock.Advance(triggerPollLease + time.Second)
	h.poll()
	if h.lister.calls != before+1 {
		t.Errorf("after the lease the trigger must be looked at again, listings %d", h.lister.calls-before)
	}
}

// A run that failed and asked for an automatic restore (on_failure) is final, but
// the restore is still changing the same services: the trigger's next run waits
// for it too, and the restore is never the trigger's own run.
func TestAnAutomaticRestoreOfTheTriggersRunKeepsTheNextRunWaiting(t *testing.T) {
	h := newTriggerHarness(t, harnessOptions{})
	trig := h.switchOn(h.starter, "new-backend")
	h.poll()
	h.lister.set("1.0.2", "1.0.1")
	h.pollLater()
	first := *h.firings(trig.ID)[0].RunID
	ctx := context.Background()
	if _, err := h.pool.Exec(ctx, "UPDATE runs SET state = 'failed' WHERE id = $1", first); err != nil {
		t.Fatal(err)
	}
	var restoreID int64
	if err := h.pool.QueryRow(ctx, `INSERT INTO runs (kind, job_source_id, job_id, job_snapshot, inventory_commit, job_commit, inventory_snapshot_id,
		environment, label, aws_account, folder_id, selection, lock_resources, state, requested_by, via, parent_run_id)
		SELECT 'restore', job_source_id, job_id, job_snapshot, inventory_commit, job_commit, inventory_snapshot_id,
		environment, label, aws_account, folder_id, selection, lock_resources, 'running', requested_by, 'on_failure', id
		FROM runs WHERE id = $1 RETURNING id`, first).Scan(&restoreID); err != nil {
		t.Fatalf("insert the automatic restore: %v", err)
	}
	h.lister.set("1.0.3", "1.0.2", "1.0.1")
	h.pollLater()
	if h.runs() != 2 || h.trigger(trig.ID).Pending != "1.0.3" {
		t.Fatalf("while the restore runs the new version waits: runs=%d pending=%q", h.runs(), h.trigger(trig.ID).Pending)
	}
	if _, err := h.pool.Exec(ctx, "UPDATE runs SET state = 'succeeded' WHERE id = $1", restoreID); err != nil {
		t.Fatal(err)
	}
	h.pollLater()
	if h.runs() != 3 || h.trigger(trig.ID).Pending != "" {
		t.Fatalf("once the restore is final the waiting version starts: runs=%d pending=%q", h.runs(), h.trigger(trig.ID).Pending)
	}
	for _, f := range h.firings(trig.ID) {
		if f.RunID != nil && *f.RunID == restoreID {
			t.Errorf("the restore must not appear as a firing of the trigger: %+v", f)
		}
	}
}

// A run a trigger started announces itself like any run: notify.on filters its
// events and the webhook body names the trigger's owner as the requester, the
// person the run is made as (as with a schedule's run), never an empty name.
func TestARunStartedByATriggerIsAnnouncedThroughNotify(t *testing.T) {
	h := newTriggerHarness(t, harnessOptions{slackChannel: testSlackChannel, notifyOn: []string{"failed"}, webhook: &spec.Webhook{URL: "https://hooks.example.com/y"}})
	hook := h.switchOn(h.starter, "from-pipeline")
	run, err := h.eng.FireWebhook(context.Background(), hook.ID, WebhookFire{Versions: map[string]string{"g": "1.0.9"}})
	if err != nil {
		t.Fatalf("FireWebhook: %v", err)
	}
	if run.Via != "trigger" {
		t.Fatalf("via = %q", run.Via)
	}
	h.advance(run.ID)
	h.resolved(run.ID)
	h.advance(run.ID)
	h.expectState(run.ID, "queued") // a trigger's run starts by itself once planned
	h.advance(run.ID)
	h.expectState(run.ID, "running")
	h.pastRevalidation(run.ID)
	for _, service := range []string{"s1", "s2", "s3", "s4", "s5", "s6", "s7", "s8"} {
		h.setLeg(h.stepLeg(run.ID, "config", service).ID, "failed")
	}
	for i := 0; i < 8 && h.run(run.ID).State == "running"; i++ {
		h.advance(run.ID)
	}
	h.expectState(run.ID, "failed")
	kinds, bodies := h.webhookBodies(run.ID)
	if len(kinds) != 1 || kinds[0] != "webhook:finished" {
		t.Fatalf("notify.on [failed] must leave exactly the failed event, got %v", kinds)
	}
	want := h.starter.Name
	if want == "" || bodies[0]["requester"] != want || bodies[0]["event"] != "failed" {
		t.Errorf("body requester %v, event %v; want the owner %q and failed", bodies[0]["requester"], bodies[0]["event"], want)
	}
}

// A run in the on_success or always steps is still open: the trigger's next run
// waits for it, and once it ends failed afterwards (the deploy went out, a step
// after it failed) its version does not start again.
func TestARunInTheStepsAfterItsOutcomeIsOpenAndAFailedAfterwardsRunDoesNotComeBack(t *testing.T) {
	ctx := context.Background()
	h := newTriggerHarness(t, harnessOptions{})
	trig := h.switchOn(h.starter, "new-backend")
	h.poll()
	h.lister.set("1.0.2", "1.0.1")
	h.pollLater()
	first := *h.firings(trig.ID)[0].RunID
	for i, marker := range []string{"success_steps_started_at", "always_steps_started_at"} {
		newest := fmt.Sprintf("1.0.%d", 3+i)
		if _, err := h.pool.Exec(ctx, "UPDATE runs SET state = 'running', "+marker+" = now() WHERE id = $1", first); err != nil {
			t.Fatal(err)
		}
		h.lister.set(newest, "1.0.2", "1.0.1")
		h.pollLater()
		if h.runs() != 1 || h.trigger(trig.ID).Pending != newest {
			t.Fatalf("%s: while the run is in its after steps the newest version waits: runs=%d pending=%q", marker, h.runs(), h.trigger(trig.ID).Pending)
		}
		if _, err := h.pool.Exec(ctx, "UPDATE runs SET "+marker+" = NULL WHERE id = $1", first); err != nil {
			t.Fatal(err)
		}
		if _, err := h.pool.Exec(ctx, "UPDATE triggers SET pending = '' WHERE id = $1", trig.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.pool.Exec(ctx, "UPDATE runs SET state = 'failed', end_reason = 'Failed afterwards: tell-team' WHERE id = $1", first); err != nil {
		t.Fatal(err)
	}
	h.lister.set("1.0.2", "1.0.1")
	h.pollLater()
	h.pollLater()
	if h.runs() != 1 {
		t.Errorf("a failed-afterwards run's version started again: %d runs", h.runs())
	}
}
