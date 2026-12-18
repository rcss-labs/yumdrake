package k8s

import (
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

// jobHandler is the fake kubectl of the Job tests. The files in the state
// folder program it: head (what the manifest's apiVersion|kind|namespace
// reads as, one line per object), res (name|requests cpu|requests memory|
// limits cpu|limits memory per container), conds (the Job's conditions), pods,
// logs, cronjob (its spec.suspend), no-cronjob, exists (the Job exists
// already) and run-label (the run label an existing Job carries).
const jobHandler = `
case "$yd_args" in
*"patch --local"*"-p {} "*"{.apiVersion}"*) cat "$d/head" ;;
*"patch --local"*"-p {} "*"initContainers"*) cat "$d/res" ;;
*"patch --local"*"-p {} "*"{.spec.activeDeadlineSeconds}"*) cat "$d/deadline" 2>/dev/null || true ;;
*"patch --local"*"-o yaml"*) printf 'kind: Job\nenv: MANIFEST-BODY SECRET-VALUE\n' ;;
*" create job "*"--from=cronjob/"*)
	[ -f "$d/no-cronjob" ] && { echo 'Error from server (NotFound): cronjobs.batch "x" not found' >&2; exit 1; }
	printf 'kind: Job\nenv: MANIFEST-BODY\n' ;;
*" create -f "*)
	[ -f "$d/exists" ] && { echo 'Error from server (AlreadyExists): jobs.batch "x" already exists' >&2; exit 1; }
	echo "job.batch/x created" ;;
*" get job "*"labels"*) cat "$d/run-label" ;;
*" get job "*"status.conditions"*) cat "$d/conds" ;;
*" get pods "*) cat "$d/pods" ;;
*" logs "*) cat "$d/logs" ;;
*" delete job "*) echo "job.batch/x deleted" ;;
*" get cronjob "*)
	[ -f "$d/no-cronjob" ] && { echo 'Error from server (NotFound): cronjobs.batch "x" not found' >&2; exit 1; }
	cat "$d/cronjob" ;;
*" patch cronjob "*) echo "cronjob.batch/x patched" ;;
*) echo "fake kubectl: unexpected: $yd_args" >&2; exit 64 ;;
esac
`

const (
	testJobName   = "migrate-yd1042-7-1"
	testJobObject = "Job\t" + testJobName + "\t-\t-\t-\t-\t-\t-\t-\t"
)

func jobInput(use string) ScriptInput {
	p := testPlan(use)
	p.From, p.Manifest = "deploy", "job.yaml"
	return ScriptInput{Plan: p, Out: testOut, JobName: testJobName, RunID: 1042, StepName: "migrate"}
}

// jobEnvFor is a script env whose cluster has a good Job manifest that
// completes with exit code 0.
func jobEnvFor(t *testing.T) *scriptEnv {
	e := newScriptEnv(t)
	e.workspace("deploy/job.yaml", "kind: Job\nenv: MANIFEST-BODY SECRET-VALUE\n")
	e.handle(jobHandler)
	e.file("head", "batch/v1|Job|shop\n")
	e.file("res", "init|100m|64Mi|100m|64Mi\nmain|100m|64Mi|200m|128Mi\n")
	e.file("conds", "Complete=True\n")
	e.file("pods", "2026-01-01T00:00:00Z|0\n")
	e.file("run-label", "1042\n")
	return e
}

func runAct(t *testing.T, e *scriptEnv, in ScriptInput) (int, string) {
	t.Helper()
	script, err := ActScript(in)
	if err != nil {
		t.Fatal(err)
	}
	return e.run(script, in.Out)
}

func called(e *scriptEnv, fragment string) bool {
	for _, c := range e.calls() {
		if strings.Contains(c, fragment) {
			return true
		}
	}
	return false
}

func TestJobScriptManifestCompletes(t *testing.T) {
	e := jobEnvFor(t)
	code, out := runAct(t, e, jobInput(spec.ActionK8sJob))
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if got, want := e.kept(testOut, ReportFile), "job="+testJobName+"\nstatus=Complete\nexit_code=0\n"; got != want {
		t.Errorf("report = %q, want %q", got, want)
	}
	if got, want := e.kept(testOut, ObjectsFile), testJobObject+"Complete\n"; got != want {
		t.Errorf("objects = %q, want %q", got, want)
	}
	if !called(e, `-p {"metadata":{"generateName":null,"labels":{"yumdrake.io/run":"1042","yumdrake.io/step":"migrate"},"name":"`+testJobName+`","namespace":"shop"},"spec":{"ttlSecondsAfterFinished":3600}} -f ./deploy/job.yaml -o yaml`) {
		t.Errorf("no patch building the Job:\n%s", strings.Join(e.calls(), "\n"))
	}
	if !called(e, "-n shop create -f ") {
		t.Errorf("the Job was not created in the namespace:\n%s", strings.Join(e.calls(), "\n"))
	}
}

func TestJobScriptManifestAnotherNamespaceNameOrNoNamespaceIsFine(t *testing.T) {
	e := jobEnvFor(t)
	e.file("head", "batch/v1|Job|\n")
	if code, out := runAct(t, e, jobInput(spec.ActionK8sJob)); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
}

func TestJobScriptRefusesManifests(t *testing.T) {
	for name, tc := range map[string]struct {
		head, res string
		want      string // in the output
	}{
		"two objects":                      {"batch/v1|Job|shop\nbatch/v1|Job|shop\n", "", "exactly one object"},
		"no object":                        {"", "", "exactly one object"},
		"wrong kind":                       {"apps/v1|Deployment|shop\n", "", "batch/v1 Job"},
		"wrong apiVersion":                 {"batch/v1beta1|Job|shop\n", "", "batch/v1 Job"},
		"other namespace":                  {"batch/v1|Job|other\n", "", "namespace"},
		"container without limits":         {"", "main|100m|64Mi||64Mi\n", "main"},
		"container without requests":       {"", "main|||200m|128Mi\n", "main"},
		"container without memory limit":   {"", "main|100m|64Mi|200m|\n", "main"},
		"initContainer without requests":   {"", "setup|||100m|64Mi\nmain|100m|64Mi|100m|64Mi\n", "setup"},
		"odd container name is not echoed": {"", "MANIFEST-BODY|||||\n", "????????-????"},
	} {
		t.Run(name, func(t *testing.T) {
			e := jobEnvFor(t)
			if tc.head != "" || name == "no object" {
				e.file("head", tc.head)
			}
			if tc.res != "" {
				e.file("res", tc.res)
			}
			code, out := runAct(t, e, jobInput(spec.ActionK8sJob))
			if code != ExitRefused {
				t.Fatalf("exit %d, want %d: %s", code, ExitRefused, out)
			}
			if !strings.Contains(out, tc.want) {
				t.Errorf("output lacks %q:\n%s", tc.want, out)
			}
			if called(e, " create ") {
				t.Error("a refused manifest was created")
			}
		})
	}
}

func TestJobScriptUnreadableManifest(t *testing.T) {
	t.Run("missing file", func(t *testing.T) {
		e := jobEnvFor(t)
		in := jobInput(spec.ActionK8sJob)
		in.Plan.Manifest = "other.yaml"
		if code, out := runAct(t, e, in); code != ExitRender {
			t.Fatalf("exit %d, want %d: %s", code, ExitRender, out)
		}
	})
	t.Run("kubectl cannot parse it", func(t *testing.T) {
		e := jobEnvFor(t)
		e.handle(`echo 'error: error parsing deploy/job.yaml: MANIFEST-BODY' >&2; exit 1`)
		code, out := runAct(t, e, jobInput(spec.ActionK8sJob))
		if code != ExitRender {
			t.Fatalf("exit %d, want %d: %s", code, ExitRender, out)
		}
	})
}

func TestJobScriptAdoptsExistingJob(t *testing.T) {
	t.Run("this run's Job", func(t *testing.T) {
		e := jobEnvFor(t)
		e.file("exists", "")
		code, out := runAct(t, e, jobInput(spec.ActionK8sJob))
		if code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
		if !strings.Contains(e.kept(testOut, ReportFile), "status=Complete") {
			t.Errorf("report = %q", e.kept(testOut, ReportFile))
		}
	})
	t.Run("another run's Job", func(t *testing.T) {
		e := jobEnvFor(t)
		e.file("exists", "")
		e.file("run-label", "999\n")
		if code, out := runAct(t, e, jobInput(spec.ActionK8sJob)); code != ExitRefused {
			t.Fatalf("exit %d, want %d: %s", code, ExitRefused, out)
		}
	})
}

func TestJobScriptCreateFails(t *testing.T) {
	e := jobEnvFor(t)
	e.handle(`case "$yd_args" in *" create -f "*) echo 'Error from server (Forbidden): jobs.batch "x" is invalid: spec.env: Invalid value: "SECRET-VALUE"' >&2; exit 1 ;; esac` + "\n" + jobHandler)
	code, out := runAct(t, e, jobInput(spec.ActionK8sJob))
	if code != ExitKubectl {
		t.Fatalf("exit %d, want %d: %s", code, ExitKubectl, out)
	}
}

func TestJobScriptFailedPrintsLogTail(t *testing.T) {
	e := jobEnvFor(t)
	e.file("conds", "Failed=True\n")
	e.file("pods", "2026-01-01T00:00:00Z|2\n2026-01-01T00:01:00Z|3\n")
	e.file("logs", "first line\nok \x1b[31mred\x1b[0m\x07bell\r\n"+strings.Repeat("a", 600)+"\n")
	code, out := runAct(t, e, jobInput(spec.ActionK8sJob))
	if code != ExitJobFailed {
		t.Fatalf("exit %d, want %d: %s", code, ExitJobFailed, out)
	}
	if !strings.Contains(out, "the last lines of the Job's log:\nfirst line\nok [31mred[0mbell\n") {
		t.Errorf("log tail not as expected:\n%q", out)
	}
	if strings.ContainsAny(out, "\x1b\x07\r") {
		t.Errorf("control characters were not removed: %q", out)
	}
	if !strings.Contains(out, "\n"+strings.Repeat("a", 500)+"\n") {
		t.Errorf("long line not cut to 500 bytes: %q", out)
	}
	if !called(e, "logs job/"+testJobName+" --tail=50 --all-containers") {
		t.Errorf("logs not read as expected:\n%s", strings.Join(e.calls(), "\n"))
	}
	if called(e, " delete ") {
		t.Error("a failed Job was deleted")
	}
	if !strings.Contains(e.kept(testOut, ReportFile), "status=Failed\nexit_code=3\n") {
		t.Errorf("report = %q (last pod's exit code expected)", e.kept(testOut, ReportFile))
	}
}

func TestJobScriptCapsTheJobAtTheStepTimeout(t *testing.T) {
	const capPatch = `-p {"spec":{"activeDeadlineSeconds":300}} -f `
	for name, tc := range map[string]struct {
		deadline string
		capped   bool
	}{
		"none in the manifest":     {"", true},
		"longer than the timeout":  {"900", true},
		"not a number":             {"x1", true},
		"too long to be a number":  {"99999999999999999999", true},
		"shorter than the timeout": {"60", false},
		"equal to the timeout":     {"300", false},
	} {
		t.Run(name, func(t *testing.T) {
			for _, in := range []ScriptInput{jobInput(spec.ActionK8sJob), cronInput(spec.K8sCronJobTrigger)} {
				e := jobEnvFor(t)
				e.file("deadline", tc.deadline)
				if code, out := runAct(t, e, in); code != 0 {
					t.Fatalf("exit %d: %s", code, out)
				}
				if got := called(e, capPatch); got != tc.capped {
					t.Errorf("%s: patch with the step's timeout = %v, want %v:\n%s", in.Plan.Use, got, tc.capped, strings.Join(e.calls(), "\n"))
				}
			}
		})
	}
}

func TestJobScriptCompleteDoesNotPrintLogs(t *testing.T) {
	e := jobEnvFor(t)
	e.file("logs", "a log line\n")
	code, out := runAct(t, e, jobInput(spec.ActionK8sJob))
	if code != 0 || strings.Contains(out, "a log line") || called(e, " logs ") {
		t.Fatalf("exit %d, the log of a succeeded Job was read or printed: %s", code, out)
	}
}

func TestJobScriptUnreadableExitCodeIsEmpty(t *testing.T) {
	e := jobEnvFor(t)
	e.file("pods", "2026-01-01T00:00:00Z|\n")
	if code, out := runAct(t, e, jobInput(spec.ActionK8sJob)); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if got := e.kept(testOut, ReportFile); !strings.HasSuffix(got, "status=Complete\nexit_code=\n") {
		t.Errorf("report = %q", got)
	}
}

func TestJobScriptTimeoutDeletesTheJob(t *testing.T) {
	e := jobEnvFor(t)
	e.file("conds", "")
	e.file("logs", "still starting\n")
	in := jobInput(spec.ActionK8sJob)
	in.Plan.Timeout = time.Second
	code, out := runAct(t, e, in)
	if code != ExitTimeout {
		t.Fatalf("exit %d, want %d: %s", code, ExitTimeout, out)
	}
	if !called(e, "delete job "+testJobName+" --ignore-not-found --wait=false") {
		t.Errorf("the Job was not deleted:\n%s", strings.Join(e.calls(), "\n"))
	}
	if !strings.Contains(out, "the last lines of the Job's log:\nstill starting\n") {
		t.Errorf("no log tail on timeout:\n%s", out)
	}
}

func TestJobScriptFromCronJob(t *testing.T) {
	e := jobEnvFor(t)
	in := jobInput(spec.ActionK8sJob)
	in.Plan.Manifest, in.Plan.From, in.Plan.FromCronJob = "", "", "nightly"
	code, out := runAct(t, e, in)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if !called(e, "-n shop create job "+testJobName+" --from=cronjob/nightly --dry-run=client -o yaml") {
		t.Errorf("Job not made from the CronJob:\n%s", strings.Join(e.calls(), "\n"))
	}
	if !called(e, `"ttlSecondsAfterFinished":3600`) || !called(e, "-n shop create -f ") {
		t.Errorf("Job not patched and created:\n%s", strings.Join(e.calls(), "\n"))
	}
	t.Run("missing CronJob", func(t *testing.T) {
		e := jobEnvFor(t)
		e.file("no-cronjob", "")
		if code, out := runAct(t, e, in); code != ExitNotFound {
			t.Fatalf("exit %d, want %d: %s", code, ExitNotFound, out)
		}
	})
	t.Run("container without limits", func(t *testing.T) {
		e := jobEnvFor(t)
		e.file("res", "main|100m|64Mi||\n")
		if code, out := runAct(t, e, in); code != ExitRefused || called(e, "create -f") {
			t.Fatalf("exit %d, want %d: %s", code, ExitRefused, out)
		}
	})
}

func TestJobScriptRejectsBadInput(t *testing.T) {
	for name, change := range map[string]func(*ScriptInput){
		"no source":    func(in *ScriptInput) { in.Plan.Manifest = "" },
		"two sources":  func(in *ScriptInput) { in.Plan.FromCronJob = "x" },
		"no job name":  func(in *ScriptInput) { in.JobName = "" },
		"path escapes": func(in *ScriptInput) { in.Plan.Manifest = "../../x.yaml" },
		"bad cronjob":  func(in *ScriptInput) { in.Plan.Manifest, in.Plan.FromCronJob = "", "a'b" },
	} {
		t.Run(name, func(t *testing.T) {
			in := jobInput(spec.ActionK8sJob)
			change(&in)
			if _, err := ActScript(in); err == nil {
				t.Fatal("no error")
			}
		})
	}
}

func cronInput(do string) ScriptInput {
	in := jobInput(spec.ActionK8sCronJob)
	in.Plan.Manifest, in.Plan.From, in.Plan.CronJob, in.Plan.Do = "", "", "nightly", do
	return in
}

func TestCronJobSuspendAndResume(t *testing.T) {
	for name, tc := range map[string]struct {
		do, current, patch, report, object string
	}{
		"suspend": {spec.K8sCronJobSuspend, "false", `{"spec":{"suspend":true}}`,
			"changes=1\nprevious=false\n", "CronJob\tnightly\tchange\t-\t-\t-\t-\t-\ttrue\t-\n"},
		"suspend with no field": {spec.K8sCronJobSuspend, "", `{"spec":{"suspend":true}}`,
			"changes=1\nprevious=false\n", "CronJob\tnightly\tchange\t-\t-\t-\t-\t-\ttrue\t-\n"},
		"resume": {spec.K8sCronJobResume, "true", `{"spec":{"suspend":false}}`,
			"changes=1\nprevious=true\n", "CronJob\tnightly\tchange\t-\t-\t-\t-\t-\tfalse\t-\n"},
		"already suspended": {spec.K8sCronJobSuspend, "true", "",
			"changes=0\nprevious=true\n", "CronJob\tnightly\t-\t-\t-\t-\t-\t-\ttrue\t-\n"},
		"already running": {spec.K8sCronJobResume, "false", "",
			"changes=0\nprevious=false\n", "CronJob\tnightly\t-\t-\t-\t-\t-\t-\tfalse\t-\n"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newScriptEnv(t)
			e.handle(jobHandler)
			e.file("cronjob", tc.current+"\n")
			code, out := runAct(t, e, cronInput(tc.do))
			if code != 0 {
				t.Fatalf("exit %d: %s", code, out)
			}
			if got := e.kept(testOut, ReportFile); got != tc.report {
				t.Errorf("report = %q, want %q", got, tc.report)
			}
			if got := e.kept(testOut, ObjectsFile); got != tc.object {
				t.Errorf("objects = %q, want %q", got, tc.object)
			}
			if tc.patch == "" && called(e, " patch ") {
				t.Error("patched a CronJob already in the state")
			}
			if tc.patch != "" && !called(e, "-n shop patch cronjob nightly --type=merge -p "+tc.patch) {
				t.Errorf("no patch %s:\n%s", tc.patch, strings.Join(e.calls(), "\n"))
			}
		})
	}
	t.Run("missing CronJob", func(t *testing.T) {
		e := newScriptEnv(t)
		e.handle(jobHandler)
		e.file("no-cronjob", "")
		if code, out := runAct(t, e, cronInput(spec.K8sCronJobSuspend)); code != ExitNotFound {
			t.Fatalf("exit %d, want %d: %s", code, ExitNotFound, out)
		}
	})
	t.Run("kubectl fails", func(t *testing.T) {
		e := newScriptEnv(t)
		e.handle(`echo 'error: the server is unavailable' >&2; exit 1`)
		if code, out := runAct(t, e, cronInput(spec.K8sCronJobSuspend)); code != ExitKubectl {
			t.Fatalf("exit %d, want %d: %s", code, ExitKubectl, out)
		}
	})
}

