package resolve_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	tgImage      = "registry.example.com/terragrunt@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	tgOtherImage = "registry.example.com/opentofu@sha256:2222222222222222222222222222222222222222222222222222222222222222"
)

func tgSettings() store.TerragruntSettings {
	s := store.DefaultTerragruntSettings()
	s.Image = tgImage
	s.OtherImages = []string{tgOtherImage}
	s.RunLocations = []string{"ai-use1"}
	s.MaxParallelism = 6
	s.PlanTimeoutSeconds, s.ApplyTimeoutSeconds, s.ApprovalTimeoutSeconds = 600, 1200, 3600
	return s
}

func tgPlanStep() spec.Step {
	return spec.Step{Name: "tg", Use: spec.ActionTerragruntPlan, Group: "site", From: "app", Path: "live/{version}/vpc", RunIn: "ai-use1", Needs: []spec.Need{{Step: "co", Scope: "step"}}}
}

func tgApplyStep() spec.Step {
	step := tgPlanStep()
	step.Use = spec.ActionTerragruntApply
	step.Outputs = []string{"vpc_id"}
	return step
}

// tgHarness plans a checkout and then step, with Admin, Terragrunt set to settings.
func tgHarness(t *testing.T, step spec.Step, settings store.TerragruntSettings) (*frontendHarness, func() (manifest.Manifest, string)) {
	t.Helper()
	h, task := newFrontendHarness(t, []spec.Step{checkoutStep(), step})
	h.gh.refs = map[string]string{appRepo + "@1.2.3": appCommit}
	withRunLocation(h, "ai-use1")
	h.deps.TerragruntSettings = func(context.Context) (store.TerragruntSettings, error) { return settings, nil }
	return h, func() (manifest.Manifest, string) {
		out, m := h.run(t, task)
		return m, out.State
	}
}

func tgPlanOf(t *testing.T, m manifest.Manifest) *manifest.PlannedTerragrunt {
	t.Helper()
	steps := serviceOf(t, m, "site").Steps
	last := steps[len(steps)-1]
	if last.Terragrunt == nil {
		t.Fatalf("the plan pins no terragrunt block: %+v", last)
	}
	return last.Terragrunt
}

func TestTerragruntPlanPinsEveryField(t *testing.T) {
	step := tgApplyStep()
	step.All, step.AllowDestroy, step.CPU, step.Memory = new(true), new(true), 2048, 8192
	_, run := tgHarness(t, step, tgSettings())
	m, state := run()
	if state != "succeeded" {
		t.Fatalf("State = %q", state)
	}
	want := manifest.PlannedTerragrunt{
		From: "app", Repo: appRepo, Commit: appCommit, Path: "live/1.2.3/vpc", All: true,
		RunIn: "ai-use1", Region: "us-east-1", Image: tgImage, CPU: 2048, Memory: 8192, Parallelism: 6,
		PlanTimeout: 10 * time.Minute, ApplyTimeout: 20 * time.Minute, ApprovalTimeout: time.Hour,
		AllowDestroy: true, Outputs: []string{"vpc_id"}, Retention: store.RetentionRun,
	}
	got := tgPlanOf(t, m)
	if got.From != want.From || got.Repo != want.Repo || got.Commit != want.Commit || got.Path != want.Path || got.All != want.All ||
		got.RunIn != want.RunIn || got.Region != want.Region || got.Image != want.Image || got.CPU != want.CPU || got.Memory != want.Memory ||
		got.Parallelism != want.Parallelism || got.PlanTimeout != want.PlanTimeout || got.ApplyTimeout != want.ApplyTimeout ||
		got.ApprovalTimeout != want.ApprovalTimeout || got.AllowDestroy != want.AllowDestroy || got.Retention != want.Retention ||
		strings.Join(got.Outputs, ",") != "vpc_id" {
		t.Errorf("pinned %+v, want %+v", *got, want)
	}
	for _, name := range []string{"terragrunt is configured tg", "image is allowed tg", "run location is allowed tg", "run location is usable tg"} {
		if c, ok := check(m, "site", name); !ok || c.Status != "passed" {
			t.Errorf("check %q = %+v (%v)", name, c, ok)
		}
	}
}

