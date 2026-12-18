package k8s

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// workloadCallPrefix is what yd_k adds to every kubectl call of the test namespace.
const workloadCallPrefix = "--request-timeout=60s -n shop "

// workloadCalls returns the kubectl calls the script made through yd_k, without the flags yd_k adds.
func workloadCalls(e *scriptEnv) []string {
	var calls []string
	for _, c := range e.calls() {
		if rest, ok := strings.CutPrefix(c, workloadCallPrefix); ok {
			calls = append(calls, rest)
		}
	}
	return calls
}

func assertCalls(t *testing.T, got, want []string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("kubectl calls:\n got %q\nwant %q", got, want)
	}
}

func assertKept(t *testing.T, e *scriptEnv, name, want string) {
	t.Helper()
	if got := e.kept(testOut, name); got != want {
		t.Errorf("%s = %q, want %q", name, got, want)
	}
}

// workloadInput is testPlan of use, edited, written to testOut.
func workloadInput(use string, edit func(*manifest.PlannedK8s)) ScriptInput {
	p := testPlan(use)
	if edit != nil {
		edit(&p)
	}
	return ScriptInput{Plan: p, Out: testOut}
}

// handler is the fake kubectl's handler: cases match the call's arguments
// ($yd_args); anything else exits 64.
func handler(cases ...string) string {
	return "case \"$yd_args\" in\n" + strings.Join(cases, "\n") +
		"\n*) echo \"fake kubectl: unexpected: $yd_args\" >&2; exit 64 ;;\nesac\n"
}

// failCase makes a call whose arguments contain pattern print stderr and exit with status.
func failCase(pattern, stderr string, status int) string {
	return fmt.Sprintf("*\"%s\"*) echo '%s' >&2; exit %d ;;", pattern, stderr, status)
}

// printCase makes a read whose arguments contain pattern print value.
func printCase(pattern, value string) string {
	return fmt.Sprintf("*%s*) printf '%%s' '%s' ;;", pattern, value)
}

func TestRestartScript(t *testing.T) {
	restart := func(edit func(*manifest.PlannedK8s)) ScriptInput {
		return workloadInput(spec.ActionK8sRestart, func(p *manifest.PlannedK8s) {
			p.Workload = "deployment/x"
			if edit != nil {
				edit(p)
			}
		})
	}
	happy := []string{
		`*"get deployment x -o name"*) echo deployment.apps/x ;;`,
		`*"rollout restart deployment/x"*) echo "SECRET-VALUE restarted" ;;`,
		`*"rollout status deployment/x"*) echo "successfully rolled out" ;;`,
		`*jsonpath*) printf '3\t2' ;;`,
	}

	t.Run("restarts, waits and reports", func(t *testing.T) {
		script, err := restartScript(restart(nil))
		if err != nil {
			t.Fatal(err)
		}
		e := newScriptEnv(t)
		e.handle(handler(happy...))
		if code, out := e.run(script, testOut); code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
		assertCalls(t, workloadCalls(e), []string{
			"get deployment x -o name",
			"rollout restart deployment/x",
			"rollout status deployment/x --timeout=300s",
			`get deployment x -o jsonpath={.spec.replicas}{"\t"}{.status.readyReplicas}`,
		})
		assertKept(t, e, ReportFile, "changes=1\n")
		assertKept(t, e, ObjectsFile, "Deployment\tx\tchange\t3\t-\t2\t-\t-\t-\t-\n")
	})

	t.Run("daemonset counts scheduled and ready pods", func(t *testing.T) {
		script, err := restartScript(workloadInput(spec.ActionK8sRestart, func(p *manifest.PlannedK8s) {
			p.Workload = "daemonset/x"
		}))
		if err != nil {
			t.Fatal(err)
		}
		e := newScriptEnv(t)
		e.handle(handler(
			`*"get daemonset x -o name"*) echo daemonset.apps/x ;;`,
			`*"rollout restart daemonset/x"*) echo restarted ;;`,
			`*"rollout status daemonset/x"*) echo rolled out ;;`,
			`*jsonpath*) printf '4\t3' ;;`,
		))
		if code, out := e.run(script, testOut); code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
		assertKept(t, e, ObjectsFile, "DaemonSet\tx\tchange\t4\t-\t3\t-\t-\t-\t-\n")
	})

	for name, tc := range map[string]struct {
		cases []string
		exit  int
	}{
		"not found":       {[]string{failCase("get deployment x -o name", `Error from server (NotFound): deployments.apps "x" not found`, 1)}, ExitNotFound},
		"restart refused": {[]string{failCase("rollout restart", "error: the server refused the restart", 1)}, ExitKubectl},
		"rollout timeout": {[]string{failCase("rollout status", "error: timed out waiting for the condition", 1)}, ExitTimeout},
	} {
		t.Run(name, func(t *testing.T) {
			script, err := restartScript(restart(nil))
			if err != nil {
				t.Fatal(err)
			}
			e := newScriptEnv(t)
			e.handle(handler(append(tc.cases, happy...)...))
			if code, out := e.run(script, testOut); code != tc.exit {
				t.Fatalf("exit %d, want %d: %s", code, tc.exit, out)
			}
		})
	}
}

