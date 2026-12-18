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

const helmImage = "registry.example.com/helm@sha256:4444444444444444444444444444444444444444444444444444444444444444"

func helmSettings() store.HelmSettings {
	s := store.DefaultHelmSettings()
	s.Image, s.HelmVersion, s.DiffVersion = helmImage, "3.16.2", "3.9.11"
	s.Clusters = []store.HelmCluster{{RunLocation: "ai-use1", Cluster: "prod"}}
	s.DiffTimeoutSeconds, s.ApprovalTimeoutSeconds, s.HelmTimeoutSeconds = 300, 3600, 900
	return s
}

func helmUpgradeStep() spec.Step {
	return spec.Step{
		Name: "hm", Use: spec.ActionHelmUpgrade, Group: "site", RunIn: "ai-use1", From: "app",
		Needs: []spec.Need{{Step: "co", Scope: "step"}}, Timeout: 0,
		Helm: &spec.HelmStep{
			Cluster: "prod", Namespace: "web", Release: "web", Chart: "charts/web",
			Values: []string{"values/prod.yaml"}, Set: map[string]string{"image.tag": "1.2.3"},
		},
	}
}

func helmHarness(t *testing.T, step spec.Step, settings store.HelmSettings, repos []store.HelmRepository) (*frontendHarness, func() (manifest.Manifest, string)) {
	t.Helper()
	h, task := newFrontendHarness(t, []spec.Step{checkoutStep(), step})
	h.gh.refs = map[string]string{appRepo + "@1.2.3": appCommit}
	withRunLocation(h, "ai-use1")
	h.deps.HelmSettings = func(context.Context) (store.HelmSettings, error) { return settings, nil }
	h.deps.HelmRepositories = func(context.Context) ([]store.HelmRepository, error) { return repos, nil }
	return h, func() (manifest.Manifest, string) {
		out, m := h.run(t, task)
		return m, out.State
	}
}

func helmPlanOf(t *testing.T, m manifest.Manifest) *manifest.PlannedHelm {
	t.Helper()
	steps := serviceOf(t, m, "site").Steps
	last := steps[len(steps)-1]
	if last.Helm == nil {
		t.Fatalf("the plan pins no helm block: %+v", last)
	}
	return last.Helm
}

func TestHelmPlanPinsEveryField(t *testing.T) {
	step := helmUpgradeStep()
	step.CPU, step.Memory = 2048, 8192
	step.Approvers = &spec.Approvers{}
	_, run := helmHarness(t, step, helmSettings(), nil)
	m, state := run()
	if state != "succeeded" {
		t.Fatalf("State = %q", state)
	}
	got := helmPlanOf(t, m)
	if got.RunIn != "ai-use1" || got.Region != "us-east-1" || got.Cluster != "prod" || got.Namespace != "web" || got.Release != "web" ||
		got.Chart != "charts/web" || got.ChartKind != spec.HelmChartLocal || got.From != "app" || got.FromRepo != appRepo || got.Commit != appCommit ||
		strings.Join(got.Values, ",") != "values/prod.yaml" || got.Set["image.tag"] != "1.2.3" ||
		got.Image != helmImage || got.HelmVersion != "3.16.2" || got.DiffVersion != "3.9.11" || got.CPU != 2048 || got.Memory != 8192 ||
		got.InspectTimeout != 5*time.Minute || got.HelmTimeout != 15*time.Minute || got.ApprovalTimeout != time.Hour || got.Repository != "" {
		t.Errorf("pinned %+v", *got)
	}
	for _, name := range []string{"helm is configured hm", "run location is allowed hm", "cluster is allowed hm", "run location is usable hm"} {
		if c, ok := check(m, "site", name); !ok || c.Status != "passed" {
			t.Errorf("check %q = %+v (%v)", name, c, ok)
		}
	}
}

func TestHelmTimeoutsDefaultAndStepOverride(t *testing.T) {
	t.Run("no approvers: no approval timeout", func(t *testing.T) {
		_, run := helmHarness(t, helmUpgradeStep(), helmSettings(), nil)
		m, _ := run()
		if got := helmPlanOf(t, m); got.ApprovalTimeout != 0 || got.HelmTimeout != 15*time.Minute {
			t.Errorf("pinned %+v", *got)
		}
	})
	t.Run("the step timeout is Helm's", func(t *testing.T) {
		step := helmUpgradeStep()
		step.Timeout = 7 * time.Minute
		_, run := helmHarness(t, step, helmSettings(), nil)
		m, _ := run()
		if got := helmPlanOf(t, m); got.HelmTimeout != 7*time.Minute || got.InspectTimeout != 5*time.Minute {
			t.Errorf("pinned %+v", *got)
		}
	})
	t.Run("helm-diff has no change timeout", func(t *testing.T) {
		step := helmUpgradeStep()
		step.Use = spec.ActionHelmDiff
		_, run := helmHarness(t, step, helmSettings(), nil)
		m, _ := run()
		if got := helmPlanOf(t, m); got.HelmTimeout != 0 {
			t.Errorf("pinned %+v", *got)
		}
	})
}

