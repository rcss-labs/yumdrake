package helm

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/approval"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/runcode"
	"github.com/rcss-labs/yumdrake/internal/store"
)

func TestDiffWithoutChanges(t *testing.T) {
	h := newHarness(t, spec.ActionHelmDiff)
	h.changes = "[]"
	out := h.execute()
	wantState(t, out, "succeeded")
	if out.Outputs["add"] != "0" || out.Outputs["change"] != "0" || out.Outputs["remove"] != "0" {
		t.Errorf("outputs = %v", out.Outputs)
	}
	view, tasks := viewOf(t, out)
	if view.Phase != PhaseNoChanges || tasks != 1 || view.Cluster != "prod" || view.Namespace != "web" || view.Release != "api" {
		t.Errorf("view = %+v tasks %d", view, tasks)
	}
	if got := strings.Join(h.tasks.phases(), ","); got != "inspect" || len(h.fake.Opened()) != 0 {
		t.Errorf("phases %s, approvals %d", got, len(h.fake.Opened()))
	}
	inspect := h.tasks.task("inspect")
	if len(inspect.Keep) != 1 || inspect.Keep[0] != h.inspectPath() || inspect.Retries != 2 || inspect.Timeout != h.pl.InspectTimeout ||
		len(inspect.Reads) != 1 || inspect.Reads[0] != "repo" || inspect.Image != h.pl.Image || inspect.RunIn != "builds" {
		t.Errorf("inspect task = %+v", inspect)
	}
}

func TestDiffWithChangesCountsAndShowsKindsAndNames(t *testing.T) {
	h := newHarness(t, spec.ActionHelmDiff)
	out := h.execute()
	wantState(t, out, "succeeded")
	if out.Outputs["add"] != "1" || out.Outputs["change"] != "1" || out.Outputs["remove"] != "0" {
		t.Errorf("outputs = %v", out.Outputs)
	}
	view, _ := viewOf(t, out)
	if view.Phase != PhaseDiffed || view.Summary == nil || len(view.Summary.Resources) != 2 || view.Commit != "0123456789abcdef" || view.Chart != h.pl.Chart || view.Version != "1.4.2" {
		t.Errorf("view = %+v", view)
	}
}

func TestDiffExpectNoChangesFailsWhenSomethingChanges(t *testing.T) {
	h := newHarness(t, spec.ActionHelmDiff)
	h.pl.Expect = "no-changes"
	out := h.execute()
	wantState(t, out, "failed")
	if out.FailureShort != "the diff changes 2 resources; expect: no-changes" {
		t.Errorf("short = %q", out.FailureShort)
	}
	if view, _ := viewOf(t, out); view.Phase != PhaseFailed || view.Summary == nil {
		t.Errorf("view = %+v", view)
	}
}

func TestUpgradeWithoutChangesAsksNothingAndRunsNoActTask(t *testing.T) {
	h := newHarness(t, spec.ActionHelmUpgrade).withApprovers()
	h.changes = "[]"
	out := h.execute()
	wantState(t, out, "succeeded")
	if out.Outputs["revision"] != "3" || out.Outputs["changed"] != "false" {
		t.Errorf("outputs = %v", out.Outputs)
	}
	if view, _ := viewOf(t, out); view.Phase != PhaseNoChanges {
		t.Errorf("view = %+v", view)
	}
	if h.waiter.opens != 0 || strings.Join(h.tasks.phases(), ",") != "inspect" {
		t.Errorf("opens %d phases %v", h.waiter.opens, h.tasks.phases())
	}
}