func TestScaleInspectScript(t *testing.T) {
	deployment := func(replicas int) ScriptInput {
		return workloadInput(spec.ActionK8sScale, func(p *manifest.PlannedK8s) {
			p.Workload = "deployment/x"
			p.Replicas = intPtr(replicas)
		})
	}

	t.Run("same replicas change nothing", func(t *testing.T) {
		script, err := scaleInspectScript(deployment(3))
		if err != nil {
			t.Fatal(err)
		}
		e := newScriptEnv(t)
		e.handle(handler(printCase("jsonpath", "3")))
		if code, out := e.run(script, testOut); code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
		assertKept(t, e, ReportFile, "changes=0\nprevious_replicas=3\n")
		assertKept(t, e, ObjectsFile, "Deployment\tx\t-\t3\t3\t-\t-\t-\t-\t-\n")
	})

	t.Run("different replicas are a change", func(t *testing.T) {
		script, err := scaleInspectScript(deployment(4))
		if err != nil {
			t.Fatal(err)
		}
		e := newScriptEnv(t)
		e.handle(handler(printCase("jsonpath", "2")))
		if code, out := e.run(script, testOut); code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
		assertKept(t, e, ReportFile, "changes=1\nprevious_replicas=2\n")
		assertKept(t, e, ObjectsFile, "Deployment\tx\tchange\t4\t2\t-\t-\t-\t-\t-\n")
	})

	t.Run("no replicas field is not found", func(t *testing.T) {
		script, err := scaleInspectScript(deployment(4))
		if err != nil {
			t.Fatal(err)
		}
		e := newScriptEnv(t)
		e.handle(handler(printCase("jsonpath", "")))
		if code, out := e.run(script, testOut); code != ExitNotFound {
			t.Fatalf("exit %d, want %d: %s", code, ExitNotFound, out)
		}
	})

	t.Run("hpa without minReplicas means one", func(t *testing.T) {
		script, err := scaleInspectScript(workloadInput(spec.ActionK8sScale, func(p *manifest.PlannedK8s) {
			p.Workload = "hpa/x"
			p.Max = intPtr(8)
		}))
		if err != nil {
			t.Fatal(err)
		}
		e := newScriptEnv(t)
		e.handle(handler(printCase("minReplicas", ""), printCase("maxReplicas", "6")))
		if code, out := e.run(script, testOut); code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
		assertKept(t, e, ReportFile, "changes=1\nprevious_min=1\nprevious_max=6\n")
		assertKept(t, e, ObjectsFile, "HorizontalPodAutoscaler\tx\tchange\t-\t-\t-\t1\t8\t-\t-\n")
	})

	t.Run("hpa with min only reads both bounds", func(t *testing.T) {
		script, err := scaleInspectScript(workloadInput(spec.ActionK8sScale, func(p *manifest.PlannedK8s) {
			p.Workload = "hpa/x"
			p.Min = intPtr(4)
		}))
		if err != nil {
			t.Fatal(err)
		}
		e := newScriptEnv(t)
		e.handle(handler(printCase("minReplicas", "2"), printCase("maxReplicas", "6")))
		if code, out := e.run(script, testOut); code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
		assertKept(t, e, ReportFile, "changes=1\nprevious_min=2\nprevious_max=6\n")
		assertKept(t, e, ObjectsFile, "HorizontalPodAutoscaler\tx\tchange\t-\t-\t-\t4\t6\t-\t-\n")
	})
}

