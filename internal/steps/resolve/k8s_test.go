package resolve_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

func k8sSettings() store.HelmSettings {
	s := helmSettings()
	s.KubectlVersion = "1.31.2"
	return s
}

func k8sApplyStep() spec.Step {
	return spec.Step{
		Name: "ka", Use: spec.ActionK8sApply, Group: "site", RunIn: "ai-use1", From: "app",
		Needs: []spec.Need{{Step: "co", Scope: "step"}}, Expect: "no-changes",
		K8s: &spec.K8sStep{Cluster: "prod", Namespace: "web", Manifests: "deploy", AllowPrune: true},
	}
}

func k8sHarness(t *testing.T, step spec.Step, settings store.HelmSettings) (*frontendHarness, func() (manifest.Manifest, string)) {
	t.Helper()
	return helmHarness(t, step, settings, nil)
}

func k8sPlanOf(t *testing.T, m manifest.Manifest) *manifest.PlannedK8s {
	t.Helper()
	steps := serviceOf(t, m, "site").Steps
	last := steps[len(steps)-1]
	if last.K8s == nil {
		t.Fatalf("the plan pins no k8s block: %+v", last)
	}
	return last.K8s
}

func TestK8sPlanPinsEveryField(t *testing.T) {
	step := k8sApplyStep()
	step.CPU, step.Memory = 2048, 8192
	step.Approvers = &spec.Approvers{}
	step.K8s.Kustomize = true
	_, run := k8sHarness(t, step, k8sSettings())
	m, state := run()
	if state != "succeeded" {
		t.Fatalf("State = %q", state)
	}
	got := k8sPlanOf(t, m)
	if got.Use != spec.ActionK8sApply || got.RunIn != "ai-use1" || got.Region != "us-east-1" || got.Cluster != "prod" || got.Namespace != "web" ||
		got.Manifests != "deploy" || !got.Kustomize || !got.AllowPrune || got.Expect != "no-changes" ||
		got.From != "app" || got.FromRepo != appRepo || got.Commit != appCommit ||
		got.Image != helmImage || got.KubectlVersion != "1.31.2" || got.CPU != 2048 || got.Memory != 8192 ||
		got.InspectTimeout != 5*time.Minute || got.Timeout != 15*time.Minute || got.ApprovalTimeout != time.Hour || got.ApplySet == "" {
		t.Errorf("pinned %+v", *got)
	}
	for _, name := range []string{"kubectl is configured ka", "run location is allowed ka", "cluster is allowed ka", "run location is usable ka"} {
		if c, ok := check(m, "site", name); !ok || c.Status != "passed" {
			t.Errorf("check %q = %+v (%v)", name, c, ok)
		}
	}
}

