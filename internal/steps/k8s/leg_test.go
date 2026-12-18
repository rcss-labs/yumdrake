package k8s

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/approval"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/runcode"
)

func TestLegHappyPathOfEveryUse(t *testing.T) {
	cases := []struct {
		name     string
		use      string
		setup    func(h *harness)
		approve  bool
		title    string
		phases   string
		outputs  map[string]string
		finishes bool
		retries  int
		phase    string
	}{
		{name: "restart", use: spec.ActionK8sRestart, approve: true, title: "Restart deployment/api in shop on prod",
			phases: "act", outputs: nil, retries: 0},
		{name: "scale", use: spec.ActionK8sScale, approve: true, title: "Scale deployment/api in shop on prod: 3 → 5",
			phases: "inspect,act", outputs: map[string]string{"previous_replicas": "3", "previous_min": "", "previous_max": ""}, finishes: true},
		{name: "scale hpa", use: spec.ActionK8sScale, approve: true, title: "Scale hpa/api in shop on prod: min 2 → 3, max ? → 12",
			setup: func(h *harness) {
				h.pl.Workload, h.pl.Replicas, h.pl.Min, h.pl.Max = "hpa/api", nil, intp(3), intp(12)
				h.inspectReport = "changes=1\nprevious_min=2\n"
				h.actReport = "previous_min=2\n"
			},
			phases: "inspect,act", outputs: map[string]string{"previous_replicas": "", "previous_min": "2", "previous_max": ""}, finishes: true},
		{name: "shutdown", use: spec.ActionK8sShutdown, approve: true, title: "Shut down 4 workloads and suspend 2 CronJobs in shop on prod",
			phases: "inspect,act", outputs: map[string]string{"workloads": "4", "cronjobs": "2"}, finishes: true},
		{name: "resume", use: spec.ActionK8sResume, approve: true, title: "Resume 2 workloads and 1 CronJob in shop on prod",
			phases: "inspect,act", outputs: map[string]string{"workloads": "2", "cronjobs": "1"}, finishes: true},
		{name: "apply", use: spec.ActionK8sApply, approve: true,
			title:  "Apply manifests in shop on prod: 2 to add, 1 to change, 1 to prune (0123456)",
			phases: "inspect,act", outputs: map[string]string{"add": "2", "change": "1", "remove": "1", "changed": "true"}, finishes: true},
		{name: "job", use: spec.ActionK8sJob, approve: true, title: "Run a Job from deploy/migrate.yaml in shop on prod",
			phases: "act", outputs: map[string]string{"job": "migrate-yd5-77-1", "status": "Complete", "exit_code": "0"}},
		{name: "job from cronjob", use: spec.ActionK8sJob, approve: true, title: "Run a Job from cronjob/nightly in shop on prod",
			setup:  func(h *harness) { h.pl.Manifest, h.pl.FromCronJob = "", "nightly" },
			phases: "act", outputs: map[string]string{"job": "migrate-yd5-77-1", "status": "Complete", "exit_code": "0"}},
		{name: "cronjob suspend", use: spec.ActionK8sCronJob, approve: true, title: "Suspend cronjob/nightly in shop on prod",
			phases: "act", finishes: true},
		{name: "cronjob resume", use: spec.ActionK8sCronJob, approve: true, title: "Resume cronjob/nightly in shop on prod",
			setup:  func(h *harness) { h.pl.Do = spec.K8sCronJobResume },
			phases: "act", finishes: true},
		{name: "cronjob trigger", use: spec.ActionK8sCronJob, approve: true, title: "Trigger cronjob/nightly in shop on prod",
			setup: func(h *harness) {
				h.pl.Do = spec.K8sCronJobTrigger
				h.actReport = "job=nightly-yd5-77-1\nstatus=Complete\n"
			},
			phases: "act", outputs: map[string]string{"job": "nightly-yd5-77-1", "status": "Complete"}},
		{name: "wait", use: spec.ActionK8sWait, approve: false, phases: "act", retries: 2, phase: PhaseWaiting},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, tc.use)
			if tc.approve {
				h.withApprovers()
			}
			if tc.setup != nil {
				tc.setup(h)
			}
			out := h.execute()
			wantState(t, out, "succeeded")
			if len(out.Outputs) != len(tc.outputs) {
				t.Errorf("outputs = %v, want %v", out.Outputs, tc.outputs)
			}
			for k, v := range tc.outputs {
				if out.Outputs[k] != v {
					t.Errorf("outputs = %v, want %v", out.Outputs, tc.outputs)
				}
			}
			view, tasks := viewOf(t, out)
			if view.Phase != PhaseDone || view.Use != tc.use || view.Cluster != "prod" || view.Namespace != "shop" || view.Commit != "0123456789abcdef" {
				t.Errorf("view = %+v", view)
			}
			if got := strings.Join(h.tasks.phases(), ","); got != tc.phases || tasks != len(h.tasks.phases()) {
				t.Errorf("phases = %s tasks %d, want %s", got, tasks, tc.phases)
			}
			if tc.approve {
				opened := h.fake.Opened()
				if len(opened) != 1 || opened[0].Request.Title != tc.title || opened[0].Request.Expires != h.pl.ApprovalTimeout ||
					opened[0].Request.From.Groups[0] != "ops" || len(view.ApprovedBy) != 1 {
					t.Errorf("opened = %+v, want title %q; approved by %v", opened, tc.title, view.ApprovedBy)
				}
			} else if h.waiter.opens != 0 {
				t.Errorf("asked %d times", h.waiter.opens)
			}
			act := h.tasks.task("act")
			if act.Retries != tc.retries || act.FinishOnCancel != tc.finishes || act.Timeout != h.pl.Timeout+10*time.Minute ||
				len(act.Keep) != 1 || act.Keep[0] != h.actPath() || act.Image != h.pl.Image || act.RunIn != "builds" ||
				len(act.Reads) != 1 || act.Reads[0] != "repo" {
				t.Errorf("act task = %+v", act)
			}
			if !strings.Contains(act.Code, "job="+h.jobName()) || !strings.Contains(act.Code, "step=change") || !strings.Contains(act.Code, "run=5") {
				t.Errorf("act code = %q", act.Code)
			}
			wantInspected := HasInspect(tc.use)
			if strings.Contains(act.Code, "inspected=true") != wantInspected {
				t.Errorf("act code = %q, inspected should be %v", act.Code, wantInspected)
			}
			if tc.phase != "" {
				var atAct legState
				_ = json.Unmarshal(h.tasks.checkpointAtStart["act"], &atAct)
				if atAct.View == nil || atAct.View.Phase != tc.phase {
					t.Errorf("view at act = %+v, want phase %s", atAct.View, tc.phase)
				}
			}
			if HasInspect(tc.use) {
				inspect := h.tasks.task("inspect")
				if inspect.Retries != 2 || inspect.Timeout != h.pl.InspectTimeout || len(inspect.Keep) != 1 || inspect.Keep[0] != h.inspectPath() {
					t.Errorf("inspect task = %+v", inspect)
				}
			}
		})
	}
}