// scaleInput is a scale act: the plan edited, with the inspection's report.
func scaleInput(edit func(*manifest.PlannedK8s), report map[string]string) ScriptInput {
	in := workloadInput(spec.ActionK8sScale, edit)
	in.Inspected = &Inspection{Report: report}
	return in
}

func TestScaleScript(t *testing.T) {
	t.Run("scales and waits for the rollout", func(t *testing.T) {
		script, err := scaleScript(scaleInput(func(p *manifest.PlannedK8s) {
			p.Workload = "deployment/x"
			p.Replicas = intPtr(4)
		}, map[string]string{"previous_replicas": "2"}))
		if err != nil {
			t.Fatal(err)
		}
		e := newScriptEnv(t)
		e.handle(handler(
			printCase("jsonpath", "2"),
			`*"scale deployment/x"*) echo "SECRET-VALUE scaled" ;;`,
			`*"rollout status deployment/x"*) echo rolled out ;;`,
		))
		if code, out := e.run(script, testOut); code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
		assertCalls(t, workloadCalls(e), []string{
			"get deployment x -o jsonpath={.spec.replicas}",
			"scale deployment/x --replicas=4",
			"rollout status deployment/x --timeout=300s",
		})
		assertKept(t, e, ReportFile, "changes=1\nprevious_replicas=2\n")
		assertKept(t, e, ObjectsFile, "Deployment\tx\tchange\t4\t2\t-\t-\t-\t-\t-\n")
	})

	t.Run("rollout timeout", func(t *testing.T) {
		script, err := scaleScript(scaleInput(func(p *manifest.PlannedK8s) {
			p.Workload = "statefulset/x"
			p.Replicas = intPtr(4)
		}, map[string]string{"previous_replicas": "2"}))
		if err != nil {
			t.Fatal(err)
		}
		e := newScriptEnv(t)
		e.handle(handler(
			printCase("jsonpath", "2"),
			`*"scale statefulset/x"*) echo scaled ;;`,
			failCase("rollout status", "error: timed out waiting for the condition", 1),
		))
		if code, out := e.run(script, testOut); code != ExitTimeout {
			t.Fatalf("exit %d, want %d: %s", code, ExitTimeout, out)
		}
	})

	t.Run("stale replicas change nothing", func(t *testing.T) {
		script, err := scaleScript(scaleInput(func(p *manifest.PlannedK8s) {
			p.Workload = "deployment/x"
			p.Replicas = intPtr(4)
		}, map[string]string{"previous_replicas": "2"}))
		if err != nil {
			t.Fatal(err)
		}
		e := newScriptEnv(t)
		e.handle(handler(printCase("jsonpath", "5"), `*"scale"*) echo scaled ;;`, `*"patch"*) echo patched ;;`))
		if code, out := e.run(script, testOut); code != ExitStale {
			t.Fatalf("exit %d, want %d: %s", code, ExitStale, out)
		}
		assertCalls(t, workloadCalls(e), []string{"get deployment x -o jsonpath={.spec.replicas}"})
	})

	t.Run("hpa without minReplicas acts on one", func(t *testing.T) {
		script, err := scaleScript(scaleInput(func(p *manifest.PlannedK8s) {
			p.Workload = "hpa/x"
			p.Max = intPtr(8)
		}, map[string]string{"previous_min": "1", "previous_max": "6"}))
		if err != nil {
			t.Fatal(err)
		}
		e := newScriptEnv(t)
		e.handle(handler(printCase("minReplicas", ""), printCase("maxReplicas", "6"), `*"patch hpa"*) echo patched ;;`))
		if code, out := e.run(script, testOut); code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
		assertKept(t, e, ReportFile, "changes=1\nprevious_min=1\nprevious_max=6\n")
	})

	t.Run("hpa patches only the min", func(t *testing.T) {
		script, err := scaleScript(scaleInput(func(p *manifest.PlannedK8s) {
			p.Workload = "hpa/x"
			p.Min = intPtr(4)
		}, map[string]string{"previous_min": "2", "previous_max": "6"}))
		if err != nil {
			t.Fatal(err)
		}
		e := newScriptEnv(t)
		e.handle(handler(
			printCase("minReplicas", "2"),
			printCase("maxReplicas", "6"),
			`*"patch hpa"*) echo patched ;;`,
		))
		if code, out := e.run(script, testOut); code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
		assertCalls(t, workloadCalls(e), []string{
			"get hpa x -o jsonpath={.spec.minReplicas}",
			"get hpa x -o jsonpath={.spec.maxReplicas}",
			`patch hpa x --type=merge -p {"spec":{"minReplicas":4}}`,
		})
		assertKept(t, e, ReportFile, "changes=1\nprevious_min=2\nprevious_max=6\n")
		assertKept(t, e, ObjectsFile, "HorizontalPodAutoscaler\tx\tchange\t-\t-\t-\t4\t6\t-\t-\n")
	})
}

