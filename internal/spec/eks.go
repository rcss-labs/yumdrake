package spec

// The eks-* steps change an EKS cluster through the EKS API, from the runner,
// with the deployment role of the run's account in the region of the run
// location the step names (run_in). The cluster must be allowed for that run
// location in Admin, Helm, the same list the helm-* steps read.
const (
	ActionEKSNodegroup = "eks-nodegroup"
	ActionEKSAddon     = "eks-addon"
)

// EKSActions are the eks-* steps.
var EKSActions = []string{ActionEKSNodegroup, ActionEKSAddon}

// IsEKS says whether use is one of the eks-* steps.
func IsEKS(use string) bool { return use == ActionEKSNodegroup || use == ActionEKSAddon }

// The do values of eks-nodegroup.
const (
	// EKSUpdateVersion updates the node group to KubernetesVersion and/or
	// ReleaseVersion (eks:UpdateNodegroupVersion).
	EKSUpdateVersion = "update-version"
	// EKSScale sets the node group's min, max and desired size
	// (eks:UpdateNodegroupConfig), from Step.Min, Step.Max and Step.Desired.
	EKSScale = "scale"
)

// The resolve_conflicts values of eks-addon. EKSConflictsOverwrite also needs
// allow_overwrite: true on the step.
const (
	EKSConflictsNone      = "none"
	EKSConflictsPreserve  = "preserve"
	EKSConflictsOverwrite = "overwrite"
)

// EKSStep holds the fields of the eks-* steps; Step.EKS is nil for every other
// step. Step.RunIn (run_in, required, written out) names the run location: its
// region is the cluster's region. Step.Approvers is approve: (optional on
// both). Step.Timeout bounds the wait for the update.
//
//   - both: Cluster (an EKS cluster name, written out, as helm-* steps take it).
//   - eks-nodegroup: Nodegroup (placeholders) and Step.Do (update-version or
//     scale). update-version takes KubernetesVersion and/or ReleaseVersion (at
//     least one; placeholders, pinned once filled in: never "latest"); scale
//     takes Step.Min, Step.Max and Step.Desired (at least one, as asg-action's
//     do: set).
//   - eks-addon: Addon (placeholders), Version (required, placeholders, an
//     exact add-on version once filled in), ResolveConflicts ("" means
//     EKSConflictsNone) and AllowOverwrite (required true with
//     resolve_conflicts: overwrite, refused otherwise).
type EKSStep struct {
	Cluster string `json:"cluster"`

	Nodegroup         string `json:"nodegroup,omitempty"`
	KubernetesVersion string `json:"kubernetes_version,omitempty"`
	ReleaseVersion    string `json:"release_version,omitempty"`

	Addon            string `json:"addon,omitempty"`
	Version          string `json:"version,omitempty"`
	ResolveConflicts string `json:"resolve_conflicts,omitempty"`
	AllowOverwrite   bool   `json:"allow_overwrite,omitempty"`
}

// EffectiveResolveConflicts is ResolveConflicts with "" read as EKSConflictsNone.
func (e EKSStep) EffectiveResolveConflicts() string {
	if e.ResolveConflicts == "" {
		return EKSConflictsNone
	}
	return e.ResolveConflicts
}

// EKSLock is the lock a filled-in eks-* step takes, "" for any other step:
// eks:<account>:<cluster>:nodegroup/<name> or eks:<account>:<cluster>:addon/<name>.
// Like HelmLock it leaves the region out, which is the safe side.
func (s Step) EKSLock(account string) string {
	if s.EKS == nil {
		return ""
	}
	switch s.Use {
	case ActionEKSNodegroup:
		return "eks:" + account + ":" + s.EKS.Cluster + ":nodegroup/" + s.EKS.Nodegroup
	case ActionEKSAddon:
		return "eks:" + account + ":" + s.EKS.Cluster + ":addon/" + s.EKS.Addon
	}
	return ""
}
