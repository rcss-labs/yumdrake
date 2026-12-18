package k8s

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/rcss-labs/yumdrake/internal/steps/kubescript"
)

// Task S (shutdown): k8s-shutdown and k8s-resume.
//
// Decision: Deployments and StatefulSets that an HorizontalPodAutoscaler
// manages are shut down and resumed exactly like the others: scaled to 0 and
// back to the recorded replica count, with the HPA objects never touched.
// The HPAs are only listed (min and max, for the run page's view). The
// options, scored 1 (bad) to 5 (best) on the guarantees the step must give:
// no object deleted, an exact restore, no extra state, no surprise on resume.
//
//   - (a) scale the targets to 0, leave the HPAs alone: 5. An HPA does not
//     scale a target whose spec.replicas is 0 (ScalingActive=False, reason
//     ScalingDisabled) and takes over again as soon as replicas is above 0,
//     so scaling the target is a complete off and on switch. The only state
//     is the one the step records on each target, which is what a restore
//     needs anyway. A resume puts back the recorded replicas, the count the
//     HPA had chosen; the HPA then adjusts it as it always would.
//   - (b) also patch the HPAs (minReplicas/maxReplicas): 2. minReplicas
//     cannot be 0 without the HPAScaleToZero feature gate, so patching
//     cannot switch an HPA off; patching only adds state (the HPA's old
//     min/max) that has to be recorded and restored, a second thing to fail
//     half-way, and HPAs the step does not select would be left fighting.
//   - (c) refuse namespaces that have HPAs: 1. It makes the step useless in
//     the clusters where it is most wanted, and refuses what (a) does safely.
//
// One residual race of (a): an HPA may change a target's replicas between
// the act task's list and its scale call. The record then holds the count
// of a moment earlier, which the HPA corrects after a resume.
//
// Other decisions: the records of every object are written before the first
// object is lowered (a failure keeps what was written, a rerun finishes);
// the act task acts on exactly what the inspect task listed (ExitStale
// otherwise) and compares kind, name, change, replicas, previous and suspend
// (not the run id inside a record). A CronJob's Previous is 1 when the
// suspend it will get back is true, 0 when false. Objects the step does not
// change are listed with change "-" so a staleness check also sees them.
// Reports: workloads and cronjobs count the Deployments, StatefulSets and
// CronJobs the selector matched (shutdown) or that carry a record (resume);
// changes counts the objects the step lowers or restores.

// Resume is what ResumeAnnotation holds: the replicas of a Deployment or
// StatefulSet, or the suspend of a CronJob, before k8s-shutdown, and the run
// that recorded it. Exactly one of Replicas and Suspend is set.
type Resume struct {
	Replicas *int
	Suspend  *bool
	RunID    int64
}

// maxResumeReplicas bounds a recorded replica count (as ParseObjects does).
const maxResumeReplicas = 1_000_000

var (
	resumeWorkloadPattern = regexp.MustCompile(`^replicas=([0-9]{1,7})/run=([0-9]{1,18})$`)
	resumeCronJobPattern  = regexp.MustCompile(`^suspend=(true|false)/run=([0-9]{1,18})$`)
)

// EncodeResume is the annotation value: "replicas=<n>/run=<id>" or
// "suspend=<true|false>/run=<id>".
func EncodeResume(r Resume) (string, error) {
	if r.RunID <= 0 {
		return "", errors.New("k8s: a resume record needs the run id")
	}
	switch {
	case r.Replicas != nil && r.Suspend == nil:
		if *r.Replicas < 0 || *r.Replicas >= maxResumeReplicas {
			return "", fmt.Errorf("k8s: replicas %d is out of range", *r.Replicas)
		}
		return fmt.Sprintf("replicas=%d/run=%d", *r.Replicas, r.RunID), nil
	case r.Suspend != nil && r.Replicas == nil:
		return fmt.Sprintf("suspend=%t/run=%d", *r.Suspend, r.RunID), nil
	}
	return "", errors.New("k8s: a resume record holds replicas or suspend, one of them")
}

