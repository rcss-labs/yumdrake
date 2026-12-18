package k8s

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestEncodeDecodeResume(t *testing.T) {
	three, zero, yes, no := 3, 0, true, false
	for _, tc := range []struct {
		r    Resume
		want string
	}{
		{Resume{Replicas: &three, RunID: 42}, "replicas=3/run=42"},
		{Resume{Replicas: &zero, RunID: 1}, "replicas=0/run=1"},
		{Resume{Suspend: &yes, RunID: 7}, "suspend=true/run=7"},
		{Resume{Suspend: &no, RunID: 7}, "suspend=false/run=7"},
	} {
		got, err := EncodeResume(tc.r)
		if err != nil || got != tc.want {
			t.Fatalf("EncodeResume = %q, %v; want %q", got, err, tc.want)
		}
		back, err := DecodeResume(got)
		if err != nil || back.RunID != tc.r.RunID || (back.Replicas == nil) != (tc.r.Replicas == nil) || (back.Suspend == nil) != (tc.r.Suspend == nil) {
			t.Fatalf("DecodeResume(%q) = %+v, %v", got, back, err)
		}
		if back.Replicas != nil && *back.Replicas != *tc.r.Replicas || back.Suspend != nil && *back.Suspend != *tc.r.Suspend {
			t.Fatalf("DecodeResume(%q) = %+v", got, back)
		}
	}
	if _, err := EncodeResume(Resume{RunID: 1}); err == nil {
		t.Error("a record with neither replicas nor suspend was encoded")
	}
	if _, err := EncodeResume(Resume{Replicas: &three, Suspend: &yes, RunID: 1}); err == nil {
		t.Error("a record with both was encoded")
	}
	neg := -1
	if _, err := EncodeResume(Resume{Replicas: &neg, RunID: 1}); err == nil {
		t.Error("negative replicas were encoded")
	}
	for _, bad := range []string{"", "replicas=3", "replicas=3/run=", "replicas=-1/run=1", "replicas=3/run=1/x", "replicas=3 /run=1",
		"replicas=1000000/run=1", "suspend=yes/run=1", "suspend=true/run=-1", "replicas=3/run=1\n", "Replicas=3/run=1", "replicas=3/run=99999999999999999999"} {
		if _, err := DecodeResume(bad); err == nil {
			t.Errorf("DecodeResume(%q) succeeded", bad)
		}
	}
}

