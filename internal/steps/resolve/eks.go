package resolve

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	ekstypes "github.com/aws/aws-sdk-go-v2/service/eks/types"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// Check names of the eks steps; each is followed by " <step name>". The run
// location and cluster allow-list checks share their names with the helm steps'.
const (
	checkEKSAdmin          = "cluster allow-list is readable"
	checkEKSClusterActive  = "eks cluster is active"
	checkNodegroupReady    = "node group is ready"
	checkNodegroupVersion  = "node group version is valid"
	checkNodegroupSizes    = "node group sizes are valid"
	checkAddonInstalled    = "add-on is installed"
	checkAddonVersionOffer = "add-on version is offered"
)

// planEKS checks an eks-nodegroup or eks-addon step against Admin, Helm (run
// location, cluster) and the live cluster, and pins what the leg changes: the
// plan's PlannedEKS. Any failed check marks the step unreadable.
func (s *serviceRun) planEKS(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	fail := func(check, detail string) {
		plan.Unreadable = true
		s.add(&s.core, check+" "+step.Name, "failed", detail)
	}
	e := step.EKS
	if e == nil {
		fail(checkEKSAdmin, "the step has no eks fields")
		return
	}
	settings, _, err := s.r.helmAdminOf(ctx)
	if err != nil {
		fail(checkEKSAdmin, "could not read Admin, Helm: "+ErrorDetail("settings", err))
		return
	}

	var region string
	switch {
	case step.RunIn == "":
		fail(checkRunLocationAllowed, "an eks step needs run_in, a run location Admin, Helm allows")
	case !settings.AllowsRunLocation(step.RunIn):
		fail(checkRunLocationAllowed, fmt.Sprintf("run location %q has no cluster in Admin, Helm", step.RunIn))
	default:
		location, found := s.r.inventory.RunLocation(s.r.run.AWSAccount, step.RunIn)
		if !found {
			fail(checkRunLocationAllowed, fmt.Sprintf("account %s has no run location %q in the run's inventory snapshot", s.r.run.AWSAccount, step.RunIn))
			break
		}
		region = location.Region
		s.add(&s.core, checkRunLocationAllowed+" "+step.Name, "passed", fmt.Sprintf("run location %q of account %s (%s) is allowed in Admin, Helm", step.RunIn, s.r.run.AWSAccount, region))
		if settings.AllowsCluster(step.RunIn, e.Cluster) {
			s.add(&s.core, checkClusterAllowed+" "+step.Name, "passed", fmt.Sprintf("cluster %q is allowed for run location %q in Admin, Helm", e.Cluster, step.RunIn))
		} else {
			fail(checkClusterAllowed, fmt.Sprintf("cluster %q is not allowed for run location %q in Admin, Helm", e.Cluster, step.RunIn))
		}
	}
	if plan.Unreadable {
		return
	}

	pinned := &manifest.PlannedEKS{RunIn: step.RunIn, Region: region, Cluster: e.Cluster}
	if step.Approvers != nil {
		pinned.ApprovalTimeout = settings.ApprovalTimeout()
	}
	clients, err := s.r.clientsForAccount(ctx, s.r.run.AWSAccount, region)
	if err != nil {
		fail(checkEKSClusterActive, ErrorDetail("sign-in", err))
		return
	}
	api := clients.EKS
	if api == nil {
		fail(checkEKSClusterActive, "no EKS client is available for this run")
		return
	}

	if !s.checkEKSCluster(ctx, api, step, pinned, fail) {
		return
	}
	switch step.Use {
	case spec.ActionEKSNodegroup:
		s.planNodegroup(ctx, api, step, pinned, fail)
	case spec.ActionEKSAddon:
		s.planAddon(ctx, api, step, pinned, fail)
	}
	if plan.Unreadable {
		return
	}
	plan.EKS = pinned
}