func TestUpgradeApprovedRunsActWithTheInspectedMeta(t *testing.T) {
	h := newHarness(t, spec.ActionHelmUpgrade).withApprovers()
	h.pl.Repository = ""
	out := h.execute()
	wantState(t, out, "succeeded")
	if out.Outputs["revision"] != "4" || out.Outputs["changed"] != "true" {
		t.Errorf("outputs = %v", out.Outputs)
	}
	view, tasks := viewOf(t, out)
	if view.Phase != PhaseDone || view.FromRevision != 3 || view.Revision != 4 || len(view.ApprovedBy) != 1 || tasks != 2 {
		t.Errorf("view = %+v tasks %d", view, tasks)
	}
	opened := h.fake.Opened()
	if len(opened) != 1 {
		t.Fatalf("opened = %+v", opened)
	}
	req := opened[0].Request
	if !strings.HasPrefix(req.Title, "Upgrade api in web on prod: 1 to add, 1 to change, 0 to remove") ||
		!strings.Contains(req.Title, "oci://registry.example/charts/api@1.4.2") || !strings.Contains(req.Title, "0123456") {
		t.Errorf("title = %q", req.Title)
	}
	if !strings.Contains(req.Summary, "Deployment") || !strings.Contains(req.Summary, "web/api") {
		t.Errorf("summary = %q", req.Summary)
	}
	if req.Expires != h.pl.ApprovalTimeout || req.From.Groups[0] != "ops" {
		t.Errorf("request = %+v", req)
	}
	act := h.tasks.task("act")
	if !strings.Contains(act.Code, "digest="+sampleDigest) || !strings.Contains(act.Code, "render="+sampleRender) || !strings.Contains(act.Code, "revision=3") {
		t.Errorf("act code = %q", act.Code)
	}
	if act.Retries != 0 || !act.FinishOnCancel || act.Timeout != h.pl.HelmTimeout+10*time.Minute ||
		len(act.Keep) != 1 || act.Keep[0] != h.resultPath() {
		t.Errorf("act task = %+v", act)
	}
	if got := strings.Join(h.tasks.phases(), ","); got != "inspect,act" {
		t.Errorf("phases = %s", got)
	}
}

func TestUpgradeWithoutApproversGoesStraightToAct(t *testing.T) {
	h := newHarness(t, spec.ActionHelmUpgrade)
	out := h.execute()
	wantState(t, out, "succeeded")
	if h.waiter.opens != 0 || strings.Join(h.tasks.phases(), ",") != "inspect,act" {
		t.Errorf("opens %d phases %v", h.waiter.opens, h.tasks.phases())
	}
}

func TestUpgradeRejectedAndExpiredFailWithThePhase(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outcome approval.Outcome
		phase   string
		short   string
	}{
		{"rejected", approval.Rejected, PhaseRejected, "the upgrade was rejected by"},
		{"expired", approval.Expired, PhaseExpired, "the approval expired"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, spec.ActionHelmUpgrade).withApprovers()
			h.fake.Decide = func(approval.Request) approval.Decision {
				return approval.Decision{Outcome: tc.outcome, By: []approval.Person{{Name: "Reviewer"}}}
			}
			out := h.execute()
			wantState(t, out, "failed")
			if !strings.Contains(out.FailureShort, tc.short) {
				t.Errorf("short = %q", out.FailureShort)
			}
			if view, _ := viewOf(t, out); view.Phase != tc.phase {
				t.Errorf("view = %+v", view)
			}
			if strings.Join(h.tasks.phases(), ",") != "inspect" {
				t.Errorf("phases = %v", h.tasks.phases())
			}
		})
	}
}

func TestCancelWhileWaitingWithdrawsTheRequest(t *testing.T) {
	h := newHarness(t, spec.ActionHelmUpgrade).withApprovers()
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
	if view, _ := viewOf(t, out); view.Phase != PhaseCancelled {
		t.Errorf("view = %+v", view)
	}
	if strings.Join(h.tasks.phases(), ",") != "inspect" {
		t.Errorf("phases = %v", h.tasks.phases())
	}
}

func TestCancelDuringInspectEndsCancelled(t *testing.T) {
	h := newHarness(t, spec.ActionHelmUpgrade).withApprovers()
	h.tasks.onTask = func(runcode.Task, int) (runcode.TaskResult, *queue.Outcome, bool) {
		return runcode.TaskResult{}, &queue.Outcome{State: "cancelled", FailureShort: "cancelled"}, true
	}
	out := h.execute()
	wantState(t, out, "cancelled")
	if view, _ := viewOf(t, out); view.Phase != PhaseCancelled || h.waiter.opens != 0 {
		t.Errorf("view = %+v opens %d", view, h.waiter.opens)
	}
}