func TestHelmNeedsSettings(t *testing.T) {
	t.Run("an image that is not set fails the plan", func(t *testing.T) {
		settings := helmSettings()
		settings.Image = ""
		_, run := helmHarness(t, helmUpgradeStep(), settings, nil)
		m, state := run()
		if c, ok := check(m, "site", "helm is configured hm"); state != "failed" || !ok || c.Status != "failed" || !strings.Contains(c.Detail, "set the image in Admin, Helm") {
			t.Errorf("state %q, check %+v (%v)", state, c, ok)
		}
	})
	t.Run("settings that cannot be read fail the plan", func(t *testing.T) {
		h, run := helmHarness(t, helmUpgradeStep(), helmSettings(), nil)
		h.deps.HelmSettings = func(context.Context) (store.HelmSettings, error) {
			return store.HelmSettings{}, context.DeadlineExceeded
		}
		m, state := run()
		if c, _ := check(m, "site", "helm is configured hm"); state != "failed" || c.Status != "failed" {
			t.Errorf("state %q, check %+v", state, c)
		}
	})
	t.Run("a runner without a loader has Helm not configured", func(t *testing.T) {
		h, run := helmHarness(t, helmUpgradeStep(), helmSettings(), nil)
		h.deps.HelmSettings = nil
		m, state := run()
		if c, _ := check(m, "site", "helm is configured hm"); state != "failed" || c.Status != "failed" {
			t.Errorf("state %q, check %+v", state, c)
		}
	})
	t.Run("two steps load them once", func(t *testing.T) {
		second := helmUpgradeStep()
		second.Name = "hm2"
		h, task := newFrontendHarness(t, []spec.Step{checkoutStep(), helmUpgradeStep(), second})
		h.gh.refs = map[string]string{appRepo + "@1.2.3": appCommit}
		withRunLocation(h, "ai-use1")
		loads := 0
		h.deps.HelmSettings = func(context.Context) (store.HelmSettings, error) {
			loads++
			return helmSettings(), nil
		}
		if out, _ := h.run(t, task); out.State != "succeeded" || loads != 1 {
			t.Errorf("state %q, loads %d", out.State, loads)
		}
	})
}

func TestHelmClusterAndRunLocationMustBeAllowed(t *testing.T) {
	t.Run("a cluster Admin does not list for the location fails at plan time", func(t *testing.T) {
		step := helmUpgradeStep()
		step.Helm.Cluster = "staging"
		_, run := helmHarness(t, step, helmSettings(), nil)
		m, state := run()
		c, ok := check(m, "site", "cluster is allowed hm")
		if state != "failed" || !ok || c.Status != "failed" || c.Detail != `cluster "staging" is not allowed for run location "ai-use1" in Admin, Helm` {
			t.Errorf("state %q, check %+v (%v)", state, c, ok)
		}
	})
	t.Run("a location with no clusters is refused", func(t *testing.T) {
		settings := helmSettings()
		settings.Clusters = []store.HelmCluster{{RunLocation: "other", Cluster: "prod"}}
		_, run := helmHarness(t, helmUpgradeStep(), settings, nil)
		m, state := run()
		if c, ok := check(m, "site", "run location is allowed hm"); state != "failed" || !ok || c.Status != "failed" {
			t.Errorf("state %q, check %+v (%v)", state, c, ok)
		}
	})
	t.Run("a location the account's snapshot lacks is refused", func(t *testing.T) {
		settings := helmSettings()
		settings.Clusters = append(settings.Clusters, store.HelmCluster{RunLocation: "missing", Cluster: "prod"})
		step := helmUpgradeStep()
		step.RunIn = "missing"
		_, run := helmHarness(t, step, settings, nil)
		m, state := run()
		c, ok := check(m, "site", "run location is allowed hm")
		if state != "failed" || !ok || c.Status != "failed" || !strings.Contains(c.Detail, "inventory snapshot") {
			t.Errorf("state %q, check %+v (%v)", state, c, ok)
		}
	})
}