func TestLegJobViewAndTargets(t *testing.T) {
	h := newHarness(t, spec.ActionK8sJob)
	out := h.execute()
	wantState(t, out, "succeeded")
	view, _ := viewOf(t, out)
	if view.Job != "migrate-yd5-77-1" || view.Status != "Complete" || view.ExitCode == nil || *view.ExitCode != 0 || view.Target != "deploy/migrate.yaml" {
		t.Errorf("view = %+v", view)
	}
	for use, want := range map[string]string{
		spec.ActionK8sRestart: "deployment/api", spec.ActionK8sScale: "deployment/api", spec.ActionK8sShutdown: "",
		spec.ActionK8sApply: "manifests: deploy", spec.ActionK8sCronJob: "cronjob/nightly", spec.ActionK8sWait: "deployment/api, deployment/web",
	} {
		h := newHarness(t, use)
		out := h.execute()
		wantState(t, out, "succeeded")
		if view, _ := viewOf(t, out); view.Target != want {
			t.Errorf("%s: target = %q, want %q", use, view.Target, want)
		}
	}
	h = newHarness(t, spec.ActionK8sShutdown)
	h.pl.Selector = "app=shop"
	if view, _ := viewOf(t, h.execute()); view.Target != "app=shop" {
		t.Errorf("selector target = %q", view.Target)
	}
}

