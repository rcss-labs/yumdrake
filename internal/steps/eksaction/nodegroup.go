package eksaction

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

// buildTarget fills l.t from the plan; false says the plan is not usable for
// this executor.
func (l *leg) buildTarget(plan manifest.PlannedEKS) bool {
	switch l.x.kind {
	case spec.ActionEKSNodegroup:
		return l.nodegroupTarget(plan)
	case spec.ActionEKSAddon:
		return l.addonTarget(plan)
	}
	return false
}

func (l *leg) nodegroupTarget(plan manifest.PlannedEKS) bool {
	if plan.Nodegroup == "" {
		return false
	}
	t := target{
		label:     fmt.Sprintf("node group %s of cluster %s", plan.Nodegroup, plan.Cluster),
		name:      plan.Nodegroup,
		nodegroup: true,
	}
	read := func(ctx context.Context) (*ekstypes.Nodegroup, error) {
		out, err := l.cl.EKS.DescribeNodegroup(ctx, &eks.DescribeNodegroupInput{ClusterName: aws.String(plan.Cluster), NodegroupName: aws.String(plan.Nodegroup)})
		if err != nil {
			return nil, err
		}
		if out.Nodegroup == nil {
			return nil, fmt.Errorf("the answer had no node group")
		}
		return out.Nodegroup, nil
	}
	usable := func(ng *ekstypes.Nodegroup) bool {
		return ng.Status == ekstypes.NodegroupStatusActive || ng.Status == ekstypes.NodegroupStatusDegraded
	}
	switch plan.Do {
	case spec.EKSUpdateVersion:
		if plan.KubernetesVersion == "" && plan.ReleaseVersion == "" {
			return false
		}
		t.opName, t.changeAPI, t.updateType = "update-nodegroup-version", "eks:UpdateNodegroupVersion", ekstypes.UpdateTypeVersionUpdate
		t.intent = map[string]string{"cluster": plan.Cluster, "nodegroup": plan.Nodegroup, "version": plan.KubernetesVersion, "release_version": plan.ReleaseVersion}
		target := "Kubernetes " + plan.KubernetesVersion
		switch {
		case plan.KubernetesVersion == "":
			target = "release " + plan.ReleaseVersion
		case plan.ReleaseVersion != "":
			target += " (release " + plan.ReleaseVersion + ")"
		}
		t.title = fmt.Sprintf("Update %s to %s", t.label, target)
		t.read = func(ctx context.Context) (live, error) {
			ng, err := read(ctx)
			if err != nil {
				return live{}, err
			}
			now := live{status: string(ng.Status), usable: usable(ng), inPlace: true}
			if plan.KubernetesVersion != "" {
				now.inPlace = now.inPlace && aws.ToString(ng.Version) == plan.KubernetesVersion
				now.lines = append(now.lines, fmt.Sprintf("Kubernetes version: %s -> %s", aws.ToString(ng.Version), plan.KubernetesVersion))
			}
			if plan.ReleaseVersion != "" {
				now.inPlace = now.inPlace && aws.ToString(ng.ReleaseVersion) == plan.ReleaseVersion
				now.lines = append(now.lines, fmt.Sprintf("Release version: %s -> %s", aws.ToString(ng.ReleaseVersion), plan.ReleaseVersion))
			}
			return now, nil
		}
		t.start = func(ctx context.Context, token string) (string, error) {
			in := &eks.UpdateNodegroupVersionInput{ClusterName: aws.String(plan.Cluster), NodegroupName: aws.String(plan.Nodegroup), ClientRequestToken: aws.String(token)}
			if plan.KubernetesVersion != "" {
				in.Version = aws.String(plan.KubernetesVersion)
			}
			if plan.ReleaseVersion != "" {
				in.ReleaseVersion = aws.String(plan.ReleaseVersion)
			}
			out, err := l.cl.EKS.UpdateNodegroupVersion(ctx, in)
			if err != nil {
				return "", err
			}
			return updateID(out.Update), nil
		}
	case spec.EKSScale:
		if plan.Min == nil && plan.Max == nil && plan.Desired == nil {
			return false
		}
		t.opName, t.changeAPI, t.updateType = "update-nodegroup-config", "eks:UpdateNodegroupConfig", ekstypes.UpdateTypeConfigUpdate
		t.intent = map[string]any{"cluster": plan.Cluster, "nodegroup": plan.Nodegroup, "min": plan.Min, "max": plan.Max, "desired": plan.Desired}
		t.title = fmt.Sprintf("Scale %s to %s", t.label, sizesText(plan))
		t.read = func(ctx context.Context) (live, error) {
			ng, err := read(ctx)
			if err != nil {
				return live{}, err
			}
			now := live{status: string(ng.Status), usable: usable(ng), inPlace: true}
			var cur ekstypes.NodegroupScalingConfig
			if ng.ScalingConfig != nil {
				cur = *ng.ScalingConfig
			}
			for _, size := range []struct {
				name       string
				want, have *int32
			}{{"min", plan.Min, cur.MinSize}, {"max", plan.Max, cur.MaxSize}, {"desired", plan.Desired, cur.DesiredSize}} {
				if size.want == nil {
					continue
				}
				now.inPlace = now.inPlace && aws.ToInt32(size.have) == *size.want
				now.lines = append(now.lines, fmt.Sprintf("%s: %d -> %d", size.name, aws.ToInt32(size.have), *size.want))
			}
			return now, nil
		}
		t.start = func(ctx context.Context, token string) (string, error) {
			out, err := l.cl.EKS.UpdateNodegroupConfig(ctx, &eks.UpdateNodegroupConfigInput{
				ClusterName: aws.String(plan.Cluster), NodegroupName: aws.String(plan.Nodegroup), ClientRequestToken: aws.String(token),
				ScalingConfig: &ekstypes.NodegroupScalingConfig{MinSize: plan.Min, MaxSize: plan.Max, DesiredSize: plan.Desired},
			})
			if err != nil {
				return "", err
			}
			return updateID(out.Update), nil
		}
	default:
		return false
	}
	t.outputs = func(id string, changed bool, _ live) map[string]string {
		return map[string]string{"update_id": id, "status": "Successful", "changed": strconv.FormatBool(changed)}
	}
	l.t = t
	return true
}

func sizesText(plan manifest.PlannedEKS) string {
	var parts []string
	for _, size := range []struct {
		name string
		v    *int32
	}{{"min", plan.Min}, {"max", plan.Max}, {"desired", plan.Desired}} {
		if size.v != nil {
			parts = append(parts, fmt.Sprintf("%s %d", size.name, *size.v))
		}
	}
	return strings.Join(parts, ", ")
}

func updateID(update *ekstypes.Update) string {
	if update == nil {
		return ""
	}
	return aws.ToString(update.Id)
}
