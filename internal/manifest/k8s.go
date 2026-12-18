package manifest

import "time"

// PlannedK8s is a k8s-* step as the plan pinned it. The image, kubectl's
// version, the timeouts and the cluster check come from Admin, Helm as they
// were when the run was planned; the leg uses exactly these. Every name has
// its placeholders filled in.
type PlannedK8s struct {
	// Use is the step's use (spec.ActionK8s*).
	Use string `json:"use"`
	// RunIn is the run location; Region its region as the plan saw it, which
	// is the cluster's region too.
	RunIn     string `json:"run_in"`
	Region    string `json:"region"`
	Cluster   string `json:"cluster"`
	Namespace string `json:"namespace"`

	// k8s-job: Manifest (inside From) or FromCronJob.
	Manifest    string `json:"manifest,omitempty"`
	FromCronJob string `json:"from_cronjob,omitempty"`
	// k8s-restart, k8s-scale: Workload as "<kind>/<name>", kind lower case.
	Workload string `json:"workload,omitempty"`
	// k8s-scale: Replicas for a deployment or statefulset; Min and Max for an hpa.
	Replicas *int `json:"replicas,omitempty"`
	Min      *int `json:"min,omitempty"`
	Max      *int `json:"max,omitempty"`
	// k8s-wait: Workloads as "<kind>/<name>" and an optional Condition.
	Workloads []string `json:"workloads,omitempty"`
	Condition string   `json:"condition,omitempty"`
	// k8s-shutdown, k8s-resume: the optional label selector.
	Selector string `json:"selector,omitempty"`
	// k8s-apply: Manifests (inside From, "." for From itself), Kustomize,
	// AllowPrune and ApplySet, the value of the label every applied object
	// gets and the only objects a prune may delete (see k8s.ApplySetLabel).
	Manifests  string `json:"manifests,omitempty"`
	Kustomize  bool   `json:"kustomize,omitempty"`
	AllowPrune bool   `json:"allow_prune,omitempty"`
	ApplySet   string `json:"apply_set,omitempty"`
	// k8s-cronjob: CronJob, Do and Wait.
	CronJob string `json:"cronjob,omitempty"`
	Do      string `json:"do,omitempty"`
	Wait    bool   `json:"wait,omitempty"`

	// From is the workspace folder entry the manifests are read from ("" when
	// the step reads none); FromRepo and Commit are the git-checkout step's
	// that wrote it, for people to read.
	From     string `json:"from,omitempty"`
	FromRepo string `json:"from_repo,omitempty"`
	Commit   string `json:"commit,omitempty"`

	// Image is pinned by digest; KubectlVersion is the exact version the
	// task checks the image's kubectl is.
	Image          string `json:"image"`
	KubectlVersion string `json:"kubectl_version"`
	CPU            int    `json:"cpu"`
	Memory         int    `json:"memory"`

	// InspectTimeout bounds an inspect task; Timeout is how long the act
	// task waits for the Job, the rollout or the readiness (the step's
	// timeout, or Admin, Helm's Helm timeout); ApprovalTimeout how long the
	// leg waits for its approval (0 without approve:).
	InspectTimeout  time.Duration `json:"inspect_timeout"`
	Timeout         time.Duration `json:"timeout"`
	ApprovalTimeout time.Duration `json:"approval_timeout,omitempty"`
	// Expect is "no-changes" or "" (k8s-apply only).
	Expect string `json:"expect,omitempty"`
}
