package resolve

import (
	"context"
	"fmt"
	"path"
	"strings"
	"sync"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// Check names of the helm steps; each is followed by " <step name>". The run
// location checks share their names with the Terragrunt steps'.
const (
	checkHelmConfigured = "helm is configured"
	checkClusterAllowed = "cluster is allowed"
)

// helmAdmin holds Admin, Helm as the plan read it: once per run, so every
// helm step of the run is judged by the same values.
type helmAdmin struct {
	once     sync.Once
	settings store.HelmSettings
	repos    []store.HelmRepository
	err      error
}

// helmAdminOf loads the settings and the private repositories on first use.
// Without a settings loader Helm is not configured; without a repositories
// loader there are no private repositories.
func (r *resolution) helmAdminOf(ctx context.Context) (store.HelmSettings, []store.HelmRepository, error) {
	r.helm.once.Do(func() {
		if r.x.d.HelmSettings == nil {
			r.helm.settings = store.DefaultHelmSettings()
			return
		}
		if r.helm.settings, r.helm.err = r.x.d.HelmSettings(ctx); r.helm.err != nil {
			r.helm.err = fmt.Errorf("settings: %w", r.helm.err)
			return
		}
		if r.x.d.HelmRepositories != nil {
			if r.helm.repos, r.helm.err = r.x.d.HelmRepositories(ctx); r.helm.err != nil {
				r.helm.err = fmt.Errorf("repositories: %w", r.helm.err)
			}
		}
	})
	return r.helm.settings, r.helm.repos, r.helm.err
}

// planHelm checks a helm-* step against Admin, Helm (configured, run
// location, cluster) and pins what the leg runs: the plan's PlannedHelm. Any
// failed check marks the step unreadable, as run-code's do.
func (s *serviceRun) planHelm(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	fail := func(check, detail string) {
		plan.Unreadable = true
		s.add(&s.core, check+" "+step.Name, "failed", detail)
	}
	h := step.Helm
	if h == nil {
		fail(checkHelmConfigured, "the step has no helm fields")
		return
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
	settings, repos, err := s.r.helmAdminOf(ctx)
	switch {
	case err != nil:
		fail(checkHelmConfigured, "could not read Admin, Helm: "+ErrorDetail("settings", err))
		return
	case settings.Image == "":
		fail(checkHelmConfigured, "Helm is not configured: set the image in Admin, Helm")
		return
	}
	s.add(&s.core, checkHelmConfigured+" "+step.Name, "passed", "the image is set in Admin, Helm")

	location, allowed := s.helmLocation(step, settings, fail)
	if allowed {
		if settings.AllowsCluster(step.RunIn, h.Cluster) {
			s.add(&s.core, checkClusterAllowed+" "+step.Name, "passed", fmt.Sprintf("cluster %q is allowed for run location %q in Admin, Helm", h.Cluster, step.RunIn))
		} else {
			fail(checkClusterAllowed, fmt.Sprintf("cluster %q is not allowed for run location %q in Admin, Helm", h.Cluster, step.RunIn))
		}
	}
	if h.ChartKind() == spec.HelmChartLocal {
		if !insideFrom(h.Chart) {
			fail(checkPlaceholders, fmt.Sprintf("chart %q must be a folder inside from once the placeholders are filled in", h.Chart))
		}
	}
	for _, v := range h.Values {
		if !insideFrom(v) {
			fail(checkPlaceholders, fmt.Sprintf("values file %q must be inside from once the placeholders are filled in", v))
		}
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

	pinned := &manifest.PlannedHelm{
		RunIn: step.RunIn, Region: location.Region, Cluster: h.Cluster, Namespace: h.Namespace, Release: h.Release,
		Chart: h.Chart, ChartKind: h.ChartKind(), Repo: h.Repo, Version: h.Version,
		From: step.From, Values: h.Values, Set: h.Set, Revision: h.Revision,
		Image: settings.Image, HelmVersion: settings.HelmVersion, DiffVersion: settings.DiffVersion,
		CPU: step.EffectiveCPU(), Memory: step.EffectiveMemory(),
		InspectTimeout: settings.DiffTimeout(), Expect: step.Expect,
	}
	pinned.Repository = matchHelmRepository(repos, pinned.ChartKind, h.Chart, h.Repo)
	if spec.HelmChangesRelease(step.Use) {
		pinned.HelmTimeout = settings.HelmTimeout()
		if step.Timeout > 0 {
			pinned.HelmTimeout = step.Timeout
		}
	}
	if step.Approvers != nil {
		pinned.ApprovalTimeout = settings.ApprovalTimeout()
	}
	if step.From != "" {
		for _, earlier := range s.svc.Steps {
			if earlier.Use == "git-checkout" && !earlier.Unreadable && sameFolder(earlier.To, step.From) {
				pinned.FromRepo, pinned.Commit = earlier.Repo, earlier.Commit
			}
		}
	}
	plan.Helm = pinned
}

// helmLocation judges run_in against Admin, Helm and the run's inventory
// snapshot. allowed is true when both agree; the location is the snapshot's,
// for its region.
func (s *serviceRun) helmLocation(step spec.Step, settings store.HelmSettings, fail func(check, detail string)) (location spec.RunLocation, allowed bool) {
	return s.clusterLocation("helm", step, settings, fail)
}

// clusterLocation is helmLocation for any step family that runs in Admin,
// Helm's clusters; noun ("helm", "k8s") only words the missing run_in detail.
func (s *serviceRun) clusterLocation(noun string, step spec.Step, settings store.HelmSettings, fail func(check, detail string)) (location spec.RunLocation, allowed bool) {
	switch {
	case step.RunIn == "":
		fail(checkRunLocationAllowed, "a "+noun+" step needs run_in, a run location Admin, Helm allows")
	case !settings.AllowsRunLocation(step.RunIn):
		fail(checkRunLocationAllowed, fmt.Sprintf("run location %q has no cluster in Admin, Helm", step.RunIn))
	default:
		var found bool
		location, found = s.r.inventory.RunLocation(s.r.run.AWSAccount, step.RunIn)
		if !found {
			fail(checkRunLocationAllowed, fmt.Sprintf("account %s has no run location %q in the run's inventory snapshot", s.r.run.AWSAccount, step.RunIn))
			return location, false
		}
		s.add(&s.core, checkRunLocationAllowed+" "+step.Name, "passed", fmt.Sprintf("run location %q of account %s (%s) is allowed in Admin, Helm", step.RunIn, s.r.run.AWSAccount, location.Region))
		return location, true
	}
	return location, false
}

// insideFrom says whether a filled-in path stays inside the folder it is read from.
func insideFrom(p string) bool {
	cleaned := path.Clean(p)
	return !path.IsAbs(cleaned) && cleaned != ".." && !strings.HasPrefix(cleaned, "../")
}

// matchHelmRepository names the private repository a chart logs in with, ""
// for none. A repo chart uses the repository whose URL equals repo (a trailing
// "/" ignored); an oci chart the one whose oci:// URL is a prefix of the
// chart reference at a "/" boundary, the longest winning.
func matchHelmRepository(repos []store.HelmRepository, kind, chart, repo string) string {
	best, bestLen := "", -1
	switch kind {
	case spec.HelmChartRepo:
		for _, r := range repos {
			if strings.TrimRight(r.URL, "/") == strings.TrimRight(repo, "/") {
				return r.Name
			}
		}
	case spec.HelmChartOCI:
		for _, r := range repos {
			prefix := strings.TrimRight(r.URL, "/")
			if !strings.HasPrefix(r.URL, "oci://") {
				continue
			}
			if (chart == prefix || strings.HasPrefix(chart, prefix+"/")) && len(prefix) > bestLen {
				best, bestLen = r.Name, len(prefix)
			}
		}
	}
	return best
}
