package resolve

import (
	"context"
	"fmt"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// Check names of the Terragrunt steps; each is followed by " <step name>".
const (
	checkTerragruntConfigured = "terragrunt is configured"
	checkImageAllowed         = "image is allowed"
	checkRunLocationAllowed   = "run location is allowed"
)

// terragruntSettings holds Admin, Terragrunt as the plan read them: once per
// run, so every Terragrunt step of the run is judged by the same values.
type terragruntSettings struct {
	once     sync.Once
	settings store.TerragruntSettings
	err      error
}

// terragruntSettingsOf loads the settings on first use. Without a loader
// (Deps.TerragruntSettings nil) Terragrunt is not configured.
func (r *resolution) terragruntSettingsOf(ctx context.Context) (store.TerragruntSettings, error) {
	r.terragrunt.once.Do(func() {
		if r.x.d.TerragruntSettings == nil {
			r.terragrunt.settings = store.DefaultTerragruntSettings()
			return
		}
		r.terragrunt.settings, r.terragrunt.err = r.x.d.TerragruntSettings(ctx)
	})
	return r.terragrunt.settings, r.terragrunt.err
}

// planTerragrunt checks a terragrunt-plan or terragrunt-apply step against
// Admin, Terragrunt (configured, image, run location) and pins what the leg
// runs: the plan's PlannedTerragrunt. Any failed check marks the step
// unreadable, as run-code's do.
func (s *serviceRun) planTerragrunt(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	fail := func(check, detail string) {
		plan.Unreadable = true
		s.add(&s.core, check+" "+step.Name, "failed", detail)
	}
	if s.r.x.d.WorkspaceBucket == "" {
		// spec.UsesWorkspace may already have said so for this step.
		already := false
		for _, c := range s.core {
			already = already || c.Name == checkWorkspace
		}
		if !already {
			s.add(&s.core, checkWorkspace, "failed", "step "+step.Name+" uses the run workspace, but YUMDRAKE_WORKSPACE_BUCKET is not set on the runner")
		}
		plan.Unreadable = true
	}
	settings, err := s.r.terragruntSettingsOf(ctx)
	switch {
	case err != nil:
		fail(checkTerragruntConfigured, "could not read Admin, Terragrunt: "+ErrorDetail("settings", err))
		return
	case settings.Image == "":
		fail(checkTerragruntConfigured, "Terragrunt is not configured: set the default image in Admin, Terragrunt")
		return
	}
	s.add(&s.core, checkTerragruntConfigured+" "+step.Name, "passed", "the default image is set in Admin, Terragrunt")

	image := step.Image
	if image == "" {
		image = settings.Image
	}
	if settings.AllowsImage(image) {
		s.add(&s.core, checkImageAllowed+" "+step.Name, "passed", image)
	} else {
		fail(checkImageAllowed, fmt.Sprintf("image %q is not the default image or one of the other images of Admin, Terragrunt", image))
	}

	location, allowed := s.terragruntLocation(step, settings, fail)
	if cleaned := path.Clean(step.TerragruntPath()); path.IsAbs(cleaned) || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		fail(checkPlaceholders, fmt.Sprintf("path %q must be a folder inside from once the placeholders are filled in", step.TerragruntPath()))
	}
	if plan.Unreadable {
		return
	}
	if allowed {
		s.planRunLocation(ctx, step, plan)
	}
	if plan.Unreadable {
		return
	}

	timeout := func(fallback time.Duration) time.Duration {
		if step.Timeout > 0 {
			return step.Timeout
		}
		return fallback
	}
	pinned := &manifest.PlannedTerragrunt{
		From: step.From, Path: step.TerragruntPath(), All: step.TerragruntAll(),
		RunIn: step.RunIn, Region: location.Region, Image: image,
		CPU: step.EffectiveCPU(), Memory: step.EffectiveMemory(),
		Parallelism: settings.MaxParallelism, PlanTimeout: timeout(settings.PlanTimeout()),
		AllowDestroy: step.TerragruntAllowsDestroy(), Expect: step.Expect, Retention: settings.PlanRetention,
	}
	if step.Use == spec.ActionTerragruntApply {
		pinned.ApplyTimeout = timeout(settings.ApplyTimeout())
		pinned.ApprovalTimeout = settings.ApprovalTimeout()
		pinned.Outputs = step.Outputs
	}
	for _, earlier := range s.svc.Steps {
		if earlier.Use == "git-checkout" && !earlier.Unreadable && sameFolder(earlier.To, step.From) {
			pinned.Repo, pinned.Commit = earlier.Repo, earlier.Commit
		}
	}
	plan.Terragrunt = pinned
}

// terragruntLocation judges run_in against Admin, Terragrunt and the run's
// inventory snapshot. allowed is true when both agree; the location is the
// snapshot's, for its region.
func (s *serviceRun) terragruntLocation(step spec.Step, settings store.TerragruntSettings, fail func(check, detail string)) (location spec.RunLocation, allowed bool) {
	switch {
	case step.RunIn == "":
		fail(checkRunLocationAllowed, "a Terragrunt step needs run_in, a run location Admin, Terragrunt allows")
	case !settings.AllowsRunLocation(step.RunIn):
		fail(checkRunLocationAllowed, fmt.Sprintf("run location %q is not allowed in Admin, Terragrunt", step.RunIn))
	default:
		var found bool
		location, found = s.r.inventory.RunLocation(s.r.run.AWSAccount, step.RunIn)
		if !found {
			fail(checkRunLocationAllowed, fmt.Sprintf("account %s has no run location %q in the run's inventory snapshot", s.r.run.AWSAccount, step.RunIn))
			return location, false
		}
		s.add(&s.core, checkRunLocationAllowed+" "+step.Name, "passed", fmt.Sprintf("run location %q of account %s (%s) is allowed in Admin, Terragrunt", step.RunIn, s.r.run.AWSAccount, location.Region))
		return location, true
	}
	return location, false
}

// sameFolder says whether two workspace folder entries name the same folder.
func sameFolder(a, b string) bool {
	return strings.Trim(path.Clean(a), "/") == strings.Trim(path.Clean(b), "/")
}