// fakeCluster is the handler of the fake kubectl: a small cluster in
// $FAKE_K8S_DIR/cluster, one tab-separated line per object: resource
// (deployment, statefulset, cronjob), name, replicas or suspend, the resume
// annotation. $d/hpas holds "name kind target min max" lines. Files in $d
// steer failures: fail-scale-<name>, stuck (replicas never drop),
// rollout-timeout.
const fakeCluster = `
yd_upd() { awk -F'\t' -v OFS='\t' -v r="$1" -v n="$2" -v col="$3" -v v="$4" '$1==r && $2==n { $col=v } { print }' "$d/cluster" > "$d/cluster.new" && cat "$d/cluster.new" > "$d/cluster"; }
shift 3
yd_ref() { yd_res=${1%%/*}; yd_name=${1#*/}; }
case "$1" in
get)
	case "$2" in
	deployments|statefulsets|cronjobs)
		case "$2" in deployments) r=deployment ;; statefulsets) r=statefulset ;; cronjobs) r=cronjob ;; esac
		awk -F'\t' -v r="$r" '$1==r { print $2 "\t" $3 "\t" $4 }' "$d/cluster" ;;
	hpa)
		[ -f "$d/hpas" ] && awk '{ print $1 "\t" $2 "\t" $3 "\t" $4 "\t" $5 }' "$d/hpas"; true ;;
	*/*)
		yd_ref "$2"
		case "$4" in
		*updateStrategy*) if [ -f "$d/ondelete-$yd_name" ]; then echo OnDelete; else echo RollingUpdate; fi; exit 0 ;;
		*readyReplicas*)
			yd_want=$(awk -F'\t' -v r="$yd_res" -v n="$yd_name" '$1==r && $2==n { print $3 }' "$d/cluster")
			yd_have=$yd_want; [ -f "$d/ready-$yd_name" ] && yd_have=$(cat "$d/ready-$yd_name")
			[ "$yd_have" = 0 ] && yd_have=
			printf '%s|%s\n' "$yd_want" "$yd_have"; exit 0 ;;
		esac
		if [ -f "$d/stuck" ]; then echo 2; else awk -F'\t' -v r="$yd_res" -v n="$yd_name" '$1==r && $2==n && $3 > 0 { print $3 }' "$d/cluster"; fi ;;
	*) echo "fake: unexpected get $2" >&2; exit 64 ;;
	esac ;;
scale)
	yd_ref "$2"
	[ -f "$d/fail-scale-$yd_name" ] && { echo 'Error from server (Forbidden): scale "SECRET-VALUE"' >&2; exit 1; }
	yd_upd "$yd_res" "$yd_name" 3 "${3#--replicas=}" ;;
patch)
	yd_ref "$2"
	case "$*" in *'"suspend":true'*) yd_upd "$yd_res" "$yd_name" 3 true ;; *'"suspend":false'*) yd_upd "$yd_res" "$yd_name" 3 false ;; *) exit 64 ;; esac ;;
annotate)
	yd_ref "$2"
	case "$3" in
	yumdrake.io/resume=*) yd_upd "$yd_res" "$yd_name" 4 "${3#yumdrake.io/resume=}" ;;
	yumdrake.io/resume-) yd_upd "$yd_res" "$yd_name" 4 "" ;;
	*) exit 64 ;;
	esac ;;
rollout)
	case "$*" in *statefulset/*) [ -f "$d/ondelete-${2#*/}" ] || [ -f "$d/ondelete-${3#*/}" ] && { echo 'error: rollout status is only available for RollingUpdate strategy type' >&2; exit 1; } ;; esac
	[ -f "$d/rollout-timeout" ] && { echo 'error: timed out waiting for the condition' >&2; exit 1; }
	echo "rolled out" ;;
*) echo "fake: unexpected: $*" >&2; exit 64 ;;
esac
`

type shutdownEnv struct {
	*scriptEnv
	t *testing.T
}

func newShutdownEnv(t *testing.T, cluster string) *shutdownEnv {
	e := &shutdownEnv{scriptEnv: newScriptEnv(t), t: t}
	e.handle(fakeCluster)
	e.file("cluster", tabs(cluster))
	return e
}

// tabs turns the "|" of a readable cluster listing into tabs.
func tabs(s string) string {
	var lines []string
	for _, l := range strings.Split(strings.TrimSpace(s), "\n") {
		lines = append(lines, strings.ReplaceAll(strings.TrimSpace(l), "|", "\t"))
	}
	return strings.Join(lines, "\n") + "\n"
}

func (e *shutdownEnv) setCluster(s string) { e.file("cluster", tabs(s)) }

// objectLine is "res|name|value|annotation" of the cluster file.
func (e *shutdownEnv) cluster() string {
	data, err := os.ReadFile(filepath.Join(e.state, "cluster"))
	if err != nil {
		e.t.Fatal(err)
	}
	return strings.ReplaceAll(strings.TrimRight(string(data), "\n"), "\t", "|")
}

func (e *shutdownEnv) plan(use, selector string) ScriptInput {
	p := testPlan(use)
	p.Selector = selector
	p.Timeout = 2e9
	return ScriptInput{Plan: p, Out: testOut, RunID: 7, StepName: "stop"}
}

