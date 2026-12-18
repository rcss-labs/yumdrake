package k8s

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/kubescript"
)

// Task J (Jobs): k8s-job, k8s-cronjob and the cleanup task.
//
// A Job is built offline and created from a file under $yd_tmp, so no
// manifest body, environment value or Secret reaches the log or a kept file.
// The offline step is `kubectl patch --local --type=merge -f <file> -o ...`:
// it reads the file without contacting the cluster (checked with kubectl
// 1.34 and no kubeconfig), applies a JSON merge patch (name, namespace,
// labels, ttlSecondsAfterFinished, generateName removed) and prints one
// object per document, so the same command with an empty patch and a
// jsonpath reads apiVersion, kind, namespace and the containers' resources
// without printing the YAML. It is run without -n on purpose: with -n,
// kubectl itself rejects a file whose namespace differs, with words that
// quote the manifest. Rejected alternatives: `kubectl create --dry-run=client`
// (needs the server and cannot rename), `kubectl set`/`label --local` (one
// field each, five calls) and yq/jq (not in the image).

var (
	cronJobNamePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,250}[a-z0-9])?$`)
	nonLabelValue      = regexp.MustCompile(`[^A-Za-z0-9._-]+`)
)

// jobSteps checks the values the Job scripts share.
func jobSteps(in ScriptInput) error {
	if in.JobName == "" {
		return errors.New("k8s: the Job script needs a JobName")
	}
	return nil
}

// labelValue makes s a valid label value.
func labelValue(s string) string {
	s = nonLabelValue.ReplaceAllString(s, "-")
	if len(s) > 63 {
		s = s[:63]
	}
	s = strings.Trim(s, "-_.")
	if s == "" {
		return "step"
	}
	return s
}

// jobPatch is the merge patch that makes a manifest or a CronJob's Job this
// run's Job.
func jobPatch(in ScriptInput) string {
	patch := map[string]any{
		"metadata": map[string]any{
			"name":         in.JobName,
			"namespace":    in.Plan.Namespace,
			"generateName": nil,
			"labels":       map[string]string{RunLabel: fmt.Sprint(in.RunID), StepLabel: labelValue(in.StepName)},
		},
		"spec": map[string]any{"ttlSecondsAfterFinished": JobTTLSeconds},
	}
	data, _ := json.Marshal(patch) // maps of strings and numbers cannot fail
	return string(data)
}

// jobFromManifest checks and builds $yd_tmp/job.yaml from the manifest file.
func (b *builder) jobFromManifest(file string) {
	ns := b.in.Plan.Namespace
	b.Line(`yd_src=%s`, kubescript.Rel(file))
	b.Line(`[ -f "$yd_src" ] || yd_fail %d 'the manifest file does not exist'`, ExitRender)
	// Kubectl's own words are never shown here: a parse error can quote the manifest.
	b.Line(`kubectl patch --local --type=merge -p '{}' -f "$yd_src" -o jsonpath='{.apiVersion}|{.kind}|{.metadata.namespace}{"\n"}' >"$yd_tmp/head" 2>/dev/null || yd_fail %d 'the manifest could not be read'`, ExitRender)
	b.Line(`[ "$(grep -c '' "$yd_tmp/head")" = 1 ] || yd_fail %d 'the manifest must hold exactly one object'`, ExitRefused)
	b.Line(`yd_head=$(cat "$yd_tmp/head")`)
	b.Line(`case $yd_head in 'batch/v1|Job|'|'batch/v1|Job|'%s) ;; 'batch/v1|Job|'*) yd_fail %d %s ;; *) yd_fail %d 'the manifest object must be a batch/v1 Job' ;; esac`,
		kubescript.Quote(ns), ExitRefused, kubescript.Quote("the manifest's namespace is not "+ns), ExitRefused)
	b.Line(`kubectl patch --local --type=merge -p %s -f "$yd_src" -o yaml >"$yd_tmp/job.yaml" 2>/dev/null || yd_fail %d 'the manifest could not be read'`, kubescript.Quote(jobPatch(b.in)), ExitRender)
	b.capDeadline()
}

// jobFromCronJob builds $yd_tmp/job.yaml from the CronJob's template.
func (b *builder) jobFromCronJob(name string) {
	b.Line(`yd_k create job %s --from=%s --dry-run=client -o yaml >"$yd_tmp/raw.yaml" || { yd_errs; if grep -q NotFound "$yd_tmp/err"; then yd_fail %d %s; fi; yd_fail %d 'could not make a Job from the CronJob'; }`,
		kubescript.Quote(b.in.JobName), kubescript.Quote("cronjob/"+name), ExitNotFound, kubescript.Quote("cronjob "+name+" does not exist"), ExitKubectl)
	b.Line(`kubectl patch --local --type=merge -p %s -f "$yd_tmp/raw.yaml" -o yaml >"$yd_tmp/job.yaml" 2>/dev/null || yd_fail %d 'the Job could not be read'`, kubescript.Quote(jobPatch(b.in)), ExitRender)
	b.capDeadline()
}

// capDeadline makes sure the Job stops by itself when the step's timeout is
// over, so a task killed by run-code's bound does not leave it running: a
// missing, unreadable or longer spec.activeDeadlineSeconds is set to the
// timeout, a shorter one the manifest asks for stays. Deciding in the script
// (not in the merge patch) is what lets the smaller of the two win.
func (b *builder) capDeadline() {
	b.Line(`yd_ad=$(kubectl patch --local --type=merge -p '{}' -f "$yd_tmp/job.yaml" -o jsonpath='{.spec.activeDeadlineSeconds}' 2>/dev/null) || yd_fail %d 'the Job could not be read'`, ExitRender)
	b.Line(`case $yd_ad in ''|*[!0-9]*|??????????*) yd_cap=1 ;; *) yd_cap=0; [ "$yd_ad" -le %d ] || yd_cap=1 ;; esac`, b.timeoutSeconds)
	b.Line(`if [ "$yd_cap" = 1 ]; then`)
	b.Line(`  kubectl patch --local --type=merge -p %s -f "$yd_tmp/job.yaml" -o yaml >"$yd_tmp/job.capped" 2>/dev/null && cat "$yd_tmp/job.capped" >"$yd_tmp/job.yaml" || yd_fail %d 'the Job could not be read'`,
		kubescript.Quote(fmt.Sprintf(`{"spec":{"activeDeadlineSeconds":%d}}`, b.timeoutSeconds)), ExitRender)
	b.Line(`fi`)
}

// requireResources refuses a Job whose container or initContainer lacks
// requests or limits for cpu or memory. Only the container's name is shown,
// with anything but a DNS label's characters replaced.
func (b *builder) requireResources() {
	row := `{.name}{"|"}{.resources.requests.cpu}{"|"}{.resources.requests.memory}{"|"}{.resources.limits.cpu}{"|"}{.resources.limits.memory}{"\n"}`
	b.Line(`kubectl patch --local --type=merge -p '{}' -f "$yd_tmp/job.yaml" -o jsonpath='{range .spec.template.spec.initContainers[*]}%s{end}{range .spec.template.spec.containers[*]}%s{end}' >"$yd_tmp/res" 2>/dev/null || yd_fail %d 'the Job could not be read'`, row, row, ExitRender)
	b.Line(`LC_ALL=C awk -F'|' '$2 == "" || $3 == "" || $4 == "" || $5 == "" { n = $1; gsub(/[^a-z0-9-]/, "?", n); print substr(n, 1, 63) }' "$yd_tmp/res" >"$yd_tmp/bad"`)
	b.Line(`if [ -s "$yd_tmp/bad" ]; then`)
	b.Line(`  { echo 'every container and initContainer needs resources.requests and resources.limits for cpu and memory; these have not:'; cat "$yd_tmp/bad"; } >&2`)
	b.Line(`  exit %d`, ExitRefused)
	b.Line(`fi`)
}

// createJob creates $yd_tmp/job.yaml; a Job of the name that this run made
// already (a takeover) is adopted.
func (b *builder) createJob() {
	name := kubescript.Quote(b.in.JobName)
	b.Line(`if yd_k create -f "$yd_tmp/job.yaml" >/dev/null; then :`)
	b.Line(`elif grep -q AlreadyExists "$yd_tmp/err"; then`)
	b.Line(`  yd_run=$(yd_k get job %s -o jsonpath='{.metadata.labels.yumdrake\.io/run}') || { yd_errs; yd_fail %d 'could not read the existing Job'; }`, name, ExitKubectl)
	b.Line(`  [ "$yd_run" = %s ] || yd_fail %d 'a Job of that name exists that this run did not create'`, kubescript.Quote(fmt.Sprint(b.in.RunID)), ExitRefused)
	b.Line(`else yd_errs; yd_fail %d 'could not create the Job'; fi`, ExitKubectl)
}

// logTail prints the Job's last log lines to stderr, as ecs-run-task does on
// a failure: control characters removed, each line cut to 500 bytes.
func (b *builder) logTail() {
	b.Line(`yd_logtail() {`)
	b.Line(`  echo "the last lines of the Job's log:" >&2`)
	b.Line(`  yd_k logs %s --tail=%d --all-containers | LC_ALL=C awk '{ gsub(/[[:cntrl:]]/, ""); print substr($0, 1, 500) }' >&2 || true`, kubescript.Quote("job/"+b.in.JobName), LogTailLines)
	b.Line(`}`)
}

// waitJob waits for Complete or Failed, up to the timeout, then writes the
// report and the objects line; a Failed Job exits ExitJobFailed after the log
// tail, a timeout deletes the Job and exits ExitTimeout.
func (b *builder) waitJob() {
	name := kubescript.Quote(b.in.JobName)
	b.logTail()
	b.Line(`yd_deadline=$(( $(date +%%s) + %d ))`, b.timeoutSeconds)
	b.Line(`yd_status=`)
	b.Line(`while :; do`)
	b.Line(`  yd_conds=$(yd_k get job %s -o jsonpath='{range .status.conditions[*]}{.type}={.status}{"\n"}{end}') || { yd_errs; yd_fail %d 'could not read the Job'; }`, name, ExitKubectl)
	b.Line(`  case "