// checkEKSCluster reads the cluster, requires it ACTIVE and pins its version.
func (s *serviceRun) checkEKSCluster(ctx context.Context, api EKSAPI, step spec.Step, pinned *manifest.PlannedEKS, fail func(check, detail string)) bool {
	var out *eks.DescribeClusterOutput
	err := s.call(ctx, "eks:DescribeCluster", pinned.Cluster, func(ctx context.Context) (callErr error) {
		out, callErr = api.DescribeCluster(ctx, &eks.DescribeClusterInput{Name: aws.String(pinned.Cluster)})
		return callErr
	})
	switch {
	case err != nil && ErrorCode(err) == "ResourceNotFoundException":
		fail(checkEKSClusterActive, fmt.Sprintf("cluster %q does not exist in %s", pinned.Cluster, pinned.Region))
		return false
	case err != nil:
		fail(checkEKSClusterActive, ErrorDetail("eks:DescribeCluster", err))
		return false
	case out.Cluster == nil || out.Cluster.Status != ekstypes.ClusterStatusActive:
		status := "unknown"
		if out.Cluster != nil {
			status = string(out.Cluster.Status)
		}
		fail(checkEKSClusterActive, fmt.Sprintf("cluster %q is %s, not ACTIVE", pinned.Cluster, status))
		return false
	}
	pinned.ClusterVersion = aws.ToString(out.Cluster.Version)
	s.add(&s.core, checkEKSClusterActive+" "+step.Name, "passed", fmt.Sprintf("cluster %q is ACTIVE at Kubernetes %s", pinned.Cluster, pinned.ClusterVersion))
	return true
}

// planNodegroup reads the node group and judges the step's targets against it.
func (s *serviceRun) planNodegroup(ctx context.Context, api EKSAPI, step spec.Step, pinned *manifest.PlannedEKS, fail func(check, detail string)) {
	e := step.EKS
	pinned.Nodegroup, pinned.Do = e.Nodegroup, step.Do
	var out *eks.DescribeNodegroupOutput
	err := s.call(ctx, "eks:DescribeNodegroup", pinned.Cluster+"/"+e.Nodegroup, func(ctx context.Context) (callErr error) {
		out, callErr = api.DescribeNodegroup(ctx, &eks.DescribeNodegroupInput{ClusterName: aws.String(pinned.Cluster), NodegroupName: aws.String(e.Nodegroup)})
		return callErr
	})
	switch {
	case err != nil && ErrorCode(err) == "ResourceNotFoundException":
		fail(checkNodegroupReady, fmt.Sprintf("node group %q does not exist in cluster %q", e.Nodegroup, pinned.Cluster))
		return
	case err != nil:
		fail(checkNodegroupReady, ErrorDetail("eks:DescribeNodegroup", err))
		return
	case out.Nodegroup == nil:
		fail(checkNodegroupReady, fmt.Sprintf("node group %q was not returned", e.Nodegroup))
		return
	case out.Nodegroup.Status != ekstypes.NodegroupStatusActive && out.Nodegroup.Status != ekstypes.NodegroupStatusDegraded:
		fail(checkNodegroupReady, fmt.Sprintf("node group %q is %s, not ACTIVE", e.Nodegroup, out.Nodegroup.Status))
		return
	}
	group := out.Nodegroup
	current := &manifest.EKSNodegroupState{
		Status: string(group.Status), Version: aws.ToString(group.Version), ReleaseVersion: aws.ToString(group.ReleaseVersion),
	}
	if sc := group.ScalingConfig; sc != nil {
		current.Min, current.Max, current.Desired = aws.ToInt32(sc.MinSize), aws.ToInt32(sc.MaxSize), aws.ToInt32(sc.DesiredSize)
	}
	pinned.Current = current
	s.add(&s.core, checkNodegroupReady+" "+step.Name, "passed", fmt.Sprintf("node group %q is %s at Kubernetes %s", e.Nodegroup, current.Status, current.Version))

	switch step.Do {
	case spec.EKSUpdateVersion:
		pinned.KubernetesVersion, pinned.ReleaseVersion = e.KubernetesVersion, e.ReleaseVersion
		s.checkNodegroupVersion(step, pinned, fail)
	case spec.EKSScale:
		s.checkNodegroupSizes(step, pinned, fail)
	default:
		fail(checkNodegroupVersion, fmt.Sprintf("do %q is not update-version or scale", step.Do))
	}
}