func TestLegActObjectsReplaceTheInspectedOnes(t *testing.T) {
	h := newHarness(t, spec.ActionK8sScale)
	out := h.execute()
	view, _ := viewOf(t, out)
	if len(view.Objects) != 1 || view.Objects[0].Kind != "Deployment" || view.Objects[0].Change != "" || *view.Objects[0].Replicas != 5 {
		t.Errorf("objects = %+v", view.Objects)
	}
}

func TestLegJobNameBaseIsTheCronJobElseTheStep(t *testing.T) {
	h := newHarness(t, spec.ActionK8sCronJob)
	h.pl.Do = spec.K8sCronJobTrigger
	h.actReport = "job=x\n"
	h.execute()
	if code := h.tasks.task("act").Code; !strings.Contains(code, "job=nightly-yd5-77-1 ") {
		t.Errorf("code = %q", code)
	}
	h = newHarness(t, spec.ActionK8sJob)
	h.execute()
	if code := h.tasks.task("act").Code; !strings.Contains(code, "job=change-yd5-77-1 ") {
		t.Errorf("code = %q", code)
	}
}

func TestLegNoChangesEndsWithoutApprovalOrAct(t *testing.T) {
	cases := []struct {
		use     string
		report  string
		outputs map[string]string
	}{
		{spec.ActionK8sApply, "changes=0\n", map[string]string{"add": "0", "change": "0", "remove": "0", "changed": "false"}},
		{spec.ActionK8sShutdown, "changes=0\n", map[string]string{"workloads": "0", "cronjobs": "0"}},
		{spec.ActionK8sResume, "changes=0\n", map[string]string{"workloads": "0", "cronjobs": "0"}},
		{spec.ActionK8sScale, "changes=0\nprevious_replicas=5\nsecret=ignored\n", map[string]string{"previous_replicas": "5", "previous_min": "", "previous_max": ""}},
	}
	for _, tc := range cases {
		t.Run(tc.use, func(t *testing.T) {
			h := newHarness(t, tc.use).withApprovers()
			h.inspectReport, h.inspectObjects = tc.report, ""
			out := h.execute()
			wantState(t, out, "succeeded")
			if len(out.Outputs) != len(tc.outputs) {
				t.Errorf("outputs = %v", out.Outputs)
			}
			for k, v := range tc.outputs {
				if out.Outputs[k] != v {
					t.Errorf("outputs = %v, want %v", out.Outputs, tc.outputs)
				}
			}
			if view, _ := viewOf(t, out); view.Phase != PhaseNoChanges {
				t.Errorf("view = %+v", view)
			}
			if h.waiter.opens != 0 || strings.Join(h.tasks.phases(), ",") != "inspect" {
				t.Errorf("opens %d phases %v", h.waiter.opens, h.tasks.phases())
			}
		})
	}
}

func TestLegInspectReportWithoutChangesFails(t *testing.T) {
	h := newHarness(t, spec.ActionK8sScale)
	h.inspectReport = "previous_replicas=3\n"
	out := h.execute()
	wantState(t, out, "failed")
	if !strings.Contains(out.FailureShort, "number of changes") || strings.Join(h.tasks.phases(), ",") != "inspect" {
		t.Errorf("short = %q phases %v", out.FailureShort, h.tasks.phases())
	}
}