$yd_conds
" in`)
	b.Line(`  *"
Complete=True
"*) yd_status=Complete; break ;;`)
	b.Line(`  *"
Failed=True
"*) yd_status=Failed; break ;;`)
	b.Line(`  esac`)
	b.Line(`  yd_left=$(( yd_deadline - $(date +%%s) ))`)
	b.Line(`  [ "$yd_left" -gt 0 ] || break`)
	b.Line(`  [ "$yd_left" -le 5 ] || yd_left=5`)
	b.Line(`  sleep "$yd_left"`)
	b.Line(`done`)
	b.Line(`if [ -z "$yd_status" ]; then`)
	b.Line(`  yd_logtail`)
	b.Line(`  yd_k delete job %s --ignore-not-found --wait=false >/dev/null || true`, name)
	b.Line(`  yd_fail %d 'the Job did not finish within the timeout; it was deleted'`, ExitTimeout)
	b.Line(`fi`)
	// The exit code of the last pod's first container, when it can be read.
	b.Line(`yd_pods=$(yd_k get pods -l %s -o jsonpath='{range .items[*]}{.metadata.creationTimestamp}|{.status.containerStatuses[0].state.terminated.exitCode}{"\n"}{end}') || yd_pods=`, kubescript.Quote("job-name="+b.in.JobName))
	b.Line(`yd_code=$(printf '%%s\n' "$yd_pods" | sort | tail -1 | cut -d'|' -f2)`)
	b.Line(`case $yd_code in ''|*[!0-9]*) yd_code= ;; esac`)
	b.report("job", name)
	b.report("status", `"$yd_status"`)
	b.report("exit_code", `"$yd_code"`)
	b.Line(`printf 'Job\t%%s\t-\t-\t-\t-\t-\t-\t-\t%%s\n' %s "$yd_status" >> %s`, name, b.objectsPath())
	b.Line(`if [ "$yd_status" = Failed ]; then yd_logtail; yd_fail %d 'the Job failed'; fi`, ExitJobFailed)
}

