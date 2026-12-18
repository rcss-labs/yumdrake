package k8s

import (
	"slices"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// The scripts and the leg are written apart. These tests run the real inspect
// and act scripts against a fake kubectl and read what they keep with the
// real parsers, so a key or a column one side writes and the other does not
// read shows up here.

const (
	contractInspectOut = ".yumdrake/k8s/step/t1/inspect"
	contractActOut     = ".yumdrake/k8s/step/t1/act"
)

// contractCase is one step on a happy path: its env, its input and the
// fixed outputs its act report may leave out.
type contractCase struct {
	use, do string
	setup   func(t *testing.T) (*scriptEnv, ScriptInput)
	// optional are fixed outputs the act report does not carry for this do.
	optional []string
}

// keptFolder reads what the task kept with the real parsers.
func keptFolder(t *testing.T, e *scriptEnv, out string) *Inspection {
	t.Helper()
	report, err := ParseReport([]byte(e.kept(out, ReportFile)))
	if err != nil {
		t.Fatalf("ParseReport(%s): %v\n%s", out, err, e.kept(out, ReportFile))
	}
	objects, truncated, err := ParseObjects([]byte(e.kept(out, ObjectsFile)))
	if err != nil {
		t.Fatalf("ParseObjects(%s): %v\n%s", out, err, e.kept(out, ObjectsFile))
	}
	return &Inspection{Report: report, Objects: objects, Truncated: truncated}
}

func contractShutdown(use string) func(t *testing.T) (*scriptEnv, ScriptInput) {
	return func(t *testing.T) (*scriptEnv, ScriptInput) {
		e := newShutdownEnv(t, baseCluster)
		in := e.plan(use, "")
		if use == spec.ActionK8sResume {
			// A resume needs a namespace that was shut down.
			down := e.plan(spec.ActionK8sShutdown, "")
			e.mustAct(down, e.mustInspect(down))
		}
		return e.scriptEnv, in
	}
}

func contractCronJob(do, suspended string) func(t *testing.T) (*scriptEnv, ScriptInput) {
	return func(t *testing.T) (*scriptEnv, ScriptInput) {
		e := jobEnvFor(t)
		e.file("cronjob", suspended+"\n")
		if do == spec.K8sCronJobTrigger {
			e.file("conds", "")
		}
		return e, cronInput(do)
	}
}

func TestScriptsKeepWhatTheLegReads(t *testing.T) {
	cases := map[string]contractCase{
		"k8s-job": {use: spec.ActionK8sJob, setup: func(t *testing.T) (*scriptEnv, ScriptInput) {
			return jobEnvFor(t), jobInput(spec.ActionK8sJob)
		}},
		"k8s-cronjob trigger": {use: spec.ActionK8sCronJob, do: spec.K8sCronJobTrigger, setup: contractCronJob(spec.K8sCronJobTrigger, "false")},
		"k8s-cronjob suspend": {use: spec.ActionK8sCronJob, do: spec.K8sCronJobSuspend, setup: contractCronJob(spec.K8sCronJobSuspend, "false"),
			optional: []string{"job", "status"}},
		"k8s-cronjob resume": {use: spec.ActionK8sCronJob, do: spec.K8sCronJobResume, setup: contractCronJob(spec.K8sCronJobResume, "true"),
			optional: []string{"job", "status"}},
		"k8s-restart": {use: spec.ActionK8sRestart, setup: func(t *testing.T) (*scriptEnv, ScriptInput) {
			e := newScriptEnv(t)
			e.handle(handler(
				`*"get deployment x -o name"*) echo deployment.apps/x ;;`,
				`*"rollout restart deployment/x"*) echo restarted ;;`,
				`*"rollout status deployment/x"*) echo rolled out ;;`,
				`*jsonpath*) printf '3\t2' ;;`))
			return e, workloadInput(spec.ActionK8sRestart, func(p *manifest.PlannedK8s) { p.Workload = "deployment/x" })
		}},
		"k8s-wait": {use: spec.ActionK8sWait, setup: func(t *testing.T) (*scriptEnv, ScriptInput) {
			e := newScriptEnv(t)
			e.handle(handler(`*"rollout status deployment/a"*) echo ready ;;`))
			return e, workloadInput(spec.ActionK8sWait, func(p *manifest.PlannedK8s) { p.Workloads = []string{"deployment/a"} })
		}},
		"k8s-scale deployment": {use: spec.ActionK8sScale, optional: []string{"previous_min", "previous_max"}, setup: func(t *testing.T) (*scriptEnv, ScriptInput) {
			e := newScriptEnv(t)
			e.handle(handler(printCase("jsonpath", "2"), `*"scale deployment/x"*) echo scaled ;;`, `*"rollout status"*) echo ok ;;`))
			return e, workloadInput(spec.ActionK8sScale, func(p *manifest.PlannedK8s) {
				p.Workload, p.Replicas = "deployment/x", intPtr(4)
			})
		}},
		"k8s-scale hpa": {use: spec.ActionK8sScale, optional: []string{"previous_replicas"}, setup: func(t *testing.T) (*scriptEnv, ScriptInput) {
			e := newScriptEnv(t)
			e.handle(handler(printCase("minReplicas", "2"), printCase("maxReplicas", "6"), `*"patch hpa"*) echo patched ;;`))
			return e, workloadInput(spec.ActionK8sScale, func(p *manifest.PlannedK8s) {
				p.Workload, p.Min = "hpa/x", intPtr(4)
			})
		}},
		"k8s-shutdown": {use: spec.ActionK8sShutdown, setup: contractShutdown(spec.ActionK8sShutdown)},
		"k8s-resume":   {use: spec.ActionK8sResume, setup: contractShutdown(spec.ActionK8sResume)},
		"k8s-apply": {use: spec.ActionK8sApply, setup: func(t *testing.T) (*scriptEnv, ScriptInput) {
			e := applyEnv(t)
			e.workspace("src/deploy/a.yml", deployYML)
			return e, applyInput(nil)
		}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e, in := tc.setup(t)
			if in.Plan.Use != tc.use {
				t.Fatalf("plan use = %q, want %q", in.Plan.Use, tc.use)
			}
			if HasInspect(tc.use) {
				in.Out = contractInspectOut
				script, err := InspectScript(in)
				if err != nil {
					t.Fatal(err)
				}
				if code, out := e.run(script, in.Out); code != 0 {
					t.Fatalf("inspect exit %d: %s", code, out)
				}
				inspected := keptFolder(t, e, in.Out)
				if _, ok := inspected.Report[KeyChanges]; !ok {
					t.Errorf("inspect report has no %q: %v", KeyChanges, inspected.Report)
				}
				if tc.use == spec.ActionK8sApply {
					for _, key := range []string{KeyRender, KeyRenderDiff, "add", "change", "remove"} {
						if _, ok := inspected.Report[key]; !ok {
							t.Errorf("apply inspect report has no %q: %v", key, inspected.Report)
						}
					}
				}
				in.Inspected = inspected
			}
			in.Out = contractActOut
			script, err := ActScript(in)
			if err != nil {
				t.Fatal(err)
			}
			if code, out := e.run(script, in.Out); code != 0 {
				t.Fatalf("act exit %d: %s", code, out)
			}
			act := keptFolder(t, e, in.Out)
			for _, key := range spec.FixedOutputs(tc.use, tc.do) {
				if _, ok := act.Report[key]; !ok && !slices.Contains(tc.optional, key) {
					t.Errorf("act report has no fixed output %q: %v", key, act.Report)
				}
			}
			for _, key := range tc.optional {
				if _, ok := act.Report[key]; ok {
					t.Errorf("act report now has %q: drop it from optional", key)
				}
			}
		})
	}
}
