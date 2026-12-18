package k8s

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/steps/kubescript"
)

// Task W (workloads): k8s-restart, k8s-scale and k8s-wait.

var (
	workloadNamePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`)
	conditionPattern    = regexp.MustCompile(`^[A-Z][A-Za-z0-9]{0,62}$`)
)

// kindNames are the kinds as kubectl prints them in the objects file.
var kindNames = map[string]string{
	"deployment": "Deployment", "statefulset": "StatefulSet", "daemonset": "DaemonSet",
	"hpa": "HorizontalPodAutoscaler", "job": "Job", "pod": "Pod",
}

// none is the shell word of an objects column that has no value.
const none = "'-'"

// workloadRef is a "<kind>/<name>" the plan pinned; kind is lower case.
type workloadRef struct{ kind, name string }

func (w workloadRef) String() string { return w.kind + "/" + w.name }

// parseWorkload splits "<kind>/<name>", checking the kind is one of kinds and
// the name is a DNS subdomain.
func parseWorkload(s string, kinds ...string) (workloadRef, error) {
	kind, name, ok := strings.Cut(s, "/")
	if !ok || !slices.Contains(kinds, kind) || !workloadNamePattern.MatchString(name) {
		return workloadRef{}, fmt.Errorf("k8s: workload %q must be %s as <kind>/<name>", s, strings.Join(kinds, " or "))
	}
	return workloadRef{kind: kind, name: name}, nil
}

// checkWorkloadTimeout refuses a timeout under one second.
func checkWorkloadTimeout(p manifest.PlannedK8s) error {
	if p.Timeout < time.Second {
		return errors.New("k8s: Timeout is under one second")
	}
	return nil
}

// scaleTarget checks a k8s-scale plan: a deployment or statefulset with
// replicas, or an hpa with min and/or max.
func scaleTarget(p manifest.PlannedK8s) (workloadRef, error) {
	w, err := parseWorkload(p.Workload, "deployment", "statefulset", "hpa")
	if err != nil {
		return w, err
	}
	if w.kind == "hpa" {
		if p.Min == nil && p.Max == nil {
			return w, errors.New("k8s: an hpa scale needs min or max")
		}
	} else if p.Replicas == nil {
		return w, fmt.Errorf("k8s: %s needs replicas", w)
	}
	return w, nil
}

// read sets the shell variable to one jsonpath field of an object. A failed
// read, or an empty field, exits ExitNotFound with words.
func (b *builder) read(variable, kind, name, field, words string) {
	b.Line(`%s=$(yd_k get %s %s -o jsonpath=%s) || { yd_errs; yd_fail %d %s; }`,
		variable, kubescript.Quote(kind), kubescript.Quote(name), kubescript.Quote("{"+field+"}"), ExitNotFound, kubescript.Quote(words))
	b.Line(`[ -n "$%s" ] || yd_fail %d %s`, variable, ExitNotFound, kubescript.Quote(words))
}

// readHPAMin sets yd_min to the HPA's minReplicas; Kubernetes defaults an
// unset one to 1, so an empty field reads as 1. Only a failed read (the HPA
// does not exist) exits ExitNotFound.
func (b *builder) readHPAMin(name string) {
	b.Line(`yd_min=$(yd_k get hpa %s -o jsonpath=%s) || { yd_errs; yd_fail %d %s; }`,
		kubescript.Quote(name), kubescript.Quote("{.spec.minReplicas}"), ExitNotFound, kubescript.Quote("hpa/"+name+" does not exist"))
	b.Line(`[ -n "$yd_min" ] || yd_min=1`)
}

// object writes one objects line; each column is a shell word, in the order
// kind, name, change, replicas, previous, ready, min, max, suspend, status.
func (b *builder) object(columns ...string) {
	b.Line(`printf '%%s\t%%s\t%%s\t%%s\t%%s\t%%s\t%%s\t%%s\t%%s\t%%s\n' %s >> %s`,
		strings.Join(columns, " "), b.objectsPath())
}

// valueOr is the shell word of the planned bound, or of the current one (a
// shell word too) when the plan leaves that bound alone.
func valueOr(n *int, current string) string {
	if n == nil {
		return current
	}
	return kubescript.Quote(strconv.Itoa(*n))
}

// hpaPatch is the merge patch that sets only the bounds the plan gives.
func hpaPatch(p manifest.PlannedK8s) string {
	var fields []string
	if p.Min != nil {
		fields = append(fields, `"minReplicas":`+strconv.Itoa(*p.Min))
	}
	if p.Max != nil {
		fields = append(fields, `"maxReplicas":`+strconv.Itoa(*p.Max))
	}
	return `{"spec":{` + strings.Join(fields, ",") + `}}`
}

// restartScript restarts a deployment, statefulset or daemonset and waits for its rollout.
func restartScript(in ScriptInput) (string, error) {
	w, err := parseWorkload(in.Plan.Workload, "deployment", "statefulset", "daemonset")
	if err != nil {
		return "", err
	}
	if err := checkWorkloadTimeout(in.Plan); err != nil {
		return "", err
	}
	b, err := newBuilder(in)
	if err != nil {
		return "", err
	}
	target, name := kubescript.Quote(w.String()), kubescript.Quote(w.name)
	// A zero ready count is left out of the status, so an absent field reads as 0 below.
	counts := `{.spec.replicas}{"\t"}{.status.readyReplicas}`
	if w.kind == "daemonset" {
		counts = `{.status.desiredNumberScheduled}{"\t"}{.status.numberReady}`
	}
	b.Line(`yd_k get %s %s -o name >/dev/null || { yd_errs; yd_fail %d %s; }`,
		kubescript.Quote(w.kind), name, ExitNotFound, kubescript.Quote(w.String()+" does not exist"))
	if w.kind == "statefulset" {
		// A restart only edits the pod template; an OnDelete StatefulSet never rolls it out.
		b.Line(`yd_update=$(yd_k get statefulset %s -o jsonpath=%s) || { yd_errs; yd_fail %d %s; }`,
			name, kubescript.Quote("{.spec.updateStrategy.type}"), ExitKubectl, kubescript.Quote("could not read "+w.String()))
		b.Line(`[ "$yd_update" != OnDelete ] || yd_fail %d %s`, ExitRefused,
			kubescript.Quote(w.String()+" has updateStrategy OnDelete, so a restart would change nothing; delete its pods one by one instead; nothing was changed"))
	}
	b.Line(`yd_k rollout restart %s >/dev/null || { yd_errs; yd_fail %d %s; }`,
		target, ExitKubectl, kubescript.Quote("could not restart "+w.String()))
	b.Line(`yd_k rollout status %s --timeout=%ds >/dev/null || { yd_errs; yd_fail %d %s; }`,
		target, b.timeoutSeconds, ExitTimeout, kubescript.Quote(fmt.Sprintf("%s did not finish its rollout within %ds", w, b.timeoutSeconds)))
	b.Line(`yd_rr=$(yd_k get %s %s -o jsonpath=%s) || { yd_errs; yd_fail %d %s; }`,
		kubescript.Quote(w.kind), name, kubescript.Quote(counts), ExitNotFound, kubescript.Quote(w.String()+" does not exist"))
	b.Line(`yd_rep=$(printf '%%s\n' "$yd_rr" | awk -F '\t' '{ print $1 }')`)
	b.Line(`yd_ready=$(printf '%%s\n' "$yd_rr" | awk -F '\t' '{ print ($2 == "" ? 0 : $2) }')`)
	b.report(KeyChanges, "'1'")
	b.object(kubescript.Quote(kindNames[w.kind]), name, kubescript.Quote("change"), `"$yd_rep"`, none, `"$yd_ready"`, none, none, none, none)
	return b.keep(), nil
}

// rollFunc defines yd_roll, which waits for "<kind>/<name>" ($1) to be rolled
// out within the timeout and returns non-zero when it is not (a timeout
// leaves "error: timed out waiting for the condition" in $yd_tmp/err).
// `kubectl rollout status` always fails for a StatefulSet whose updateStrategy
// is OnDelete (it has no rollout to follow), so such a StatefulSet is waited
// on until readyReplicas equals replicas instead. Decision, scored 1 to 5 on
// an honest answer, no hang and no surprise: wait for the ready count 5; skip
// the wait 2 (the step would say ready too early); keep rollout status 1
// (always an error, so k8s-scale times out and k8s-resume keeps its records
// forever).
func (b *builder) rollFunc() {
	b.Line(`yd_roll() {`)
	b.Line(`  case $1 in statefulset/*)`)
	b.Line(`    yd_update=$(yd_k get "$1" -o 'jsonpath={.spec.updateStrategy.type}' </dev/null) || return 1`)
	b.Line(`    if [ "$yd_update" = OnDelete ]; then`)
	b.Line(`      yd_end=$(( $(date +%%s) + %d ))`, b.timeoutSeconds)
	b.Line(`      while :; do`)
	b.Line(`        yd_rd=$(yd_k get "$1" -o 'jsonpath={.spec.replicas}{"|"}{.status.readyReplicas}' </dev/null) || return 1`)
	b.Line(`        yd_want=${yd_rd%%%%|*}; yd_have=${yd_rd#*|}`)
	b.Line(`        [ -n "$yd_want" ] || yd_want=1; [ -n "$yd_have" ] || yd_have=0`)
	b.Line(`        [ "$yd_have" = "$yd_want" ] && return 0`)
	b.Line(`        [ "$(date +%%s)" -lt "$yd_end" ] || { echo 'error: timed out waiting for the condition' > "$yd_tmp/err"; return 1; }`)
	b.Line(`        sleep 1`)
	b.Line(`      done`)
	b.Line(`    fi ;;`)
	b.Line(`  esac`)
	b.Line(`  yd_k rollout status "$1" --timeout=%ds </dev/null >/dev/null`, b.timeoutSeconds)
	b.Line(`}`)
}

// scaleInspectScript reads what a k8s-scale would change, without changing it.
func scaleInspectScript(in ScriptInput) (string, error) {
	w, err := scaleTarget(in.Plan)
	if err != nil {
		return "", err
	}
	if err := checkWorkloadTimeout(in.Plan); err != nil {
		return "", err
	}
	b, err := newBuilder(in)
	if err != nil {
		return "", err
	}
	name := kubescript.Quote(w.name)
	if w.kind == "hpa" {
		b.readHPAMin(w.name)
		b.read("yd_max", "hpa", w.name, ".spec.maxReplicas", w.String()+" does not exist or has no maxReplicas")
		b.Line(`yd_chn=0`)
		if in.Plan.Min != nil {
			b.Line(`[ "$yd_min" = %d ] || yd_chn=1`, *in.Plan.Min)
		}
		if in.Plan.Max != nil {
			b.Line(`[ "$yd_max" = %d ] || yd_chn=1`, *in.Plan.Max)
		}
		b.Line(`yd_ch=-; [ "$yd_chn" = 0 ] || yd_ch=change`)
		b.report(KeyChanges, `"$yd_chn"`)
		b.report("previous_min", `"$yd_min"`)
		b.report("previous_max", `"$yd_max"`)
		b.object(kubescript.Quote(kindNames["hpa"]), name, `"$yd_ch"`, none, none, none,
			valueOr(in.Plan.Min, `"$yd_min"`), valueOr(in.Plan.Max, `"$yd_max"`), none, none)
		return b.keep(), nil
	}
	b.read("yd_cur", w.kind, w.name, ".spec.replicas", w.String()+" does not exist or has no replicas")
	b.Line(`yd_chn=0; yd_ch=-; [ "$yd_cur" = %d ] || { yd_chn=1; yd_ch=change; }`, *in.Plan.Replicas)
	b.report(KeyChanges, `"$yd_chn"`)
	b.report("previous_replicas", `"$yd_cur"`)
	b.object(kubescript.Quote(kindNames[w.kind]), name, `"$yd_ch"`, kubescript.Quote(strconv.Itoa(*in.Plan.Replicas)),
		`"$yd_cur"`, none, none, none, none, none)
	return b.keep(), nil
}

// scaleScript changes what scaleInspectScript read. It exits ExitStale,
// changing nothing, when the workload no longer has the inspected values.
func scaleScript(in ScriptInput) (string, error) {
	w, err := scaleTarget(in.Plan)
	if err != nil {
		return "", err
	}
	if err := checkWorkloadTimeout(in.Plan); err != nil {
		return "", err
	}
	if in.Inspected == nil {
		return "", errors.New("k8s: the scale needs the inspection")
	}
	b, err := newBuilder(in)
	if err != nil {
		return "", err
	}
	name := kubescript.Quote(w.name)
	stale := kubescript.Quote(w.String() + " changed since it was inspected: nothing was changed")
	if w.kind == "hpa" {
		prevMin, okMin := in.Inspected.Report["previous_min"]
		prevMax, okMax := in.Inspected.Report["previous_max"]
		if !okMin || !okMax {
			return "", errors.New("k8s: the inspection has no previous bounds")
		}
		b.readHPAMin(w.name)
		b.read("yd_max", "hpa", w.name, ".spec.maxReplicas", w.String()+" does not exist or has no maxReplicas")
		b.Line(`[ "$yd_min" = %s ] && [ "$yd_max" = %s ] || yd_fail %d %s`,
			kubescript.Quote(prevMin), kubescript.Quote(prevMax), ExitStale, stale)
		b.Line(`yd_k patch hpa %s --type=merge -p %s >/dev/null || { yd_errs; yd_fail %d %s; }`,
			name, kubescript.Quote(hpaPatch(in.Plan)), ExitKubectl, kubescript.Quote("could not patch "+w.String()))
		b.report(KeyChanges, "'1'")
		b.report("previous_min", kubescript.Quote(prevMin))
		b.report("previous_max", kubescript.Quote(prevMax))
		b.object(kubescript.Quote(kindNames["hpa"]), name, kubescript.Quote("change"), none, none, none,
			valueOr(in.Plan.Min, kubescript.Quote(prevMin)), valueOr(in.Plan.Max, kubescript.Quote(prevMax)), none, none)
		return b.keep(), nil
	}
	prev, ok := in.Inspected.Report["previous_replicas"]
	if !ok {
		return "", errors.New("k8s: the inspection has no previous replicas")
	}
	b.read("yd_cur", w.kind, w.name, ".spec.replicas", w.String()+" does not exist or has no replicas")
	b.Line(`[ "$yd_cur" = %s ] || yd_fail %d %s`, kubescript.Quote(prev), ExitStale, stale)
	b.Line(`yd_k scale %s --replicas=%d >/dev/null || { yd_errs; yd_fail %d %s; }`,
		kubescript.Quote(w.String()), *in.Plan.Replicas, ExitKubectl, kubescript.Quote("could not scale "+w.String()))
	b.rollFunc()
	b.Line(`yd_roll %s || { yd_errs; yd_fail %d %s; }`,
		kubescript.Quote(w.String()), ExitTimeout, kubescript.Quote(fmt.Sprintf("%s did not finish its rollout within %ds", w, b.timeoutSeconds)))
	b.report(KeyChanges, "'1'")
	b.report("previous_replicas", kubescript.Quote(prev))
	b.object(kubescript.Quote(kindNames[w.kind]), name, kubescript.Quote("change"),
		kubescript.Quote(strconv.Itoa(*in.Plan.Replicas)), kubescript.Quote(prev), none, none, none, none, none)
	return b.keep(), nil
}

// waitScript waits for each workload in order, all within the step's timeout.
func waitScript(in ScriptInput) (string, error) {
	p := in.Plan
	if len(p.Workloads) == 0 {
		return "", errors.New("k8s: wait needs at least one workload")
	}
	kinds := []string{"deployment", "statefulset", "daemonset"}
	if p.Condition != "" {
		if !conditionPattern.MatchString(p.Condition) {
			return "", fmt.Errorf("k8s: condition %q is not usable", p.Condition)
		}
		kinds = append(kinds, "job", "pod")
	}
	refs := make([]workloadRef, 0, len(p.Workloads))
	for _, s := range p.Workloads {
		w, err := parseWorkload(s, kinds...)
		if err != nil {
			return "", err
		}
		refs = append(refs, w)
	}
	if err := checkWorkloadTimeout(p); err != nil {
		return "", err
	}
	b, err := newBuilder(in)
	if err != nil {
		return "", err
	}
	b.Line(`yd_start=$(date +%%s)`)
	for _, w := range refs {
		target := kubescript.Quote(w.String())
		b.Line(`yd_left=$(( %d - ($(date +%%s) - yd_start) ))`, b.timeoutSeconds)
		b.Line(`[ "$yd_left" -ge 1 ] || yd_fail %d %s`, ExitTimeout, kubescript.Quote("the timeout ran out before "+w.String()))
		wait := fmt.Sprintf("yd_k rollout status %s --timeout=${yd_left}s", target)
		if p.Condition != "" {
			wait = fmt.Sprintf("yd_k wait %s --for=condition=%s --timeout=${yd_left}s", target, p.Condition)
		}
		b.Line(`%s >/dev/null || { if grep -q NotFound "$yd_tmp/err"; then yd_errs; yd_fail %d %s; fi; yd_errs; yd_fail %d %s; }`,
			wait, ExitNotFound, kubescript.Quote(w.String()+" does not exist"),
			ExitTimeout, kubescript.Quote(w.String()+" did not become ready in time"))
		b.object(kubescript.Quote(kindNames[w.kind]), kubescript.Quote(w.name), none, none, none, none, none, none, none, kubescript.Quote("ready"))
	}
	b.report(KeyChanges, "'0'")
	return b.keep(), nil
}
