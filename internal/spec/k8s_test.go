package spec

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// k8sStepLine is a k8s step that needs the checkout. Each field is written as a
// flow-mapping entry and replaces the valid default with the same key; a field
// written as "!key" removes the default instead.
func k8sStepLine(use string, fields ...string) string {
	defaults := [][2]string{
		{"run_in", "run_in: ai-use1"}, {"cluster", "cluster: prod-eks"}, {"namespace", "namespace: web"},
	}
	switch use {
	case ActionK8sJob:
		defaults = append(defaults, [2]string{"manifest", "manifest: jobs/migrate.yaml"}, [2]string{"from", "from: infra"})
	case ActionK8sRestart:
		defaults = append(defaults, [2]string{"workload", "workload: deployment/api"})
	case ActionK8sScale:
		defaults = append(defaults, [2]string{"workload", "workload: deployment/api"}, [2]string{"replicas", "replicas: 3"})
	case ActionK8sWait:
		defaults = append(defaults, [2]string{"workloads", "workloads: [deployment/api]"})
	case ActionK8sApply:
		defaults = append(defaults, [2]string{"from", "from: infra"})
	case ActionK8sCronJob:
		defaults = append(defaults, [2]string{"cronjob", "cronjob: nightly"}, [2]string{"do", "do: suspend"})
	}
	key := func(field string) string { return strings.TrimPrefix(strings.SplitN(field, ":", 2)[0], "!") }
	line := "  - {name: k8, use: " + use + ", group: site, needs: [co]"
	for _, d := range defaults {
		overridden := false
		for _, f := range fields {
			if key(f) == d[0] {
				overridden = true
			}
		}
		if !overridden {
			line += ", " + d[1]
		}
	}
	for _, f := range fields {
		if !strings.HasPrefix(f, "!") {
			line += ", " + f
		}
	}
	return line + "}\n"
}

func parseK8sJob(use string, fields ...string) (Job, Problems) {
	return ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, helmCheckout+k8sStepLine(use, fields...))))
}

func k8sStepOf(t *testing.T, use string, fields ...string) Step {
	t.Helper()
	job, problems := parseK8sJob(use, fields...)
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	for _, step := range job.Steps {
		if step.Name == "k8" {
			return step
		}
	}
	t.Fatal("no step k8")
	return Step{}
}

func TestK8sStepsAreValid(t *testing.T) {
	cases := []struct {
		name, use string
		fields    []string
	}{
		{"job from a manifest", ActionK8sJob, nil},
		{"job from a cronjob", ActionK8sJob, []string{"!manifest", "!from", "from_cronjob: nightly", `timeout: 30m`}},
		{"job with placeholders", ActionK8sJob, []string{"!manifest", "!from", `from_cronjob: "etl-{env}"`, `namespace: "{env}"`}},
		{"restart a statefulset", ActionK8sRestart, []string{"workload: statefulset/db", "approve: {groups: [platform]}"}},
		{"restart a daemonset by placeholder", ActionK8sRestart, []string{`workload: "daemonset/{service}"`}},
		{"scale to zero", ActionK8sScale, []string{"replicas: 0"}},
		{"scale a statefulset", ActionK8sScale, []string{"workload: statefulset/db", "replicas: 1000"}},
		{"scale an hpa with min and max", ActionK8sScale, []string{"workload: hpa/api", "!replicas", "min: 2", "max: 10"}},
		{"scale an hpa with min only", ActionK8sScale, []string{"workload: hpa/api", "!replicas", "min: 1"}},
		{"scale an hpa with max only", ActionK8sScale, []string{"workload: hpa/api", "!replicas", "max: 1000"}},
		{"wait for rollouts", ActionK8sWait, []string{"workloads: [deployment/api, statefulset/db, daemonset/agent]"}},
		{"wait for a job to complete", ActionK8sWait, []string{"workloads: [job/migrate, pod/p-1]", "condition: Complete", "timeout: 10m"}},
		{"shutdown the namespace", ActionK8sShutdown, nil},
		{"shutdown by selector", ActionK8sShutdown, []string{`selector: "app=api,tier!=db,example.org/team==a,empty="`}},
		{"resume by selector", ActionK8sResume, []string{`selector: "app.kubernetes.io/part-of=shop"`, "approve: {users: [a@example.org]}"}},
		{"apply the checkout", ActionK8sApply, nil},
		{"apply a file expecting no changes", ActionK8sApply, []string{"manifests: deploy/app.yaml", "expect: no-changes", "kustomize: true", "allow_prune: true"}},
		{"apply the root", ActionK8sApply, []string{`manifests: "."`}},
		{"cronjob suspend", ActionK8sCronJob, nil},
		{"cronjob resume", ActionK8sCronJob, []string{"do: resume"}},
		{"cronjob trigger and wait", ActionK8sCronJob, []string{"do: trigger", "wait: true", "timeout: 6h"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			step := k8sStepOf(t, tc.use, tc.fields...)
			if step.K8s == nil || step.K8s.Cluster != "prod-eks" || step.RunIn != "ai-use1" {
				t.Errorf("step = %+v, k8s = %+v", step, step.K8s)
			}
		})
	}
}

