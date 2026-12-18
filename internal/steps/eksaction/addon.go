package eksaction

import (
	"context"
	"fmt"
	"strconv"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	ekstypes "github.com/aws/aws-sdk-go-v2/service/eks/types"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

func (l *leg) addonTarget(plan manifest.PlannedEKS) bool {
	if plan.Addon == "" || plan.Version == "" {
		return false
	}
	var conflicts ekstypes.ResolveConflicts
	switch plan.ResolveConflicts {
	case "", spec.EKSConflictsNone:
		conflicts = ekstypes.ResolveConflictsNone
	case spec.EKSConflictsPreserve:
		conflicts = ekstypes.ResolveConflictsPreserve
	case spec.EKSConflictsOverwrite:
		conflicts = ekstypes.ResolveConflictsOverwrite
	default:
		return false
	}
	label := fmt.Sprintf("add-on %s of cluster %s", plan.Addon, plan.Cluster)
	read := func(ctx context.Context) (*ekstypes.Addon, error) {
		out, err := l.cl.EKS.DescribeAddon(ctx, &eks.DescribeAddonInput{ClusterName: aws.String(plan.Cluster), AddonName: aws.String(plan.Addon)})
		if err != nil {
			return nil, err
		}
		if out.Addon == nil {
			return nil, fmt.Errorf("the answer had no add-on")
		}
		return out.Addon, nil
	}
	l.t = target{
		label: label, name: plan.Addon,
		opName: "update-addon", changeAPI: "eks:UpdateAddon", updateType: ekstypes.UpdateTypeAddonUpdate,
		intent: map[string]string{"cluster": plan.Cluster, "addon": plan.Addon, "version": plan.Version, "resolve_conflicts": string(conflicts)},
		title:  fmt.Sprintf("Update %s to %s", label, plan.Version),
		read: func(ctx context.Context) (live, error) {
			addon, err := read(ctx)
			if err != nil {
				return live{}, err
			}
			usable := addon.Status == ekstypes.AddonStatusActive || addon.Status == ekstypes.AddonStatusDegraded || addon.Status == ekstypes.AddonStatusUpdateFailed
			have := aws.ToString(addon.AddonVersion)
			return live{status: string(addon.Status), usable: usable, inPlace: have == plan.Version, version: have, lines: []string{
				fmt.Sprintf("Version: %s -> %s", have, plan.Version),
				"Resolve conflicts: " + string(conflicts),
			}}, nil
		},
		start: func(ctx context.Context, token string) (string, error) {
			out, err := l.cl.EKS.UpdateAddon(ctx, &eks.UpdateAddonInput{
				ClusterName: aws.String(plan.Cluster), AddonName: aws.String(plan.Addon),
				AddonVersion: aws.String(plan.Version), ResolveConflicts: conflicts, ClientRequestToken: aws.String(token),
			})
			if err != nil {
				return "", err
			}
			return updateID(out.Update), nil
		},
		ready: func(ctx context.Context) (bool, string, error) {
			addon, err := read(ctx)
			if err != nil {
				return false, "", err
			}
			if addon.Status == ekstypes.AddonStatusActive && aws.ToString(addon.AddonVersion) == plan.Version {
				return true, "", nil
			}
			return false, fmt.Sprintf("%s at %s, not ACTIVE at %s", addon.Status, aws.ToString(addon.AddonVersion), plan.Version), nil
		},
		outputs: func(id string, changed bool, now live) map[string]string {
			version := now.version
			if changed {
				version = plan.Version
			}
			return map[string]string{"update_id": id, "version": version, "changed": strconv.FormatBool(changed)}
		},
	}
	return true
}