// DecodeResume reads what EncodeResume wrote; any other value is an error.
func DecodeResume(s string) (Resume, error) {
	if m := resumeWorkloadPattern.FindStringSubmatch(s); m != nil {
		n, _ := strconv.Atoi(m[1])
		run, err := strconv.ParseInt(m[2], 10, 64)
		if n >= maxResumeReplicas || err != nil {
			return Resume{}, errors.New("k8s: the resume record is out of range")
		}
		return Resume{Replicas: &n, RunID: run}, nil
	}
	if m := resumeCronJobPattern.FindStringSubmatch(s); m != nil {
		run, err := strconv.ParseInt(m[2], 10, 64)
		if err != nil {
			return Resume{}, errors.New("k8s: the resume record is out of range")
		}
		suspend := m[1] == "true"
		return Resume{Suspend: &suspend, RunID: run}, nil
	}
	return Resume{}, errors.New("k8s: the resume record cannot be read")
}

// listWorkloads is the shell function yd_list: it writes $yd_tmp/cur, one
// tab-separated line per selected Deployment, StatefulSet and CronJob: kind,
// name, spec.replicas (spec.suspend), the ResumeAnnotation value.
func listWorkloads(selector string) string {
	lopt := ""
	if selector != "" {
		lopt = " -l " + kubescript.Quote(selector)
	}
	annotation := strings.ReplaceAll(ResumeAnnotation, ".", `\.`)
	row := func(spec string) string {
		return `'jsonpath={range .items[*]}{.metadata.name}{"\t"}{` + spec + `}{"\t"}{.metadata.annotations.` + annotation + `}{"\n"}{end}'`
	}
	var sb strings.Builder
	sb.WriteString("yd_list() {\n  : > \"$yd_tmp/cur\"\n")
	for _, k := range []struct{ plural, kind, spec string }{
		{"deployments", "Deployment", ".spec.replicas"}, {"statefulsets", "StatefulSet", ".spec.replicas"}, {"cronjobs", "CronJob", ".spec.suspend"},
	} {
		fmt.Fprintf(&sb, "  yd_k get %s%s -o %s </dev/null > \"$yd_tmp/raw\" || { yd_errs; yd_fail %d %s; }\n",
			k.plural, lopt, row(k.spec), ExitKubectl, kubescript.Quote("could not list the "+k.plural))
		fmt.Fprintf(&sb, "  awk -F'\\t' -v k=%s '{ print k \"\\t\" $1 \"\\t\" $2 \"\\t\" $3 }' \"$yd_tmp/raw\" >> \"$yd_tmp/cur\"\n", k.kind)
	}
	sb.WriteString("}\n")
	return sb.String()
}

// awkAnnotation checks a record's form; shared by both classifiers.
const awkAnnotation = `
function badann(kind, ann,   n, p) {
  n = split(ann, p, "/")
  if (n != 2) return 1
  if (p[2] !~ /^run=[0-9]+$/ || length(p[2]) > 24) return 1
  if (kind == "CronJob") { if (p[1] !~ /^suspend=(true|false)$/) return 1; return 0 }
  if (p[1] !~ /^replicas=[0-9]+$/ || length(p[1]) > 15) return 1
  return 0
}
function recorded(ann,   v) { v = ann; sub(/\/.*/, "", v); sub(/^[a-z]+=/, "", v); return v }
`