func TestLegApplyExpectNoChanges(t *testing.T) {
	h := newHarness(t, spec.ActionK8sApply).withApprovers()
	h.pl.Expect = "no-changes"
	out := h.execute()
	wantState(t, out, "failed")
	if out.FailureShort != "the diff changes 4 objects; expect: no-changes" {
		t.Errorf("short = %q", out.FailureShort)
	}
	if view, _ := viewOf(t, out); view.Phase != PhaseFailed || view.Add != 2 || view.Change != 1 || view.Remove != 1 {
		t.Errorf("view = %+v", view)
	}
	if h.waiter.opens != 0 || strings.Join(h.tasks.phases(), ",") != "inspect" {
		t.Errorf("opens %d phases %v", h.waiter.opens, h.tasks.phases())
	}
	h = newHarness(t, spec.ActionK8sApply)
	h.pl.Expect = "no-changes"
	h.inspectReport, h.inspectObjects = "changes=0\n", ""
	out = h.execute()
	wantState(t, out, "succeeded")
	if view, _ := viewOf(t, out); view.Phase != PhaseNoChanges || out.Outputs["changed"] != "false" {
		t.Errorf("view = %+v outputs %v", view, out.Outputs)
	}
}

func TestLegApprovalOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outcome approval.Outcome
		state   string
		phase   string
		short   string
	}{
		{"rejected", approval.Rejected, "failed", PhaseRejected, "the change was rejected by"},
		{"expired", approval.Expired, "failed", PhaseExpired, "the approval expired"},
		{"cancelled", approval.Cancelled, "cancelled", PhaseCancelled, "the approval was cancelled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, spec.ActionK8sShutdown).withApprovers()
			h.fake.Decide = func(approval.Request) approval.Decision {
				return approval.Decision{Outcome: tc.outcome, By: []approval.Person{{Name: "Reviewer"}}}
			}
			out := h.execute()
			wantState(t, out, tc.state)
			if !strings.Contains(out.FailureShort, tc.short) {
				t.Errorf("short = %q", out.FailureShort)
			}
			if view, _ := viewOf(t, out); view.Phase != tc.phase {
				t.Errorf("view = %+v", view)
			}
			if strings.Join(h.tasks.phases(), ",") != "inspect" {
				t.Errorf("phases = %v: nothing may change without the approval", h.tasks.phases())
			}
		})
	}
}

func TestLegCancelWhileWaitingWithdrawsTheRequest(t *testing.T) {
	h := newHarness(t, spec.ActionK8sRestart).withApprovers()
	h.fake.Block = true
	go func() {
		for len(h.fake.Opened()) == 0 {
			time.Sleep(time.Millisecond)
		}
		h.env.SetCancel(true)
	}()
	out := h.execute()
	wantState(t, out, "cancelled")
	if opened := h.fake.Opened(); len(opened) != 1 || opened[0].Withdrawn != "the leg was cancelled" {
		t.Errorf("opened = %+v", opened)
	}
	if view, _ := viewOf(t, out); view.Phase != PhaseCancelled || len(h.tasks.phases()) != 0 {
		t.Errorf("view = %+v phases %v", view, h.tasks.phases())
	}
}

func TestLegApproversWithoutAnEngineFailBeforeAnyTask(t *testing.T) {
	for _, use := range []string{spec.ActionK8sScale, spec.ActionK8sRestart} {
		h := newHarness(t, use).withApprovers()
		h.noWaiter = true
		out := h.execute()
		wantState(t, out, "failed")
		if len(h.tasks.phases()) != 0 || !strings.Contains(out.FailureShort, "no approval engine") {
			t.Errorf("%s: short = %q phases %v", use, out.FailureShort, h.tasks.phases())
		}
	}
}

func TestLegWaitNeverAsks(t *testing.T) {
	h := newHarness(t, spec.ActionK8sWait).withApprovers()
	h.noWaiter = true
	wantState(t, h.execute(), "succeeded")
	if strings.Join(h.tasks.phases(), ",") != "act" {
		t.Errorf("phases = %v", h.tasks.phases())
	}
}