func TestK8sStepFields(t *testing.T) {
	job := k8sStepOf(t, ActionK8sJob, "timeout: 20m")
	if k := job.K8s; k.Namespace != "web" || k.Manifest != "jobs/migrate.yaml" || job.From != "infra" || job.Timeout != 20*time.Minute {
		t.Errorf("job = %+v %+v", job, k)
	}
	if k := k8sStepOf(t, ActionK8sJob, "!manifest", "!from", "from_cronjob: etl").K8s; k.FromCronJob != "etl" || k.Manifest != "" {
		t.Errorf("job from cronjob = %+v", k)
	}
	if k := k8sStepOf(t, ActionK8sScale).K8s; k.Workload != "deployment/api" || k.Replicas == nil || *k.Replicas != 3 || k.Min != nil || k.Max != nil {
		t.Errorf("scale = %+v", k)
	}
	if k := k8sStepOf(t, ActionK8sScale, "replicas: 0").K8s; k.Replicas == nil || *k.Replicas != 0 {
		t.Errorf("scale to zero = %+v", k)
	}
	if k := k8sStepOf(t, ActionK8sScale, "workload: hpa/api", "!replicas", "min: 2", "max: 9").K8s; k.Replicas != nil || *k.Min != 2 || *k.Max != 9 {
		t.Errorf("hpa = %+v", k)
	}
	wait := k8sStepOf(t, ActionK8sWait, "workloads: [job/a, pod/b]", "condition: Complete").K8s
	if !slices.Equal(wait.Workloads, []string{"job/a", "pod/b"}) || wait.Condition != "Complete" {
		t.Errorf("wait = %+v", wait)
	}
	if k := k8sStepOf(t, ActionK8sShutdown, `selector: "app=api"`).K8s; k.Selector != "app=api" {
		t.Errorf("shutdown = %+v", k)
	}
	apply := k8sStepOf(t, ActionK8sApply, "manifests: deploy", "expect: no-changes", "kustomize: true", "allow_prune: true")
	if k := apply.K8s; k.Manifests != "deploy" || !k.Kustomize || !k.AllowPrune || apply.Expect != ExpectNoChanges || apply.From != "infra" {
		t.Errorf("apply = %+v %+v", apply, k)
	}
	if k := k8sStepOf(t, ActionK8sApply).K8s; k.Manifests != "" || k.Kustomize || k.AllowPrune {
		t.Errorf("apply defaults = %+v", k)
	}
	cron := k8sStepOf(t, ActionK8sCronJob, "do: trigger", "wait: true").K8s
	if cron.CronJob != "nightly" || cron.Do != K8sCronJobTrigger || !cron.Wait {
		t.Errorf("cronjob = %+v", cron)
	}
	if got := k8sStepOf(t, ActionK8sRestart, "approve: {groups: [SRE]}").Approvers; got == nil || !slices.Equal(got.Groups, []string{"SRE"}) {
		t.Errorf("approvers = %+v", got)
	}
}