func TestTakeoverAfterActStartedAdoptsTheTaskAndNeverAsksAgain(t *testing.T) {
	h := newHarness(t, spec.ActionHelmUpgrade).withApprovers()
	state, _ := json.Marshal(legState{
		Summary:    &Summary{Add: 1, Resources: []Resource{{Change: "add", Kind: "ConfigMap", Name: "x"}}},
		Meta:       &Meta{Revision: 3, ChartDigest: sampleDigest, Render: sampleRender},
		ActStarted: true, View: &View{Phase: PhaseChanging, Release: "api", ApprovedBy: []string{"A"}},
	})
	h.env.Resumed = state
	out := h.execute()
	wantState(t, out, "succeeded")
	if h.waiter.opens != 0 || strings.Join(h.tasks.phases(), ",") != "act" {
		t.Errorf("opens %d phases %v", h.waiter.opens, h.tasks.phases())
	}
	if view, _ := viewOf(t, out); view.Revision != 4 || len(view.ApprovedBy) != 1 {
		t.Errorf("view = %+v", view)
	}
}

func TestTakeoverReattachesToTheOpenRequest(t *testing.T) {
	h := newHarness(t, spec.ActionHelmUpgrade).withApprovers()
	h.fake.Block = true
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for len(h.fake.Opened()) == 0 {
			time.Sleep(time.Millisecond)
		}
		cancel()
	}()
	out := h.executeCtx(ctx)
	wantState(t, out, "unknown")
	h.fake.Block = false
	out = h.execute()
	wantState(t, out, "succeeded")
	if h.waiter.opens != 2 || len(h.fake.Opened()) != 1 {
		t.Errorf("Open called %d times, %d requests", h.waiter.opens, len(h.fake.Opened()))
	}
	if got := strings.Join(h.tasks.phases(), ","); got != "inspect,act" {
		t.Errorf("phases = %s (the inspect must not run again)", got)
	}
}

func TestActExitStatusesAreWorded(t *testing.T) {
	type tc struct {
		kind   string
		status int
		want   string
	}
	var cases []tc
	for status, want := range map[int]string{
		ExitStale:          "the release, chart or values changed since the diff; nothing was changed; run the job again",
		ExitVersion:        "the image's helm or helm-diff is not the version Admin, Helm pins",
		ExitCluster:        "the run location's task role could not reach cluster prod: check its EKS access entry",
		ExitMissingTool:    "the image lacks helm, the helm-diff plugin, aws or sha256sum",
		ExitLogin:          "the login to the chart repository failed",
		ExitChart:          "the chart could not be pulled or packaged",
		ExitDiff:           "helm diff failed",
		ExitNotFound:       "the release or the revision does not exist",
		ExitRevisionUnread: "the change was made, but the release's new revision could not be read; check it with helm history",
	} {
		cases = append(cases, tc{spec.ActionHelmUpgrade, status, want})
	}
	cases = append(cases,
		tc{spec.ActionHelmUpgrade, ExitHelmFailed, "helm upgrade failed; --atomic rolled it back; see the log"},
		tc{spec.ActionHelmRollback, ExitHelmFailed, "helm rollback failed; see the log"},
		tc{spec.ActionHelmUninstall, ExitHelmFailed, "helm uninstall failed; see the log"},
	)
	for _, c := range cases {
		h := newHarness(t, c.kind)
		if c.kind != spec.ActionHelmUpgrade {
			h.step.Approvers = &spec.Approvers{Groups: []string{"ops"}}
		}
		h.tasks.onTask = func(task runcode.Task, _ int) (runcode.TaskResult, *queue.Outcome, bool) {
			if task.Phase != "act" {
				return runcode.TaskResult{}, nil, false
			}
			return runcode.TaskResult{ExitStatus: exitStatus(c.status)}, &queue.Outcome{State: "failed", FailureShort: "the code exited with status"}, true
		}
		out := h.execute()
		wantState(t, out, "failed")
		if !strings.Contains(out.FailureShort, c.want) {
			t.Errorf("%s exit %d: short = %q, want %q", c.kind, c.status, out.FailureShort, c.want)
		}
		if view, _ := viewOf(t, out); view.Phase != PhaseFailed {
			t.Errorf("%s exit %d: view = %+v", c.kind, c.status, view)
		}
	}
}

func TestActStartedIsCheckpointedBeforeTheActTaskStarts(t *testing.T) {
	h := newHarness(t, spec.ActionHelmUpgrade)
	wantState(t, h.execute(), "succeeded")
	var atInspect, atAct legState
	if err := json.Unmarshal(h.tasks.checkpointAtStart["inspect"], &atInspect); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(h.tasks.checkpointAtStart["act"], &atAct); err != nil {
		t.Fatal(err)
	}
	if atInspect.ActStarted || !atAct.ActStarted {
		t.Errorf("ActStarted at the inspect task %v, at the act task %v; the act task must be recorded before it starts", atInspect.ActStarted, atAct.ActStarted)
	}
}

