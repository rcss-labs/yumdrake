package k8s

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"time"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/kubescript"
)

// ScriptInput is what every task script is made from. Every value goes into
// the script through kubescript.Quote or Rel.
type ScriptInput struct {
	Plan manifest.PlannedK8s
	// Out is the workspace folder the task keeps (ReportFile and the rest).
	Out string
	// JobName is the run-unique name of the Job k8s-job or a trigger
	// creates (JobName); RunID and StepName label it (RunLabel, StepLabel).
	JobName  string
	RunID    int64
	StepName string
	// Inspected is what the inspect task found; the act task of a step that
	// has one acts on exactly this and exits ExitStale when the cluster moved.
	Inspected *Inspection
}

// HasInspect says whether the step runs an inspect task before its approval.
func HasInspect(use string) bool {
	switch use {
	case spec.ActionK8sScale, spec.ActionK8sShutdown, spec.ActionK8sResume, spec.ActionK8sApply:
		return true
	}
	return false
}

// HasCleanup says whether a cancelled act task is followed by a cleanup task
// that deletes the Job it created.
func HasCleanup(p manifest.PlannedK8s) bool {
	return p.Use == spec.ActionK8sJob || (p.Use == spec.ActionK8sCronJob && p.Do == spec.K8sCronJobTrigger)
}

// CreatesJob says whether the act task creates a Job named ScriptInput.JobName.
func CreatesJob(p manifest.PlannedK8s) bool { return HasCleanup(p) }

// InspectScript is the inspect task of a step HasInspect names.
func InspectScript(in ScriptInput) (string, error) {
	switch in.Plan.Use {
	case spec.ActionK8sScale:
		return scaleInspectScript(in)
	case spec.ActionK8sShutdown:
		return shutdownInspectScript(in)
	case spec.ActionK8sResume:
		return resumeInspectScript(in)
	case spec.ActionK8sApply:
		return applyInspectScript(in)
	}
	return "", fmt.Errorf("k8s: %s has no inspect task", in.Plan.Use)
}

// ActScript is the act task of every step.
func ActScript(in ScriptInput) (string, error) {
	if HasInspect(in.Plan.Use) && in.Inspected == nil {
		return "", errors.New("k8s: the act task needs the inspection")
	}
	switch in.Plan.Use {
	case spec.ActionK8sJob:
		return jobScript(in)
	case spec.ActionK8sRestart:
		return restartScript(in)
	case spec.ActionK8sScale:
		return scaleScript(in)
	case spec.ActionK8sShutdown:
		return shutdownScript(in)
	case spec.ActionK8sResume:
		return resumeScript(in)
	case spec.ActionK8sWait:
		return waitScript(in)
	case spec.ActionK8sApply:
		return applyScript(in)
	case spec.ActionK8sCronJob:
		return cronJobScript(in)
	}
	return "", fmt.Errorf("k8s: %q is not a k8s step", in.Plan.Use)
}

// CleanupScript deletes the Job in.JobName (k8s-job and trigger), if it exists.
func CleanupScript(in ScriptInput) (string, error) {
	if !HasCleanup(in.Plan) {
		return "", fmt.Errorf("k8s: %s has no cleanup task", in.Plan.Use)
	}
	return jobCleanupScript(in)
}

var (
	jobNamePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	nonName        = regexp.MustCompile(`[^a-z0-9-]+`)
)

// JobName is the run-unique name of the Job a leg creates: base (the
// manifest's Job name or the CronJob's), cut so the whole fits 63
// characters, then "-yd<run>-<leg>-<try>". A takeover of the same try gets
// the same name and adopts the Job.
func JobName(base string, runID, legID int64, try int) string {
	suffix := fmt.Sprintf("-yd%d-%d-%d", runID, legID, max(try, 1))
	base = nonName.ReplaceAllString(toLower(base), "-")
	if limit := 63 - len(suffix); len(base) > limit {
		base = base[:limit]
	}
	for len(base) > 0 && base[len(base)-1] == '-' {
		base = base[:len(base)-1]
	}
	for len(base) > 0 && base[0] == '-' {
		base = base[1:]
	}
	if base == "" {
		base = "job"
	}
	return base + suffix
}

func toLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// builder is a script with the head every k8s task shares.
type builder struct {
	kubescript.Builder
	in ScriptInput
	// ns is the namespace, quoted; out the Out folder, quoted.
	ns, out string
	// timeoutSeconds is Plan.Timeout rounded up to whole seconds.
	timeoutSeconds int
}

// newBuilder checks the values every script takes and writes the head: the
// tool checks, kubectl's version check, the temporary folder, yd_errs, the
// kubeconfig, a check that the namespace exists (ExitNotFound; a Forbidden
// answer goes on), and an empty
// Out folder. Callers then use kubectl with -n "$yd_ns" through yd_k (which
// sends kubectl's stderr to $yd_tmp/err) and finish with keep.
func newBuilder(in ScriptInput) (*builder, error) {
	p := in.Plan
	for _, f := range []struct {
		name, value string
		pattern     *regexp.Regexp
	}{
		{"Cluster", p.Cluster, kubescript.ClusterPattern}, {"Region", p.Region, kubescript.RegionPattern},
		{"Namespace", p.Namespace, kubescript.NamespacePattern}, {"KubectlVersion", p.KubectlVersion, kubescript.ToolVersion},
	} {
		if !f.pattern.MatchString(f.value) {
			return nil, fmt.Errorf("k8s: %s is not usable", f.name)
		}
	}
	if p.Namespace == "default" {
		return nil, errors.New("k8s: namespace default is refused")
	}
	if err := spec.ValidWorkspacePath(in.Out); err != nil {
		return nil, fmt.Errorf("k8s: Out %q: %w", in.Out, err)
	}
	if in.JobName != "" && !jobNamePattern.MatchString(in.JobName) {
		return nil, errors.New("k8s: JobName is not usable")
	}
	b := &builder{in: in, ns: kubescript.Quote(p.Namespace), out: kubescript.Rel(in.Out),
		timeoutSeconds: int((p.Timeout + time.Second - 1) / time.Second)}
	b.Start([]string{"kubectl", "aws", "sha256sum", "awk", "sed", "grep", "cat", "tr", "rm", "mkdir", "mktemp", "sort", "head", "tail", "touch", "diff", "date", "sleep", "cut"}, ExitMissingTool)
	b.Line(`yd_kv=$(kubectl version --client 2>/dev/null | awk '/^Client Version:/ { print $3; exit }') || yd_kv=`)
	b.Line(`[ "${yd_kv#v}" = %s ] || yd_fail %d %s`, kubescript.Quote(p.KubectlVersion), ExitVersion, kubescript.Quote("kubectl is not version "+p.KubectlVersion))
	b.TempDir("yd-k8s", ExitMissingTool)
	b.ErrorFilter(`/^(error|Error|The )/`)
	b.Kubeconfig(p.Cluster, p.Region, ExitCluster)
	b.Line(`yd_ns=%s`, b.ns)
	b.Line(`yd_k() { kubectl --request-timeout=60s -n "$yd_ns" "$@" 2>"$yd_tmp/err"; }`)
	// Only a NotFound answer stops the task: a role limited to the namespace
	// (an EKS access policy scoped to it) may not get namespaces at all.
	b.Line(`if ! kubectl --request-timeout=60s get namespace "$yd_ns" -o name >/dev/null 2>"$yd_tmp/err"; then`)
	b.Line(`  grep -q NotFound "$yd_tmp/err" && { yd_errs; yd_fail %d %s; }`, ExitNotFound, kubescript.Quote("namespace "+p.Namespace+" does not exist"))
	b.Line(`fi`)
	b.Line(`rm -rf %s && mkdir -p %s || yd_fail %d 'could not make the output folder'`, b.out, b.out, ExitMissingTool)
	return b, nil
}

// report appends key=value to the report; value is a shell expression
// (quoted by the caller, or a "$variable").
func (b *builder) report(key, value string) {
	b.Line(`printf '%%s=%%s\n' %s %s >> %s`, kubescript.Quote(key), value, kubescript.Rel(path.Join(b.in.Out, ReportFile)))
}

// objectsPath is the quoted path of the Out folder's ObjectsFile.
func (b *builder) objectsPath() string { return kubescript.Rel(path.Join(b.in.Out, ObjectsFile)) }

// keep makes sure the report exists, so an empty one still reads.
func (b *builder) keep() string {
	b.Line(`touch %s`, kubescript.Rel(path.Join(b.in.Out, ReportFile)))
	return b.String()
}