// readInspection reads the report and objects the last script kept.
func (e *shutdownEnv) readInspection() *Inspection {
	e.t.Helper()
	insp := &Inspection{Report: map[string]string{}}
	for _, l := range strings.Split(strings.TrimSpace(e.kept(testOut, ReportFile)), "\n") {
		if k, v, ok := strings.Cut(l, "="); ok {
			insp.Report[k] = v
		}
	}
	num := func(s string) *int {
		if s == "-" {
			return nil
		}
		n, err := strconv.Atoi(s)
		if err != nil {
			e.t.Fatalf("number %q", s)
		}
		return &n
	}
	for _, l := range strings.Split(strings.TrimSpace(e.kept(testOut, ObjectsFile)), "\n") {
		if l == "" {
			continue
		}
		f := strings.Split(l, "\t")
		if len(f) != 10 {
			e.t.Fatalf("objects line %q has %d columns", l, len(f))
		}
		o := Object{Kind: f[0], Name: f[1], Replicas: num(f[3]), Previous: num(f[4]), Ready: num(f[5]), Min: num(f[6]), Max: num(f[7])}
		if f[2] != "-" {
			o.Change = f[2]
		}
		if f[8] != "-" {
			b := f[8] == "true"
			o.Suspend = &b
		}
		insp.Objects = append(insp.Objects, o)
	}
	return insp
}

// inspect runs the inspect script and returns its exit status and output.
func (e *shutdownEnv) inspect(in ScriptInput) (int, string) {
	e.t.Helper()
	script, err := InspectScript(in)
	if err != nil {
		e.t.Fatal(err)
	}
	return e.run(script, testOut)
}

// act runs the act script on what the inspect task found.
func (e *shutdownEnv) act(in ScriptInput, insp *Inspection) (int, string) {
	e.t.Helper()
	in.Inspected = insp
	script, err := ActScript(in)
	if err != nil {
		e.t.Fatal(err)
	}
	return e.run(script, testOut)
}

func (e *shutdownEnv) mustInspect(in ScriptInput) *Inspection {
	e.t.Helper()
	if code, out := e.inspect(in); code != 0 {
		e.t.Fatalf("inspect exit %d: %s", code, out)
	}
	return e.readInspection()
}

func (e *shutdownEnv) mustAct(in ScriptInput, insp *Inspection) {
	e.t.Helper()
	if code, out := e.act(in, insp); code != 0 {
		e.t.Fatalf("act exit %d: %s", code, out)
	}
}

// noDelete fails when any call deleted an object.
func (e *shutdownEnv) noDelete() {
	e.t.Helper()
	for _, c := range e.calls() {
		if strings.Contains(" "+c+" ", " delete ") {
			e.t.Errorf("an object was deleted: %s", c)
		}
	}
}

// writes lists the calls that change the cluster.
func (e *shutdownEnv) writes() []string {
	var w []string
	for _, c := range e.calls() {
		for _, verb := range []string{"scale ", "patch ", "annotate "} {
			if strings.Contains(c, verb) {
				w = append(w, c)
			}
		}
	}
	return w
}

func (e *shutdownEnv) report(key string) string {
	for _, l := range strings.Split(e.kept(testOut, ReportFile), "\n") {
		if v, ok := strings.CutPrefix(l, key+"="); ok {
			return v
		}
	}
	return "<missing " + key + ">"
}

const baseCluster = `
deployment|web|3|
deployment|api|2|
statefulset|db|1|
cronjob|nightly|false|
cronjob|weekly|true|
`

