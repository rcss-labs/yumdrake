package resolve_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/store"
)

func eksSettings() store.HelmSettings {
	s := store.DefaultHelmSettings() // no image: eks steps do not need one
	s.Clusters = []store.HelmCluster{{RunLocation: "ai-use1", Cluster: "prod-1"}}
	s.ApprovalTimeoutSeconds = 5400
	return s
}

func nodegroupVersionStep() spec.Step {
	return spec.Step{
		Name: "up", Use: spec.ActionEKSNodegroup, Group: "site", RunIn: "ai-use1", Do: spec.EKSUpdateVersion,
		EKS: &spec.EKSStep{Cluster: "prod-1", Nodegroup: "workers", KubernetesVersion: "1.30", ReleaseVersion: "1.30.4-20241109"},
	}
}

func nodegroupScaleStep(min, max, desired string) spec.Step {
	return spec.Step{
		Name: "up", Use: spec.ActionEKSNodegroup, Group: "site", RunIn: "ai-use1", Do: spec.EKSScale,
		Min: min, Max: max, Desired: desired,
		EKS: &spec.EKSStep{Cluster: "prod-1", Nodegroup: "workers"},
	}
}

func addonStep() spec.Step {
	return spec.Step{
		Name: "up", Use: spec.ActionEKSAddon, Group: "site", RunIn: "ai-use1",
		EKS: &spec.EKSStep{Cluster: "prod-1", Addon: "vpc-cni", Version: "v1.18.3-eksbuild.1"},
	}
}

// healthyEKS is a cluster at 1.30 whose node group runs 1.29 and whose add-on is older than the target.
func healthyEKS() *fakeEKS {
	return &fakeEKS{
		clusterStatus: "ACTIVE", clusterVersion: "1.30",
		nodegroup: &fakeNodegroup{status: "ACTIVE", version: "1.29", release: "1.29.8-20240901", min: 2, max: 6, desired: 3},
		addon:     &fakeAddon{status: "ACTIVE", version: "v1.18.1-eksbuild.1"},
		offered:   []string{"v1.18.1-eksbuild.1", "v1.18.3-eksbuild.1"},
	}
}

func eksHarness(t *testing.T, step spec.Step, settings store.HelmSettings, fake *fakeEKS) func() (manifest.Manifest, string) {
	t.Helper()
	h, task := newFrontendHarness(t, []spec.Step{step})
	withRunLocation(h, "ai-use1")
	h.deps.HelmSettings = func(context.Context) (store.HelmSettings, error) { return settings, nil }
	clients := h.deps.Clients
	h.deps.Clients = func(cfg aws.Config) resolve.Clients {
		if cfg.Region != "us-east-1" {
			t.Errorf("the clients were built for region %q, want the run location's us-east-1", cfg.Region)
		}
		c := clients(cfg)
		c.EKS = fake
		return c
	}
	return func() (manifest.Manifest, string) {
		out, m := h.run(t, task)
		return m, out.State
	}
}

func eksPlanOf(t *testing.T, m manifest.Manifest) manifest.StepPlan {
	t.Helper()
	steps := serviceOf(t, m, "site").Steps
	return steps[len(steps)-1]
}

func eksFailedCheck(t *testing.T, m manifest.Manifest, name, detail string) {
	t.Helper()
	c, ok := check(m, "site", name)
	if !ok || c.Status != "failed" || !strings.Contains(c.Detail, detail) {
		t.Errorf("check %q = %+v (%v), want failed containing %q", name, c, ok, detail)
	}
}

func TestEKSNodegroupUpdateVersionPlanPinsTheStateAndTargets(t *testing.T) {
	m, state := eksHarness(t, nodegroupVersionStep(), eksSettings(), healthyEKS())()
	plan := eksPlanOf(t, m)
	p := plan.EKS
	if state == "failed" || plan.Unreadable || p == nil {
		t.Fatalf("state %q, plan %+v", state, plan)
	}
	want := manifest.PlannedEKS{
		RunIn: "ai-use1", Region: "us-east-1", Cluster: "prod-1", ClusterVersion: "1.30",
		Nodegroup: "workers", Do: spec.EKSUpdateVersion, KubernetesVersion: "1.30", ReleaseVersion: "1.30.4-20241109",
		Current: &manifest.EKSNodegroupState{Status: "ACTIVE", Version: "1.29", ReleaseVersion: "1.29.8-20240901", Min: 2, Max: 6, Desired: 3},
	}
	if p.Current == nil || *p.Current != *want.Current {
		t.Fatalf("current = %+v", p.Current)
	}
	got := *p
	got.Current = want.Current
	if got != want {
		t.Errorf("plan = %+v, want %+v", got, want)
	}
	for _, name := range []string{"run location is allowed up", "cluster is allowed up", "eks cluster is active up", "node group is ready up", "node group version is valid up"} {
		if c, ok := check(m, "site", name); !ok || c.Status != "passed" {
			t.Errorf("check %q = %+v (%v)", name, c, ok)
		}
	}
}