// jobScript is the act task of k8s-job.
func jobScript(in ScriptInput) (string, error) {
	if err := jobSteps(in); err != nil {
		return "", err
	}
	p := in.Plan
	if (p.Manifest == "") == (p.FromCronJob == "") {
		return "", errors.New("k8s: k8s-job needs exactly one of Manifest and FromCronJob")
	}
	var file string
	if p.Manifest != "" {
		file = path.Join(p.From, p.Manifest)
		if err := spec.ValidWorkspacePath(file); err != nil {
			return "", fmt.Errorf("k8s: manifest %q: %w", file, err)
		}
	} else if !cronJobNamePattern.MatchString(p.FromCronJob) {
		return "", errors.New("k8s: FromCronJob is not usable")
	}
	b, err := newBuilder(in)
	if err != nil {
		return "", err
	}
	if file != "" {
		b.jobFromManifest(file)
	} else {
		b.jobFromCronJob(p.FromCronJob)
	}
	b.requireResources()
	b.createJob()
	b.waitJob()
	return b.keep(), nil
}

// cronJobScript is the act task of k8s-cronjob.
func cronJobScript(in ScriptInput) (string, error) {
	p := in.Plan
	if !cronJobNamePattern.MatchString(p.CronJob) {
		return "", errors.New("k8s: CronJob is not usable")
	}
	switch p.Do {
	case spec.K8sCronJobSuspend, spec.K8sCronJobResume:
		return cronJobSuspendScript(in, p.Do == spec.K8sCronJobSuspend)
	case spec.K8sCronJobTrigger:
		if err := jobSteps(in); err != nil {
			return "", err
		}
		b, err := newBuilder(in)
		if err != nil {
			return "", err
		}
		b.jobFromCronJob(p.CronJob)
		b.requireResources()
		b.createJob()
		if p.Wait {
			b.waitJob()
			return b.keep(), nil
		}
		b.report("job", kubescript.Quote(in.JobName))
		b.report("status", "Created")
		b.Line(`printf 'Job\t%%s\t-\t-\t-\t-\t-\t-\t-\tCreated\n' %s >> %s`, kubescript.Quote(in.JobName), b.objectsPath())
		return b.keep(), nil
	}
	return "", fmt.Errorf("k8s: do %q is not a k8s-cronjob action", p.Do)
}