func TestShutdownInspect(t *testing.T) {
	e := newShutdownEnv(t, baseCluster)
	e.file("hpas", "web-hpa Deployment web 2 10\n")
	insp := e.mustInspect(e.plan("k8s-shutdown", ""))
	if e.report("changes") != "4" || e.report("workloads") != "3" || e.report("cronjobs") != "2" {
		t.Errorf("report = %q", e.kept(testOut, ReportFile))
	}
	objects := e.kept(testOut, ObjectsFile)
	for _, want := range []string{
		"Deployment\tweb\tchange\t3\t3\t-\t-\t-\t-\t-",
		"Deployment\tapi\tchange\t2\t2\t-\t-\t-\t-\t-",
		"StatefulSet\tdb\tchange\t1\t1\t-\t-\t-\t-\t-",
		"CronJob\tnightly\tchange\t-\t0\t-\t-\t-\tfalse\t-",
		"CronJob\tweekly\t-\t-\t1\t-\t-\t-\ttrue\t-",
		"HorizontalPodAutoscaler\tweb-hpa\t-\t-\t-\t-\t2\t10\t-\t-",
	} {
		if !strings.Contains(objects, want+"\n") {
			t.Errorf("objects lack %q:\n%s", want, objects)
		}
	}
	if len(insp.Objects) != 6 {
		t.Errorf("objects = %d", len(insp.Objects))
	}
	if w := e.writes(); len(w) != 0 {
		t.Errorf("inspect wrote: %v", w)
	}
}

func TestShutdownResumeRoundTrip(t *testing.T) {
	e := newShutdownEnv(t, baseCluster)
	e.file("hpas", "web-hpa Deployment web 2 10\n")
	shut := e.plan("k8s-shutdown", "")
	e.mustAct(shut, e.mustInspect(shut))

	if got, want := e.cluster(), strings.TrimSpace(tabsToBars(`
deployment|web|0|replicas=3/run=7
deployment|api|0|replicas=2/run=7
statefulset|db|0|replicas=1/run=7
cronjob|nightly|true|suspend=false/run=7
cronjob|weekly|true|`)); got != want {
		t.Fatalf("after shutdown:\n%s\nwant:\n%s", got, want)
	}
	if e.report("changes") != "4" || e.report("workloads") != "3" || e.report("cronjobs") != "2" {
		t.Errorf("shutdown report = %q", e.kept(testOut, ReportFile))
	}
	// Every record is written before the first object is lowered.
	lastAnnotate, firstLower := -1, -1
	for i, c := range e.calls() {
		if strings.Contains(c, "annotate ") {
			lastAnnotate = i
		}
		if (strings.Contains(c, "scale ") || strings.Contains(c, "patch ")) && firstLower < 0 {
			firstLower = i
		}
	}
	if lastAnnotate < 0 || firstLower < 0 || lastAnnotate > firstLower {
		t.Errorf("annotate/lower order: last annotate %d, first lower %d\n%v", lastAnnotate, firstLower, e.calls())
	}
	// The HPA is never written.
	for _, c := range e.calls() {
		if strings.Contains(c, "hpa") && !strings.HasPrefix(c, "--request-timeout=60s -n shop get hpa") {
			t.Errorf("the HPA was touched: %s", c)
		}
	}

	res := e.plan("k8s-resume", "")
	insp := e.mustInspect(res)
	if e.report("changes") != "4" || e.report("workloads") != "3" || e.report("cronjobs") != "1" {
		t.Errorf("resume inspect report = %q", e.kept(testOut, ReportFile))
	}
	before := len(e.calls())
	e.mustAct(res, insp)
	if got, want := e.cluster(), strings.TrimSpace(tabsToBars(baseCluster)); got != want {
		t.Fatalf("after resume:\n%s\nwant:\n%s", got, want)
	}
	if e.report("workloads") != "3" || e.report("cronjobs") != "1" {
		t.Errorf("resume report = %q", e.kept(testOut, ReportFile))
	}
	// The records go only after every rollout was ready.
	lastRollout, firstRemove := -1, -1
	for i, c := range e.calls()[before:] {
		if strings.Contains(c, "rollout status") {
			lastRollout = i
		}
		if strings.Contains(c, "yumdrake.io/resume-") && firstRemove < 0 {
			firstRemove = i
		}
	}
	if lastRollout < 0 || firstRemove < 0 || firstRemove < lastRollout {
		t.Errorf("rollout/remove order: last rollout %d, first remove %d", lastRollout, firstRemove)
	}
	e.noDelete()
}