func TestUninstallWithoutApproversFailsBeforeAnyTask(t *testing.T) {
	h := newHarness(t, spec.ActionHelmUninstall)
	out := h.execute()
	wantState(t, out, "failed")
	if !strings.Contains(out.FailureShort, "helm-uninstall needs approve:") || len(h.tasks.phases()) != 0 {
		t.Errorf("short = %q phases %v", out.FailureShort, h.tasks.phases())
	}
}

func TestApproversWithoutAnEngineFailBeforeAnyTask(t *testing.T) {
	h := newHarness(t, spec.ActionHelmUpgrade).withApprovers()
	h.noWaiter = true
	out := h.execute()
	wantState(t, out, "failed")
	if len(h.tasks.phases()) != 0 || !strings.Contains(out.FailureShort, "no approval engine") {
		t.Errorf("short = %q phases %v", out.FailureShort, h.tasks.phases())
	}
}

func TestUninstallOfAMissingReleaseSucceedsWithoutAsking(t *testing.T) {
	h := newHarness(t, spec.ActionHelmUninstall).withApprovers()
	h.changes, h.meta = "[]", "revision=0\n"
	out := h.execute()
	wantState(t, out, "succeeded")
	if view, _ := viewOf(t, out); view.Phase != PhaseNotInstalled {
		t.Errorf("view = %+v", view)
	}
	if h.waiter.opens != 0 || strings.Join(h.tasks.phases(), ",") != "inspect" {
		t.Errorf("opens %d phases %v", h.waiter.opens, h.tasks.phases())
	}
	if !strings.HasPrefix(h.tasks.task("inspect").Code, "uninstall-inspect") {
		t.Errorf("code = %q", h.tasks.task("inspect").Code)
	}
}

func TestUninstallAsksThenActs(t *testing.T) {
	h := newHarness(t, spec.ActionHelmUninstall).withApprovers()
	h.changes = `[{"api":"v1","kind":"Service","namespace":"web","name":"api","change":"REMOVE"}]`
	out := h.execute()
	wantState(t, out, "succeeded")
	if len(out.Outputs) != 0 {
		t.Errorf("outputs = %v", out.Outputs)
	}
	if opened := h.fake.Opened(); len(opened) != 1 || !strings.HasPrefix(opened[0].Request.Title, "Uninstall api in web on prod") {
		t.Errorf("opened = %+v", opened)
	}
	if !strings.HasPrefix(h.tasks.task("act").Code, "uninstall ") {
		t.Errorf("code = %q", h.tasks.task("act").Code)
	}
}

func TestRollbackAsksThenActsAndGivesTheRevision(t *testing.T) {
	h := newHarness(t, spec.ActionHelmRollback).withApprovers()
	h.result = "revision=5\n"
	out := h.execute()
	wantState(t, out, "succeeded")
	if out.Outputs["revision"] != "5" {
		t.Errorf("outputs = %v", out.Outputs)
	}
	if !strings.HasPrefix(h.tasks.task("inspect").Code, "rollback-inspect") || !strings.Contains(h.tasks.task("act").Code, "target=2") {
		t.Errorf("inspect %q act %q", h.tasks.task("inspect").Code, h.tasks.task("act").Code)
	}
	if opened := h.fake.Opened(); len(opened) != 1 || !strings.HasPrefix(opened[0].Request.Title, "Roll back api in web on prod") {
		t.Errorf("opened = %+v", opened)
	}
}

const secretPassword = "pa55w0rd-never-shown"

func privateRepository(t *testing.T, h *harness) {
	t.Helper()
	h.pl.Repository = "corp"
	sealed, err := h.cipher.Encrypt(context.Background(), store.HelmRepositoryPurpose, []byte(secretPassword))
	if err != nil {
		t.Fatal(err)
	}
	h.repository = func(_ context.Context, name string) (store.HelmRepository, []byte, error) {
		if name != "corp" {
			return store.HelmRepository{}, nil, errors.New("unknown")
		}
		return store.HelmRepository{Name: "corp", URL: "oci://registry.example/charts", Username: "robot"}, sealed, nil
	}
}