func TestLegTakeoverAfterActStartedAdoptsTheTaskAndNeverAsksAgain(t *testing.T) {
	h := newHarness(t, spec.ActionK8sScale).withApprovers()
	state, _ := json.Marshal(legState{
		Inspection: &Inspection{Report: map[string]string{"changes": "1", "previous_replicas": "3"}},
		ActStarted: true, View: &View{Phase: PhaseChanging, Use: spec.ActionK8sScale, ApprovedBy: []string{"A"}},
	})
	h.env.Resumed = state
	out := h.execute()
	wantState(t, out, "succeeded")
	if h.waiter.opens != 0 || strings.Join(h.tasks.phases(), ",") != "act" {
		t.Errorf("opens %d phases %v", h.waiter.opens, h.tasks.phases())
	}
	if code := h.tasks.task("act").Code; !strings.Contains(code, "inspected=true") || !strings.Contains(code, "changes=1") {
		t.Errorf("act code = %q: the takeover must give the act script the saved inspection", code)
	}
	if view, _ := viewOf(t, out); len(view.ApprovedBy) != 1 {
		t.Errorf("view = %+v", view)
	}
}

func TestLegTakeoverReattachesToTheOpenRequest(t *testing.T) {
	h := newHarness(t, spec.ActionK8sShutdown).withApprovers()
	h.fake.Block = true
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for len(h.fake.Opened()) == 0 {
			time.Sleep(time.Millisecond)
		}
		cancel()
	}()
	wantState(t, h.executeCtx(ctx), "unknown")
	h.fake.Block = false
	wantState(t, h.execute(), "succeeded")
	if h.waiter.opens != 2 || len(h.fake.Opened()) != 1 {
		t.Errorf("Open called %d times, %d requests", h.waiter.opens, len(h.fake.Opened()))
	}
	if got := strings.Join(h.tasks.phases(), ","); got != "inspect,act" {
		t.Errorf("phases = %s (the inspect must not run again)", got)
	}
}

func TestLegActStartedIsCheckpointedBeforeTheActTaskStarts(t *testing.T) {
	h := newHarness(t, spec.ActionK8sScale)
	wantState(t, h.execute(), "succeeded")
	var atInspect, atAct legState
	if err := json.Unmarshal(h.tasks.checkpointAtStart["inspect"], &atInspect); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(h.tasks.checkpointAtStart["act"], &atAct); err != nil {
		t.Fatal(err)
	}
	if atInspect.ActStarted || !atAct.ActStarted || atAct.Inspection == nil {
		t.Errorf("ActStarted at the inspect task %v, at the act task %v (inspection %v)", atInspect.ActStarted, atAct.ActStarted, atAct.Inspection)
	}
}

func TestLegCheckpointSaveFailureEndsUnknown(t *testing.T) {
	for _, use := range []string{spec.ActionK8sScale, spec.ActionK8sRestart} {
		h := newHarness(t, use)
		h.runEnv = failingEnv{h.env}
		out := h.execute()
		wantState(t, out, "unknown")
		if len(h.tasks.phases()) != 0 {
			t.Errorf("%s: phases = %v: nothing may start when the leg cannot record it", use, h.tasks.phases())
		}
	}
}