func tabsToBars(s string) string { return strings.TrimSpace(s) }

func TestShutdownSecondRunKeepsFirstRecord(t *testing.T) {
	e := newShutdownEnv(t, baseCluster)
	first := e.plan("k8s-shutdown", "")
	e.mustAct(first, e.mustInspect(first))
	// Somebody scales web up by hand; the next shutdown must not record 5.
	e.setCluster(strings.Replace(e.cluster(), "deployment|web|0|", "deployment|web|5|", 1))
	second := e.plan("k8s-shutdown", "")
	second.RunID = 8
	insp := e.mustInspect(second)
	if !strings.Contains(e.kept(testOut, ObjectsFile), "Deployment\tweb\tchange\t5\t3\t") {
		t.Errorf("objects:\n%s", e.kept(testOut, ObjectsFile))
	}
	if e.report("changes") != "1" {
		t.Errorf("changes = %s", e.report("changes"))
	}
	before := len(e.calls())
	e.mustAct(second, insp)
	if got := e.cluster(); !strings.Contains(got, "deployment|web|0|replicas=3/run=7\n") || strings.Contains(got, "run=8") {
		t.Errorf("cluster:\n%s", got)
	}
	for _, c := range e.calls()[before:] {
		if strings.Contains(c, "annotate ") {
			t.Errorf("a record was rewritten: %s", c)
		}
	}
	e.noDelete()
}

func TestShutdownSkipsWorkloadAtZeroWithoutRecord(t *testing.T) {
	e := newShutdownEnv(t, "deployment|web|3|\nstatefulset|idle|0|\ncronjob|weekly|true|\n")
	in := e.plan("k8s-shutdown", "")
	insp := e.mustInspect(in)
	if e.report("changes") != "1" {
		t.Errorf("changes = %s", e.report("changes"))
	}
	e.mustAct(in, insp)
	for _, c := range e.writes() {
		if strings.Contains(c, "idle") || strings.Contains(c, "weekly") {
			t.Errorf("skipped object written: %s", c)
		}
	}
	if got := e.cluster(); !strings.Contains(got, "statefulset|idle|0|\n") || !strings.Contains(got, "cronjob|weekly|true|") {
		t.Errorf("cluster:\n%s", got)
	}
	// Nothing to do at all.
	e2 := newShutdownEnv(t, "statefulset|idle|0|\n")
	e2.mustInspect(e2.plan("k8s-shutdown", ""))
	if e2.report("changes") != "0" {
		t.Errorf("changes = %s", e2.report("changes"))
	}
}

func TestShutdownStale(t *testing.T) {
	for name, move := range map[string]func(*shutdownEnv){
		"value changed": func(e *shutdownEnv) {
			e.setCluster(strings.Replace(e.cluster(), "deployment|web|3|", "deployment|web|4|", 1))
		},
		"object added": func(e *shutdownEnv) { e.setCluster(e.cluster() + "\ndeployment|new|1|") },
		"object gone":  func(e *shutdownEnv) { e.setCluster(strings.Replace(e.cluster(), "cronjob|weekly|true|", "", 1)) },
		"record added": func(e *shutdownEnv) {
			e.setCluster(strings.Replace(e.cluster(), "deployment|api|2|", "deployment|api|2|replicas=9/run=1", 1))
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newShutdownEnv(t, baseCluster)
			in := e.plan("k8s-shutdown", "")
			insp := e.mustInspect(in)
			move(e)
			code, out := e.act(in, insp)
			if code != ExitStale {
				t.Fatalf("exit %d, want %d: %s", code, ExitStale, out)
			}
			if w := e.writes(); len(w) != 0 {
				t.Errorf("wrote before the stale check: %v", w)
			}
			e.noDelete()
		})
	}
}