// awkShutdownClassify turns cur into the objects of a shutdown (stdout), the
// things to do (acts: resource, name, 1 when a record exists, the value to
// record) and the counts.
const awkShutdownClassify = awkAnnotation + `
BEGIN { FS = OFS = "\t" }
{
  kind = $1; name = $2; cur = $3; ann = $4
  if (ann != "" && badann(kind, ann)) { print "the resume record of " kind "/" name " cannot be read" > "/dev/stderr"; rc = 14; next }
  if (kind == "CronJob") {
    if (cur == "") cur = "false"
    if (cur != "true" && cur != "false") { print "cannot read the suspend of " kind "/" name > "/dev/stderr"; if (!rc) rc = 16; next }
    prev = cur; if (ann != "") prev = recorded(ann)
    cj++; change = "-"
    if (cur == "false") { change = "change"; changes++; print "cronjob", name, (ann != "") ? 1 : 0, "suspend=" prev > acts }
    print kind, name, change, "-", (prev == "true") ? 1 : 0, "-", "-", "-", cur, "-"
  } else {
    if (cur !~ /^[0-9]+$/ || length(cur) > 6) { print "cannot read the replicas of " kind "/" name > "/dev/stderr"; if (!rc) rc = 16; next }
    prev = cur; if (ann != "") prev = recorded(ann)
    wl++; change = "-"
    if (cur + 0 > 0) { change = "change"; changes++; print tolower(kind), name, (ann != "") ? 1 : 0, "replicas=" prev > acts }
    print kind, name, change, cur, prev, "-", "-", "-", "-", "-"
  }
}
END { printf "yd_changes=%d\nyd_workloads=%d\nyd_cronjobs=%d\n", changes, wl, cj > counts; exit rc }
`

// awkResumeClassify is the same for a resume: only objects that carry a
// record, restored to it. acts holds resource, name, 1, the value (replicas
// or true/false).
const awkResumeClassify = awkAnnotation + `
BEGIN { FS = OFS = "\t" }
{
  kind = $1; name = $2; cur = $3; ann = $4
  if (ann == "") next
  if (badann(kind, ann)) { print "the resume record of " kind "/" name " cannot be read" > "/dev/stderr"; rc = 14; next }
  target = recorded(ann)
  if (kind == "CronJob") {
    if (cur == "") cur = "false"
    if (cur != "true" && cur != "false") { print "cannot read the suspend of " kind "/" name > "/dev/stderr"; if (!rc) rc = 16; next }
    cj++; changes++
    print "cronjob", name, 1, target > acts
    print kind, name, "change", "-", (cur == "true") ? 1 : 0, "-", "-", "-", target, "-"
  } else {
    if (cur !~ /^[0-9]+$/ || length(cur) > 6) { print "cannot read the replicas of " kind "/" name > "/dev/stderr"; if (!rc) rc = 16; next }
    wl++; changes++
    print tolower(kind), name, 1, target > acts
    print kind, name, "change", target, cur, "-", "-", "-", "-", "-"
  }
}
END { printf "yd_changes=%d\nyd_workloads=%d\nyd_cronjobs=%d\n", changes, wl, cj > counts; exit rc }
`

// awkHPAs lists the HPAs whose target is one of the listed objects, for the
// view; cur is the first file, the HPAs (name, target kind, target name, min,
// max) the second.
const awkHPAs = `
BEGIN { FS = OFS = "\t" }
NR == FNR { tgt[$1 "/" $2] = 1; next }
($2 "/" $3) in tgt {
  mn = ($4 ~ /^[0-9]+$/ && length($4) < 7) ? $4 : "-"; mx = ($5 ~ /^[0-9]+$/ && length($5) < 7) ? $5 : "-"
  print "HorizontalPodAutoscaler", $1, "-", "-", "-", "-", mn, mx, "-", "-"
}
`

// awkActObjects turns the objects of a shutdown into what the act task did.
const awkActObjects = `
BEGIN { FS = OFS = "\t" }
$3 == "change" { if ($1 == "CronJob") $9 = "true"; else $4 = 0 }
{ print }
`