// kubernetesMinor reads the minor number of a "1.N" Kubernetes version.
func kubernetesMinor(version string) (int, bool) {
	major, minor, found := strings.Cut(version, ".")
	if !found || major != "1" {
		return 0, false
	}
	n, err := strconv.Atoi(minor)
	return n, err == nil && n >= 0
}

func (s *serviceRun) checkNodegroupVersion(step spec.Step, pinned *manifest.PlannedEKS, fail func(check, detail string)) {
	current := pinned.Current
	pinned.InPlace = (pinned.KubernetesVersion == "" || pinned.KubernetesVersion == current.Version) &&
		(pinned.ReleaseVersion == "" || pinned.ReleaseVersion == current.ReleaseVersion)
	if pinned.KubernetesVersion != "" {
		target, okTarget := kubernetesMinor(pinned.KubernetesVersion)
		cluster, okCluster := kubernetesMinor(pinned.ClusterVersion)
		node, okNode := kubernetesMinor(current.Version)
		switch {
		case !okTarget:
			fail(checkNodegroupVersion, fmt.Sprintf("kubernetes_version %q is not a Kubernetes version like 1.30", pinned.KubernetesVersion))
			return
		case !okCluster:
			fail(checkNodegroupVersion, fmt.Sprintf("the cluster's version %q is not a Kubernetes version like 1.30", pinned.ClusterVersion))
			return
		case !okNode:
			fail(checkNodegroupVersion, fmt.Sprintf("the node group's version %q is not a Kubernetes version like 1.30", current.Version))
			return
		case target > cluster:
			fail(checkNodegroupVersion, fmt.Sprintf("kubernetes_version %s is above the cluster's %s: a node group cannot be newer than its control plane", pinned.KubernetesVersion, pinned.ClusterVersion))
			return
		case target < node:
			fail(checkNodegroupVersion, fmt.Sprintf("kubernetes_version %s is below the node group's %s: a node group cannot be downgraded", pinned.KubernetesVersion, current.Version))
			return
		}
	}
	if pinned.InPlace {
		s.add(&s.core, checkNodegroupVersion+" "+step.Name, "passed", fmt.Sprintf("already at Kubernetes %s, release %s: nothing to change", current.Version, current.ReleaseVersion))
		return
	}
	s.add(&s.core, checkNodegroupVersion+" "+step.Name, "passed", fmt.Sprintf("Kubernetes %s (cluster %s, node group now %s) is allowed", orNone(pinned.KubernetesVersion), pinned.ClusterVersion, current.Version))
}

func orNone(v string) string {
	if v == "" {
		return "(unchanged)"
	}
	return v
}

func (s *serviceRun) checkNodegroupSizes(step spec.Step, pinned *manifest.PlannedEKS, fail func(check, detail string)) {
	var err error
	for _, size := range []struct {
		name string
		text string
		into **int32
	}{{"min", step.Min, &pinned.Min}, {"max", step.Max, &pinned.Max}, {"desired", step.Desired, &pinned.Desired}} {
		if size.text == "" {
			continue
		}
		n, parseErr := strconv.ParseInt(size.text, 10, 32)
		if parseErr != nil || n < 0 {
			err = fmt.Errorf("%s %q is not a whole number of nodes", size.name, size.text)
			break
		}
		value := int32(n)
		*size.into = &value
	}
	if err != nil {
		fail(checkNodegroupSizes, err.Error())
		return
	}
	current := pinned.Current
	lo, hi, want := current.Min, current.Max, current.Desired
	if pinned.Min != nil {
		lo = *pinned.Min
	}
	if pinned.Max != nil {
		hi = *pinned.Max
	}
	if pinned.Desired != nil {
		want = *pinned.Desired
	}
	switch {
	case hi < 1:
		fail(checkNodegroupSizes, "a node group's max must be at least 1")
		return
	case lo > want:
		fail(checkNodegroupSizes, fmt.Sprintf("min %d is above desired %d", lo, want))
		return
	case want > hi:
		fail(checkNodegroupSizes, fmt.Sprintf("desired %d is above max %d", want, hi))
		return
	}
	pinned.InPlace = lo == current.Min && hi == current.Max && want == current.Desired
	detail := fmt.Sprintf("min %d, max %d, desired %d hold min <= desired <= max (now %d, %d, %d)", lo, hi, want, current.Min, current.Max, current.Desired)
	if pinned.InPlace {
		detail = fmt.Sprintf("already at min %d, max %d, desired %d: nothing to change", lo, hi, want)
	}
	s.add(&s.core, checkNodegroupSizes+" "+step.Name, "passed", detail)
}

