package resolve

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// checkKubectlConfigured is the check of the k8s-* steps that Admin, Helm is
// set up for kubectl (image and kubectl's version); followed by " <step name>".
// The run location and cluster checks share Helm's names.
const checkKubectlConfigured = "kubectl is configured"

// applySetOf names the apply set of a k8s-apply step: "yd-" and the first 16
// hex characters of the SHA-256 of account, cluster, namespace, job id and
// step name, joined by NUL bytes. It is the same on every run of one job's
// step (so a later run finds and may prune what an earlier run applied) and
// differs between jobs, steps, namespaces, clusters and accounts, so one step
// never prunes another's objects. It leaves out the manifests path on
// purpose: moving the folder must not orphan the objects already applied.
func applySetOf(account, cluster, namespace, jobID, stepName string) string {
	sum := sha256.Sum256([]byte(account + "\x00" + cluster + "\x00" + namespace + "\x00" + jobID + "\x00" + stepName))
	return "yd-" + hex.EncodeToString(sum[:])[:16]
}

// planK8s checks a k8s-* step against Admin, Helm (kubectl configured, run
// location, cluster) and pins what the leg runs: the plan's PlannedK8s. Any
// failed check marks the step unreadable, as helm's do.
func (s *serviceRun) planK8s(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	fail := func(check, detail string) {
		plan.Unreadable = true
		s.add(&s.core, check+" "+step.Name, "failed", detail)
	}
	k := step.K8s
	if k == nil {
		fail(checkKubectlConfigured, "the step has no k8s fields")
		return
	}
	if s.r.x.d.WorkspaceBucket == "" {
		already := false
		for _, c := range s.core {
			already = already || c.Name == checkWorkspace
		}
		if !already {
			s.add(&s.core, checkWorkspace, "failed", "step "+step.Name+" uses the run workspace, but YUMDRAKE_WORKSPACE_BUCKET is not set on the runner")
		}
		plan.Unreadable = true
	}
	settings, _, err := s.r.helmAdminOf(ctx)
	switch {
	case err != nil:
		fail(checkKubectlConfigured, "could not read Admin, Helm: "+ErrorDetail("settings", err))
		return
	case settings.Image == "":
		fail(checkKubectlConfigured, "Helm is not configured: set the image in Admin, Helm")
		return
	case settings.KubectlVersion == "":
		fail(checkKubectlConfigured, "kubectl's version is not set: set kubectl's version in Admin, Helm")
		return
	}
	s.add(&s.core, checkKubectlConfigured+" "+step.Name, "passed", "the image and kubectl's version are set in Admin, Helm")

	location, allowed := s.clusterLocation("k8s", step, settings, fail)
	if allowed {
		if settings.AllowsCluster(step.RunIn, k.Cluster) {
			s.add(&s.core, checkClusterAllowed+" "+step.Name, "passed", fmt.Sprintf("cluster %q is allowed for run location %q in Admin, Helm", k.Cluster, step.RunIn))
		} else {
			fail(checkClusterAllowed, fmt.Sprintf("cluster %q is not allowed for run location %q in Admin, Helm", k.Cluster, step.RunIn))
		}
	}
	if k.Manifest != "" && !insideFrom(k.Manifest) {
		fail(checkPlaceholders, fmt.Sprintf("manifest %q must be a file inside from once the placeholders are filled in", k.Manifest))
	}
	if k.Manifests != "" && !insideFrom(k.Manifests) {
		fail(checkPlaceholders, fmt.Sprintf("manifests %q must be inside from once the placeholders are filled in", k.Manifests))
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

	pinned := &manifest.PlannedK8s{
		Use: step.Use, RunIn: step.RunIn, Region: location.Region, Cluster: k.Cluster, Namespace: k.Namespace,
		Manifest: k.Manifest, FromCronJob: k.FromCronJob,
		Workload: strings.ToLower(k.Workload), Replicas: k.Replicas, Min: k.Min, Max: k.Max,
		Workloads: k.Workloads, Condition: k.Condition, Selector: k.Selector,
		Manifests: k.Manifests, Kustomize: k.Kustomize, AllowPrune: k.AllowPrune,
		CronJob: k.CronJob, Do: k.Do, Wait: k.Wait,
		From:  step.From,
		Image: settings.Image, KubectlVersion: settings.KubectlVersion,
		CPU: step.EffectiveCPU(), Memory: step.EffectiveMemory(),
		InspectTimeout: settings.DiffTimeout(), Timeout: settings.HelmTimeout(), Expect: step.Expect,
	}
	if step.Timeout > 0 {
		pinned.Timeout = step.Timeout
	}
	if step.Use == spec.ActionK8sApply {
		if pinned.Manifests == "" {
			pinned.Manifests = "."
		}
		pinned.ApplySet = applySetOf(s.r.run.AWSAccount, k.Cluster, k.Namespace, s.r.run.JobID, step.Name)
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
	plan.K8s = pinned
}