// classifyFuncs writes yd_list and yd_classify, with the awk program of mode.
func (b *builder) classifyFuncs(program string) {
	b.Raw(listWorkloads(b.in.Plan.Selector))
	b.Line(`yd_tab=$(printf '\t')`)
	b.Line(`yd_classify() {`)
	b.Line(`  : > "$yd_tmp/acts"; yd_rc=0`)
	b.Line(`  awk -v acts="$yd_tmp/acts" -v counts="$yd_tmp/counts" '%s' "$yd_tmp/cur" > "$yd_tmp/now" || yd_rc=$?`, program)
	b.Line(`  case $yd_rc in`)
	b.Line(`    0) ;;`)
	b.Line(`    %d) yd_fail %d %s ;;`, ExitRefused, ExitRefused, kubescript.Quote("a resume record cannot be read (see above); nothing was changed"))
	b.Line(`    *) yd_fail %d %s ;;`, ExitKubectl, kubescript.Quote("a value could not be read (see above); nothing was changed"))
	b.Line(`  esac`)
	b.Line(`  . "$yd_tmp/counts"`)
	b.Line(`}`)
}

// reportCounts writes the three counts of yd_classify to the report.
func (b *builder) reportCounts() {
	b.report(KeyChanges, `"$yd_changes"`)
	b.report("workloads", `"$yd_workloads"`)
	b.report("cronjobs", `"$yd_cronjobs"`)
}

// writeObjects keeps the classified objects (and the HPAs, when hpa is set).
func (b *builder) writeObjects(src string, hpa bool) {
	extra := ""
	if hpa {
		extra = ` "$yd_tmp/hpa-objects"`
	}
	b.Line(`cat %s%s | head -n %d > %s`, src, extra, MaxObjects+1, b.objectsPath())
}

// bakeInspected writes $yd_tmp/want: the inspected objects of the three kinds
// in the form yd_classify writes them.
func (b *builder) bakeInspected() {
	b.Line(`: > "$yd_tmp/want"`)
	dash := func(n *int) string {
		if n == nil {
			return "-"
		}
		return strconv.Itoa(*n)
	}
	for _, o := range b.in.Inspected.Objects {
		switch o.Kind {
		case "Deployment", "StatefulSet", "CronJob":
		default:
			continue
		}
		change, suspend := o.Change, "-"
		if change == "" {
			change = "-"
		}
		if o.Suspend != nil {
			suspend = strconv.FormatBool(*o.Suspend)
		}
		b.Line(`printf '%%s\t%%s\t%%s\t%%s\t%%s\t-\t-\t-\t%%s\t-\n' %s %s %s %s %s %s >> "$yd_tmp/want"`,
			kubescript.Quote(o.Kind), kubescript.Quote(o.Name), kubescript.Quote(change), kubescript.Quote(dash(o.Replicas)), kubescript.Quote(dash(o.Previous)), kubescript.Quote(suspend))
	}
}

// staleCheck exits ExitStale, changing nothing, when what yd_classify found
// is not what the inspect task found.
func (b *builder) staleCheck() {
	b.bakeInspected()
	b.Line(`sort "$yd_tmp/now" > "$yd_tmp/now.sorted"; sort "$yd_tmp/want" > "$yd_tmp/want.sorted"`)
	b.Line(`[ "$(cat "$yd_tmp/now.sorted")" = "$(cat "$yd_tmp/want.sorted")" ] || yd_fail %d %s`, ExitStale, kubescript.Quote("the objects changed since the inspection; nothing was changed"))
}

// hpaView lists the HPAs of the listed objects into $yd_tmp/hpa-objects. An
// HPA that cannot be read only costs the view its min and max.
func (b *builder) hpaView() {
	b.Line(`: > "$yd_tmp/hpa-objects"`)
	b.Line(`if yd_k get hpa -o 'jsonpath={range .items[*]}{.metadata.name}{"\t"}{.spec.scaleTargetRef.kind}{"\t"}{.spec.scaleTargetRef.name}{"\t"}{.spec.minReplicas}{"\t"}{.spec.maxReplicas}{"\n"}{end}' </dev/null > "$yd_tmp/hpa"; then`)
	b.Line(`  awk '%s' "$yd_tmp/cur" "$yd_tmp/hpa" > "$yd_tmp/hpa-objects"`, awkHPAs)
	b.Line(`else yd_errs; echo 'the HPAs could not be read; they are left out of the view' >&2; fi`)
}