// planAddon reads the add-on and requires its target version to be offered
// for the cluster's Kubernetes version.
func (s *serviceRun) planAddon(ctx context.Context, api EKSAPI, step spec.Step, pinned *manifest.PlannedEKS, fail func(check, detail string)) {
	e := step.EKS
	pinned.Addon, pinned.Version = e.Addon, e.Version
	pinned.ResolveConflicts = e.EffectiveResolveConflicts()
	var out *eks.DescribeAddonOutput
	err := s.call(ctx, "eks:DescribeAddon", pinned.Cluster+"/"+e.Addon, func(ctx context.Context) (callErr error) {
		out, callErr = api.DescribeAddon(ctx, &eks.DescribeAddonInput{ClusterName: aws.String(pinned.Cluster), AddonName: aws.String(e.Addon)})
		return callErr
	})
	switch {
	case err != nil && ErrorCode(err) == "ResourceNotFoundException":
		fail(checkAddonInstalled, fmt.Sprintf("add-on %q is not installed in cluster %q", e.Addon, pinned.Cluster))
		return
	case err != nil:
		fail(checkAddonInstalled, ErrorDetail("eks:DescribeAddon", err))
		return
	case out.Addon == nil:
		fail(checkAddonInstalled, fmt.Sprintf("add-on %q was not returned", e.Addon))
		return
	}
	switch out.Addon.Status {
	case ekstypes.AddonStatusActive, ekstypes.AddonStatusDegraded, ekstypes.AddonStatusUpdateFailed:
	default:
		fail(checkAddonInstalled, fmt.Sprintf("add-on %q is %s, not ACTIVE", e.Addon, out.Addon.Status))
		return
	}
	pinned.CurrentVersion = aws.ToString(out.Addon.AddonVersion)
	s.add(&s.core, checkAddonInstalled+" "+step.Name, "passed", fmt.Sprintf("add-on %q is %s at %s", e.Addon, out.Addon.Status, pinned.CurrentVersion))

	offered, err := s.addonVersionOffered(ctx, api, pinned)
	switch {
	case err != nil:
		fail(checkAddonVersionOffer, ErrorDetail("eks:DescribeAddonVersions", err))
		return
	case !offered:
		fail(checkAddonVersionOffer, fmt.Sprintf("version %s of add-on %q is not offered for Kubernetes %s", pinned.Version, e.Addon, pinned.ClusterVersion))
		return
	}
	pinned.InPlace = pinned.CurrentVersion == pinned.Version
	detail := fmt.Sprintf("version %s is offered for Kubernetes %s (now %s)", pinned.Version, pinned.ClusterVersion, pinned.CurrentVersion)
	if pinned.InPlace {
		detail = fmt.Sprintf("already at %s: nothing to change", pinned.Version)
	}
	s.add(&s.core, checkAddonVersionOffer+" "+step.Name, "passed", detail)
}

func (s *serviceRun) addonVersionOffered(ctx context.Context, api EKSAPI, pinned *manifest.PlannedEKS) (bool, error) {
	var token *string
	for {
		var out *eks.DescribeAddonVersionsOutput
		err := s.call(ctx, "eks:DescribeAddonVersions", pinned.Addon, func(ctx context.Context) (callErr error) {
			out, callErr = api.DescribeAddonVersions(ctx, &eks.DescribeAddonVersionsInput{
				AddonName: aws.String(pinned.Addon), KubernetesVersion: aws.String(pinned.ClusterVersion), NextToken: token,
			})
			return callErr
		})
		if err != nil {
			return false, err
		}
		for _, addon := range out.Addons {
			for _, version := range addon.AddonVersions {
				if aws.ToString(version.AddonVersion) == pinned.Version {
					return true, nil
				}
			}
		}
		if out.NextToken == nil {
			return false, nil
		}
		token = out.NextToken
	}
}