func TestRepositoryCredentialsAreVarsAndMaskedAndNeverShown(t *testing.T) {
	h := newHarness(t, spec.ActionHelmUpgrade).withApprovers()
	privateRepository(t, h)
	out := h.execute()
	wantState(t, out, "succeeded")
	for _, phase := range []string{"inspect", "act"} {
		task := h.tasks.task(phase)
		vars := map[string]string{}
		for _, v := range task.Vars {
			vars[v.Name] = v.Value
		}
		if vars[UsernameVar] != "robot" || vars[PasswordVar] != secretPassword {
			t.Errorf("%s vars = %v", phase, task.Vars)
		}
		masks := strings.Join(task.Masks, "|")
		if !strings.Contains(masks, "robot") || !strings.Contains(masks, secretPassword) {
			t.Errorf("%s masks = %v", phase, task.Masks)
		}
		if !strings.Contains(task.Code, "login=true") || !strings.Contains(task.Code, "repo=oci://registry.example/charts") {
			t.Errorf("%s code = %q", phase, task.Code)
		}
	}
	opened, _ := json.Marshal(h.fake.Opened())
	for what, text := range map[string]string{"log": h.lines(), "checkpoint": string(h.env.Resumed), "result": string(out.Result), "approval": string(opened), "task code": h.tasks.task("act").Code} {
		if strings.Contains(text, secretPassword) {
			t.Errorf("the password is in the %s", what)
		}
	}
}

func TestRepositoryCredentialsThatCannotBeReadFailTheLegBeforeAnyTask(t *testing.T) {
	h := newHarness(t, spec.ActionHelmUpgrade)
	privateRepository(t, h)
	h.repository = func(context.Context, string) (store.HelmRepository, []byte, error) {
		return store.HelmRepository{Name: "corp", URL: "oci://registry.example/charts"}, []byte("not a sealed password"), nil
	}
	out := h.execute()
	wantState(t, out, "failed")
	if out.FailureShort != "the credentials of repository corp could not be read" || len(h.tasks.phases()) != 0 {
		t.Errorf("short = %q phases %v", out.FailureShort, h.tasks.phases())
	}
	if strings.Contains(h.lines()+out.FailureDetail, "not a sealed") {
		t.Error("ciphertext leaked")
	}
}

func TestMissingHelmBlockFailsTheLeg(t *testing.T) {
	h := newHarness(t, spec.ActionHelmDiff)
	claimed := queue.Claimed{Leg: store.Leg{ID: 1, Service: "web", Try: 1}, Run: store.Run{ID: 5, Manifest: []byte(`{"services":[{"name":"web","steps":[{"name":"deploy","use":"helm-diff"}]}]}`)}, Step: &store.RunStep{Name: "deploy"}}
	out := newExecutor(h.deps(), h.kind).Execute(context.Background(), h.env, claimed)
	wantState(t, out, "failed")
	if !strings.Contains(out.FailureShort, "no Helm block") {
		t.Errorf("short = %q", out.FailureShort)
	}
}

func TestUnreadableInspectFilesFailTheLeg(t *testing.T) {
	h := newHarness(t, spec.ActionHelmDiff)
	h.changes = "not json"
	out := h.execute()
	wantState(t, out, "failed")
	if !strings.Contains(out.FailureShort, "could not be read") || strings.Contains(out.FailureDetail+out.FailureShort, "not json") {
		t.Errorf("short %q detail %q", out.FailureShort, out.FailureDetail)
	}
}

// With the real parsers (T6) the same realistic files must read the same.
func TestRealParsersReadTheTasksFiles(t *testing.T) {
	if _, err := ParseMeta([]byte("revision=1\n")); err != nil {
		t.Skip("the real parsers are not in this branch yet")
	}
	h := newHarness(t, spec.ActionHelmUpgrade).withApprovers()
	h.real = true
	out := h.execute()
	wantState(t, out, "succeeded")
	if out.Outputs["revision"] != "4" || out.Outputs["changed"] != "true" {
		t.Errorf("outputs = %v", out.Outputs)
	}
	if view, _ := viewOf(t, out); view.Summary == nil || view.Summary.Add != 1 || view.Summary.Change != 1 {
		t.Errorf("view = %+v", view)
	}
}

