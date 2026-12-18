package helm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/internal/approval"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/runcode"
	"github.com/rcss-labs/yumdrake/internal/steps/taskleg"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/workspace"
)

const (
	// maxInspectRetries is how often an inspect task Spot reclaimed is started
	// again; inspecting is always safe. The act task is never retried.
	maxInspectRetries = 2
	// approvalKey names the leg's one approval request.
	approvalKey = "change"
	// actGrace is added to Helm's own --timeout for the act task's bound: the
	// chart pull, the checks and the release lookup.
	actGrace = 10 * time.Minute
	// maxApprovalLines bounds the resources an approval request lists.
	maxApprovalLines = 50

	// maxKeptSmallBytes bounds the meta and result files the leg reads.
	maxKeptSmallBytes = 64 << 10
)

// legRun is one attempt at one leg.
type legRun struct {
	x       *executor
	ctx     context.Context
	env     runner.Env
	claimed queue.Claimed
	pl      manifest.PlannedHelm
	step    spec.Step
	st      *taskleg.State[legState]
	ws      *workspace.Workspace
	// vars and masks carry a private repository's credentials to the tasks.
	vars  []runcode.Var
	masks []string
	// repoURL is that repository's URL as the plan pinned it.
	repoURL string
	// noLogin is set on a takeover whose repository could not be read: the
	// adopted task has its own login, and the script for this attempt is not run.
	noLogin bool
	// inspectPath, actPath and resultPath are the workspace entries of this step and try.
	inspectPath, resultPath string
}

// Execute runs the step for one service.
func (x *executor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	l := &legRun{x: x, ctx: ctx, env: env, claimed: task, st: &taskleg.State[legState]{}}
	if out := l.setup(); out != nil {
		return *out
	}
	return l.finish(l.run())
}

// setup finds what the leg works on and reads the checkpoint.
func (l *legRun) setup() *queue.Outcome {
	fail := func(log, short, detail string) *queue.Outcome {
		l.env.Log("error", log)
		out := taskleg.End("failed", short, detail)
		return &out
	}
	task := l.claimed
	if task.Step == nil {
		out := taskleg.End("failed", "the leg has no step", "")
		return &out
	}
	var m manifest.Manifest
	if json.Unmarshal(task.Run.Manifest, &m) != nil {
		return fail("The run's manifest could not be read.", "the run's manifest could not be read", "")
	}
	var plan *manifest.StepPlan
	for _, service := range m.Services {
		if service.Name != task.Leg.Service {
			continue
		}
		for i := range service.Steps {
			if service.Steps[i].Name == task.Step.Name {
				plan = &service.Steps[i]
			}
		}
	}
	if plan == nil {
		return fail("The run's plan has nothing for this step and service.", "the run's plan has no plan for this step and service", "")
	}
	if plan.Unreadable {
		return fail("The plan could not read what this step works on.", "the plan could not read what this step works on", "see the plan's failed checks")
	}
	if plan.Helm == nil {
		return fail("The run's plan has no Helm block for this step.", "the run's plan has no Helm block for this step", "run the plan again")
	}
	l.pl = *plan.Helm
	l.step = stepParameters(task.Run.JobSnapshot, task.Step.Name)
	l.ws = workspace.New(l.x.d.Store, l.x.d.Workspace.Bucket, l.x.d.Workspace.Prefix, task.Run.ID, task.Leg.Service, l.x.d.Workspace.Limits)
	base := fmt.Sprintf(".yumdrake/helm/%s/t%d", task.Step.Name, max(task.Leg.Try, 1))
	l.inspectPath, l.resultPath = base+"/inspect", base+"/act/result"
	var resumeErr error
	l.st.Update(func(s *legState) { _, resumeErr = l.env.Resume(s) })
	if resumeErr != nil {
		return fail("The leg's checkpoint could not be read.", "the leg's checkpoint could not be read", "")
	}
	return nil
}

func stepParameters(snapshot []byte, name string) spec.Step {
	var job spec.Job
	if json.Unmarshal(snapshot, &job) != nil {
		return spec.Step{}
	}
	for _, s := range job.AllSteps() {
		if s.Name == name {
			return s
		}
	}
	return spec.Step{}
}