func TestK8sStepRefusals(t *testing.T) {
	cases := []struct {
		name, use string
		fields    []string
		want      string
	}{
		{"missing namespace", ActionK8sRestart, []string{"!namespace"}, `missing required field "namespace"`},
		{"missing cluster", ActionK8sRestart, []string{"!cluster"}, `missing required field "cluster"`},
		{"missing run_in", ActionK8sRestart, []string{"!run_in"}, `missing required field "run_in"`},
		{"cluster with a placeholder", ActionK8sRestart, []string{`cluster: "{env}"`}, "cluster"},
		{"namespace default", ActionK8sShutdown, []string{"namespace: default"}, "namespace default is refused"},
		{"namespace not a label", ActionK8sShutdown, []string{"namespace: Web_1"}, "namespace"},
		{"restart without workload", ActionK8sRestart, []string{"!workload"}, `missing required field "workload"`},
		{"restart an hpa", ActionK8sRestart, []string{"workload: hpa/api"}, "kind"},
		{"restart a job", ActionK8sRestart, []string{"workload: job/api"}, "kind"},
		{"restart in capitals", ActionK8sRestart, []string{"workload: Deployment/api"}, "kind"},
		{"restart without a kind", ActionK8sRestart, []string{"workload: api"}, "kind/name"},
		{"restart with a bad name", ActionK8sRestart, []string{"workload: deployment/Api_1"}, "name"},
		{"scale a daemonset", ActionK8sScale, []string{"workload: daemonset/a"}, "kind"},
		{"scale without replicas", ActionK8sScale, []string{"!replicas"}, "replicas"},
		{"scale with too many replicas", ActionK8sScale, []string{"replicas: 1001"}, "replicas"},
		{"scale with negative replicas", ActionK8sScale, []string{"replicas: -1"}, "replicas"},
		{"scale a deployment with min", ActionK8sScale, []string{"min: 1"}, "min"},
		{"scale a deployment with max", ActionK8sScale, []string{"max: 1"}, "max"},
		{"hpa with replicas", ActionK8sScale, []string{"workload: hpa/api", "replicas: 2", "min: 1"}, "replicas"},
		{"hpa without min or max", ActionK8sScale, []string{"workload: hpa/api", "!replicas"}, "min or max"},
		{"hpa min above max", ActionK8sScale, []string{"workload: hpa/api", "!replicas", "min: 5", "max: 4"}, "min"},
		{"hpa min zero", ActionK8sScale, []string{"workload: hpa/api", "!replicas", "min: 0"}, "min"},
		{"hpa max too big", ActionK8sScale, []string{"workload: hpa/api", "!replicas", "max: 1001"}, "max"},
		{"wait with approve", ActionK8sWait, []string{"approve: {groups: [a]}"}, "approve is only allowed"},
		{"wait without workloads", ActionK8sWait, []string{"!workloads"}, `missing required field "workloads"`},
		{"wait with an empty list", ActionK8sWait, []string{"workloads: []"}, "workloads"},
		{"wait with a job and no condition", ActionK8sWait, []string{"workloads: [job/a]"}, "condition"},
		{"wait with a pod and no condition", ActionK8sWait, []string{"workloads: [pod/a]"}, "condition"},
		{"wait for an hpa", ActionK8sWait, []string{"workloads: [hpa/a]", "condition: Available"}, "kind"},
		{"wait with a lower-case condition", ActionK8sWait, []string{"condition: available"}, "condition"},
		{"wait with a condition with a dash", ActionK8sWait, []string{"condition: Pod-Ready"}, "condition"},
		{"wait with 21 workloads", ActionK8sWait, []string{"workloads: [" + strings.TrimSuffix(strings.Repeat("deployment/a, ", 21), ", ") + "]"}, "workloads"},
		{"job with both", ActionK8sJob, []string{"from_cronjob: nightly"}, "exactly one"},
		{"job with neither", ActionK8sJob, []string{"!manifest", "!from"}, "exactly one"},
		{"job manifest without from", ActionK8sJob, []string{"!from"}, "from is required"},
		{"job manifest not yaml", ActionK8sJob, []string{"manifest: jobs/migrate.json"}, ".yaml"},
		{"job manifest with a placeholder", ActionK8sJob, []string{`manifest: "jobs/{env}.yaml"`}, "manifest"},
		{"job manifest escaping", ActionK8sJob, []string{"manifest: ../a.yaml"}, "manifest"},
		{"job from cronjob with from", ActionK8sJob, []string{"!manifest", "from_cronjob: nightly"}, "from is only allowed"},
		{"job from cronjob with a bad name", ActionK8sJob, []string{"!manifest", "!from", "from_cronjob: Night_ly"}, "from_cronjob"},
		{"apply without from", ActionK8sApply, []string{"!from"}, "from is required"},
		{"apply with a placeholder path", ActionK8sApply, []string{`manifests: "{env}"`}, "manifests"},
		{"apply with a reserved path", ActionK8sApply, []string{"manifests: .yumdrake/x"}, "reserved"},
		{"apply expecting something else", ActionK8sApply, []string{"expect: changes"}, "expect"},
		{"apply with allow_failure", ActionK8sApply, []string{"allow_failure: true"}, "allow_failure is not allowed"},
		{"selector with set-based in", ActionK8sShutdown, []string{`selector: "env in (a,b)"`}, "selector"},
		{"selector with set-based notin", ActionK8sShutdown, []string{`selector: "env notin (a)"`}, "selector"},
		{"selector with exists", ActionK8sShutdown, []string{`selector: "app"`}, "selector"},
		{"selector with not exists", ActionK8sResume, []string{`selector: "!app"`}, "selector"},
		{"selector with a space", ActionK8sResume, []string{`selector: "app = api"`}, "selector"},
		{"selector with an empty entry", ActionK8sResume, []string{`selector: "a=b,,c=d"`}, "selector"},
		{"selector with a bad value", ActionK8sResume, []string{`selector: "a=b c"`}, "selector"},
		{"selector with a bad prefix", ActionK8sResume, []string{`selector: "Ex_ample.org/a=b"`}, "selector"},
		{"selector with a placeholder", ActionK8sResume, []string{`selector: "app={service}"`}, "selector"},
		{"selector with 11 entries", ActionK8sShutdown, []string{`selector: "` + strings.TrimSuffix(strings.Repeat("a=b,", 11), ",") + `"`}, "selector"},
		{"cronjob without do", ActionK8sCronJob, []string{"!do"}, `missing required field "do"`},
		{"cronjob with a bad do", ActionK8sCronJob, []string{"do: delete"}, "do"},
		{"cronjob without a name", ActionK8sCronJob, []string{"!cronjob"}, `missing required field "cronjob"`},
		{"cronjob wait on suspend", ActionK8sCronJob, []string{"wait: true"}, "wait"},
		{"cronjob wait as text", ActionK8sCronJob, []string{"do: trigger", `wait: "10m"`}, "wait"},
		{"timeout over 6h", ActionK8sRestart, []string{"timeout: 7h"}, "more than 6h"},
		{"replicas on restart", ActionK8sRestart, []string{"replicas: 2"}, "replicas is only allowed"},
		{"selector on restart", ActionK8sRestart, []string{`selector: "a=b"`}, "selector is only allowed"},
		{"manifests on job", ActionK8sJob, []string{"manifests: x"}, "manifests is only allowed"},
		{"workload on shutdown", ActionK8sShutdown, []string{"workload: deployment/a"}, "workload is only allowed"},
		{"do on restart", ActionK8sRestart, []string{"do: suspend"}, "do is only allowed"},
		{"min on shutdown", ActionK8sShutdown, []string{"min: 1"}, "min is only allowed"},
		{"expect on a job", ActionK8sJob, []string{"expect: no-changes"}, "expect is only allowed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := parseK8sJob(tc.use, tc.fields...)
			if len(problems) == 0 {
				t.Fatalf("no problem, want %q", tc.want)
			}
			if !strings.Contains(problems.Error(), tc.want) {
				t.Errorf("problems = %v, want %q", problems, tc.want)
			}
		})
	}
}