func TestLegCancelledJobIsCleanedUp(t *testing.T) {
	for _, do := range []string{"", spec.K8sCronJobTrigger} {
		h := newHarness(t, spec.ActionK8sJob)
		if do != "" {
			h = newHarness(t, spec.ActionK8sCronJob)
			h.pl.Do = do
		}
		h.env.SetCancel(true)
		h.failAct("cancelled", nil)
		out := h.execute()
		wantState(t, out, "cancelled")
		if got := strings.Join(h.tasks.phases(), ","); got != "act,cleanup" {
			t.Fatalf("%s: phases = %s", do, got)
		}
		cleanup := h.tasks.task("cleanup")
		if cleanup.Retries != 1 || cleanup.Timeout != 5*time.Minute || !cleanup.FinishOnCancel ||
			!strings.Contains(cleanup.Code, "cleanup use=") || !strings.Contains(cleanup.Code, "job="+h.jobName()) {
			t.Errorf("cleanup task = %+v", cleanup)
		}
		if h.tasks.cancelSeen["cleanup"] {
			t.Error("the cleanup task was given an Env that says cancelled; run-code would refuse to start it")
		}
		if want := "the Job " + h.jobName() + " was deleted"; !strings.Contains(out.FailureDetail, want) {
			t.Errorf("detail = %q, want %q", out.FailureDetail, want)
		}
		view, tasks := viewOf(t, out)
		if view.Phase != PhaseCancelled || view.Job != h.jobName() || tasks != 1 {
			t.Errorf("view = %+v tasks %d", view, tasks)
		}
		var atCleanup legState
		_ = json.Unmarshal(h.tasks.checkpointAtStart["cleanup"], &atCleanup)
		if atCleanup.View == nil || atCleanup.View.Phase != PhaseCleaningUp {
			t.Errorf("view at cleanup = %+v", atCleanup.View)
		}
	}
}

func TestLegTimedOutJobIsCleanedUpAndStaysFailed(t *testing.T) {
	h := newHarness(t, spec.ActionK8sJob)
	h.failAct("failed", exitStatus(ExitTimeout))
	out := h.execute()
	wantState(t, out, "failed")
	if got := strings.Join(h.tasks.phases(), ","); got != "act,cleanup" {
		t.Fatalf("phases = %s", got)
	}
	if !strings.Contains(out.FailureShort, "the Job did not finish within 15m0s") || !strings.Contains(out.FailureDetail, "was deleted") {
		t.Errorf("short %q detail %q", out.FailureShort, out.FailureDetail)
	}
	if view, _ := viewOf(t, out); view.Phase != PhaseFailed {
		t.Errorf("view = %+v", view)
	}
}

func TestLegCleanupThatFailsSaysTheJobMayRemain(t *testing.T) {
	h := newHarness(t, spec.ActionK8sJob)
	h.env.SetCancel(true)
	h.tasks.onTask = func(task runcode.Task, _ int) (runcode.TaskResult, *queue.Outcome, bool) {
		if task.Phase == taskAct {
			return runcode.TaskResult{}, &queue.Outcome{State: "cancelled"}, true
		}
		if task.Phase == taskCleanup {
			return runcode.TaskResult{ExitStatus: exitStatus(ExitKubectl)}, &queue.Outcome{State: "failed"}, true
		}
		return runcode.TaskResult{}, nil, false
	}
	out := h.execute()
	wantState(t, out, "cancelled")
	if !strings.Contains(out.FailureDetail, "may still exist") {
		t.Errorf("detail = %q", out.FailureDetail)
	}
}

func TestLegNoCleanupWhereThereIsNoJobToDelete(t *testing.T) {
	cases := []struct {
		use   string
		state string
		exit  *int
	}{
		{spec.ActionK8sRestart, "cancelled", nil},
		{spec.ActionK8sJob, "failed", exitStatus(ExitJobFailed)},
		{spec.ActionK8sRestart, "failed", exitStatus(ExitTimeout)},
		{spec.ActionK8sWait, "failed", exitStatus(ExitTimeout)},
	}
	for _, tc := range cases {
		h := newHarness(t, tc.use)
		h.failAct(tc.state, tc.exit)
		out := h.execute()
		wantState(t, out, tc.state)
		if got := strings.Join(h.tasks.phases(), ","); got != "act" {
			t.Errorf("%s %s: phases = %s", tc.use, tc.state, got)
		}
	}
}