func TestK8sPinsEachUsesFields(t *testing.T) {
	three, one := 3, 1
	base := func(use string, k *spec.K8sStep) spec.Step {
		return spec.Step{Name: "kx", Use: use, Group: "site", RunIn: "ai-use1", K8s: k}
	}
	tests := []struct {
		name  string
		step  spec.Step
		check func(*manifest.PlannedK8s) bool
	}{
		{"job manifest", func() spec.Step {
			s := base(spec.ActionK8sJob, &spec.K8sStep{Cluster: "prod", Namespace: "web", Manifest: "jobs/m.yaml"})
			s.From, s.Needs = "app", []spec.Need{{Step: "co", Scope: "step"}}
			return s
		}(), func(p *manifest.PlannedK8s) bool {
			return p.Manifest == "jobs/m.yaml" && p.From == "app" && p.FromRepo == appRepo
		}},
		{"job from cronjob", base(spec.ActionK8sJob, &spec.K8sStep{Cluster: "prod", Namespace: "web", FromCronJob: "nightly"}),
			func(p *manifest.PlannedK8s) bool {
				return p.FromCronJob == "nightly" && p.From == "" && p.Manifests == ""
			}},
		{"restart", base(spec.ActionK8sRestart, &spec.K8sStep{Cluster: "prod", Namespace: "web", Workload: "deployment/api"}),
			func(p *manifest.PlannedK8s) bool { return p.Workload == "deployment/api" && p.ApplySet == "" }},
		{"scale replicas", base(spec.ActionK8sScale, &spec.K8sStep{Cluster: "prod", Namespace: "web", Workload: "statefulset/db", Replicas: &three}),
			func(p *manifest.PlannedK8s) bool {
				return p.Workload == "statefulset/db" && p.Replicas != nil && *p.Replicas == 3
			}},
		{"scale hpa", base(spec.ActionK8sScale, &spec.K8sStep{Cluster: "prod", Namespace: "web", Workload: "hpa/api", Min: &one, Max: &three}),
			func(p *manifest.PlannedK8s) bool { return p.Min != nil && *p.Min == 1 && p.Max != nil && *p.Max == 3 }},
		{"shutdown", base(spec.ActionK8sShutdown, &spec.K8sStep{Cluster: "prod", Namespace: "web", Selector: "app=api"}),
			func(p *manifest.PlannedK8s) bool { return p.Selector == "app=api" }},
		{"resume", base(spec.ActionK8sResume, &spec.K8sStep{Cluster: "prod", Namespace: "web"}),
			func(p *manifest.PlannedK8s) bool { return p.Selector == "" }},
		{"wait", base(spec.ActionK8sWait, &spec.K8sStep{Cluster: "prod", Namespace: "web", Workloads: []string{"deployment/api", "job/m"}, Condition: "Complete"}),
			func(p *manifest.PlannedK8s) bool {
				return strings.Join(p.Workloads, ",") == "deployment/api,job/m" && p.Condition == "Complete"
			}},
		{"cronjob", base(spec.ActionK8sCronJob, &spec.K8sStep{Cluster: "prod", Namespace: "web", CronJob: "nightly", Do: spec.K8sCronJobTrigger, Wait: true}),
			func(p *manifest.PlannedK8s) bool { return p.CronJob == "nightly" && p.Do == "trigger" && p.Wait }},
		{"apply defaults manifests to .", func() spec.Step {
			s := k8sApplyStep()
			s.K8s.Manifests = ""
			return s
		}(), func(p *manifest.PlannedK8s) bool { return p.Manifests == "." && p.ApplySet != "" }},
		{"workload kind is lower case", base(spec.ActionK8sRestart, &spec.K8sStep{Cluster: "prod", Namespace: "web", Workload: "Deployment/api"}),
			func(p *manifest.PlannedK8s) bool { return p.Workload == "deployment/api" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, run := k8sHarness(t, tt.step, k8sSettings())
			m, state := run()
			got := k8sPlanOf(t, m)
			if state != "succeeded" || got.Use != tt.step.Use || !tt.check(got) {
				t.Errorf("state %q, pinned %+v", state, *got)
			}
		})
	}
}

func TestK8sTimeoutsDefaultAndStepOverride(t *testing.T) {
	t.Run("no approvers: no approval timeout; Helm's timeout", func(t *testing.T) {
		_, run := k8sHarness(t, k8sApplyStep(), k8sSettings())
		m, _ := run()
		if got := k8sPlanOf(t, m); got.ApprovalTimeout != 0 || got.Timeout != 15*time.Minute || got.InspectTimeout != 5*time.Minute {
			t.Errorf("pinned %+v", *got)
		}
	})
	t.Run("the step timeout wins", func(t *testing.T) {
		step := k8sApplyStep()
		step.Timeout = 7 * time.Minute
		_, run := k8sHarness(t, step, k8sSettings())
		m, _ := run()
		if got := k8sPlanOf(t, m); got.Timeout != 7*time.Minute || got.InspectTimeout != 5*time.Minute {
			t.Errorf("pinned %+v", *got)
		}
	})
}