func TestK8sRetryOnlyOnWait(t *testing.T) {
	if _, problems := parseK8sJob(ActionK8sWait, "retry: {attempts: 3}"); len(problems) > 0 {
		t.Errorf("k8s-wait with retry: %v", problems)
	}
	if _, problems := parseK8sJob(ActionK8sRestart, "retry: {attempts: 3}"); len(problems) == 0 {
		t.Error("k8s-restart with retry was accepted")
	}
}

func TestK8sPlaceholdersRefusedOnceFilledIn(t *testing.T) {
	cases := []struct {
		name, use string
		fields    []string
		values    map[string]string
		want      string
	}{
		{"namespace becomes default", ActionK8sShutdown, []string{`namespace: "{env}"`}, map[string]string{"env": "default"}, "namespace default is refused"},
		{"namespace becomes invalid", ActionK8sShutdown, []string{`namespace: "{env}"`}, map[string]string{"env": "Prod_1"}, "namespace"},
		{"from_cronjob invalid", ActionK8sJob, []string{"!manifest", "!from", `from_cronjob: "{env}"`}, map[string]string{"env": "A b"}, "from_cronjob"},
		{"workload name invalid", ActionK8sRestart, []string{`workload: "deployment/{env}"`}, map[string]string{"env": "A b"}, "workload"},
		{"workloads name invalid", ActionK8sWait, []string{`workloads: [deployment/ok, "deployment/{env}"]`}, map[string]string{"env": "-x"}, "workloads"},
		{"cronjob invalid", ActionK8sCronJob, []string{`cronjob: "{env}"`}, map[string]string{"env": "x_y"}, "cronjob"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			step := k8sStepOf(t, tc.use, tc.fields...)
			filled, err := step.Expand(tc.values)
			var problems []string
			if err != nil {
				problems = append(problems, err.Error())
			} else {
				problems = filled.CheckExpanded()
			}
			if len(problems) == 0 || !strings.Contains(strings.Join(problems, "; "), tc.want) {
				t.Errorf("problems = %v, want %q", problems, tc.want)
			}
		})
	}
	step := k8sStepOf(t, ActionK8sWait, `workloads: [deployment/ok, "deployment/{env}"]`, `namespace: "{env}"`)
	filled, err := step.Expand(map[string]string{"env": "prod"})
	if err != nil || len(filled.CheckExpanded()) > 0 {
		t.Fatalf("problems = %v %v", err, filled.CheckExpanded())
	}
	if filled.K8s.Namespace != "prod" || !slices.Equal(filled.K8s.Workloads, []string{"deployment/ok", "deployment/prod"}) {
		t.Errorf("filled = %+v", filled.K8s)
	}
	if step.K8s.Namespace != "{env}" || step.K8s.Workloads[1] != "deployment/{env}" {
		t.Errorf("Expand changed the original: %+v", step.K8s)
	}
}

