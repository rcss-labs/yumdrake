package spec

import "strings"

// The k8s-* steps run kubectl in a one-off task of a run location, against an
// EKS cluster that Admin, Helm allows for that location, exactly like the
// helm-* steps (same image, same allowed clusters, same identity).
const (
	ActionK8sJob      = "k8s-job"
	ActionK8sRestart  = "k8s-restart"
	ActionK8sScale    = "k8s-scale"
	ActionK8sShutdown = "k8s-shutdown"
	ActionK8sResume   = "k8s-resume"
	ActionK8sWait     = "k8s-wait"
	ActionK8sApply    = "k8s-apply"
	ActionK8sCronJob  = "k8s-cronjob"
)

// K8sActions are the k8s-* steps, in documentation order.
var K8sActions = []string{
	ActionK8sJob, ActionK8sRestart, ActionK8sScale, ActionK8sShutdown,
	ActionK8sResume, ActionK8sWait, ActionK8sApply, ActionK8sCronJob,
}

// IsK8s says whether use is one of the k8s-* steps.
func IsK8s(use string) bool {
	for _, a := range K8sActions {
		if a == use {
			return true
		}
	}
	return false
}

// K8sChanges says whether the step changes the cluster (every k8s step but k8s-wait).
func K8sChanges(use string) bool { return IsK8s(use) && use != ActionK8sWait }

// Workload kinds, as K8sStep.Workload and Workloads name them: "<kind>/<name>".
const (
	K8sDeployment  = "deployment"
	K8sStatefulSet = "statefulset"
	K8sDaemonSet   = "daemonset"
	K8sHPA         = "hpa"
	K8sJobKind     = "job"
	K8sPod         = "pod"
)

// k8s-cronjob's do: values.
const (
	K8sCronJobSuspend = "suspend"
	K8sCronJobResume  = "resume"
	K8sCronJobTrigger = "trigger"
)

// K8sStep holds the fields of the k8s-* steps; Step.K8s is nil for every
// other step. Shared Step fields: RunIn (run_in, required, written out),
// From (the git-checkout folder k8s-job's manifest and k8s-apply's manifests
// are read from), Timeout (how long the step waits for the Job, the rollout or
// the readiness; default Admin, Helm's Helm timeout), Approvers (approve:,
// optional on every step but k8s-wait, which refuses it) and Expect
// ("no-changes", k8s-apply only).
//
//   - all: Cluster (an EKS cluster name, written out) and Namespace
//     (placeholders; required; "default" is refused, also once filled in).
//   - k8s-job: exactly one of Manifest (a file inside From holding exactly
//     one batch/v1 Job) and FromCronJob (a CronJob name).
//   - k8s-restart: Workload (deployment/, statefulset/ or daemonset/<name>).
//   - k8s-scale: Workload (deployment/ or statefulset/<name>) with Replicas,
//     or hpa/<name> with Min and/or Max.
//   - k8s-shutdown, k8s-resume: Selector (optional equality-based label selector).
//   - k8s-wait: Workloads (kind/name, kinds deployment, statefulset,
//     daemonset; with Condition also job and pod) and Condition (optional
//     condition name: kubectl wait --for=condition=<Condition>).
//   - k8s-apply: Manifests (a file or folder inside From; default "."),
//     Kustomize (render with kustomize; also when the folder holds
//     kustomization.yaml) and AllowPrune.
//   - k8s-cronjob: CronJob, Do (suspend, resume or trigger) and Wait (trigger
//     only: wait for the Job's end).
type K8sStep struct {
	Cluster   string `json:"cluster"`
	Namespace string `json:"namespace"`

	Manifest    string `json:"manifest,omitempty"`
	FromCronJob string `json:"from_cronjob,omitempty"`

	Workload  string   `json:"workload,omitempty"`
	Workloads []string `json:"workloads,omitempty"`
	Replicas  *int     `json:"replicas,omitempty"`
	Min       *int     `json:"min,omitempty"`
	Max       *int     `json:"max,omitempty"`
	Condition string   `json:"condition,omitempty"`

	Selector string `json:"selector,omitempty"`

	Manifests  string `json:"manifests,omitempty"`
	Kustomize  bool   `json:"kustomize,omitempty"`
	AllowPrune bool   `json:"allow_prune,omitempty"`

	CronJob string `json:"cronjob,omitempty"`
	Do      string `json:"do,omitempty"`
	Wait    bool   `json:"wait,omitempty"`
}

// K8sLock is the lock a filled-in k8s step that changes the cluster takes,
// "" for any other step: k8s:<account>:<cluster>:<namespace>/<object>, where
// object is what the step changes:
//
//   - k8s-job: cronjob/<from_cronjob> or manifest/<manifest>
//   - k8s-restart, k8s-scale: the workload as written (deployment/api, hpa/api)
//   - k8s-shutdown, k8s-resume: "" (the whole namespace: the lock
//     k8s:<account>:<cluster>:<namespace>/ ends with "/", so store.AcquireLocks
//     treats it as a prefix that conflicts with every k8s lock of that
//     namespace across runs, and a shutdown and a resume of one namespace
//     conflict too. Within one run the locks never conflict, so
//     engine.Build refuses a job whose steps meet in a namespace with such a
//     lock unless one step needs the other)
//   - k8s-apply: apply/<step name>. The ApplySet a prune may delete is derived
//     from account, cluster, namespace, job and step, not from the manifests
//     path, so the lock follows the step: two runs of one step never overlap.
//     Two jobs with the same step name serialise too, the safe side.
//   - k8s-cronjob: cronjob/<cronjob>
//
// Like HelmLock it leaves run_in out.
func (s Step) K8sLock(account string) string {
	if s.K8s == nil || !K8sChanges(s.Use) {
		return ""
	}
	k := s.K8s
	var object string
	switch s.Use {
	case ActionK8sJob:
		if k.FromCronJob != "" {
			object = "cronjob/" + k.FromCronJob
		} else {
			object = "manifest/" + k.Manifest
		}
	case ActionK8sRestart, ActionK8sScale:
		object = strings.ToLower(k.Workload)
	case ActionK8sShutdown, ActionK8sResume:
		object = "" // the namespace prefix lock
	case ActionK8sApply:
		object = "apply/" + s.Name
	case ActionK8sCronJob:
		object = "cronjob/" + k.CronJob
	}
	return "k8s:" + account + ":" + k.Cluster + ":" + k.Namespace + "/" + object
}