func TestHelmLocalPathsStayInsideFrom(t *testing.T) {
	for name, edit := range map[string]func(*spec.Step){
		"chart":  func(s *spec.Step) { s.Helm.Chart = "../elsewhere" },
		"values": func(s *spec.Step) { s.Helm.Values = []string{"a/../../x.yaml"} },
	} {
		t.Run(name, func(t *testing.T) {
			step := helmUpgradeStep()
			edit(&step)
			_, run := helmHarness(t, step, helmSettings(), nil)
			m, state := run()
			if c, ok := check(m, "site", "placeholders hm"); state != "failed" || !ok || c.Status != "failed" {
				t.Errorf("state %q, check %+v (%v)", state, c, ok)
			}
		})
	}
}

func TestHelmRepositoryMatching(t *testing.T) {
	repos := []store.HelmRepository{
		{Name: "charts", URL: "https://charts.example.com/stable"},
		{Name: "reg", URL: "oci://reg.example.com/team"},
		{Name: "reg-deep", URL: "oci://reg.example.com/team/deep/"},
	}
	repoStep := func(chart, repo string) spec.Step {
		step := helmUpgradeStep()
		step.From, step.Helm.Values = "", nil
		step.Helm.Chart, step.Helm.Repo, step.Helm.Version = chart, repo, "1.4.2"
		return step
	}
	tests := []struct {
		name        string
		chart, repo string
		kind, want  string
	}{
		{"repo exact", "web", "https://charts.example.com/stable", spec.HelmChartRepo, "charts"},
		{"repo with trailing slash", "web", "https://charts.example.com/stable/", spec.HelmChartRepo, "charts"},
		{"repo with no match", "web", "https://public.example.com", spec.HelmChartRepo, ""},
		{"oci prefix", "oci://reg.example.com/team/web", "", spec.HelmChartOCI, "reg"},
		{"oci longest prefix wins", "oci://reg.example.com/team/deep/web", "", spec.HelmChartOCI, "reg-deep"},
		{"oci prefix only at a slash", "oci://reg.example.com/teammate/web", "", spec.HelmChartOCI, ""},
		{"oci with no match", "oci://other.example.com/web", "", spec.HelmChartOCI, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, run := helmHarness(t, repoStep(tt.chart, tt.repo), helmSettings(), repos)
			m, state := run()
			got := helmPlanOf(t, m)
			if state != "succeeded" || got.Repository != tt.want || got.ChartKind != tt.kind || got.Version != "1.4.2" || got.From != "" || got.Commit != "" {
				t.Errorf("state %q, pinned %+v", state, *got)
			}
		})
	}
	t.Run("repositories that cannot be read fail the plan", func(t *testing.T) {
		h, run := helmHarness(t, repoStep("web", "https://charts.example.com/stable"), helmSettings(), repos)
		h.deps.HelmRepositories = func(context.Context) ([]store.HelmRepository, error) { return nil, context.DeadlineExceeded }
		m, state := run()
		if c, ok := check(m, "site", "helm is configured hm"); state != "failed" || !ok || c.Status != "failed" {
			t.Errorf("state %q, check %+v (%v)", state, c, ok)
		}
	})
}

func TestHelmRollbackAndUninstallPinNoChart(t *testing.T) {
	step := helmUpgradeStep()
	step.Use = spec.ActionHelmRollback
	step.From = ""
	step.Helm = &spec.HelmStep{Cluster: "prod", Namespace: "web", Release: "web", Revision: 3}
	_, run := helmHarness(t, step, helmSettings(), nil)
	m, state := run()
	got := helmPlanOf(t, m)
	if state != "succeeded" || got.Chart != "" || got.ChartKind != "" || got.Revision != 3 || got.HelmTimeout != 15*time.Minute {
		t.Errorf("state %q, pinned %+v", state, *got)
	}
}

func TestHelmStepWithoutFromStillNeedsTheWorkspaceBucket(t *testing.T) {
	step := helmUpgradeStep()
	step.From, step.Needs = "", nil
	step.Helm = &spec.HelmStep{Cluster: "prod", Namespace: "web", Release: "web", Chart: "oci://registry.example.com/charts/web", Version: "1.2.3"}
	h, run := helmHarness(t, step, helmSettings(), nil)
	h.deps.WorkspaceBucket = ""
	m, state := run()
	if c, ok := check(m, "site", "workspace configured"); state != "failed" || !ok || c.Status != "failed" || !strings.Contains(c.Detail, "YUMDRAKE_WORKSPACE_BUCKET") {
		t.Errorf("state %q, check %+v (%v)", state, c, ok)
	}
}