func TestK8sLockPerStep(t *testing.T) {
	cases := []struct {
		use    string
		fields []string
		want   string
	}{
		{ActionK8sJob, nil, "k8s:111:prod-eks:web/manifest/jobs/migrate.yaml"},
		{ActionK8sJob, []string{"!manifest", "!from", "from_cronjob: etl"}, "k8s:111:prod-eks:web/cronjob/etl"},
		{ActionK8sRestart, nil, "k8s:111:prod-eks:web/deployment/api"},
		{ActionK8sScale, []string{"workload: hpa/api", "!replicas", "min: 1"}, "k8s:111:prod-eks:web/hpa/api"},
		{ActionK8sShutdown, nil, "k8s:111:prod-eks:web/*"},
		{ActionK8sResume, nil, "k8s:111:prod-eks:web/*"},
		{ActionK8sWait, nil, ""},
		{ActionK8sApply, nil, "k8s:111:prod-eks:web/apply/."},
		{ActionK8sApply, []string{"manifests: deploy"}, "k8s:111:prod-eks:web/apply/deploy"},
		{ActionK8sCronJob, nil, "k8s:111:prod-eks:web/cronjob/nightly"},
	}
	for _, tc := range cases {
		t.Run(tc.use+" "+tc.want, func(t *testing.T) {
			if got := k8sStepOf(t, tc.use, tc.fields...).K8sLock("111"); got != tc.want {
				t.Errorf("lock = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestK8sRegistries(t *testing.T) {
	for _, use := range K8sActions {
		step := k8sStepOf(t, use)
		if !slices.Contains(Actions, use) {
			t.Errorf("%s is not in Actions", use)
		}
		if class, err := step.ChangeClass(); err != nil || class != ChangesNoAccount {
			t.Errorf("ChangeClass(%s) = %v, %v", use, class, err)
		}
		if !step.UsesWorkspace() || !ActionUsesWorkspace(use) {
			t.Errorf("%s does not use the workspace", use)
		}
		if got := slices.Contains(OptionalApproveSteps, use); got != K8sChanges(use) {
			t.Errorf("%s optional approve = %v", use, got)
		}
	}
}

func TestK8sFixedOutputs(t *testing.T) {
	want := map[string][]string{
		ActionK8sJob:      {"job", "status", "exit_code"},
		ActionK8sScale:    {"previous_replicas", "previous_min", "previous_max"},
		ActionK8sShutdown: {"workloads", "cronjobs"},
		ActionK8sResume:   {"workloads", "cronjobs"},
		ActionK8sApply:    {"add", "change", "remove", "changed"},
		ActionK8sCronJob:  {"job", "status"},
		ActionK8sRestart:  nil,
		ActionK8sWait:     nil,
	}
	for use, names := range want {
		if got := FixedOutputs(use, ""); !slices.Equal(got, names) {
			t.Errorf("FixedOutputs(%s) = %v, want %v", use, got, names)
		}
	}
}

// k8s-cronjob gives job and status for do: trigger only.
func TestK8sCronJobOutputsBelongToTrigger(t *testing.T) {
	if got := FixedOutputs(ActionK8sCronJob, K8sCronJobTrigger); len(got) != 2 {
		t.Errorf("trigger outputs = %v", got)
	}
	for _, do := range []string{K8sCronJobSuspend, K8sCronJobResume} {
		if got := FixedOutputs(ActionK8sCronJob, do); got != nil {
			t.Errorf("%s outputs = %v, want none", do, got)
		}
	}
}