func TestLegCancelledBeforeApprovalIsAskedEndsWithoutTasks(t *testing.T) {
	h := newHarness(t, spec.ActionK8sRestart).withApprovers()
	h.env.SetCancel(true)
	out := h.execute()
	wantState(t, out, "cancelled")
	if len(h.tasks.phases()) != 0 || h.waiter.opens != 0 {
		t.Errorf("phases %v opens %d", h.tasks.phases(), h.waiter.opens)
	}
}

func TestLegExitStatusesAreWorded(t *testing.T) {
	type tc struct {
		use    string
		status int
		want   string
	}
	var cases []tc
	for status, want := range map[int]string{
		ExitMissingTool: "the image lacks kubectl",
		ExitVersion:     "the image's kubectl is not version 1.31.2",
		ExitCluster:     "the run location's task role could not reach cluster prod: check its EKS access entry",
		ExitNotFound:    "the namespace, workload, CronJob or HPA does not exist",
		ExitRefused:     "refused: see the log for why; nothing was changed",
		ExitStale:       "the cluster changed since the inspection; nothing was changed; run the job again",
		ExitKubectl:     "a kubectl command failed; see the log",
		ExitJobFailed:   "the Job failed; its last log lines are in the log",
		ExitRender:      "the manifests could not be read or kustomize failed; see the log",
		ExitPartial:     "the change stopped part way; see the log",
	} {
		cases = append(cases, tc{spec.ActionK8sScale, status, want})
	}
	for use, want := range map[string]string{
		spec.ActionK8sJob:      "the Job did not finish within 15m0s",
		spec.ActionK8sCronJob:  "the Job did not finish within 15m0s",
		spec.ActionK8sRestart:  "the rollout did not finish within 15m0s",
		spec.ActionK8sWait:     "the workloads were not ready within 15m0s",
		spec.ActionK8sScale:    "the workloads were not ready within 15m0s; the change was made",
		spec.ActionK8sApply:    "the workloads were not ready within 15m0s; the change was made",
		spec.ActionK8sShutdown: "the workloads were not ready within 15m0s; the change was made",
	} {
		cases = append(cases, tc{use, ExitTimeout, want})
	}
	for _, c := range cases {
		h := newHarness(t, c.use)
		h.failAct("failed", exitStatus(c.status))
		out := h.execute()
		wantState(t, out, "failed")
		if !strings.Contains(out.FailureShort, c.want) {
			t.Errorf("%s exit %d: short = %q, want %q", c.use, c.status, out.FailureShort, c.want)
		}
		if view, _ := viewOf(t, out); view.Phase != PhaseFailed {
			t.Errorf("%s exit %d: view = %+v", c.use, c.status, view)
		}
	}
}

func TestLegFailedJobShowsItsStatusAndKeepsUnknownExitsAsRunCodeWordedThem(t *testing.T) {
	h := newHarness(t, spec.ActionK8sJob)
	h.failAct("failed", exitStatus(ExitJobFailed))
	view, _ := viewOf(t, h.execute())
	if view.Status != "Failed" || view.Job != h.jobName() {
		t.Errorf("view = %+v", view)
	}
	h = newHarness(t, spec.ActionK8sRestart)
	h.failAct("failed", exitStatus(3))
	out := h.execute()
	if out.FailureShort != "run-code's words" {
		t.Errorf("short = %q", out.FailureShort)
	}
}

func TestLegOutputsAreOnlyTheFixedKeys(t *testing.T) {
	h := newHarness(t, spec.ActionK8sShutdown)
	h.actReport = "workloads=4\ncronjobs=2\nchanges=6\nrender=abc\nextra=ignored\n"
	out := h.execute()
	wantState(t, out, "succeeded")
	if len(out.Outputs) != 2 || out.Outputs["workloads"] != "4" || out.Outputs["cronjobs"] != "2" {
		t.Errorf("outputs = %v", out.Outputs)
	}
	h = newHarness(t, spec.ActionK8sRestart)
	h.actReport = "extra=ignored\n"
	if out := h.execute(); len(out.Outputs) != 0 {
		t.Errorf("outputs = %v: k8s-restart has none", out.Outputs)
	}
}