func TestWaitScript(t *testing.T) {
	wait := func(workloads []string, condition string, timeout time.Duration) ScriptInput {
		return workloadInput(spec.ActionK8sWait, func(p *manifest.PlannedK8s) {
			p.Workloads = workloads
			p.Condition = condition
			p.Timeout = timeout
		})
	}

	t.Run("rollout status for each workload in order", func(t *testing.T) {
		script, err := waitScript(wait([]string{"deployment/a", "statefulset/b"}, "", 5*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		e := newScriptEnv(t)
		e.handle(handler(
			`*"rollout status"*) echo "SECRET-VALUE ready" ;;`,
		))
		if code, out := e.run(script, testOut); code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
		calls := workloadCalls(e)
		if len(calls) != 2 || !strings.HasPrefix(calls[0], "rollout status deployment/a --timeout=") ||
			!strings.HasPrefix(calls[1], "rollout status statefulset/b --timeout=") {
			t.Errorf("kubectl calls = %q", calls)
		}
		assertKept(t, e, ReportFile, "changes=0\n")
		assertKept(t, e, ObjectsFile, "Deployment\ta\t-\t-\t-\t-\t-\t-\t-\tready\n"+
			"StatefulSet\tb\t-\t-\t-\t-\t-\t-\t-\tready\n")
	})

	t.Run("condition uses kubectl wait", func(t *testing.T) {
		script, err := waitScript(wait([]string{"job/a"}, "Complete", 5*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		e := newScriptEnv(t)
		e.handle(handler(`*"wait job/a"*) echo "job.batch/a condition met" ;;`))
		if code, out := e.run(script, testOut); code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
		calls := workloadCalls(e)
		if len(calls) != 1 || !strings.HasPrefix(calls[0], "wait job/a --for=condition=Complete --timeout=") {
			t.Errorf("kubectl calls = %q", calls)
		}
		assertKept(t, e, ObjectsFile, "Job\ta\t-\t-\t-\t-\t-\t-\t-\tready\n")
	})

	// The handlers sleep a real two seconds: the remaining-time tests need the clock to move.
	t.Run("remaining time shrinks across workloads", func(t *testing.T) {
		script, err := waitScript(wait([]string{"deployment/a", "statefulset/b"}, "", 10*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		e := newScriptEnv(t)
		e.handle(handler(
			`*"rollout status deployment/a"*) sleep 2; echo ready ;;`,
			`*"rollout status statefulset/b"*) echo ready ;;`,
		))
		if code, out := e.run(script, testOut); code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
		calls := workloadCalls(e)
		if len(calls) != 2 {
			t.Fatalf("kubectl calls = %q", calls)
		}
		// The first wait takes two seconds, so the second gets 7 or 8 of the 10.
		if !regexp.MustCompile(`^rollout status statefulset/b --timeout=(7|8)s$`).MatchString(calls[1]) {
			t.Errorf("second call = %q, want a timeout of 7s or 8s", calls[1])
		}
	})

	t.Run("exhausted timeout stops before the next workload", func(t *testing.T) {
		script, err := waitScript(wait([]string{"deployment/a", "statefulset/b"}, "", 2*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		e := newScriptEnv(t)
		e.handle(handler(
			`*"rollout status deployment/a"*) sleep 2; echo ready ;;`,
			`*"rollout status statefulset/b"*) echo ready ;;`,
		))
		if code, out := e.run(script, testOut); code != ExitTimeout {
			t.Fatalf("exit %d, want %d: %s", code, ExitTimeout, out)
		}
		for _, c := range workloadCalls(e) {
			if strings.Contains(c, "statefulset/b") {
				t.Errorf("waited for statefulset/b after the timeout ran out: %q", c)
			}
		}
	})

	for name, tc := range map[string]struct {
		cases []string
		exit  int
	}{
		"not found": {
			[]string{failCase("wait deployment/a", `Error from server (NotFound): deployments.apps "a" not found`, 1)},
			ExitNotFound,
		},
		"not ready in time": {
			[]string{failCase("wait deployment/a", "error: timed out waiting for the condition", 1)},
			ExitTimeout,
		},
	} {
		t.Run(name, func(t *testing.T) {
			script, err := waitScript(wait([]string{"deployment/a"}, "Available", 5*time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			e := newScriptEnv(t)
			e.handle(handler(append(tc.cases, `*"wait deployment/a"*) echo ready ;;`)...))
			if code, out := e.run(script, testOut); code != tc.exit {
				t.Fatalf("exit %d, want %d: %s", code, tc.exit, out)
			}
		})
	}
}

func TestWorkloadPlanErrors(t *testing.T) {
	restart := func(workload string) ScriptInput {
		return workloadInput(spec.ActionK8sRestart, func(p *manifest.PlannedK8s) { p.Workload = workload })
	}
	scale := func(workload string, replicas, min, max *int) ScriptInput {
		return workloadInput(spec.ActionK8sScale, func(p *manifest.PlannedK8s) {
			p.Workload, p.Replicas, p.Min, p.Max = workload, replicas, min, max
		})
	}
	wait := func(workloads []string, condition string) ScriptInput {
		return workloadInput(spec.ActionK8sWait, func(p *manifest.PlannedK8s) {
			p.Workloads, p.Condition = workloads, condition
		})
	}

	for name, tc := range map[string]struct {
		run func(ScriptInput) (string, error)
		in  ScriptInput
	}{
		"restart refuses an hpa":         {restartScript, restart("hpa/x")},
		"restart refuses an upper kind":  {restartScript, restart("Deployment/x")},
		"restart refuses a bad name":     {restartScript, restart("deployment/Bad_Name")},
		"restart refuses a missing kind": {restartScript, restart("x")},
		"restart refuses a sub-second timeout": {restartScript, func() ScriptInput {
			in := restart("deployment/x")
			in.Plan.Timeout = 500 * time.Millisecond
			return in
		}()},
		"restart refuses the default namespace": {restartScript, func() ScriptInput {
			in := restart("deployment/x")
			in.Plan.Namespace = "default"
			return in
		}()},
		"scale refuses a daemonset":             {scaleInspectScript, scale("daemonset/x", intPtr(2), nil, nil)},
		"scale needs replicas for a deployment": {scaleInspectScript, scale("deployment/x", nil, nil, nil)},
		"scale needs min or max for an hpa":     {scaleInspectScript, scale("hpa/x", nil, nil, nil)},
		"scale act refuses a daemonset":         {scaleScript, scale("daemonset/x", intPtr(2), nil, nil)},
		"wait refuses a job without condition":  {waitScript, wait([]string{"job/a"}, "")},
		"wait refuses a bad condition":          {waitScript, wait([]string{"deployment/a"}, "available")},
		"wait refuses no workloads":             {waitScript, wait(nil, "")},
		"wait refuses a cronjob":                {waitScript, wait([]string{"cronjob/a"}, "")},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := tc.run(tc.in); err == nil {
				t.Fatal("no error")
			}
		})
	}

	t.Run("wait accepts a job with a condition", func(t *testing.T) {
		if _, err := waitScript(wait([]string{"job/a", "pod/b"}, "Complete")); err != nil {
			t.Fatal(err)
		}
	})
}

// A lower-case "error:" line (kustomize, YAML, kubectl's own) quotes the
// value it refuses in any quote style; none of it may reach the log.
func TestErrorLinesRedactEveryQuoteStyle(t *testing.T) {
	script, err := restartScript(workloadInput(spec.ActionK8sRestart, func(p *manifest.PlannedK8s) { p.Workload = "deployment/x" }))
	if err != nil {
		t.Fatal(err)
	}
	e := newScriptEnv(t)
	e.handle(handler(
		`*"get deployment x -o name"*) echo deployment.apps/x ;;`,
		"*\"rollout restart\"*) printf '%s\\n' \"error: bad \\\"SECRET-VALUE\\\" then 'hunter2' then \\`CONFIGMAP-VALUE\\` end\" >&2; exit 1 ;;",
	))
	code, out := e.run(script, testOut)
	if code != ExitKubectl {
		t.Fatalf("exit %d, want %d: %s", code, ExitKubectl, out)
	}
	if want := "error: bad \"***\" then '***' then `***` end"; !strings.Contains(out, want) {
		t.Errorf("output = %q, want it to contain %q", out, want)
	}
}

// kubectl rollout status always errors for a StatefulSet with updateStrategy
// OnDelete: scale waits on readyReplicas instead, restart is refused.
func TestOnDeleteStatefulSet(t *testing.T) {
	t.Run("scale waits on readyReplicas", func(t *testing.T) {
		script, err := scaleScript(scaleInput(func(p *manifest.PlannedK8s) {
			p.Workload = "statefulset/x"
			p.Replicas = intPtr(4)
		}, map[string]string{"previous_replicas": "2"}))
		if err != nil {
			t.Fatal(err)
		}
		e := newScriptEnv(t)
		e.handle(handler(
			failCase("rollout status", "error: rollout status is only available for RollingUpdate strategy type", 1),
			printCase("updateStrategy", "OnDelete"),
			printCase("readyReplicas", "4|4"),
			printCase("jsonpath", "2"),
			`*"scale statefulset/x"*) echo scaled ;;`,
		))
		if code, out := e.run(script, testOut); code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
		assertKept(t, e, ObjectsFile, "StatefulSet\tx\tchange\t4\t2\t-\t-\t-\t-\t-\n")
	})
	t.Run("scale times out when the pods never get ready", func(t *testing.T) {
		script, err := scaleScript(scaleInput(func(p *manifest.PlannedK8s) {
			p.Workload = "statefulset/x"
			p.Replicas = intPtr(4)
			p.Timeout = time.Second
		}, map[string]string{"previous_replicas": "2"}))
		if err != nil {
			t.Fatal(err)
		}
		e := newScriptEnv(t)
		e.handle(handler(
			printCase("updateStrategy", "OnDelete"),
			printCase("readyReplicas", "4|"),
			printCase("jsonpath", "2"),
			`*"scale statefulset/x"*) echo scaled ;;`,
		))
		if code, out := e.run(script, testOut); code != ExitTimeout {
			t.Fatalf("exit %d, want %d: %s", code, ExitTimeout, out)
		}
	})
	t.Run("restart is refused", func(t *testing.T) {
		script, err := restartScript(workloadInput(spec.ActionK8sRestart, func(p *manifest.PlannedK8s) { p.Workload = "statefulset/x" }))
		if err != nil {
			t.Fatal(err)
		}
		e := newScriptEnv(t)
		e.handle(handler(
			`*"get statefulset x -o name"*) echo statefulset.apps/x ;;`,
			printCase("updateStrategy", "OnDelete"),
		))
		code, out := e.run(script, testOut)
		if code != ExitRefused || !strings.Contains(out, "updateStrategy OnDelete") {
			t.Fatalf("exit %d, want %d: %s", code, ExitRefused, out)
		}
		for _, c := range workloadCalls(e) {
			if strings.Contains(c, "rollout restart") {
				t.Errorf("the restart was made: %s", c)
			}
		}
	})
}