func TestResumeStale(t *testing.T) {
	for name, move := range map[string]func(*shutdownEnv){
		"record removed": func(e *shutdownEnv) { e.setCluster(strings.Replace(e.cluster(), "replicas=2/run=7", "", 1)) },
		"record added": func(e *shutdownEnv) {
			e.setCluster(strings.Replace(e.cluster(), "cronjob|weekly|true|", "cronjob|weekly|true|suspend=true/run=1", 1))
		},
		"value changed": func(e *shutdownEnv) {
			e.setCluster(strings.Replace(e.cluster(), "deployment|web|0|", "deployment|web|2|", 1))
		},
		"record changed": func(e *shutdownEnv) {
			e.setCluster(strings.Replace(e.cluster(), "replicas=3/run=7", "replicas=4/run=7", 1))
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newShutdownEnv(t, baseCluster)
			shut := e.plan("k8s-shutdown", "")
			e.mustAct(shut, e.mustInspect(shut))
			res := e.plan("k8s-resume", "")
			insp := e.mustInspect(res)
			move(e)
			before := len(e.calls())
			code, out := e.act(res, insp)
			if code != ExitStale {
				t.Fatalf("exit %d, want %d: %s", code, ExitStale, out)
			}
			for _, c := range e.calls()[before:] {
				for _, verb := range []string{"scale ", "patch ", "annotate ", "rollout "} {
					if strings.Contains(c, verb) {
						t.Errorf("changed before the stale check: %s", c)
					}
				}
			}
		})
	}
}

func TestShutdownPartialAndRerun(t *testing.T) {
	e := newShutdownEnv(t, baseCluster)
	in := e.plan("k8s-shutdown", "")
	insp := e.mustInspect(in)
	e.file("fail-scale-api", "")
	code, out := e.act(in, insp)
	if code != ExitPartial {
		t.Fatalf("exit %d, want %d: %s", code, ExitPartial, out)
	}
	if !strings.Contains(out, "api") || !strings.Contains(out, "1 of 4") {
		t.Errorf("the log does not say how far it got:\n%s", out)
	}
	got := e.cluster()
	if !strings.Contains(got, "deployment|web|0|replicas=3/run=7") || !strings.Contains(got, "deployment|api|2|replicas=2/run=7") {
		t.Errorf("cluster:\n%s", got)
	}
	// The records stay, so a rerun finishes the job and keeps them.
	if err := os.Remove(filepath.Join(e.state, "fail-scale-api")); err != nil {
		t.Fatal(err)
	}
	in.RunID = 8
	e.mustAct(in, e.mustInspect(in))
	want := strings.TrimSpace(tabsToBars(`
deployment|web|0|replicas=3/run=7
deployment|api|0|replicas=2/run=7
statefulset|db|0|replicas=1/run=7
cronjob|nightly|true|suspend=false/run=7
cronjob|weekly|true|`))
	if got := e.cluster(); got != want {
		t.Errorf("after rerun:\n%s\nwant:\n%s", got, want)
	}
	e.noDelete()
}

func TestShutdownFirstWriteFailsIsNotPartial(t *testing.T) {
	e := newShutdownEnv(t, baseCluster)
	in := e.plan("k8s-shutdown", "")
	insp := e.mustInspect(in)
	e.file("fail-scale-web", "")
	if code, out := e.act(in, insp); code != ExitKubectl {
		t.Fatalf("exit %d, want %d: %s", code, ExitKubectl, out)
	}
}

func TestShutdownTimeout(t *testing.T) {
	e := newShutdownEnv(t, "deployment|web|3|\n")
	in := e.plan("k8s-shutdown", "")
	insp := e.mustInspect(in)
	e.file("stuck", "")
	code, out := e.act(in, insp)
	if code != ExitTimeout || !strings.Contains(out, "web") {
		t.Fatalf("exit %d, want %d: %s", code, ExitTimeout, out)
	}
}