func TestTakeoverAfterActStartedAdoptsEvenWhenTheRepositoryCannotBeRead(t *testing.T) {
	h := newHarness(t, spec.ActionHelmUpgrade).withApprovers()
	h.noWaiter = true // adopting needs no approval engine either
	privateRepository(t, h)
	h.repository = func(context.Context, string) (store.HelmRepository, []byte, error) {
		return store.HelmRepository{}, nil, errors.New("database is down")
	}
	state, _ := json.Marshal(legState{
		Summary:    &Summary{Add: 1},
		Meta:       &Meta{Revision: 3, ChartDigest: sampleDigest, Render: sampleRender},
		ActStarted: true, View: &View{Phase: PhaseChanging, Release: "api", ApprovedBy: []string{"A"}},
	})
	h.env.Resumed = state
	out := h.execute()
	wantState(t, out, "succeeded")
	act := h.tasks.task("act")
	if strings.Join(h.tasks.phases(), ",") != "act" || len(act.Vars) != 0 || len(act.Masks) != 0 {
		t.Errorf("phases %v, vars %v, masks %v", h.tasks.phases(), act.Vars, act.Masks)
	}
	if !strings.Contains(h.lines(), "warn:") {
		t.Errorf("no warning in the log:\n%s", h.lines())
	}
}

func TestRepositoryURLThatChangedSinceThePlanFailsTheLeg(t *testing.T) {
	const want = "repository corp's URL changed since the plan; run the job again"
	moved := func(h *harness, url string) {
		inner := h.repository
		h.repository = func(ctx context.Context, name string) (store.HelmRepository, []byte, error) {
			repo, sealed, err := inner(ctx, name)
			repo.URL = url
			return repo, sealed, err
		}
	}
	t.Run("oci chart outside the repository's URL", func(t *testing.T) {
		h := newHarness(t, spec.ActionHelmUpgrade)
		privateRepository(t, h)
		moved(h, "oci://registry.example/chart") // a prefix, but not at a "/" boundary
		out := h.execute()
		wantState(t, out, "failed")
		if out.FailureShort != want || len(h.tasks.phases()) != 0 {
			t.Errorf("short = %q, phases %v", out.FailureShort, h.tasks.phases())
		}
	})
	t.Run("repo chart whose repo moved", func(t *testing.T) {
		h := newHarness(t, spec.ActionHelmUpgrade)
		privateRepository(t, h)
		h.pl.ChartKind, h.pl.Chart, h.pl.Repo = spec.HelmChartRepo, "api", "https://charts.example/stable"
		moved(h, "https://evil.example/stable")
		out := h.execute()
		wantState(t, out, "failed")
		if out.FailureShort != want || len(h.tasks.phases()) != 0 {
			t.Errorf("short = %q, phases %v", out.FailureShort, h.tasks.phases())
		}
	})
	t.Run("a trailing slash is not a change, and the pinned URL goes to the script", func(t *testing.T) {
		h := newHarness(t, spec.ActionHelmUpgrade)
		privateRepository(t, h)
		h.pl.ChartKind, h.pl.Chart, h.pl.Repo = spec.HelmChartRepo, "api", "https://charts.example/stable"
		moved(h, "https://charts.example/stable/")
		wantState(t, h.execute(), "succeeded")
		if code := h.tasks.task("inspect").Code; !strings.Contains(code, "repo=https://charts.example/stable ") && !strings.HasSuffix(code, "repo=https://charts.example/stable") {
			t.Errorf("code = %q", code)
		}
	})
}

func TestShortUsernamesAreNotMasked(t *testing.T) {
	h := newHarness(t, spec.ActionHelmUpgrade)
	privateRepository(t, h)
	inner := h.repository
	h.repository = func(ctx context.Context, name string) (store.HelmRepository, []byte, error) {
		repo, sealed, err := inner(ctx, name)
		repo.Username = "ci"
		return repo, sealed, err
	}
	wantState(t, h.execute(), "succeeded")
	task := h.tasks.task("act")
	if strings.Join(task.Masks, "|") != secretPassword {
		t.Errorf("masks = %v, want only the password", task.Masks)
	}
	vars := map[string]string{}
	for _, v := range task.Vars {
		vars[v.Name] = v.Value
	}
	if vars[UsernameVar] != "ci" {
		t.Errorf("the username still goes to the task: %v", vars)
	}
}