// phaseEnv is the Env a task phase gets: RunTask's own progress is kept
// inside the leg's checkpoint under the phase's name.
func (l *legRun) phaseEnv(phase string) taskleg.PhaseEnv[legState] {
	return taskleg.PhaseEnv[legState]{Env: l.env, State: l.st, Slot: func(s *legState) *json.RawMessage {
		if phase == taskAct {
			return &s.ActPhase
		}
		return &s.InspectPhase
	}}
}

// save changes the state and checkpoints it.
func (l *legRun) save(change func(*legState)) *queue.Outcome {
	state := l.st.Update(change)
	if err := l.env.Checkpoint(l.ctx, state); err != nil {
		out := taskleg.SaveFailed(l.ctx, err)
		return &out
	}
	return nil
}

func (l *legRun) newView() *View {
	return &View{
		Cluster: l.pl.Cluster, Namespace: l.pl.Namespace, Release: l.pl.Release,
		Chart: l.pl.Chart, Version: l.pl.Version, Commit: l.pl.Commit,
	}
}

// edit changes the View in memory only (finish puts it in the result).
func (l *legRun) edit(change func(*View)) {
	l.st.Update(func(s *legState) {
		if s.View == nil {
			s.View = l.newView()
		}
		change(s.View)
	})
}

func (l *legRun) setPhase(phase string) { l.edit(func(v *View) { v.Phase = phase }) }

// publish changes the phase and checkpoints it, so the run page shows it.
func (l *legRun) publish(phase string, more func(*legState)) *queue.Outcome {
	return l.save(func(s *legState) {
		if s.View == nil {
			s.View = l.newView()
		}
		s.View.Phase = phase
		if more != nil {
			more(s)
		}
	})
}

func (l *legRun) fail(phase, short, detail string) queue.Outcome {
	l.setPhase(phase)
	return taskleg.End("failed", short, detail)
}

// unknown is the outcome of a leg whose context ended: the next attempt takes over.
func unknown(what string) queue.Outcome {
	return taskleg.End("unknown", "the leg ended while "+what, "the next attempt takes over")
}

func (l *legRun) acts() bool { return l.x.kind != spec.ActionHelmDiff }

// run is the leg.
func (l *legRun) run() queue.Outcome {
	d := l.x.d
	asks := l.step.Approvers != nil && !l.step.Approvers.Empty()
	if state := l.st.Get(); state.ActStarted && state.Summary != nil && state.Meta != nil {
		// The act task may still be running: its inspection was checked and
		// approved by an earlier attempt, and the checkpoint holds it. The
		// adopted task has its own credentials, so a repository that cannot
		// be read now is no reason to stop, and no approval is asked.
		l.env.Log("info", "Taking over the change an earlier attempt started.")
		if err := l.readCredentials(); err != nil {
			l.env.Log("warn", "The repository's credentials could not be read; the adopted task keeps its own.")
			l.vars, l.masks, l.repoURL, l.noLogin = nil, nil, "", true
		}
		l.edit(func(v *View) {})
		return l.actPhase()
	}
	if l.x.kind == spec.ActionHelmUninstall && !asks {
		l.env.Log("error", "The step has no approvers.")
		return l.fail(PhaseFailed, "helm-uninstall needs approve:", "nothing was inspected; name who may approve the uninstall")
	}
	if l.acts() && asks && d.Approvals == nil {
		l.env.Log("error", "There is no approval engine on this runner.")
		return l.fail(PhaseFailed, "no approval engine on this runner", "this step asks for an approval, so it does not inspect")
	}
	if out := l.loadCredentials(); out != nil {
		return *out
	}
	l.edit(func(v *View) {})
	if out := l.inspectPhase(); out != nil {
		return *out
	}
	state := l.st.Get()
	summary, meta := *state.Summary, *state.Meta
	l.edit(func(v *View) { v.Summary, v.FromRevision = &summary, meta.Revision })
	l.env.Log("info", fmt.Sprintf("The inspection: %d to add, %d to change, %d to remove.", summary.Add, summary.Change, summary.Remove))
	switch l.x.kind {
	case spec.ActionHelmDiff:
		return l.finishDiff(summary)
	case spec.ActionHelmUpgrade:
		if summary.NoChanges() {
			l.setPhase(PhaseNoChanges)
			return queue.Outcome{State: "succeeded", Outputs: map[string]string{"revision": strconv.Itoa(meta.Revision), "changed": "false"}}
		}
	case spec.ActionHelmUninstall:
		if meta.Revision == 0 {
			l.setPhase(PhaseNotInstalled)
			return queue.Outcome{State: "succeeded"}
		}
	}
	if asks && state.Decision == nil {
		if out := l.approve(summary); out != nil {
			return *out
		}
	}
	return l.actPhase()
}