func cronJobSuspendScript(in ScriptInput, suspend bool) (string, error) {
	b, err := newBuilder(in)
	if err != nil {
		return "", err
	}
	name := kubescript.Quote(in.Plan.CronJob)
	want := fmt.Sprint(suspend)
	b.Line(`yd_cur=$(yd_k get cronjob %s -o jsonpath='{.spec.suspend}') || { yd_errs; if grep -q NotFound "$yd_tmp/err"; then yd_fail %d %s; fi; yd_fail %d 'could not read the CronJob'; }`,
		name, ExitNotFound, kubescript.Quote("cronjob "+in.Plan.CronJob+" does not exist"), ExitKubectl)
	b.Line(`yd_prev=false; [ "$yd_cur" != true ] || yd_prev=true`)
	b.Line(`if [ "$yd_prev" = %s ]; then`, want)
	b.report(KeyChanges, "0")
	b.Line(`  yd_change=-`)
	b.Line(`else`)
	b.Line(`  yd_k patch cronjob %s --type=merge -p %s >/dev/null || { yd_errs; yd_fail %d 'could not change the CronJob'; }`,
		name, kubescript.Quote(`{"spec":{"suspend":`+want+`}}`), ExitKubectl)
	b.report(KeyChanges, "1")
	b.Line(`  yd_change=change`)
	b.Line(`fi`)
	b.report("previous", `"$yd_prev"`)
	b.Line(`printf 'CronJob\t%%s\t%%s\t-\t-\t-\t-\t-\t%%s\t-\n' %s "$yd_change" %s >> %s`, name, kubescript.Quote(want), b.objectsPath())
	return b.keep(), nil
}

// jobCleanupScript deletes the Job in.JobName if it exists and carries this
// run's label; a Job of that name that another run made is left alone.
func jobCleanupScript(in ScriptInput) (string, error) {
	if err := jobSteps(in); err != nil {
		return "", err
	}
	b, err := newBuilder(in)
	if err != nil {
		return "", err
	}
	b.Line(`yd_k delete job -l %s --field-selector %s --ignore-not-found --wait=false --cascade=background >/dev/null || { yd_errs; yd_fail %d 'could not delete the Job'; }`,
		kubescript.Quote(RunLabel+"="+fmt.Sprint(in.RunID)), kubescript.Quote("metadata.name="+in.JobName), ExitKubectl)
	b.report("deleted", "true")
	return b.keep(), nil
}