func TestCronJobTrigger(t *testing.T) {
	t.Run("without wait", func(t *testing.T) {
		e := jobEnvFor(t)
		e.file("conds", "")
		code, out := runAct(t, e, cronInput(spec.K8sCronJobTrigger))
		if code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
		if got, want := e.kept(testOut, ReportFile), "job="+testJobName+"\nstatus=Created\n"; got != want {
			t.Errorf("report = %q, want %q", got, want)
		}
		if called(e, "status.conditions") {
			t.Error("waited for a trigger without wait")
		}
		if !called(e, "--from=cronjob/nightly") || !called(e, "-n shop create -f ") {
			t.Errorf("Job not created:\n%s", strings.Join(e.calls(), "\n"))
		}
	})
	t.Run("with wait", func(t *testing.T) {
		e := jobEnvFor(t)
		in := cronInput(spec.K8sCronJobTrigger)
		in.Plan.Wait = true
		code, out := runAct(t, e, in)
		if code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
		if got, want := e.kept(testOut, ReportFile), "job="+testJobName+"\nstatus=Complete\nexit_code=0\n"; got != want {
			t.Errorf("report = %q, want %q", got, want)
		}
	})
	t.Run("with wait, Job fails", func(t *testing.T) {
		e := jobEnvFor(t)
		e.file("conds", "Failed=True\n")
		in := cronInput(spec.K8sCronJobTrigger)
		in.Plan.Wait = true
		if code, out := runAct(t, e, in); code != ExitJobFailed {
			t.Fatalf("exit %d, want %d: %s", code, ExitJobFailed, out)
		}
	})
	t.Run("container without limits", func(t *testing.T) {
		e := jobEnvFor(t)
		e.file("res", "main|100m|64Mi||\n")
		if code, out := runAct(t, e, cronInput(spec.K8sCronJobTrigger)); code != ExitRefused || called(e, "create -f") {
			t.Fatalf("exit %d, want %d: %s", code, ExitRefused, out)
		}
	})
}

func TestJobCleanupScript(t *testing.T) {
	e := newScriptEnv(t)
	e.handle(jobHandler)
	script, err := CleanupScript(jobInput(spec.ActionK8sJob))
	if err != nil {
		t.Fatal(err)
	}
	if code, out := e.run(script, testOut); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if !called(e, "-n shop delete job -l yumdrake.io/run=1042 --field-selector metadata.name="+testJobName+" --ignore-not-found --wait=false --cascade=background") {
		t.Errorf("Job not deleted:\n%s", strings.Join(e.calls(), "\n"))
	}
	if got := e.kept(testOut, ReportFile); got != "deleted=true\n" {
		t.Errorf("report = %q", got)
	}
	t.Run("needs a Job name", func(t *testing.T) {
		in := jobInput(spec.ActionK8sJob)
		in.JobName = ""
		if _, err := CleanupScript(in); err == nil {
			t.Fatal("no error")
		}
	})
	t.Run("kubectl fails", func(t *testing.T) {
		e := newScriptEnv(t)
		e.handle(`echo 'error: forbidden' >&2; exit 1`)
		if code, out := e.run(script, testOut); code != ExitKubectl {
			t.Fatalf("exit %d, want %d: %s", code, ExitKubectl, out)
		}
	})
}