// loadCredentials reads the private repository's credentials, when the plan
// names one. They live in memory only, as task variables, and are masked.
func (l *legRun) loadCredentials() *queue.Outcome {
	if l.pl.Repository == "" {
		return nil
	}
	err := l.readCredentials()
	if err == nil {
		return nil
	}
	if l.ctx.Err() != nil {
		l.env.Log("error", "The credentials of repository "+l.pl.Repository+" could not be read.")
		out := unknown("reading the repository's credentials")
		return &out
	}
	var moved *urlChangedError
	if errors.As(err, &moved) {
		l.env.Log("error", "The URL of repository "+l.pl.Repository+" changed since the plan.")
		out := l.fail(PhaseFailed, "repository "+l.pl.Repository+"'s URL changed since the plan; run the job again", "")
		return &out
	}
	l.env.Log("error", "The credentials of repository "+l.pl.Repository+" could not be read.")
	out := l.fail(PhaseFailed, "the credentials of repository "+l.pl.Repository+" could not be read", "")
	return &out
}

// urlChangedError says the repository's URL is no longer the one the plan pinned.
type urlChangedError struct{}

func (*urlChangedError) Error() string { return "the repository's URL changed since the plan" }

// minMaskedUsername is the shortest username that is masked in the log: a
// shorter one would blank out ordinary words.
const minMaskedUsername = 4

// readCredentials reads the repository's username and password. The
// repository must still be at the URL the plan pinned (a trailing "/" aside),
// or the credentials would go to a host nobody approved; the script is
// given the pinned URL.
func (l *legRun) readCredentials() error {
	d := l.x.d
	if l.pl.Repository == "" {
		return nil
	}
	if d.Repository == nil || d.Cipher == nil {
		return errors.New("no repository store")
	}
	repo, sealed, err := d.Repository(l.ctx, l.pl.Repository)
	if err != nil {
		return err
	}
	stored := strings.TrimRight(repo.URL, "/")
	var pinned string
	switch l.pl.ChartKind {
	case spec.HelmChartRepo:
		pinned = l.pl.Repo
		if stored != strings.TrimRight(l.pl.Repo, "/") {
			return &urlChangedError{}
		}
	case spec.HelmChartOCI:
		pinned = stored
		if l.pl.Chart != stored && !strings.HasPrefix(l.pl.Chart, stored+"/") {
			return &urlChangedError{}
		}
	}
	password, err := d.Cipher.Decrypt(l.ctx, store.HelmRepositoryPurpose, sealed)
	if err != nil {
		return err
	}
	l.repoURL = pinned
	l.vars = []runcode.Var{{Name: UsernameVar, Value: repo.Username}, {Name: PasswordVar, Value: string(password)}}
	l.masks = nil
	if len(repo.Username) >= minMaskedUsername {
		l.masks = append(l.masks, repo.Username)
	}
	if len(password) > 0 {
		l.masks = append(l.masks, string(password))
	}
	return nil
}

func (l *legRun) scriptInput(out string) ScriptInput {
	return ScriptInput{
		Cluster: l.pl.Cluster, Region: l.pl.Region, Namespace: l.pl.Namespace, Release: l.pl.Release,
		HelmVersion: l.pl.HelmVersion, DiffVersion: l.pl.DiffVersion,
		ChartKind: l.pl.ChartKind, Chart: l.pl.Chart, Repo: l.pl.Repo, Version: l.pl.Version,
		From: l.pl.From, Values: l.pl.Values, Set: l.pl.Set, Revision: l.pl.Revision, HelmTimeout: l.pl.HelmTimeout,
		Login: l.pl.Repository != "" && !l.noLogin, RepositoryURL: l.repoURL, Out: out,
	}
}

func (l *legRun) task(phase, code string) runcode.Task {
	t := runcode.Task{
		Phase: phase, Image: l.pl.Image, CPU: l.pl.CPU, Memory: l.pl.Memory, RunIn: l.pl.RunIn,
		Code: code, Vars: l.vars, Masks: l.masks,
	}
	if l.pl.From != "" {
		t.Reads = []string{l.pl.From}
	}
	return t
}