func TestEKSApprovalTimeoutIsPinnedOnlyWithApprove(t *testing.T) {
	m, _ := eksHarness(t, nodegroupVersionStep(), eksSettings(), healthyEKS())()
	if got := eksPlanOf(t, m).EKS.ApprovalTimeout; got != 0 {
		t.Errorf("without approve: %v", got)
	}
	step := nodegroupVersionStep()
	step.Approvers = &spec.Approvers{Groups: []string{"platform"}}
	m, _ = eksHarness(t, step, eksSettings(), healthyEKS())()
	if got := eksPlanOf(t, m).EKS.ApprovalTimeout; got != 90*time.Minute {
		t.Errorf("with approve: %v", got)
	}
}

func TestEKSNodegroupScalePinsTheTargets(t *testing.T) {
	m, _ := eksHarness(t, nodegroupScaleStep("2", "10", "4"), eksSettings(), healthyEKS())()
	p := eksPlanOf(t, m).EKS
	if p == nil || p.Do != spec.EKSScale || p.Min == nil || *p.Min != 2 || p.Max == nil || *p.Max != 10 || p.Desired == nil || *p.Desired != 4 || p.InPlace {
		t.Errorf("plan = %+v", p)
	}
	m, _ = eksHarness(t, nodegroupScaleStep("", "", "5"), eksSettings(), healthyEKS())()
	p = eksPlanOf(t, m).EKS
	if p == nil || p.Min != nil || p.Max != nil || p.Desired == nil || *p.Desired != 5 {
		t.Errorf("only desired given: %+v", p)
	}
}

func TestEKSNodegroupScaleBreakingTheOrderOrMaxZeroIsRefused(t *testing.T) {
	// A filled-in max of 0 is refused by the step's own field check
	// (spec.CheckExpanded) before the plan reads the node group.
	for name, tc := range map[string]struct{ min, max, desired, check, detail string }{
		"min above the current desired": {"4", "", "", "node group sizes are valid up", "min 4 is above desired 3"},
		"desired above the current max": {"", "", "7", "node group sizes are valid up", "desired 7 is above max 6"},
		"max below the current desired": {"", "2", "", "node group sizes are valid up", "desired 3 is above max 2"},
		"max zero":                      {"0", "0", "0", "placeholders up", "max must be at least 1"},
	} {
		t.Run(name, func(t *testing.T) {
			m, state := eksHarness(t, nodegroupScaleStep(tc.min, tc.max, tc.desired), eksSettings(), healthyEKS())()
			eksFailedCheck(t, m, tc.check, tc.detail)
			if state != "failed" || !eksPlanOf(t, m).Unreadable {
				t.Errorf("state %q", state)
			}
		})
	}
}

func TestEKSInPlaceWhenTheTargetsAreAlreadyThere(t *testing.T) {
	t.Run("node group version", func(t *testing.T) {
		fake := healthyEKS()
		fake.nodegroup.version, fake.nodegroup.release = "1.30", "1.30.4-20241109"
		m, _ := eksHarness(t, nodegroupVersionStep(), eksSettings(), fake)()
		if p := eksPlanOf(t, m).EKS; p == nil || !p.InPlace {
			t.Errorf("plan = %+v", p)
		}
	})
	t.Run("node group sizes", func(t *testing.T) {
		m, _ := eksHarness(t, nodegroupScaleStep("2", "6", "3"), eksSettings(), healthyEKS())()
		if p := eksPlanOf(t, m).EKS; p == nil || !p.InPlace {
			t.Errorf("plan = %+v", p)
		}
	})
	t.Run("add-on", func(t *testing.T) {
		fake := healthyEKS()
		fake.addon.version = "v1.18.3-eksbuild.1"
		m, _ := eksHarness(t, addonStep(), eksSettings(), fake)()
		if p := eksPlanOf(t, m).EKS; p == nil || !p.InPlace {
			t.Errorf("plan = %+v", p)
		}
	})
}

