// Package k8s is the k8s-* steps. Like the helm-* steps, Yumdrake runs
// kubectl itself in one-off Fargate tasks of a run location of the run's
// account, through run-code's task machinery (runcode.Tasks): the task's
// identity is the location's task role (which needs an EKS access entry on the
// cluster), manifests come from a git-checkout step's workspace folder, and
// files move only through presigned links. The image is Admin, Helm's, and the
// task checks its kubectl is the version Admin, Helm pins.
//
// A leg runs up to three tasks, each writing one small folder in the
// workspace (ReportFile, and ObjectsFile when it lists objects):
//
//   - inspect (k8s-scale, k8s-shutdown, k8s-resume, k8s-apply): reads what
//     the change would do. A report with changes=0 ends the leg succeeded,
//     with nothing asked and nothing changed.
//   - the approval, when the step has approve:.
//   - act: makes the change and waits (Job, rollout, readiness). k8s-scale,
//     k8s-shutdown, k8s-resume and k8s-apply act on exactly what was
//     inspected: the act script gets the Inspection and exits ExitStale,
//     changing nothing, when the cluster moved in between.
//   - cleanup (k8s-job and k8s-cronjob do: trigger): after a cancelled act
//     task, deletes the Job the act task created.
//
// Nothing sensitive leaves a task: only kinds, names, counts, statuses and
// replica numbers. Secret and ConfigMap data are never read, rendered
// manifests and diffs never printed or kept (only their SHA-256), and a
// tool's error lines are printed with every quoted value redacted
// (kubescript.ErrorFilter). A failed or timed-out Job's last LogTailLines
// log lines are printed to stderr (control characters removed, each line cut
// to 500 bytes), so they reach the leg's log as ecs-run-task's log tail does;
// nothing of a Job's log is kept otherwise.
package k8s

import "time"

// Phases of a leg, as View.Phase shows them.
const (
	PhaseInspecting       = "inspecting"
	PhaseNoChanges        = "no_changes"
	PhaseDiffed           = "diffed" // k8s-apply with expect: no-changes that found none, or read-only end
	PhaseAwaitingApproval = "awaiting_approval"
	PhaseRejected         = "rejected"
	PhaseExpired          = "expired"
	PhaseChanging         = "changing"
	PhaseWaiting          = "waiting" // k8s-wait
	PhaseCleaningUp       = "cleaning_up"
	PhaseDone             = "done"
	PhaseFailed           = "failed"
	PhaseCancelled        = "cancelled"
)

// Exit statuses of the task scripts. They stay below run-code's own (96 to
// 99), so the leg can word each failure.
const (
	ExitMissingTool = 10 // the image lacks kubectl, aws, sha256sum or a shell tool
	ExitVersion     = 11 // kubectl is not the version Admin, Helm pins
	ExitCluster     = 12 // the kubeconfig could not be made or the cluster refused the task role
	ExitNotFound    = 13 // the namespace, workload, CronJob or HPA does not exist
	ExitRefused     = 14 // the step is refused before it changes anything (see the log): not one Job, no requests and limits, another namespace, a cluster-wide kind
	ExitStale       = 15 // the cluster moved since the inspect task; nothing was changed
	ExitKubectl     = 16 // a kubectl command failed
	ExitTimeout     = 17 // the Job, rollout or readiness did not finish within the timeout
	ExitJobFailed   = 18 // the Job failed
	ExitRender      = 19 // the manifests could not be read or kustomize failed
	// ExitPartial: the change was started but not finished (for example some
	// workloads were scaled); the log names how far it got.
	ExitPartial = 20
)

// Names of the files a task keeps in its folder.
const (
	// ReportFile holds key=value lines; ParseReport reads it.
	ReportFile = "report"
	// ObjectsFile holds one tab-separated Object per line; ParseObjects reads it.
	ObjectsFile = "objects"
)

// Report keys every script may write. A step's fixed outputs (spec.FixedOutputs)
// are copied from the act task's report under the same names.
const (
	// KeyChanges is how many objects the change touches; 0 ends the leg with nothing to do.
	KeyChanges = "changes"
	// KeyRender is the hex SHA-256 of what k8s-apply renders and diffs.
	KeyRender = "render"
)