func keptAt(kept []runcode.KeptOutput, path string) *runcode.KeptOutput {
	for i := range kept {
		if kept[i].Path == path {
			return &kept[i]
		}
	}
	return nil
}

// inspectPhase runs the inspect task unless an earlier attempt confirmed its
// folder, then reads Summary and Meta from it.
func (l *legRun) inspectPhase() *queue.Outcome {
	if s := l.st.Get(); s.Summary != nil && s.Meta != nil {
		return nil
	}
	tk := l.x.tk
	if l.st.Get().Inspect == nil {
		if out := l.publish(PhaseInspecting, nil); out != nil {
			return out
		}
		in := l.scriptInput(l.inspectPath)
		var code string
		var err error
		switch l.x.kind {
		case spec.ActionHelmRollback:
			code, err = tk.rollbackInspectScript(in)
		case spec.ActionHelmUninstall:
			code, err = tk.uninstallInspectScript(in)
		default:
			code, err = tk.diffScript(in)
		}
		if err != nil {
			l.env.Log("error", "The inspect script could not be made: "+err.Error()+".")
			out := l.fail(PhaseFailed, "the inspect script could not be made: "+err.Error(), "")
			return &out
		}
		t := l.task(taskInspect, code)
		t.Keep, t.Retries, t.Timeout = []string{l.inspectPath}, maxInspectRetries, l.pl.InspectTimeout
		res, out := l.x.d.Tasks.RunTask(l.ctx, l.phaseEnv(taskInspect), l.claimed, t)
		l.st.Update(func(s *legState) { s.InspectTasks = res.Tasks })
		if out != nil {
			return l.taskFailed(*out, res)
		}
		kept := keptAt(res.Kept, l.inspectPath)
		if kept == nil {
			l.env.Log("error", "The inspect task left nothing.")
			o := l.fail(PhaseFailed, "the inspect task left no result", "")
			return &o
		}
		if out := l.save(func(s *legState) { s.Inspect = kept }); out != nil {
			return out
		}
	}
	summary, meta, err := l.readInspect(*l.st.Get().Inspect)
	if err != nil {
		if l.ctx.Err() != nil {
			out := unknown("reading the inspection")
			return &out
		}
		l.env.Log("error", "The inspect task's result could not be read: "+err.Error())
		out := l.fail(PhaseFailed, "the inspect task's result could not be read", err.Error())
		return &out
	}
	return l.save(func(s *legState) { s.Summary, s.Meta = &summary, &meta })
}

// readInspect reads the two files through the workspace pinned to what the task confirmed.
func (l *legRun) readInspect(kept runcode.KeptOutput) (Summary, Meta, error) {
	if kept.Kind != string(workspace.Folder) {
		return Summary{}, Meta{}, fmt.Errorf("%s is not a folder", kept.Path)
	}
	var changes, meta []byte
	err := l.ws.ReadFolderAt(l.ctx, kept.Path, workspace.At{ETag: kept.ETag, VersionID: kept.VersionID},
		func(name string, _ int64, r io.Reader) error {
			var err error
			switch name {
			case ChangesFile:
				changes, err = readBounded(r, maxChangesBytes)
			case MetaFile:
				meta, err = readBounded(r, maxKeptSmallBytes)
			}
			return err
		})
	if err != nil {
		return Summary{}, Meta{}, err
	}
	if changes == nil || meta == nil {
		return Summary{}, Meta{}, errors.New("the inspect folder lacks " + ChangesFile + " or " + MetaFile)
	}
	summary, err := l.x.tk.parseChanges(changes)
	if err != nil {
		return Summary{}, Meta{}, err
	}
	m, err := l.x.tk.parseMeta(meta)
	if err != nil {
		return Summary{}, Meta{}, err
	}
	return summary, m, nil
}

func readBounded(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("a file of the inspect folder is too large")
	}
	if data == nil {
		data = []byte{}
	}
	return data, nil
}

// taskFailed words the failure of a task whose code exited with one of the
// scripts' statuses, and keeps run-code's outcome otherwise.
func (l *legRun) taskFailed(out queue.Outcome, res runcode.TaskResult) *queue.Outcome {
	switch out.State {
	case "cancelled":
		l.setPhase(PhaseCancelled)
	case "failed":
		l.setPhase(PhaseFailed)
		if res.ExitStatus != nil {
			if text := l.exitText(*res.ExitStatus); text != "" {
				out.FailureShort = text
			}
		}
	}
	return &out
}