func TestTerragruntPlanStepPinsNoApplyOnlyFields(t *testing.T) {
	step := tgPlanStep()
	step.Expect = spec.ExpectNoChanges
	_, run := tgHarness(t, step, tgSettings())
	m, _ := run()
	got := tgPlanOf(t, m)
	if got.Expect != "no-changes" || got.ApplyTimeout != 0 || got.ApprovalTimeout != 0 || len(got.Outputs) != 0 {
		t.Errorf("pinned %+v", *got)
	}
}

func TestTerragruntStepTimeoutOverridesBothTaskTimeouts(t *testing.T) {
	step := tgApplyStep()
	step.Timeout = 7 * time.Minute
	_, run := tgHarness(t, step, tgSettings())
	m, _ := run()
	got := tgPlanOf(t, m)
	if got.PlanTimeout != 7*time.Minute || got.ApplyTimeout != 7*time.Minute || got.ApprovalTimeout != time.Hour {
		t.Errorf("timeouts plan %v apply %v approval %v", got.PlanTimeout, got.ApplyTimeout, got.ApprovalTimeout)
	}
}

func TestTerragruntNeedsSettingsAndTheyAreReadOncePerRun(t *testing.T) {
	t.Run("an image that is not set fails the plan", func(t *testing.T) {
		settings := tgSettings()
		settings.Image = ""
		_, run := tgHarness(t, tgPlanStep(), settings)
		m, state := run()
		if c, ok := check(m, "site", "terragrunt is configured tg"); state != "failed" || !ok || c.Status != "failed" {
			t.Errorf("state %q, check %+v (%v)", state, c, ok)
		}
	})
	t.Run("a runner without settings has Terragrunt not configured", func(t *testing.T) {
		h, run := tgHarness(t, tgPlanStep(), tgSettings())
		h.deps.TerragruntSettings = nil
		m, state := run()
		if c, _ := check(m, "site", "terragrunt is configured tg"); state != "failed" || c.Status != "failed" {
			t.Errorf("state %q, check %+v", state, c)
		}
	})
	t.Run("settings that cannot be read fail the plan", func(t *testing.T) {
		h, run := tgHarness(t, tgPlanStep(), tgSettings())
		h.deps.TerragruntSettings = func(context.Context) (store.TerragruntSettings, error) {
			return store.TerragruntSettings{}, context.DeadlineExceeded
		}
		m, state := run()
		if c, _ := check(m, "site", "terragrunt is configured tg"); state != "failed" || c.Status != "failed" {
			t.Errorf("state %q, check %+v", state, c)
		}
	})
	t.Run("two steps load them once", func(t *testing.T) {
		second := tgPlanStep()
		second.Name = "tg2"
		h, task := newFrontendHarness(t, []spec.Step{checkoutStep(), tgPlanStep(), second})
		h.gh.refs = map[string]string{appRepo + "@1.2.3": appCommit}
		withRunLocation(h, "ai-use1")
		loads := 0
		h.deps.TerragruntSettings = func(context.Context) (store.TerragruntSettings, error) {
			loads++
			return tgSettings(), nil
		}
		if out, _ := h.run(t, task); out.State != "succeeded" || loads != 1 {
			t.Errorf("state %q, loads %d", out.State, loads)
		}
	})
}

func TestTerragruntImageIsDefaultedAndMustBeAllowed(t *testing.T) {
	t.Run("a step without image uses the default", func(t *testing.T) {
		_, run := tgHarness(t, tgPlanStep(), tgSettings())
		m, _ := run()
		if got := tgPlanOf(t, m).Image; got != tgImage {
			t.Errorf("image = %q", got)
		}
	})
	t.Run("another image of the list is allowed", func(t *testing.T) {
		step := tgPlanStep()
		step.Image = tgOtherImage
		_, run := tgHarness(t, step, tgSettings())
		m, state := run()
		if got := tgPlanOf(t, m).Image; state != "succeeded" || got != tgOtherImage {
			t.Errorf("state %q, image = %q", state, got)
		}
	})
	t.Run("an image that is not listed is refused", func(t *testing.T) {
		step := tgPlanStep()
		step.Image = "registry.example.com/other@sha256:3333333333333333333333333333333333333333333333333333333333333333"
		_, run := tgHarness(t, step, tgSettings())
		m, state := run()
		if c, ok := check(m, "site", "image is allowed tg"); state != "failed" || !ok || c.Status != "failed" {
			t.Errorf("state %q, check %+v (%v)", state, c, ok)
		}
	})
}