func TestLegApprovalSummaryListsObjectsUpToFiftyThenCounts(t *testing.T) {
	h := newHarness(t, spec.ActionK8sApply).withApprovers()
	var objects strings.Builder
	for i := 0; i < 53; i++ {
		fmt.Fprintf(&objects, "ConfigMap\tcm-%d\tadd\t-\t-\t-\t-\t-\t-\t-\n", i)
	}
	h.inspectReport, h.inspectObjects = "changes=53\nadd=53\n", objects.String()
	wantState(t, h.execute(), "succeeded")
	summary := h.fake.Opened()[0].Request.Summary
	lines := strings.Split(summary, "\n")
	if len(lines) != 51 || lines[0] != "add ConfigMap cm-0" || lines[50] != "and 3 more" {
		t.Errorf("summary has %d lines: first %q last %q", len(lines), lines[0], lines[len(lines)-1])
	}
	if title := h.fake.Opened()[0].Request.Title; !strings.Contains(title, "53 to add, 0 to change, 0 to prune") {
		t.Errorf("title = %q", title)
	}
}

func TestLegShutdownTitleCountsOnlyWhatChanges(t *testing.T) {
	h := newHarness(t, spec.ActionK8sShutdown).withApprovers()
	h.inspectReport = "changes=2\nworkloads=3\ncronjobs=2\n"
	h.inspectObjects = "Deployment\tapi\tchange\t0\t3\t-\t-\t-\t-\t-\n" +
		"Deployment\tidle\t-\t0\t0\t-\t-\t-\t-\t-\n" +
		"StatefulSet\tdb\t-\t0\t0\t-\t-\t-\t-\t-\n" +
		"CronJob\tnightly\tchange\t-\t0\t-\t-\t-\tfalse\t-\n" +
		"CronJob\tpaused\t-\t-\t1\t-\t-\t-\ttrue\t-\n"
	wantState(t, h.execute(), "succeeded")
	want := "Shut down 1 workload and suspend 1 CronJob in shop on prod"
	if title := h.fake.Opened()[0].Request.Title; title != want {
		t.Errorf("title = %q, want %q", title, want)
	}
}

func TestLegPlanProblemsFailBeforeAnyTask(t *testing.T) {
	h := newHarness(t, spec.ActionK8sRestart)
	h.pl.Use = ""
	// A plan without the k8s block.
	plan := fmt.Sprintf(`{"run_id":5,"services":[{"name":"web","steps":[{"name":"change","use":%q}]}]}`, h.use)
	claimed := queueClaimed(h, plan)
	out := newExecutor(h.deps(), h.use).Execute(context.Background(), h.env, claimed)
	wantState(t, out, "failed")
	if !strings.Contains(out.FailureShort, "no Kubernetes block") || len(h.tasks.phases()) != 0 {
		t.Errorf("short = %q", out.FailureShort)
	}
}

// A step always gives every fixed output it has, empty when it does not
// apply: an HPA scale has no previous_replicas, yet {steps.x.previous_replicas}
// must still resolve.
func TestLegGivesEveryFixedOutputEmptyWhenItDoesNotApply(t *testing.T) {
	h := newHarness(t, spec.ActionK8sScale)
	h.inspectReport = "changes=1\nprevious_min=2\nprevious_max=5\n"
	h.actReport = "changes=1\nprevious_min=2\nprevious_max=5\n"
	out := h.execute()
	wantState(t, out, "succeeded")
	want := map[string]string{"previous_replicas": "", "previous_min": "2", "previous_max": "5"}
	if len(out.Outputs) != len(want) {
		t.Fatalf("outputs = %v, want %v", out.Outputs, want)
	}
	for k, v := range want {
		if got, ok := out.Outputs[k]; !ok || got != v {
			t.Errorf("output %s = %q (given %v), want %q", k, got, ok, v)
		}
	}
}