func (l *legRun) exitText(status int) string {
	switch status {
	case ExitMissingTool:
		return "the image lacks helm, the helm-diff plugin, aws or sha256sum"
	case ExitVersion:
		return "the image's helm or helm-diff is not the version Admin, Helm pins"
	case ExitCluster:
		return "the run location's task role could not reach cluster " + l.pl.Cluster + ": check its EKS access entry"
	case ExitLogin:
		return "the login to the chart repository failed; check its credentials in Admin, Helm"
	case ExitChart:
		return "the chart could not be pulled or packaged; see the log"
	case ExitDiff:
		return "helm diff failed; see the log"
	case ExitStale:
		return "the release, chart or values changed since the diff; nothing was changed; run the job again"
	case ExitHelmFailed:
		switch l.x.kind {
		case spec.ActionHelmRollback:
			return "helm rollback failed; see the log"
		case spec.ActionHelmUninstall:
			return "helm uninstall failed; see the log"
		}
		return "helm upgrade failed; --atomic rolled it back; see the log"
	case ExitRevisionUnread:
		return "the change was made, but the release's new revision could not be read; check it with helm history"
	case ExitNotFound:
		return "the release or the revision does not exist"
	}
	return ""
}

// finishDiff ends a helm-diff leg.
func (l *legRun) finishDiff(summary Summary) queue.Outcome {
	if l.pl.Expect == "no-changes" && !summary.NoChanges() {
		n := summary.Add + summary.Change + summary.Remove
		return l.fail(PhaseFailed, fmt.Sprintf("the diff changes %d resources; expect: no-changes", n), "")
	}
	if summary.NoChanges() {
		l.setPhase(PhaseNoChanges)
	} else {
		l.setPhase(PhaseDiffed)
	}
	return queue.Outcome{State: "succeeded", Outputs: map[string]string{
		"add": strconv.Itoa(summary.Add), "change": strconv.Itoa(summary.Change), "remove": strconv.Itoa(summary.Remove),
	}}
}

// verb is how the approval words the change.
func (l *legRun) verb() (title, noun string) {
	switch l.x.kind {
	case spec.ActionHelmRollback:
		return "Roll back", "the rollback"
	case spec.ActionHelmUninstall:
		return "Uninstall", "the uninstall"
	}
	return "Upgrade", "the upgrade"
}

// approve asks for the approval and waits for it; nil means approved.
func (l *legRun) approve(summary Summary) *queue.Outcome {
	d := l.x.d
	verb, noun := l.verb()
	title := fmt.Sprintf("%s %s in %s on %s: %d to add, %d to change, %d to remove",
		verb, l.pl.Release, l.pl.Namespace, l.pl.Cluster, summary.Add, summary.Change, summary.Remove)
	var detail []string
	if l.pl.Chart != "" {
		chart := l.pl.Chart
		if l.pl.Version != "" {
			chart += "@" + l.pl.Version
		}
		detail = append(detail, chart)
	}
	if l.pl.Commit != "" {
		detail = append(detail, l.pl.Commit[:min(7, len(l.pl.Commit))])
	}
	if len(detail) > 0 {
		title += " (" + strings.Join(detail, ", ") + ")"
	}
	lines := make([]string, 0, maxApprovalLines+1)
	for i, r := range summary.Resources {
		if i == maxApprovalLines {
			lines = append(lines, fmt.Sprintf("and %d more", len(summary.Resources)-maxApprovalLines))
			break
		}
		name := r.Name
		if r.Namespace != "" {
			name = r.Namespace + "/" + name
		}
		lines = append(lines, r.Change+" "+r.Kind+" "+name)
	}
	verdict := taskleg.Approve(l.ctx, l.env, taskleg.ApprovalDeps{Waiter: d.Approvals, Clock: d.Clock, PollEvery: d.PollEvery},
		approval.Leg{RunID: l.claimed.Run.ID, LegID: l.claimed.Leg.ID},
		approval.Request{Key: approvalKey, From: *l.step.Approvers, Expires: l.pl.ApprovalTimeout, Title: title, Summary: strings.Join(lines, "\n")},
		func(pending approval.Pending) *queue.Outcome {
			return l.publish(PhaseAwaitingApproval, func(s *legState) { s.Pending = &pendingRef{ID: pending.ID, Key: pending.Key} })
		}, noun)
	if !verdict.Approved {
		if verdict.Phase != "" {
			l.setPhase(verdict.Phase)
		}
		return &verdict.Outcome
	}
	return l.save(func(s *legState) {
		s.Decision = &decisionRef{ApprovedBy: verdict.ApprovedBy}
		s.View.ApprovedBy = verdict.ApprovedBy
	})
}