func TestTerragruntRunLocationMustBeAllowedAndInTheAccount(t *testing.T) {
	t.Run("a location Admin does not list is refused", func(t *testing.T) {
		settings := tgSettings()
		settings.RunLocations = []string{"other"}
		_, run := tgHarness(t, tgPlanStep(), settings)
		m, state := run()
		if c, ok := check(m, "site", "run location is allowed tg"); state != "failed" || !ok || c.Status != "failed" {
			t.Errorf("state %q, check %+v (%v)", state, c, ok)
		}
		if _, ok := check(m, "site", "run location is usable tg"); ok {
			t.Error("the cluster was checked for a location that is not allowed")
		}
	})
	t.Run("a location the account's snapshot lacks is refused", func(t *testing.T) {
		settings := tgSettings()
		settings.RunLocations = []string{"ai-use1", "missing"}
		step := tgPlanStep()
		step.RunIn = "missing"
		_, run := tgHarness(t, step, settings)
		m, state := run()
		c, ok := check(m, "site", "run location is allowed tg")
		if state != "failed" || !ok || c.Status != "failed" || !strings.Contains(c.Detail, "inventory snapshot") {
			t.Errorf("state %q, check %+v (%v)", state, c, ok)
		}
	})
	t.Run("a cluster that is gone fails the usable check", func(t *testing.T) {
		h, run := tgHarness(t, tgPlanStep(), tgSettings())
		h.aws.clusters = nil
		m, state := run()
		if c, _ := check(m, "site", "run location is usable tg"); state != "failed" || c.Status != "failed" {
			t.Errorf("state %q, check %+v", state, c)
		}
	})
	t.Run("a step without run_in is refused", func(t *testing.T) {
		step := tgPlanStep()
		step.RunIn = ""
		_, run := tgHarness(t, step, tgSettings())
		m, state := run()
		if c, _ := check(m, "site", "run location is allowed tg"); state != "failed" || c.Status != "failed" {
			t.Errorf("state %q, check %+v", state, c)
		}
	})
}

func TestTerragruntPathPlaceholdersAreFilledAndKeptInsideFrom(t *testing.T) {
	t.Run("a path that leaves from once filled fails the plan", func(t *testing.T) {
		step := tgPlanStep()
		step.Path = "{version}/../../x"
		_, run := tgHarness(t, step, tgSettings())
		m, state := run()
		if c, ok := check(m, "site", "placeholders tg"); state != "failed" || !ok || c.Status != "failed" {
			t.Errorf("state %q, check %+v (%v)", state, c, ok)
		}
	})
	t.Run("a step without path pins the root", func(t *testing.T) {
		step := tgPlanStep()
		step.Path = ""
		_, run := tgHarness(t, step, tgSettings())
		m, _ := run()
		if got := tgPlanOf(t, m).Path; got != "." {
			t.Errorf("path = %q", got)
		}
	})
}

func TestTerragruntRepoAndCommitComeFromTheCheckoutThatWritesFrom(t *testing.T) {
	t.Run("a from no checkout writes has none", func(t *testing.T) {
		step := tgPlanStep()
		step.From = "elsewhere"
		_, run := tgHarness(t, step, tgSettings())
		m, _ := run()
		if got := tgPlanOf(t, m); got.Repo != "" || got.Commit != "" {
			t.Errorf("pinned %+v", *got)
		}
	})
	t.Run("the identity follows the commit", func(t *testing.T) {
		h, run := tgHarness(t, tgPlanStep(), tgSettings())
		first, _ := run()
		h.gh.refs[appRepo+"@1.2.3"] = "fedcba9876543210fedcba9876543210fedcba98"
		moved, _ := run()
		if first.ID == moved.ID {
			t.Error("a moved commit must change the identity")
		}
	})
	t.Run("the identity follows the settings the plan pinned", func(t *testing.T) {
		settings := tgSettings()
		h, run := tgHarness(t, tgPlanStep(), settings)
		first, _ := run()
		settings.MaxParallelism = 2
		h.deps.TerragruntSettings = func(context.Context) (store.TerragruntSettings, error) { return settings, nil }
		changed, _ := run()
		if first.ID == changed.ID {
			t.Error("different pinned parallelism must change the identity")
		}
	})
}