// The apply set is "yd-" + the first 16 hex characters of the SHA-256 of
// account, cluster, namespace, job id and step name.
func TestK8sApplySet(t *testing.T) {
	applySetOf := func(t *testing.T, edit func(*spec.Step)) string {
		step := k8sApplyStep()
		if edit != nil {
			edit(&step)
		}
		settings := k8sSettings()
		settings.Clusters = append(settings.Clusters, store.HelmCluster{RunLocation: "ai-use1", Cluster: "staging"})
		_, run := k8sHarness(t, step, settings)
		m, state := run()
		if state != "succeeded" {
			t.Fatalf("State = %q", state)
		}
		return k8sPlanOf(t, m).ApplySet
	}
	base := applySetOf(t, nil)
	sum := sha256.Sum256([]byte(account + "\x00prod\x00web\x00" + testJobID + "\x00ka"))
	if want := "yd-" + hex.EncodeToString(sum[:])[:16]; base != want {
		t.Errorf("ApplySet = %q, want %q", base, want)
	}
	if again := applySetOf(t, nil); again != base {
		t.Errorf("a second plan of the same job and step gave %q, then %q", base, again)
	}
	if other := applySetOf(t, func(s *spec.Step) { s.K8s.Namespace = "other" }); other == base {
		t.Errorf("another namespace kept the apply set %q", base)
	}
	if other := applySetOf(t, func(s *spec.Step) { s.K8s.Cluster = "staging" }); other == base {
		t.Errorf("another cluster kept the apply set %q", base)
	}
	if other := applySetOf(t, func(s *spec.Step) { s.Name = "ka2" }); other == base {
		t.Errorf("another step kept the apply set %q", base)
	}
	if same := applySetOf(t, func(s *spec.Step) { s.K8s.Manifests = "elsewhere"; s.K8s.AllowPrune = false }); same != base {
		t.Errorf("a changed manifests folder changed the apply set: %q", same)
	}
}

func TestK8sNeedsSettings(t *testing.T) {
	cases := map[string]struct {
		edit   func(*store.HelmSettings)
		detail string
	}{
		"an image that is not set":  {func(s *store.HelmSettings) { s.Image = "" }, "set the image in Admin, Helm"},
		"a kubectl version not set": {func(s *store.HelmSettings) { s.KubectlVersion = "" }, "set kubectl's version in Admin, Helm"},
	}
	for name, tt := range cases {
		t.Run(name, func(t *testing.T) {
			settings := k8sSettings()
			tt.edit(&settings)
			_, run := k8sHarness(t, k8sApplyStep(), settings)
			m, state := run()
			if c, ok := check(m, "site", "kubectl is configured ka"); state != "failed" || !ok || c.Status != "failed" || !strings.Contains(c.Detail, tt.detail) {
				t.Errorf("state %q, check %+v (%v)", state, c, ok)
			}
		})
	}
	t.Run("settings that cannot be read fail the plan", func(t *testing.T) {
		h, run := k8sHarness(t, k8sApplyStep(), k8sSettings())
		h.deps.HelmSettings = func(context.Context) (store.HelmSettings, error) {
			return store.HelmSettings{}, context.DeadlineExceeded
		}
		m, state := run()
		if c, _ := check(m, "site", "kubectl is configured ka"); state != "failed" || c.Status != "failed" {
			t.Errorf("state %q, check %+v", state, c)
		}
	})
	t.Run("a runner without a loader has it not configured", func(t *testing.T) {
		h, run := k8sHarness(t, k8sApplyStep(), k8sSettings())
		h.deps.HelmSettings = nil
		m, state := run()
		if c, _ := check(m, "site", "kubectl is configured ka"); state != "failed" || c.Status != "failed" {
			t.Errorf("state %q, check %+v", state, c)
		}
	})
}