// actPhase runs the act task and reads its result.
func (l *legRun) actPhase() queue.Outcome {
	state := l.st.Get()
	if !state.Done {
		in := l.scriptInput(l.resultPath)
		meta := *state.Meta
		var code string
		var err error
		switch l.x.kind {
		case spec.ActionHelmRollback:
			code, err = l.x.tk.rollbackScript(in, meta)
		case spec.ActionHelmUninstall:
			code, err = l.x.tk.uninstallScript(in, meta)
		default:
			code, err = l.x.tk.upgradeScript(in, meta)
		}
		if err != nil {
			return l.fail(PhaseFailed, "the change script could not be made: "+err.Error(), "")
		}
		// Recorded before the task starts: a takeover adopts it and never asks again.
		if out := l.publish(PhaseChanging, func(s *legState) { s.ActStarted = true }); out != nil {
			return *out
		}
		l.env.Log("info", "Changing the release.")
		t := l.task(taskAct, code)
		t.Keep, t.Retries, t.FinishOnCancel, t.Timeout = []string{l.resultPath}, 0, true, l.pl.HelmTimeout+actGrace
		res, out := l.x.d.Tasks.RunTask(l.ctx, l.phaseEnv(taskAct), l.claimed, t)
		l.st.Update(func(s *legState) { s.ActTasks = res.Tasks })
		if out != nil {
			return *l.taskFailed(*out, res)
		}
		kept := keptAt(res.Kept, l.resultPath)
		if kept == nil {
			return l.fail(PhaseFailed, "the change task left no result", "the change may have been made")
		}
		revision, err := l.readResult(*kept)
		if err != nil {
			if l.ctx.Err() != nil {
				return unknown("reading the result")
			}
			return l.fail(PhaseFailed, "the change's result could not be read; the change may have been made", err.Error())
		}
		if o := l.save(func(s *legState) { s.Done, s.Revision = true, revision }); o != nil {
			if o.State == "unknown" {
				return *o
			}
			// The state is held in memory; a takeover that finds no Done adopts the finished task.
			l.env.Log("warn", "The leg could not save that the change was made; carrying on.")
		}
	}
	revision := l.st.Get().Revision
	l.edit(func(v *View) { v.Phase, v.Revision = PhaseDone, revision })
	result := queue.Outcome{State: "succeeded"}
	switch l.x.kind {
	case spec.ActionHelmUpgrade:
		result.Outputs = map[string]string{"revision": strconv.Itoa(revision), "changed": "true"}
	case spec.ActionHelmRollback:
		result.Outputs = map[string]string{"revision": strconv.Itoa(revision)}
	}
	return result
}

func (l *legRun) readResult(kept runcode.KeptOutput) (int, error) {
	body, err := l.ws.ReadFileAt(l.ctx, kept.Path, workspace.At{ETag: kept.ETag, VersionID: kept.VersionID})
	if err != nil {
		return 0, err
	}
	defer func() { _ = body.Close() }()
	raw, err := readBounded(body, maxKeptSmallBytes)
	if err != nil {
		return 0, err
	}
	return l.x.tk.parseResult(raw)
}

// finish adds the View and the task count to the outcome as its result.
func (l *legRun) finish(out queue.Outcome) queue.Outcome {
	state := l.st.Get()
	view := state.View
	if view == nil {
		view = l.newView()
		view.Phase = PhaseFailed
	}
	switch out.State {
	case "failed":
		if inFlight(view.Phase) {
			view.Phase = PhaseFailed
		}
	case "cancelled":
		view.Phase = PhaseCancelled
	}
	result, err := json.Marshal(map[string]any{"helm": view, "tasks": state.InspectTasks + state.ActTasks})
	if err == nil {
		out.Result = result
	}
	return out
}

func inFlight(phase string) bool {
	switch phase {
	case "", PhaseInspecting, PhaseAwaitingApproval, PhaseChanging:
		return true
	}
	return false
}