func TestEKSNodegroupVersionBounds(t *testing.T) {
	t.Run("above the cluster's", func(t *testing.T) {
		step := nodegroupVersionStep()
		step.EKS.KubernetesVersion = "1.31"
		m, state := eksHarness(t, step, eksSettings(), healthyEKS())()
		eksFailedCheck(t, m, "node group version is valid up", "above the cluster's 1.30")
		if state != "failed" {
			t.Errorf("state %q", state)
		}
	})
	t.Run("below the node group's", func(t *testing.T) {
		step := nodegroupVersionStep()
		step.EKS.KubernetesVersion = "1.28"
		m, _ := eksHarness(t, step, eksSettings(), healthyEKS())()
		eksFailedCheck(t, m, "node group version is valid up", "below the node group's 1.29")
	})
	t.Run("an unparsable version fails clearly", func(t *testing.T) {
		fake := healthyEKS()
		fake.clusterVersion = "latest"
		m, _ := eksHarness(t, nodegroupVersionStep(), eksSettings(), fake)()
		eksFailedCheck(t, m, "node group version is valid up", `the cluster's version "latest" is not a Kubernetes version`)
	})
	t.Run("a release version alone needs no comparison", func(t *testing.T) {
		step := nodegroupVersionStep()
		step.EKS.KubernetesVersion = ""
		m, _ := eksHarness(t, step, eksSettings(), healthyEKS())()
		if p := eksPlanOf(t, m).EKS; p == nil || p.KubernetesVersion != "" || p.InPlace {
			t.Errorf("plan = %+v", p)
		}
	})
}

func TestEKSAddonPlanPinsTheCurrentVersionAndDefaultsResolveConflicts(t *testing.T) {
	fake := healthyEKS()
	m, _ := eksHarness(t, addonStep(), eksSettings(), fake)()
	p := eksPlanOf(t, m).EKS
	if p == nil || p.Addon != "vpc-cni" || p.Version != "v1.18.3-eksbuild.1" || p.CurrentVersion != "v1.18.1-eksbuild.1" ||
		p.ResolveConflicts != "none" || p.ClusterVersion != "1.30" || p.InPlace || p.Nodegroup != "" || p.Current != nil {
		t.Errorf("plan = %+v", p)
	}
	if fake.offeredFor != "1.30" {
		t.Errorf("versions asked for Kubernetes %q", fake.offeredFor)
	}
	step := addonStep()
	step.EKS.ResolveConflicts = spec.EKSConflictsPreserve
	m, _ = eksHarness(t, step, eksSettings(), healthyEKS())()
	if p := eksPlanOf(t, m).EKS; p == nil || p.ResolveConflicts != "preserve" {
		t.Errorf("plan = %+v", p)
	}
}

func TestEKSAddonInUpdateFailedIsPlanned(t *testing.T) {
	fake := healthyEKS()
	fake.addon.status = "UPDATE_FAILED"
	m, state := eksHarness(t, addonStep(), eksSettings(), fake)()
	if p := eksPlanOf(t, m).EKS; state == "failed" || p == nil || p.CurrentVersion != "v1.18.1-eksbuild.1" {
		t.Errorf("state %q, plan %+v", state, p)
	}
}

func TestEKSAddonVersionOnALaterPageOfOfferedVersionsIsFound(t *testing.T) {
	fake := healthyEKS()
	fake.offered = []string{"v1.17.1-eksbuild.1", "v1.18.1-eksbuild.1", "v1.18.3-eksbuild.1"}
	fake.offeredPerPage = 1
	m, state := eksHarness(t, addonStep(), eksSettings(), fake)()
	if p := eksPlanOf(t, m).EKS; state == "failed" || p == nil {
		t.Errorf("state %q, plan %+v", state, p)
	}
	if n := countCalls(fake, "DescribeAddonVersions"); n != 3 {
		t.Errorf("DescribeAddonVersions was called %d times, want 3 pages", n)
	}
}

func countCalls(f *fakeEKS, call string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == call {
			n++
		}
	}
	return n
}

func TestEKSAddonRefusals(t *testing.T) {
	t.Run("not installed", func(t *testing.T) {
		fake := healthyEKS()
		fake.addon = nil
		m, state := eksHarness(t, addonStep(), eksSettings(), fake)()
		eksFailedCheck(t, m, "add-on is installed up", "is not installed")
		if state != "failed" {
			t.Errorf("state %q", state)
		}
	})
	t.Run("version not offered for the cluster version", func(t *testing.T) {
		fake := healthyEKS()
		fake.offered = []string{"v1.18.1-eksbuild.1"}
		m, _ := eksHarness(t, addonStep(), eksSettings(), fake)()
		eksFailedCheck(t, m, "add-on version is offered up", "is not offered for Kubernetes 1.30")
	})
	t.Run("being updated", func(t *testing.T) {
		fake := healthyEKS()
		fake.addon.status = "UPDATING"
		m, _ := eksHarness(t, addonStep(), eksSettings(), fake)()
		eksFailedCheck(t, m, "add-on is installed up", "UPDATING")
	})
}