// A StatefulSet with updateStrategy OnDelete has no rollout to follow
// (kubectl rollout status always errors), so resume waits on readyReplicas.
func TestResumeOnDeleteStatefulSetWaitsOnReadyReplicas(t *testing.T) {
	e := newShutdownEnv(t, baseCluster)
	e.file("ondelete-db", "")
	shut := e.plan("k8s-shutdown", "")
	e.mustAct(shut, e.mustInspect(shut))
	res := e.plan("k8s-resume", "")
	insp := e.mustInspect(res)
	if code, out := e.act(res, insp); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if got, want := e.cluster(), strings.TrimSpace(tabsToBars(baseCluster)); got != want {
		t.Errorf("after resume:\n%s", got)
	}
	for _, c := range e.calls() {
		if strings.Contains(c, "rollout status statefulset/db") {
			t.Errorf("rollout status was used on an OnDelete StatefulSet: %s", c)
		}
	}
	t.Run("not ready in time keeps the records", func(t *testing.T) {
		e := newShutdownEnv(t, baseCluster)
		e.file("ondelete-db", "")
		e.mustAct(shut, e.mustInspect(shut))
		insp := e.mustInspect(res)
		e.file("ready-db", "0")
		if code, out := e.act(res, insp); code != ExitTimeout {
			t.Fatalf("exit %d, want %d: %s", code, ExitTimeout, out)
		}
		if !strings.Contains(e.cluster(), "replicas=1/run=7") {
			t.Errorf("the record was removed:\n%s", e.cluster())
		}
	})
}

func TestShutdownAndResumeRefuseMoreThanMaxObjects(t *testing.T) {
	var cluster strings.Builder
	for i := 0; i <= MaxObjects; i++ {
		fmt.Fprintf(&cluster, "deployment|d%d|1|\n", i)
	}
	for _, use := range []string{"k8s-shutdown", "k8s-resume"} {
		t.Run(use, func(t *testing.T) {
			e := newShutdownEnv(t, cluster.String())
			if use == "k8s-resume" {
				e.setCluster(strings.ReplaceAll(cluster.String(), "|1|", "|0|replicas=1/run=7"))
			}
			code, out := e.inspect(e.plan(use, ""))
			if code != ExitRefused || !strings.Contains(out, "more than 500 objects; narrow it with selector") {
				t.Fatalf("exit %d, want %d: %s", code, ExitRefused, out)
			}
		})
	}
	t.Run("exactly the maximum is fine", func(t *testing.T) {
		e := newShutdownEnv(t, strings.Join(strings.Split(cluster.String(), "\n")[:MaxObjects], "\n"))
		if code, out := e.inspect(e.plan("k8s-shutdown", "")); code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
	})
}

func TestResumeRolloutTimeoutKeepsRecords(t *testing.T) {
	e := newShutdownEnv(t, baseCluster)
	shut := e.plan("k8s-shutdown", "")
	e.mustAct(shut, e.mustInspect(shut))
	res := e.plan("k8s-resume", "")
	insp := e.mustInspect(res)
	e.file("rollout-timeout", "")
	if code, out := e.act(res, insp); code != ExitTimeout {
		t.Fatalf("exit %d, want %d: %s", code, ExitTimeout, out)
	}
	got := e.cluster()
	for _, rec := range []string{"replicas=3/run=7", "replicas=2/run=7", "replicas=1/run=7", "suspend=false/run=7"} {
		if !strings.Contains(got, rec) {
			t.Errorf("record %s was removed:\n%s", rec, got)
		}
	}
	// Rerun works once the rollout is fine.
	if err := os.Remove(filepath.Join(e.state, "rollout-timeout")); err != nil {
		t.Fatal(err)
	}
	e.mustAct(res, e.mustInspect(res))
	if got, want := e.cluster(), strings.TrimSpace(tabsToBars(baseCluster)); got != want {
		t.Errorf("after rerun:\n%s", got)
	}
	e.noDelete()
}