func runIDText(in ScriptInput) (string, error) {
	if in.RunID <= 0 {
		return "", errors.New("k8s: the run id is needed")
	}
	return strconv.FormatInt(in.RunID, 10), nil
}

// refuseTooMany exits ExitRefused when yd_classify found more objects than
// the objects file and the approval can hold: the act task could never match
// a truncated inspection (it would always end ExitStale).
func (b *builder) refuseTooMany() {
	b.Line(`[ "$(awk 'END { print NR }' "$yd_tmp/now")" -le %d ] || yd_fail %d %s`, MaxObjects, ExitRefused,
		kubescript.Quote(fmt.Sprintf("more than %d objects; narrow it with selector; nothing was changed", MaxObjects)))
}

func shutdownInspectScript(in ScriptInput) (string, error) {
	b, err := newBuilder(in)
	if err != nil {
		return "", err
	}
	b.classifyFuncs(awkShutdownClassify)
	b.Line(`yd_list`)
	b.Line(`yd_classify`)
	b.refuseTooMany()
	b.hpaView()
	b.writeObjects(`"$yd_tmp/now"`, true)
	b.reportCounts()
	return b.keep(), nil
}

func resumeInspectScript(in ScriptInput) (string, error) {
	b, err := newBuilder(in)
	if err != nil {
		return "", err
	}
	b.classifyFuncs(awkResumeClassify)
	b.Line(`yd_list`)
	b.Line(`yd_classify`)
	b.refuseTooMany()
	b.hpaView()
	b.writeObjects(`"$yd_tmp/now"`, true)
	b.reportCounts()
	return b.keep(), nil
}

// forEachAct writes a loop over the lines of $yd_tmp/acts (yd_res, yd_name,
// yd_has, yd_val) with body.
func (b *builder) forEachAct(body string) {
	b.Line(`while IFS="$yd_tab" read -r yd_res yd_name yd_has yd_val; do`)
	b.Raw(body)
	b.Line(`done < "$yd_tmp/acts"`)
}

func shutdownScript(in ScriptInput) (string, error) {
	run, err := runIDText(in)
	if err != nil {
		return "", err
	}
	b, err := newBuilder(in)
	if err != nil {
		return "", err
	}
	b.classifyFuncs(awkShutdownClassify)
	b.Line(`yd_list`)
	b.Line(`yd_classify`)
	b.staleCheck()
	b.Line(`yd_all=$(awk 'END { print NR }' "$yd_tmp/acts")`)

	// 1. Every record first.
	b.Line(`yd_done=0`)
	b.forEachAct(`  if [ "$yd_has" = 0 ]; then
    yd_k annotate "$yd_res/$yd_name" "` + ResumeAnnotation + `=$yd_val/run=` + run + `" --overwrite </dev/null >/dev/null || { yd_errs; yd_fail ` + fmt.Sprint(ExitKubectl) + ` "could not record $yd_res/$yd_name; $yd_done records written, nothing was lowered"; }
    yd_done=$((yd_done + 1))
  fi
`)
	// 2. Then lower.
	b.Line(`yd_done=0`)
	b.forEachAct(`  case $yd_res in
    cronjob) yd_k patch "cronjob/$yd_name" -p '{"spec":{"suspend":true}}' </dev/null >/dev/null || yd_bad=1 ;;
    *) yd_k scale "$yd_res/$yd_name" --replicas=0 </dev/null >/dev/null || yd_bad=1 ;;
  esac
  if [ "${yd_bad:-0}" = 1 ]; then
    yd_errs
    if [ "$yd_done" -gt 0 ]; then yd_fail ` + fmt.Sprint(ExitPartial) + ` "lowered $yd_done of $yd_all objects; stopped at $yd_res/$yd_name; the records are kept, run again"; fi
    yd_fail ` + fmt.Sprint(ExitKubectl) + ` "could not lower $yd_res/$yd_name; nothing was lowered"
  fi
  yd_done=$((yd_done + 1))
  echo "lowered $yd_res/$yd_name"
`)
	// 3. Wait until the workloads report no replicas.
	b.Line(`yd_i=0`)
	b.forEachAct(`  case $yd_res in cronjob) continue ;; esac
  while :; do
    yd_k get "$yd_res/$yd_name" -o 'jsonpath={.status.replicas}' </dev/null > "$yd_tmp/st" || { yd_errs; yd_fail ` + fmt.Sprint(ExitKubectl) + ` "could not read $yd_res/$yd_name"; }
    yd_st=$(cat "$yd_tmp/st")
    case $yd_st in ''|0) break ;; esac
    [ "$yd_i" -lt ` + strconv.Itoa(b.timeoutSeconds) + ` ] || yd_fail ` + fmt.Sprint(ExitTimeout) + ` "$yd_res/$yd_name still has replicas after ` + strconv.Itoa(b.timeoutSeconds) + ` seconds; the records are kept"
    yd_i=$((yd_i + 1)); sleep 1
  done
`)
	b.Line(`awk '%s' "$yd_tmp/now" | head -n %d > %s`, awkActObjects, MaxObjects+1, b.objectsPath())
	b.reportCounts()
	return b.keep(), nil
}