func TestK8sClusterAndRunLocationMustBeAllowed(t *testing.T) {
	t.Run("a cluster Admin does not list for the location", func(t *testing.T) {
		step := k8sApplyStep()
		step.K8s.Cluster = "staging"
		_, run := k8sHarness(t, step, k8sSettings())
		m, state := run()
		c, ok := check(m, "site", "cluster is allowed ka")
		if state != "failed" || !ok || c.Status != "failed" || c.Detail != `cluster "staging" is not allowed for run location "ai-use1" in Admin, Helm` {
			t.Errorf("state %q, check %+v (%v)", state, c, ok)
		}
	})
	t.Run("a location with no clusters is refused", func(t *testing.T) {
		settings := k8sSettings()
		settings.Clusters = []store.HelmCluster{{RunLocation: "other", Cluster: "prod"}}
		_, run := k8sHarness(t, k8sApplyStep(), settings)
		m, state := run()
		if c, ok := check(m, "site", "run location is allowed ka"); state != "failed" || !ok || c.Status != "failed" {
			t.Errorf("state %q, check %+v (%v)", state, c, ok)
		}
	})
	t.Run("a location the snapshot lacks is refused", func(t *testing.T) {
		settings := k8sSettings()
		settings.Clusters = append(settings.Clusters, store.HelmCluster{RunLocation: "missing", Cluster: "prod"})
		step := k8sApplyStep()
		step.RunIn = "missing"
		_, run := k8sHarness(t, step, settings)
		m, state := run()
		c, ok := check(m, "site", "run location is allowed ka")
		if state != "failed" || !ok || c.Status != "failed" || !strings.Contains(c.Detail, "inventory snapshot") {
			t.Errorf("state %q, check %+v (%v)", state, c, ok)
		}
	})
}

func TestK8sPathsStayInsideFrom(t *testing.T) {
	t.Run("manifests", func(t *testing.T) {
		step := k8sApplyStep()
		step.K8s.Manifests = "../elsewhere"
		_, run := k8sHarness(t, step, k8sSettings())
		m, state := run()
		if c, ok := check(m, "site", "placeholders ka"); state != "failed" || !ok || c.Status != "failed" {
			t.Errorf("state %q, check %+v (%v)", state, c, ok)
		}
	})
	t.Run("job manifest", func(t *testing.T) {
		step := spec.Step{
			Name: "kj", Use: spec.ActionK8sJob, Group: "site", RunIn: "ai-use1", From: "app", Needs: []spec.Need{{Step: "co", Scope: "step"}},
			K8s: &spec.K8sStep{Cluster: "prod", Namespace: "web", Manifest: "a/../../job.yaml"},
		}
		_, run := k8sHarness(t, step, k8sSettings())
		m, state := run()
		if c, ok := check(m, "site", "placeholders kj"); state != "failed" || !ok || c.Status != "failed" {
			t.Errorf("state %q, check %+v (%v)", state, c, ok)
		}
	})
}

func TestK8sUnreadableStepPinsNothing(t *testing.T) {
	settings := k8sSettings()
	settings.KubectlVersion = ""
	_, run := k8sHarness(t, k8sApplyStep(), settings)
	m, _ := run()
	steps := serviceOf(t, m, "site").Steps
	last := steps[len(steps)-1]
	if last.K8s != nil || !last.Unreadable {
		t.Errorf("unreadable step: %+v", last)
	}
}

func TestK8sStepWithoutFromStillNeedsTheWorkspaceBucket(t *testing.T) {
	step := spec.Step{Name: "kr", Use: spec.ActionK8sRestart, Group: "site", RunIn: "ai-use1",
		K8s: &spec.K8sStep{Cluster: "prod", Namespace: "web", Workload: "deployment/api"}}
	h, run := k8sHarness(t, step, k8sSettings())
	h.deps.WorkspaceBucket = ""
	m, state := run()
	if c, ok := check(m, "site", "workspace configured"); state != "failed" || !ok || c.Status != "failed" {
		t.Errorf("state %q, check %+v (%v)", state, c, ok)
	}
}
