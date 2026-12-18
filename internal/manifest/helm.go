package manifest

import "time"

// PlannedHelm is a helm-* step as the plan pinned it. The image, the Helm and
// helm-diff versions, the timeouts and the cluster check come from Admin, Helm
// as they were when the run was planned; the leg uses exactly these.
type PlannedHelm struct {
	// RunIn is the run location; Region its region as the plan saw it, which
	// is the cluster's region too.
	RunIn   string `json:"run_in"`
	Region  string `json:"region"`
	Cluster string `json:"cluster"`
	// Namespace and Release have their placeholders filled in.
	Namespace string `json:"namespace"`
	Release   string `json:"release"`

	// Chart is the chart as the step names it (placeholders filled in);
	// ChartKind is spec.HelmChartOCI, HelmChartRepo or HelmChartLocal ("" for
	// helm-rollback and helm-uninstall). Repo is the repository URL of a repo
	// chart. Version is the exact chart version ("" for a local chart).
	Chart     string `json:"chart,omitempty"`
	ChartKind string `json:"chart_kind,omitempty"`
	Repo      string `json:"repo,omitempty"`
	Version   string `json:"version,omitempty"`
	// Repository is the name of the Admin, Helm private repository whose
	// credentials the task logs in with; "" means none (a public repository,
	// or OCI in ECR through the task role).
	Repository string `json:"repository,omitempty"`

	// From is the workspace folder entry the local chart and the values
	// files are read from ("" when the step reads neither); FromRepo and
	// Commit are the git-checkout step's that wrote it, for people to read.
	From     string `json:"from,omitempty"`
	FromRepo string `json:"from_repo,omitempty"`
	Commit   string `json:"commit,omitempty"`
	// Values are files inside From, in order.
	Values []string `json:"values,omitempty"`
	// Set are the --set values, placeholders filled in.
	Set map[string]string `json:"set,omitempty"`
	// Revision is helm-rollback's target revision; 0 is the previous one.
	Revision int `json:"revision,omitempty"`

	// Image is pinned by digest; HelmVersion and DiffVersion are the exact
	// versions the task checks the image has.
	Image       string `json:"image"`
	HelmVersion string `json:"helm_version"`
	DiffVersion string `json:"diff_version"`
	CPU         int    `json:"cpu"`
	Memory      int    `json:"memory"`

	// InspectTimeout bounds the task that diffs or inspects; HelmTimeout is
	// Helm's own --timeout for the change (the step's timeout, or Admin's
	// default); ApprovalTimeout how long the leg waits for its approval.
	InspectTimeout  time.Duration `json:"inspect_timeout"`
	HelmTimeout     time.Duration `json:"helm_timeout,omitempty"`
	ApprovalTimeout time.Duration `json:"approval_timeout,omitempty"`
	// Expect is "no-changes" or "" (helm-diff only).
	Expect string `json:"expect,omitempty"`
}