func resumeScript(in ScriptInput) (string, error) {
	b, err := newBuilder(in)
	if err != nil {
		return "", err
	}
	b.classifyFuncs(awkResumeClassify)
	b.Line(`yd_list`)
	b.Line(`yd_classify`)
	b.staleCheck()
	b.Line(`yd_all=$(awk 'END { print NR }' "$yd_tmp/acts")`)

	// 1. Put the values back.
	b.Line(`yd_done=0`)
	b.forEachAct(`  case $yd_res in
    cronjob) yd_k patch "cronjob/$yd_name" -p '{"spec":{"suspend":'"$yd_val"'}}' </dev/null >/dev/null || yd_bad=1 ;;
    *) yd_k scale "$yd_res/$yd_name" --replicas="$yd_val" </dev/null >/dev/null || yd_bad=1 ;;
  esac
  if [ "${yd_bad:-0}" = 1 ]; then
    yd_errs
    if [ "$yd_done" -gt 0 ]; then yd_fail ` + fmt.Sprint(ExitPartial) + ` "restored $yd_done of $yd_all objects; stopped at $yd_res/$yd_name; the records are kept, run again"; fi
    yd_fail ` + fmt.Sprint(ExitKubectl) + ` "could not restore $yd_res/$yd_name; nothing was restored"
  fi
  yd_done=$((yd_done + 1))
  echo "restored $yd_res/$yd_name"
`)
	// 2. Wait for every restored workload.
	b.rollFunc()
	b.forEachAct(`  case $yd_res in cronjob) continue ;; esac
  if ! yd_roll "$yd_res/$yd_name"; then
    yd_errs
    if grep -q 'timed out' "$yd_tmp/err"; then yd_fail ` + fmt.Sprint(ExitTimeout) + ` "$yd_res/$yd_name was not ready within ` + strconv.Itoa(b.timeoutSeconds) + ` seconds; the records are kept, run again"; fi
    yd_fail ` + fmt.Sprint(ExitKubectl) + ` "the rollout of $yd_res/$yd_name failed; the records are kept, run again"
  fi
`)
	// 3. Only now forget the records.
	b.Line(`yd_removed=0`)
	b.forEachAct(`  if ! yd_k annotate "$yd_res/$yd_name" '` + ResumeAnnotation + `-' </dev/null >/dev/null; then
    yd_errs
    if [ "$yd_removed" -gt 0 ]; then yd_fail ` + fmt.Sprint(ExitPartial) + ` "everything is restored but only $yd_removed of $yd_all records were removed; stopped at $yd_res/$yd_name"; fi
    yd_fail ` + fmt.Sprint(ExitKubectl) + ` "everything is restored but the record of $yd_res/$yd_name could not be removed"
  fi
  yd_removed=$((yd_removed + 1))
`)
	b.writeObjects(`"$yd_tmp/now"`, false)
	b.reportCounts()
	return b.keep(), nil
}