// Labels and annotations Yumdrake puts on objects.
const (
	// ApplySetLabel marks every object k8s-apply applies, with the value
	// PlannedK8s.ApplySet; a prune only ever deletes objects carrying it.
	ApplySetLabel = "yumdrake.io/apply-set"
	// ResumeAnnotation is what k8s-shutdown remembers on each Deployment,
	// StatefulSet and CronJob it changes (EncodeResume); k8s-resume restores
	// from it and removes it once the namespace is back. Like ecs-shutdown's
	// tag, it is written before anything is lowered, and a second shutdown
	// keeps the first record.
	ResumeAnnotation = "yumdrake.io/resume"
	// RunLabel and StepLabel mark the Jobs k8s-job and k8s-cronjob create.
	RunLabel  = "yumdrake.io/run"
	StepLabel = "yumdrake.io/step"
)

const (
	// JobTTLSeconds is the ttlSecondsAfterFinished every Job Yumdrake
	// creates gets: Kubernetes deletes it an hour after it ends.
	JobTTLSeconds = 3600
	// LogTailLines bounds the Job log a failed k8s-job prints (as ecs-run-task).
	LogTailLines = 50
	// MaxObjects bounds the objects a file lists; the counts stay exact.
	MaxObjects = 500
	// actGrace is added to the step's timeout for an act task's bound.
	actGrace = 10 * time.Minute
)

// Object is one object a task reads or changes: kinds, names and numbers only.
// Kind is the Kubernetes kind as kubectl prints it (Deployment, CronJob);
// Change is "add", "change", "remove", "prune" or "" (read only). Nil numbers
// were not read.
type Object struct {
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Namespace string `json:"namespace,omitempty"`
	Change    string `json:"change,omitempty"`
	// Replicas is the replica count (desired) the object has, or is set to;
	// Previous the one it had before the change (k8s-scale, k8s-shutdown,
	// k8s-resume); Ready the ready replicas.
	Replicas *int `json:"replicas,omitempty"`
	Previous *int `json:"previous,omitempty"`
	Ready    *int `json:"ready,omitempty"`
	// Min and Max are an HPA's.
	Min *int `json:"min,omitempty"`
	Max *int `json:"max,omitempty"`
	// Suspend is a CronJob's spec.suspend.
	Suspend *bool `json:"suspend,omitempty"`
	// Status is a short word: a Job's Complete or Failed, a pod phase, a
	// rollout's "ready".
	Status string `json:"status,omitempty"`
}

// Inspection is what a task's folder holds.
type Inspection struct {
	Report  map[string]string `json:"report"`
	Objects []Object          `json:"objects,omitempty"`
	// Truncated says Objects stops at MaxObjects.
	Truncated bool `json:"truncated,omitempty"`
}

// View is what the run page shows of a leg, in both the leg's checkpoint
// (while it runs, so approvers see it) and its result, under the key "k8s".
// It holds no value, no manifest and no credential.
type View struct {
	Phase     string `json:"phase"`
	Use       string `json:"use"`
	Cluster   string `json:"cluster"`
	Namespace string `json:"namespace"`
	// Target is what the step works on, as written: a workload, "cronjob/x",
	// a manifest path, the selector ("" for the whole namespace).
	Target string `json:"target,omitempty"`
	// Job is the name of the Job k8s-job or a trigger created.
	Job string `json:"job,omitempty"`
	// Counts of k8s-apply: add, change, remove (pruned).
	Add    int `json:"add,omitempty"`
	Change int `json:"change,omitempty"`
	Remove int `json:"remove,omitempty"`
	// Objects are the inspected objects, then the act task's.
	Objects   []Object `json:"objects,omitempty"`
	Truncated bool     `json:"truncated,omitempty"`
	// Status and ExitCode of k8s-job's Job (ExitCode nil when unknown).
	Status   string `json:"status,omitempty"`
	ExitCode *int   `json:"exit_code,omitempty"`
	// Commit is the commit of the from folder, when the plan knew it.
	Commit string `json:"commit,omitempty"`
	// ApprovedBy are the approvers once the change was approved.
	ApprovedBy []string `json:"approved_by,omitempty"`
}
