//go:build integration

package engine

import (
	"context"
	"errors"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

func refusalOf(t *testing.T, err error) string {
	t.Helper()
	var refusal *ForeignChangeError
	if !errors.As(err, &refusal) {
		t.Fatalf("error = %v, want a foreign-change refusal", err)
	}
	return refusal.Message
}

func TestForeignRefusalsNamesTheAccountWhenThePersonMayNotRunThere(t *testing.T) {
	h := newForeignHarness(t, harnessOptions{})
	ctx := context.Background()
	both, _ := h.scopedPerson("both", grant("run", "dev", ""), grant("run", "prod", ""))
	run := h.plannedFor(both, selectionOf("g", "s1"))
	devOnly, _ := h.scopedPerson("dev-only", grant("run", "dev", ""))

	got := h.eng.ForeignRefusalsFor(ctx, devOnly, run)
	if got.Start == "" {
		t.Fatal("Start refusal is empty for a person who may not run in the other account")
	}
	if got.Rerun != "" || got.RunAgain != "" || got.Restore != "" {
		t.Errorf("a planned run offers only Start: %+v", got)
	}
	startErr := h.eng.Start(ctx, devOnly, run.ID)
	if !errors.Is(startErr, ErrForbidden) || refusalOf(t, startErr) != got.Start {
		t.Errorf("Start = %v, want the refusal %q", startErr, got.Start)
	}
	h.expectState(run.ID, "planned") // working out the refusals changed nothing
}

func TestForeignRefusalsAreEmptyWhenThePersonMayRunInEveryEnvironment(t *testing.T) {
	h := newForeignHarness(t, harnessOptions{})
	both, _ := h.scopedPerson("both", grant("run", "dev", ""), grant("run", "prod", ""))
	run := h.plannedFor(both, selectionOf("g", "s1"))
	if got := h.eng.ForeignRefusalsFor(context.Background(), both, run); got != (ForeignRefusals{}) {
		t.Errorf("refusals = %+v, want none", got)
	}
}

func TestForeignRefusalsLeaveActionsTheStateDoesNotOfferEmpty(t *testing.T) {
	h := newForeignHarness(t, harnessOptions{})
	ctx := context.Background()
	both, _ := h.scopedPerson("both", grant("run", "dev", ""), grant("run", "prod", ""))
	run := h.plannedFor(both, selectionOf("g", "s1"))
	if err := h.eng.Start(ctx, both, run.ID); err != nil {
		t.Fatal(err)
	}
	devOnly, _ := h.scopedPerson("dev-only", grant("run", "dev", ""), grant("restore", "dev", ""))
	for _, state := range []string{"queued", "running", "resolving"} {
		h.endRunState(run.ID, state)
		if got := h.eng.ForeignRefusalsFor(ctx, devOnly, h.run(run.ID)); got != (ForeignRefusals{}) {
			t.Errorf("state %s: refusals = %+v, want none", state, got)
		}
	}
}

func (h *harness) endRunState(runID int64, state string) {
	h.t.Helper()
	if _, err := h.pool.Exec(context.Background(), `UPDATE runs SET state = $2 WHERE id = $1`, runID, state); err != nil {
		h.t.Fatalf("set state: %v", err)
	}
}

func TestForeignRefusalsForRerunAndRunAgainMatchTheRefusalOfANewRun(t *testing.T) {
	h := newForeignHarness(t, harnessOptions{})
	ctx := context.Background()
	both, _ := h.scopedPerson("both", grant("run", "dev", ""), grant("run", "prod", ""))
	run := h.plannedFor(both, selectionOf("g", "s1"))
	for _, step := range []string{"deploy", "wipe"} {
		h.setLeg(h.stepLeg(run.ID, step, "s1").ID, "failed")
	}
	devOnly, _ := h.scopedPerson("dev-only", grant("run", "dev", ""))

	h.endRun(run.ID, "failed")
	got := h.eng.ForeignRefusalsFor(ctx, devOnly, h.run(run.ID))
	_, createErr := h.eng.CreateRerun(ctx, devOnly, run.ID, "web", false)
	if got.Rerun == "" || !errors.Is(createErr, ErrForbidden) || refusalOf(t, createErr) != got.Rerun {
		t.Errorf("Rerun refusal %q, CreateRerun = %v; want the same text", got.Rerun, createErr)
	}
	if got.RunAgain != "" || got.Start != "" {
		t.Errorf("a failed run offers no Start or RunAgain: %+v", got)
	}
	if again := h.eng.ForeignRefusalsFor(ctx, both, h.run(run.ID)); again.Rerun != "" {
		t.Errorf("Rerun refusal for a person who may run in both = %q", again.Rerun)
	}

	h.endRun(run.ID, "expired")
	got = h.eng.ForeignRefusalsFor(ctx, devOnly, h.run(run.ID))
	_, createErr = h.createIn(devOnly, selectionOf("g", "s1"))
	if got.RunAgain == "" || refusalOf(t, createErr) != got.RunAgain {
		t.Errorf("RunAgain refusal %q, Create = %v; want the same text", got.RunAgain, createErr)
	}
	if got.Rerun != "" {
		t.Errorf("an expired run offers no Rerun: %+v", got)
	}
}

// withAccountInput makes the job ask for the account its wipe step changes. The
// input's default is the foreign account, so a run that gives no answer changes it.
func (h *harness) withAccountInput(t *testing.T) {
	t.Helper()
	defaultAccount := foreignAccount
	h.job.Inputs = []spec.Input{{Name: "account", Type: spec.InputText, Title: "account", Default: &defaultAccount}}
	for i := range h.job.Steps {
		if h.job.Steps[i].Name == "wipe" {
			h.job.Steps[i].Account = "{input.account}"
		}
	}
	h.saveJobOf(h.sourceID, h.job, "jobcommit-account")
}

func (h *harness) plannedWithInputs(p auth.Principal, inputs map[string]string, sel Selection) store.Run {
	h.t.Helper()
	run, err := h.eng.CreateWithInputs(context.Background(), p, h.sourceID, testEnvironment, sel, inputs, "web", false)
	if err != nil {
		h.t.Fatalf("CreateWithInputs: %v", err)
	}
	h.advance(run.ID)
	h.resolved(run.ID)
	h.advance(run.ID)
	return h.expectState(run.ID, "planned")
}

func TestRunAgainRefusalUsesTheInputDefaultsTheButtonSends(t *testing.T) {
	h := newForeignHarness(t, harnessOptions{})
	h.withAccountInput(t)
	ctx := context.Background()
	both, _ := h.scopedPerson("both", grant("run", "dev", ""), grant("run", "prod", ""))
	run := h.plannedWithInputs(both, map[string]string{"account": testAWSAccount}, selectionOf("g", "s1"))
	h.endRun(run.ID, "expired")
	devOnly, _ := h.scopedPerson("dev-only", grant("run", "dev", ""))

	got := h.eng.ForeignRefusalsFor(ctx, devOnly, h.run(run.ID))
	_, againErr := h.eng.CreateWithInputs(ctx, devOnly, h.sourceID, testEnvironment, selectionOf("g", "s1"), nil, "web", false)
	if got.RunAgain == "" || refusalOf(t, againErr) != got.RunAgain {
		t.Errorf("RunAgain refusal %q, RunAgain = %v; want the same non-empty text", got.RunAgain, againErr)
	}
}

func TestRunAgainRefusalIsEmptyForAPersonWhoMayNotRunTheJobAtAll(t *testing.T) {
	h := newForeignHarness(t, harnessOptions{})
	h.withAccountInput(t)
	ctx := context.Background()
	both, _ := h.scopedPerson("both", grant("run", "dev", ""), grant("run", "prod", ""))
	run := h.plannedWithInputs(both, map[string]string{"account": foreignAccount}, selectionOf("g", "s1"))
	h.endRun(run.ID, "expired")
	nobody, _ := h.scopedPerson("nobody")

	if got := h.eng.ForeignRefusalsFor(ctx, nobody, h.run(run.ID)).RunAgain; got != "" {
		t.Errorf("RunAgain refusal = %q, want none: the action answers a plain 403", got)
	}
	_, againErr := h.eng.CreateWithInputs(ctx, nobody, h.sourceID, testEnvironment, selectionOf("g", "s1"), nil, "web", false)
	var refusal *ForeignChangeError
	if !errors.Is(againErr, ErrForbidden) || errors.As(againErr, &refusal) {
		t.Errorf("RunAgain = %v, want a plain ErrForbidden", againErr)
	}
}

func TestRerunRefusalFillsTheDefaultsOfAnInputAddedSince(t *testing.T) {
	h := newForeignHarness(t, harnessOptions{})
	ctx := context.Background()
	for i := range h.job.Steps {
		if h.job.Steps[i].Name == "wipe" {
			h.job.Steps[i].Account = testAWSAccount // the job changes no foreign account yet
		}
	}
	h.saveJobOf(h.sourceID, h.job, "jobcommit-before-input")
	both, _ := h.scopedPerson("both", grant("run", "dev", ""), grant("run", "prod", ""))
	run := h.plannedFor(both, selectionOf("g", "s1"))
	h.withAccountInput(t) // the job now asks for the account, defaulting to the foreign one
	for _, step := range []string{"deploy", "wipe"} {
		h.setLeg(h.stepLeg(run.ID, step, "s1").ID, "failed")
	}
	h.endRun(run.ID, "failed")
	devOnly, _ := h.scopedPerson("dev-only", grant("run", "dev", ""))

	got := h.eng.ForeignRefusalsFor(ctx, devOnly, h.run(run.ID))
	_, rerunErr := h.eng.CreateRerun(ctx, devOnly, run.ID, "web", false)
	if got.Rerun == "" || refusalOf(t, rerunErr) != got.Rerun {
		t.Errorf("Rerun refusal %q, CreateRerun = %v; want the same non-empty text", got.Rerun, rerunErr)
	}
}

func TestStartRefusalNamesTheAccountOfAJobTheRunStarts(t *testing.T) {
	h := newForeignChildHarness(t)
	ctx := context.Background()
	both, _ := h.scopedPerson("both", grant("run", "dev", ""), grant("run", "prod", ""))
	run := h.foreignChildPlanned(both)
	devOnly, _ := h.scopedPerson("dev-only", grant("run", "dev", ""))

	got := h.eng.ForeignRefusalsFor(ctx, devOnly, run)
	startErr := h.eng.Start(ctx, devOnly, run.ID)
	if got.Start == "" || refusalOf(t, startErr) != got.Start {
		t.Errorf("Start refusal %q, Start = %v; want the same non-empty text", got.Start, startErr)
	}
	h.expectState(run.ID, "planned")
}

func TestRestoreForeignRefusalMatchesTheRestoreRefusal(t *testing.T) {
	h := newSiteHarness(t, harnessOptions{})
	ctx := context.Background()
	source := h.finishedSiteRun(h.everything(), Selection{"p": {Services: map[string]string{"web": ""}}}, []manifest.Service{webSite()},
		[]siteDone{{"web", "publish", "publish-objects"}})
	devOnly, _ := h.scopedPerson("dev-only", grant("restore", "dev", ""))

	_, restoreErr := h.eng.CreateRestore(ctx, devOnly, source.ID, nil, "web", false)
	want := refusalOf(t, restoreErr)
	if got := h.eng.RestoreForeignRefusal(ctx, devOnly, source, nil); got != want {
		t.Errorf("RestoreForeignRefusal = %q, want %q", got, want)
	}
	if got := h.eng.RestoreForeignRefusal(ctx, devOnly, source, []string{"web"}); got != want {
		t.Errorf("RestoreForeignRefusal for web = %q, want %q", got, want)
	}
	if got := h.eng.ForeignRefusalsFor(ctx, devOnly, source).Restore; got != want {
		t.Errorf("ForeignRefusalsFor.Restore = %q, want %q", got, want)
	}
	both, _ := h.scopedPerson("both", grant("restore", "dev", ""), grant("restore", "prod", ""))
	if got := h.eng.RestoreForeignRefusal(ctx, both, source, nil); got != "" {
		t.Errorf("refusal for a person who may restore in both = %q", got)
	}
	var restores int
	if err := h.pool.QueryRow(ctx, `SELECT count(*) FROM runs WHERE kind = 'restore'`).Scan(&restores); err != nil || restores != 0 {
		t.Errorf("restore runs = %d (%v), want none: working out a refusal writes nothing", restores, err)
	}
}
