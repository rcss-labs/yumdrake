//go:build integration

package engine

import (
	"context"
	"errors"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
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