func TestResumeRestoreFailureIsPartial(t *testing.T) {
	e := newShutdownEnv(t, baseCluster)
	shut := e.plan("k8s-shutdown", "")
	e.mustAct(shut, e.mustInspect(shut))
	res := e.plan("k8s-resume", "")
	insp := e.mustInspect(res)
	e.file("fail-scale-api", "")
	code, out := e.act(res, insp)
	if code != ExitPartial || !strings.Contains(out, "api") {
		t.Fatalf("exit %d, want %d: %s", code, ExitPartial, out)
	}
	if !strings.Contains(e.cluster(), "replicas=2/run=7") {
		t.Errorf("a record was removed:\n%s", e.cluster())
	}
}

func TestShutdownAndResumeSelector(t *testing.T) {
	e := newShutdownEnv(t, baseCluster)
	shut := e.plan("k8s-shutdown", "app=web,tier!=db")
	e.mustAct(shut, e.mustInspect(shut))
	res := e.plan("k8s-resume", "app=web,tier!=db")
	e.mustAct(res, e.mustInspect(res))
	gets := 0
	for _, c := range e.calls() {
		if strings.Contains(c, " get deployments ") || strings.Contains(c, " get statefulsets ") || strings.Contains(c, " get cronjobs ") {
			gets++
			if !strings.Contains(c, " -l app=web,tier!=db ") {
				t.Errorf("a list ignores the selector: %s", c)
			}
		}
	}
	if gets != 12 {
		t.Errorf("lists = %d, want 12 (3 kinds, inspect and act, shutdown and resume)", gets)
	}
	// No selector: no -l.
	e2 := newShutdownEnv(t, baseCluster)
	e2.mustInspect(e2.plan("k8s-shutdown", ""))
	for _, c := range e2.calls() {
		if strings.Contains(c, " -l ") {
			t.Errorf("selector given without one: %s", c)
		}
	}
}

func TestUndecodableAnnotationIsRefused(t *testing.T) {
	for _, use := range []string{"k8s-shutdown", "k8s-resume"} {
		for _, bad := range []string{"replicas=SECRET-VALUE/run=1", "suspend=true/run=1", "garbage"} {
			t.Run(use+"/"+bad, func(t *testing.T) {
				e := newShutdownEnv(t, "deployment|ok|2|\ndeployment|web|3|"+bad+"\n")
				code, out := e.inspect(e.plan(use, ""))
				if code != ExitRefused || !strings.Contains(out, "web") {
					t.Fatalf("exit %d, want %d: %s", code, ExitRefused, out)
				}
				if w := e.writes(); len(w) != 0 {
					t.Errorf("wrote: %v", w)
				}
			})
		}
	}
	// A cronjob record with a workload's form is refused too.
	e := newShutdownEnv(t, "cronjob|nightly|false|replicas=3/run=1\n")
	if code, out := e.inspect(e.plan("k8s-shutdown", "")); code != ExitRefused || !strings.Contains(out, "nightly") {
		t.Fatalf("exit %d: %s", code, out)
	}
}

func TestResumeNothingRecorded(t *testing.T) {
	e := newShutdownEnv(t, baseCluster)
	e.mustInspect(e.plan("k8s-resume", ""))
	for _, kv := range []string{"changes=0", "workloads=0", "cronjobs=0"} {
		if !strings.Contains(e.kept(testOut, ReportFile), kv+"\n") {
			t.Errorf("report lacks %s: %q", kv, e.kept(testOut, ReportFile))
		}
	}
	if w := e.writes(); len(w) != 0 {
		t.Errorf("wrote: %v", w)
	}
}

func TestShutdownScriptsNeedWhatTheyNeed(t *testing.T) {
	in := ScriptInput{Plan: testPlan("k8s-shutdown"), Out: testOut}
	if _, err := ActScript(in); err == nil {
		t.Error("an act script was made without the inspection")
	}
	in.Inspected = &Inspection{}
	if _, err := ActScript(in); err == nil || !strings.Contains(fmt.Sprint(err), "run") {
		t.Errorf("an act script was made without a run id: %v", err)
	}
}
