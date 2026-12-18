package spec

import "strings"

// The helm-* steps run Helm in a one-off task of a run location, against an
// EKS cluster that Admin, Helm allows for that location.
const (
	ActionHelmDiff      = "helm-diff"
	ActionHelmUpgrade   = "helm-upgrade"
	ActionHelmRollback  = "helm-rollback"
	ActionHelmUninstall = "helm-uninstall"
)

// HelmActions are the helm-* steps.
var HelmActions = []string{ActionHelmDiff, ActionHelmUpgrade, ActionHelmRollback, ActionHelmUninstall}

// IsHelm says whether use is one of the helm-* steps.
func IsHelm(use string) bool {
	return use == ActionHelmDiff || use == ActionHelmUpgrade || use == ActionHelmRollback || use == ActionHelmUninstall
}

// HelmChangesRelease says whether the step changes its release (everything but helm-diff).
func HelmChangesRelease(use string) bool {
	return use == ActionHelmUpgrade || use == ActionHelmRollback || use == ActionHelmUninstall
}

// Chart kinds, as HelmStep.ChartKind gives them.
const (
	// HelmChartOCI is chart: oci://host/path/name, with version.
	HelmChartOCI = "oci"
	// HelmChartRepo is chart: <name> with repo: <https URL>, with version.
	HelmChartRepo = "repo"
	// HelmChartLocal is chart: <folder inside from>, pinned by the commit
	// that from was checked out at; version is refused.
	HelmChartLocal = "local"
)

// HelmStep holds the fields of the helm-* steps; Step.Helm is nil for every
// other step. Step.RunIn (run_in, required, written out) is the run location
// whose task role is Helm's identity; Step.From (shared) is the workspace
// folder a git-checkout step wrote, which holds a local chart and the values
// files; Step.Timeout bounds Helm's own --timeout; Step.Approvers is approve:
// (optional on helm-upgrade and helm-rollback, required on helm-uninstall);
// Step.Expect ("no-changes", helm-diff only) fails the leg on any change.
//
//   - all four: Cluster (an EKS cluster name, written out, in the run
//     location's region), Namespace (placeholders; required; "default" is
//     refused) and Release (placeholders).
//   - helm-diff and helm-upgrade: Chart, Repo, Version, Values and Set.
//   - helm-rollback: Revision (0 means the one before the current).
type HelmStep struct {
	Cluster   string `json:"cluster"`
	Namespace string `json:"namespace"`
	Release   string `json:"release"`
	// Chart is oci://..., a chart name (with Repo) or a folder inside From.
	Chart string `json:"chart,omitempty"`
	// Repo is the https URL of a chart repository, with a chart name only.
	Repo string `json:"repo,omitempty"`
	// Version is the exact chart version: required for oci and repo charts,
	// refused for a local chart. Never a range.
	Version string `json:"version,omitempty"`
	// Values are files inside From, given to Helm in order (-f).
	Values []string `json:"values,omitempty"`
	// Set are --set values; keys written out, values with placeholders.
	Set map[string]string `json:"set,omitempty"`
	// Revision is the revision helm-rollback goes back to; 0 is the previous one.
	Revision int `json:"revision,omitempty"`
}

// ChartKind is HelmChartOCI, HelmChartRepo or HelmChartLocal ("" without a chart).
func (h HelmStep) ChartKind() string {
	switch {
	case h.Chart == "":
		return ""
	case strings.HasPrefix(h.Chart, "oci://"):
		return HelmChartOCI
	case h.Repo != "":
		return HelmChartRepo
	}
	return HelmChartLocal
}

// HelmLock is the lock a filled-in helm step that changes its release takes,
// "" for any other step: helm:<account>:<cluster>:<namespace>/<release>. It
// leaves run_in out: clusters of the same name in two regions share a lock,
// which serialises more than needed but is the safe side.
func (s Step) HelmLock(account string) string {
	if s.Helm == nil || !HelmChangesRelease(s.Use) {
		return ""
	}
	h := s.Helm
	return "helm:" + account + ":" + h.Cluster + ":" + h.Namespace + "/" + h.Release
}