func TestEKSNodegroupAndClusterStateRefusals(t *testing.T) {
	t.Run("cluster not active", func(t *testing.T) {
		fake := healthyEKS()
		fake.clusterStatus = "UPDATING"
		m, state := eksHarness(t, nodegroupVersionStep(), eksSettings(), fake)()
		eksFailedCheck(t, m, "eks cluster is active up", "UPDATING, not ACTIVE")
		if state != "failed" || len(fake.calls) != 1 {
			t.Errorf("state %q, calls %v", state, fake.calls)
		}
	})
	t.Run("node group missing", func(t *testing.T) {
		fake := healthyEKS()
		fake.nodegroup = nil
		m, _ := eksHarness(t, nodegroupVersionStep(), eksSettings(), fake)()
		eksFailedCheck(t, m, "node group is ready up", "does not exist")
	})
	t.Run("node group updating", func(t *testing.T) {
		fake := healthyEKS()
		fake.nodegroup.status = "UPDATING"
		m, _ := eksHarness(t, nodegroupVersionStep(), eksSettings(), fake)()
		eksFailedCheck(t, m, "node group is ready up", "is UPDATING, not ACTIVE")
	})
	t.Run("a degraded node group may still be changed", func(t *testing.T) {
		fake := healthyEKS()
		fake.nodegroup.status = "DEGRADED"
		m, _ := eksHarness(t, nodegroupVersionStep(), eksSettings(), fake)()
		if p := eksPlanOf(t, m).EKS; p == nil || p.Current.Status != "DEGRADED" {
			t.Errorf("plan = %+v", p)
		}
	})
}

func TestEKSRunLocationAndClusterMustBeAllowed(t *testing.T) {
	t.Run("a run location without a cluster in Admin, Helm", func(t *testing.T) {
		settings := eksSettings()
		settings.Clusters = []store.HelmCluster{{RunLocation: "other", Cluster: "prod-1"}}
		fake := healthyEKS()
		m, state := eksHarness(t, nodegroupVersionStep(), settings, fake)()
		eksFailedCheck(t, m, "run location is allowed up", "has no cluster in Admin, Helm")
		if state != "failed" || len(fake.calls) != 0 {
			t.Errorf("state %q, calls %v", state, fake.calls)
		}
	})
	t.Run("a cluster Admin does not list for the location", func(t *testing.T) {
		step := addonStep()
		step.EKS.Cluster = "staging"
		fake := healthyEKS()
		m, state := eksHarness(t, step, eksSettings(), fake)()
		eksFailedCheck(t, m, "cluster is allowed up", `cluster "staging" is not allowed for run location "ai-use1" in Admin, Helm`)
		if state != "failed" || len(fake.calls) != 0 {
			t.Errorf("state %q, calls %v", state, fake.calls)
		}
	})
	t.Run("a location the account's snapshot lacks", func(t *testing.T) {
		settings := eksSettings()
		settings.Clusters = append(settings.Clusters, store.HelmCluster{RunLocation: "missing", Cluster: "prod-1"})
		step := addonStep()
		step.RunIn = "missing"
		m, _ := eksHarness(t, step, settings, healthyEKS())()
		eksFailedCheck(t, m, "run location is allowed up", "inventory snapshot")
	})
	t.Run("run_in is missing", func(t *testing.T) {
		step := addonStep()
		step.RunIn = ""
		m, _ := eksHarness(t, step, eksSettings(), healthyEKS())()
		eksFailedCheck(t, m, "run location is allowed up", "needs run_in")
	})
}

func TestEKSPlanNamesTheActionWhoseCallWasDenied(t *testing.T) {
	for name, tc := range map[string]struct {
		step   spec.Step
		denied string
		check  string
		detail string
	}{
		"cluster":        {nodegroupVersionStep(), "DescribeCluster", "eks cluster is active up", "eks:DescribeCluster failed: AccessDenied"},
		"node group":     {nodegroupVersionStep(), "DescribeNodegroup", "node group is ready up", "eks:DescribeNodegroup failed: AccessDenied"},
		"add-on":         {addonStep(), "DescribeAddon", "add-on is installed up", "eks:DescribeAddon failed: AccessDenied"},
		"add-on version": {addonStep(), "DescribeAddonVersions", "add-on version is offered up", "eks:DescribeAddonVersions failed: AccessDenied"},
	} {
		t.Run(name, func(t *testing.T) {
			fake := healthyEKS()
			fake.denied = map[string]bool{tc.denied: true}
			m, state := eksHarness(t, tc.step, eksSettings(), fake)()
			eksFailedCheck(t, m, tc.check, tc.detail)
			if state != "failed" || eksPlanOf(t, m).EKS != nil {
				t.Errorf("state %q", state)
			}
			if c, _ := check(m, "site", tc.check); strings.Contains(c.Detail, "secret") {
				t.Errorf("the detail quotes the AWS message: %q", c.Detail)
			}
		})
	}
}
