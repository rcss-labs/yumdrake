package manifest

import "time"

// PlannedEKS is an eks-* step as the plan pinned it. The targets are the
// step's, placeholders filled in; the Current* fields are what the cluster
// showed when the run was planned, for people to read (the leg reads the live
// state again before it changes anything).
type PlannedEKS struct {
	// RunIn is the run location; Region its region as the plan saw it, which
	// is the cluster's region too. Cluster is allowed for RunIn in Admin, Helm.
	RunIn   string `json:"run_in"`
	Region  string `json:"region"`
	Cluster string `json:"cluster"`
	// ClusterVersion is the cluster's Kubernetes version (for example "1.30").
	ClusterVersion string `json:"cluster_version,omitempty"`

	// eks-nodegroup: Do is spec.EKSUpdateVersion or spec.EKSScale.
	Nodegroup string `json:"nodegroup,omitempty"`
	Do        string `json:"do,omitempty"`
	// update-version targets; "" means not given (AWS keeps or picks it).
	KubernetesVersion string `json:"kubernetes_version,omitempty"`
	ReleaseVersion    string `json:"release_version,omitempty"`
	// scale targets; nil means left as it is.
	Min     *int32 `json:"min,omitempty"`
	Max     *int32 `json:"max,omitempty"`
	Desired *int32 `json:"desired,omitempty"`
	// Current is the node group as the plan saw it; nil for eks-addon.
	Current *EKSNodegroupState `json:"current,omitempty"`

	// eks-addon: Version is the exact add-on version to update to;
	// ResolveConflicts is "none", "preserve" or "overwrite" (never "").
	Addon            string `json:"addon,omitempty"`
	Version          string `json:"version,omitempty"`
	ResolveConflicts string `json:"resolve_conflicts,omitempty"`
	// CurrentVersion is the add-on's version as the plan saw it.
	CurrentVersion string `json:"current_version,omitempty"`

	// InPlace says the plan found the targets already in place: the leg checks
	// again and, if they still are, changes nothing.
	InPlace bool `json:"in_place,omitempty"`
	// ApprovalTimeout is how long the leg waits for its approval (Admin,
	// Helm); 0 when the step has no approve.
	ApprovalTimeout time.Duration `json:"approval_timeout,omitempty"`
}

// EKSNodegroupState is what a node group showed.
type EKSNodegroupState struct {
	Status         string `json:"status"`
	Version        string `json:"version"`
	ReleaseVersion string `json:"release_version"`
	Min            int32  `json:"min"`
	Max            int32  `json:"max"`
	Desired        int32  `json:"desired"`
}
