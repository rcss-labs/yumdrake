package engine

import (
	"slices"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

func k8sPlanFixture(step spec.Step) (spec.Job, spec.Inventory, Selection) {
	inv := spec.Inventory{
		Environments: []spec.Environment{{Name: "dev", Label: "nonprod", AWSAccount: testAccount}},
		Services: map[string]spec.Service{
			"site": {Name: "site", Environments: map[string]spec.ServiceEnv{"dev": {}}},
			"docs": {Name: "docs", Environments: map[string]spec.ServiceEnv{"dev": {}}},
		},
	}
	step.Name, step.Group, step.RunIn = "roll", "fe", "ai-use1"
	job := spec.Job{
		ID: "kube", Labels: []string{"nonprod"},
		Groups: []spec.Group{{ID: "fe", Services: []string{"site", "docs"}}},
		Steps:  []spec.Step{step},
	}
	return job, inv, Selection{"fe": {Services: map[string]string{"site": "", "docs": ""}}}
}

func k8sRestart(workload string) spec.Step {
	return spec.Step{Use: spec.ActionK8sRestart, K8s: &spec.K8sStep{Cluster: "prod-eks", Namespace: "web", Workload: workload}}
}

// A k8s step that changes the cluster takes the lock of the object it changes.
func TestBuildLocksTheObjectOfAK8sStep(t *testing.T) {
	job, inv, _ := k8sPlanFixture(k8sRestart("deployment/api"))
	sel := Selection{"fe": {Services: map[string]string{"site": ""}}}
	built, problems := Build(job, inv, "dev", sel)
	if len(problems) > 0 {
		t.Fatalf("problems = %v", problems)
	}
	want := "k8s:" + testAccount + ":prod-eks:web/deployment/api"
	if !slices.Contains(built.Resources, want) || !slices.Contains(built.StepResources["roll"], want) {
		t.Errorf("resources = %v, step resources = %v, want %q", built.Resources, built.StepResources, want)
	}
}

// k8s-wait changes nothing, so it takes no lock.
func TestBuildLocksNothingForAK8sWait(t *testing.T) {
	step := spec.Step{Use: spec.ActionK8sWait, K8s: &spec.K8sStep{Cluster: "prod-eks", Namespace: "web", Workloads: []string{"deployment/api"}}}
	job, inv, sel := k8sPlanFixture(step)
	built, problems := Build(job, inv, "dev", sel)
	if len(problems) > 0 {
		t.Fatalf("problems = %v", problems)
	}
	for _, resource := range built.Resources {
		if strings.HasPrefix(resource, "k8s:") {
			t.Errorf("a k8s-wait took lock %q", resource)
		}
	}
}

// Two services of one step that name the same object would change it twice
// at once; refused whatever max_parallel says.
func TestBuildRefusesTwoServicesChangingOneKubernetesObject(t *testing.T) {
	for _, maxParallel := range []int{0, 1, 2} {
		step := k8sRestart("deployment/api")
		step.MaxParallel = maxParallel
		job, inv, sel := k8sPlanFixture(step)
		_, problems := Build(job, inv, "dev", sel)
		want := `services "docs" and "site" change the same Kubernetes object in step "roll": one object takes one change at a time`
		if !strings.Contains(problems.Error(), want) {
			t.Errorf("max_parallel %d: problems = %v, want %q", maxParallel, problems, want)
		}
	}
}

func k8sNamespaceJob(first, second spec.Step, secondNeedsFirst bool) (spec.Job, spec.Inventory, Selection) {
	job, inv, _ := k8sPlanFixture(first)
	first.Name, first.Group, first.RunIn = "first", "fe", "ai-use1"
	second.Name, second.Group, second.RunIn = "second", "fe", "ai-use1"
	if secondNeedsFirst {
		second.Needs = []spec.Need{{Step: "first", Scope: "step"}}
	}
	job.Steps = []spec.Step{first, second}
	return job, inv, Selection{"fe": {Services: map[string]string{"site": ""}}}
}

func k8sNamespaceStep(use, namespace string) spec.Step {
	return spec.Step{Use: use, K8s: &spec.K8sStep{Cluster: "prod-eks", Namespace: namespace, Workload: "deployment/api", Replicas: new(1)}}
}

func TestBuildRefusesUnorderedK8sShutdownAndScaleInOneNamespace(t *testing.T) {
	job, inv, sel := k8sNamespaceJob(k8sNamespaceStep(spec.ActionK8sShutdown, "web"), k8sNamespaceStep(spec.ActionK8sScale, "web"), false)
	_, problems := Build(job, inv, "dev", sel)
	want := `steps "first" and "second" change the same Kubernetes namespace (k8s:` + testAccount + `:prod-eks:web/): one must need the other`
	if !strings.Contains(problems.Error(), want) {
		t.Errorf("problems = %v, want %q", problems, want)
	}
}

func TestBuildRefusesUnorderedK8sShutdownAndResumeInOneNamespace(t *testing.T) {
	job, inv, sel := k8sNamespaceJob(k8sNamespaceStep(spec.ActionK8sShutdown, "web"), k8sNamespaceStep(spec.ActionK8sResume, "web"), false)
	_, problems := Build(job, inv, "dev", sel)
	if !strings.Contains(problems.Error(), "change the same Kubernetes namespace") {
		t.Errorf("problems = %v", problems)
	}
}

func TestBuildAllowsOrderedK8sShutdownAndRestartInOneNamespace(t *testing.T) {
	job, inv, sel := k8sNamespaceJob(k8sNamespaceStep(spec.ActionK8sShutdown, "web"), k8sNamespaceStep(spec.ActionK8sRestart, "web"), true)
	if _, problems := Build(job, inv, "dev", sel); len(problems) > 0 {
		t.Errorf("problems = %v", problems)
	}
}

func TestBuildAllowsUnorderedK8sShutdownsInDifferentNamespaces(t *testing.T) {
	job, inv, sel := k8sNamespaceJob(k8sNamespaceStep(spec.ActionK8sShutdown, "web"), k8sNamespaceStep(spec.ActionK8sScale, "jobs"), false)
	if _, problems := Build(job, inv, "dev", sel); len(problems) > 0 {
		t.Errorf("problems = %v", problems)
	}
}

func TestBuildNeverRefusesAK8sWaitNextToAShutdown(t *testing.T) {
	wait := spec.Step{Use: spec.ActionK8sWait, K8s: &spec.K8sStep{Cluster: "prod-eks", Namespace: "web", Workloads: []string{"deployment/api"}}}
	job, inv, sel := k8sNamespaceJob(k8sNamespaceStep(spec.ActionK8sShutdown, "web"), wait, false)
	if _, problems := Build(job, inv, "dev", sel); len(problems) > 0 {
		t.Errorf("problems = %v", problems)
	}
}
