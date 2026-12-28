// Package githubworkflow is the "github-workflow" step: start a GitHub Actions
// workflow, find the run that start made, wait for it to finish, and pass only
// when its conclusion is success.
//
// The start is the one change a leg makes and it goes through Env.Do once. A
// start that gets no answer may have started the workflow, so it is never sent
// again. A leg follows only the run whose id GitHub gave in the answer to its
// own start: it never takes a run it has no id for, because a run found by
// searching may be another leg's, another job's or someone else's. When the
// start got no answer, its answer named no run, or the record of it was lost,
// the leg looks for a minute only to tell the person which runs exist, then
// ends unknown, naming at most five of them, and a person decides. A start
// GitHub refused (a 4xx answer) started nothing, so a deliberate second try (a
// "check again") uses a new key. The run's id is recorded before the wait, so
// a restart or a takeover goes on with the same run, and the time the wait
// began is recorded with it, so the timeout holds across restarts.
//
// The inputs are data: they travel in the body of the start request and never
// reach the address, which is built from the repository, workflow and ref of
// the plan.
//
// While it waits, the leg copies what the run's jobs and steps printed into its
// log (steplogs.go): the start and end of each job and step as they happen, and
// the log of each step as soon as it is completed, at most 10,000 lines a step.
// Only the run attempt the leg began with is followed. A problem with the logs
// is a line in the log and never changes the outcome.
//
// GitHub permissions used: Actions read and write on the repository (write to
// start and cancel; read for the run, its jobs and the logs of its steps).
package githubworkflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/internal/github"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// OpStart is the name of the one operation of the step.
const OpStart = "start"

const (
	// findFor is how long the leg looks for the run a start made.
	findFor = 60 * time.Second
	// findEvery is the pause between two looks.
	findEvery = 5 * time.Second
	// startTimeout bounds the one start request.
	startTimeout = 60 * time.Second
	// maxPollFailures is how many reads of the run in a row may fail.
	maxPollFailures = 10
	maxTries        = 50
	shownJobs       = 10
	// shownCandidates is how many runs an unknown outcome names.
	shownCandidates = 5
)

// Clock lets tests run the waits without real time.
type Clock interface {
	Now() time.Time
	// Sleep waits d or until ctx ends, and returns ctx's error in that case.
	Sleep(ctx context.Context, d time.Duration) error
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }
func (realClock) Sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Client is what the step needs of GitHub; *github.Client satisfies it.
type Client interface {
	ActorLogin(ctx context.Context) (string, error)
	StartWorkflow(ctx context.Context, repo, file, ref string, inputs map[string]string) (github.StartedRun, error)
	FindWorkflowRuns(ctx context.Context, repo, file, ref, actor string, since time.Time) ([]github.WorkflowRun, error)
	GetWorkflowRun(ctx context.Context, repo string, runID int64) (github.WorkflowRun, error)
	WorkflowRunJobs(ctx context.Context, repo string, runID int64) ([]github.WorkflowJob, error)
	CancelWorkflowRun(ctx context.Context, repo string, runID int64) error
	OpenWorkflowStepLog(ctx context.Context, repo string, jobID int64, step int) (io.ReadCloser, error)
}

// Deps are what the executor needs from the outside.
type Deps struct {
	// GitHub returns the client for a repository owner, built from the stored
	// connection. Its errors are fixed messages that carry no credential.
	GitHub    func(ctx context.Context, owner string) (Client, error)
	PollEvery time.Duration // the pause between two reads of the run; default 10s
	Clock     Clock         // nil means real time
}

// Result is the leg's result.
type Result struct {
	Repo       string `json:"repo"`
	Workflow   string `json:"workflow"`
	Ref        string `json:"ref"`
	RunID      int64  `json:"run_id"`
	URL        string `json:"url,omitempty"`
	Conclusion string `json:"conclusion"`
}

// startIntent is what the start operation records before the request is sent:
// enough for a later attempt to tell the person which runs it could have made.
type startIntent struct {
	Repo     string `json:"repo"`
	Workflow string `json:"workflow"`
	Ref      string `json:"ref"`
	// RequestedAt is when the request was made (whole seconds, GitHub's
	// precision); a run created before is not listed.
	RequestedAt time.Time `json:"requested_at"`
}

// startResult is what the start operation records once GitHub answered.
type startResult struct {
	RunID int64  `json:"run_id,omitempty"`
	URL   string `json:"url,omitempty"`
}

// checkpoint is the run the leg follows, kept before the wait begins.
type checkpoint struct {
	RunID int64  `json:"run_id"`
	URL   string `json:"url,omitempty"`
	// FollowStarted is when the wait began, so a restart does not begin the
	// timeout again.
	FollowStarted time.Time `json:"follow_started"`
	// Progress says what of the run's jobs and steps is in the log: a job's id
	// maps to "s" (its start was announced) or "e" (its end was); "<job id>.<step number>" maps to
	// "s" (started), "e" (ended) or "c" (its log was copied). Checkpoints from
	// before the logs were copied have none, which reads as nothing logged.
	Progress map[string]string `json:"log_progress,omitempty"`
	// Partial is how many lines of a step's log were written when its copy broke
	// off, by the step's key, so the next try or a restart goes on after them.
	Partial map[string]int `json:"log_partial,omitempty"`
}

type executor struct{ d Deps }

// New returns the "github-workflow" executor.
func New(d Deps) runner.Executor {
	if d.PollEvery <= 0 {
		d.PollEvery = 10 * time.Second
	}
	if d.Clock == nil {
		d.Clock = realClock{}
	}
	return &executor{d: d}
}

type leg struct {
	x       *executor
	ctx     context.Context
	env     runner.Env
	task    queue.Claimed
	plan    manifest.StepPlan
	cl      Client
	timeout time.Duration
	// started is when the wait for the run began (the first attempt's).
	started time.Time

	// cp is what is recorded for a restart; see checkpoint.
	cp         checkpoint
	dirty      bool // cp changed and is not saved
	saveWarned bool
	jobsWarned bool
	retries    map[string]*retry
}

func end(state, short, detail string) queue.Outcome {
	return queue.Outcome{State: state, FailureShort: short, FailureDetail: detail}
}

// Execute runs the step for one service.
func (x *executor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	l := &leg{x: x, ctx: ctx, env: env, task: task, timeout: spec.DefaultWorkflowTimeout, retries: map[string]*retry{}}
	if task.Step != nil && task.Step.Timeout > 0 {
		l.timeout = min(task.Step.Timeout, spec.MaxWorkflowTimeout)
	}
	if !l.readPlan() || l.plan.Unreadable || l.plan.Repo == "" || l.plan.Workflow == "" || l.plan.Ref == "" {
		env.Log("error", "The run's plan has no usable entry for this step.")
		return end("failed", "the run's plan has no usable entry for this step", "")
	}
	owner, _, _ := strings.Cut(l.plan.Repo, "/")
	cl, err := x.d.GitHub(ctx, owner)
	if err != nil {
		env.Log("error", "There is no usable GitHub connection for "+owner+"; the workflow was not started.")
		return end("failed", fmt.Sprintf("no GitHub connection for owner %q: add one in Admin, GitHub", strings.ToLower(owner)), "")
	}
	l.cl = cl

	var cp checkpoint
	if found, err := env.Resume(&cp); err == nil && found && cp.RunID > 0 {
		env.Log("info", "Continuing with the workflow run an earlier attempt recorded.")
		l.cp = cp
		l.started = cp.FollowStarted
		if l.started.IsZero() {
			l.started = x.d.Clock.Now()
		}
		l.cp.FollowStarted = l.started
		return l.follow(cp.RunID, cp.URL)
	}
	ops, err := env.Ops(ctx)
	if err != nil {
		env.Log("error", "The leg's earlier operations could not be read.")
		return end("unknown", "could not read the leg's earlier operations", resolve.ErrorDetail("reading operations", err))
	}
	if len(ops) == 0 && env.CancelRequested(ctx) {
		env.Log("warn", "Cancelled before the workflow was started.")
		return end("cancelled", "cancelled before the workflow was started", "")
	}
	runID, link, began, out := l.start(ops)
	if out != nil {
		return *out
	}
	l.started = began
	l.cp = checkpoint{RunID: runID, URL: link, FollowStarted: began}
	if err := env.Checkpoint(ctx, l.cp); err != nil {
		// A restart reads the id from the start record instead.
		env.Log("warn", "The run could not be recorded for a restart; the start record holds its id.")
	}
	return l.follow(runID, link)
}

func (l *leg) readPlan() bool {
	if l.task.Step == nil {
		return false
	}
	var m manifest.Manifest
	if json.Unmarshal(l.task.Run.Manifest, &m) != nil {
		return false
	}
	for _, service := range m.Services {
		if service.Name != l.task.Leg.Service {
			continue
		}
		for _, step := range service.Steps {
			if step.Name == l.task.Step.Name {
				l.plan = step
				return true
			}
		}
	}
	return false
}

// keyFor is the key of the start of the nth try. A try after a start GitHub
// refused uses a new key, because that start changed nothing.
func (l *leg) keyFor(try int) string {
	key := OpStart + ":" + strconv.FormatInt(l.task.Leg.ID, 10)
	if try > 1 {
		key += ":t" + strconv.Itoa(try)
	}
	return key
}

func opWithKey(ops []store.Op, key string) *store.Op {
	for i := range ops {
		if ops[i].Key == key {
			return &ops[i]
		}
	}
	return nil
}

// start makes sure the workflow was started exactly once and returns the id of
// its run, from GitHub's answer to that start, and when the wait began. A
// non-nil outcome ends the leg.
func (l *leg) start(ops []store.Op) (int64, string, time.Time, *queue.Outcome) {
	try := 1
	for {
		if op := opWithKey(ops, l.keyFor(try)); op != nil && op.State == "failed" {
			try++
			continue
		}
		break
	}
	key := l.keyFor(try)
	existing := opWithKey(ops, key)

	intent := startIntent{Repo: l.plan.Repo, Workflow: l.plan.Workflow, Ref: l.plan.Ref, RequestedAt: l.x.d.Clock.Now().UTC().Truncate(time.Second)}
	if existing != nil && json.Unmarshal(existing.Intent, &intent) != nil {
		return 0, "", time.Time{}, unknown("the start an earlier attempt recorded cannot be read", "")
	}

	var ran bool
	var startErr error
	var started github.StartedRun
	op, err := l.env.Do(l.ctx, OpStart, key, intent, func() (any, error) {
		ran = true
		callCtx, cancel := context.WithTimeout(l.ctx, startTimeout)
		defer cancel()
		run, err := l.cl.StartWorkflow(callCtx, l.plan.Repo, l.plan.Workflow, l.plan.Ref, l.plan.Inputs)
		if err != nil {
			startErr = err
			if github.IsDispatchUnanswered(err) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				return nil, fmt.Errorf("%w: %w", runner.ErrMaybeApplied, err)
			}
			return nil, err
		}
		started = run
		return startResult{RunID: run.RunID, URL: run.HTMLURL}, nil
	})
	switch {
	case err == nil:
		var result startResult
		began := l.x.d.Clock.Now()
		if ran {
			result = startResult{RunID: started.RunID, URL: started.HTMLURL}
		} else {
			if json.Unmarshal(op.Result, &result) != nil {
				return 0, "", time.Time{}, unknown("the start an earlier attempt recorded cannot be read", "")
			}
			if !op.At.IsZero() {
				began = op.At
			}
			l.env.Log("info", "The workflow was started by an earlier attempt; it is not started again.")
		}
		if result.RunID > 0 {
			return result.RunID, result.URL, began, nil
		}
		l.env.Log("warn", "GitHub accepted the start but its answer named no run, so no run can be followed.")
		return 0, "", time.Time{}, l.look(intent, "GitHub accepted the start but its answer did not name the run")
	case errors.Is(err, runner.ErrPreviouslyFailed):
		// opWithKey skips failed starts, so this is a race with another attempt.
		return 0, "", time.Time{}, unknown("an earlier attempt's start was refused while this attempt began", "")
	case errors.Is(err, runner.ErrAmbiguous):
		l.env.Log("warn", "An earlier attempt sent the start and no answer was recorded; it is not sent again.")
		return 0, "", time.Time{}, l.look(intent, "an earlier attempt sent the start and no answer was recorded")
	case !ran:
		l.env.Log("error", "The start could not be recorded; the workflow was not started.")
		return 0, "", time.Time{}, unknown("could not record the start", resolve.ErrorDetail("recording the start", err))
	case startErr != nil && (github.IsDispatchUnanswered(startErr) || l.ctx.Err() != nil || errors.Is(startErr, context.DeadlineExceeded) || errors.Is(startErr, context.Canceled)):
		l.env.Log("warn", "The start got no answer; it may have started the workflow, so it is not sent again.")
		return 0, "", time.Time{}, l.look(intent, "the start got no answer")
	case startErr != nil:
		return 0, "", time.Time{}, l.refused(startErr)
	}
	return 0, "", time.Time{}, unknown("could not record the start", resolve.ErrorDetail("recording the start", err))
}

func unknown(short, detail string) *queue.Outcome {
	out := end("unknown", short, detail)
	return &out
}

func failed(short, detail string) *queue.Outcome {
	out := end("failed", short, detail)
	return &out
}

// refused ends the leg for a start GitHub answered that it did not make.
func (l *leg) refused(err error) *queue.Outcome {
	var limited *github.RateLimitError
	var rejected *github.DispatchRejectedError
	switch {
	case errors.As(err, &limited):
		l.env.Log("error", "GitHub's rate limit turned the start away; the workflow was not started.")
		return failed("GitHub's rate limit turned the start away; the workflow was not started", "")
	case errors.As(err, &rejected):
		l.env.Log("error", fmt.Sprintf("GitHub refused to start the workflow (status %d).", rejected.Status))
		return failed(fmt.Sprintf("GitHub refused to start the workflow (status %d); nothing was started", rejected.Status), rejected.Message)
	}
	l.env.Log("error", "The workflow was not started.")
	return failed("the workflow was not started", resolve.ErrorDetail("starting the workflow", err))
}

// look is for a start whose run is not known. It never follows a run: it only
// tells the person which runs of the workflow, started by hand on the ref with
// the connection's account since the request, exist, for up to a minute, and
// always ends the leg unknown.
func (l *leg) look(intent startIntent, why string) *queue.Outcome {
	short := why + ": the workflow may be running, so it was not started again and no run is followed; a person has to decide"
	actor, actorErr := l.cl.ActorLogin(l.ctx)
	if actorErr != nil || actor == "" {
		l.env.Log("error", "Could not tell which GitHub account the connection is, so the runs cannot be listed.")
		return unknown(short, "the runs could not be listed: look at the workflow's runs in GitHub")
	}
	found := map[int64]github.WorkflowRun{}
	var order []int64
	deadline := l.x.d.Clock.Now().Add(findFor)
	for {
		runs, err := l.cl.FindWorkflowRuns(l.ctx, intent.Repo, intent.Workflow, intent.Ref, actor, intent.RequestedAt)
		if err == nil {
			for _, run := range runs {
				if _, seen := found[run.ID]; !seen && !run.CreatedAt.Before(intent.RequestedAt) {
					found[run.ID] = run
					order = append(order, run.ID)
				}
			}
		} else {
			l.env.Log("warn", "Could not list the runs: "+resolve.ErrorDetail("listing runs", err))
		}
		if l.env.CancelRequested(l.ctx) {
			l.env.Log("warn", "Cancel asked for while looking for the run; the run is not known, so it cannot be cancelled.")
			short = "cancel asked for while the run was not known, so GitHub was not asked to cancel anything: " + short
			break
		}
		if !l.x.d.Clock.Now().Before(deadline) {
			break
		}
		if err := l.x.d.Clock.Sleep(l.ctx, findEvery); err != nil {
			break
		}
	}
	if len(order) == 0 {
		l.env.Log("error", "No run of the workflow appeared.")
		return unknown(short, "no run of the workflow by the connection appeared within a minute: it may still appear, so look at the workflow's runs in GitHub")
	}
	var links []string
	for i, id := range order {
		if i == shownCandidates {
			links = append(links, fmt.Sprintf("and %d more", len(order)-shownCandidates))
			break
		}
		run := found[id]
		link := run.HTMLURL
		if link == "" {
			link = fmt.Sprintf("run %d", id)
		}
		links = append(links, link)
	}
	detail := "runs that could be the one it made: " + strings.Join(links, ", ")
	l.env.Log("error", "Runs that could be the one this start made, none of them followed: "+strings.Join(links, ", "))
	return unknown(short, detail)
}

// follow waits for the run to finish, asking GitHub to cancel it when a person
// cancels the leg or the timeout passes.
func (l *leg) follow(runID int64, link string) queue.Outcome {
	if link != "" {
		l.env.Log("info", fmt.Sprintf("Workflow run %s: %s", l.plan.Workflow, link))
	} else {
		l.env.Log("info", fmt.Sprintf("Workflow run %d of %s.", runID, l.plan.Repo))
	}
	status := ""
	failures := 0
	for {
		if l.env.CancelRequested(l.ctx) {
			return l.cancelRun(runID, link, "cancelled: GitHub was asked to cancel the workflow run", "Cancelled; asking GitHub to cancel the workflow run.", "cancelled")
		}
		if l.x.d.Clock.Now().Sub(l.started) > l.timeout {
			l.env.Log("warn", "The workflow run is taking too long; asking GitHub to cancel it.")
			err := l.cl.CancelWorkflowRun(l.ctx, l.plan.Repo, runID)
			if errors.Is(err, github.ErrRunNotCancellable) {
				// It finished while we were deciding: judge what it did.
				if run, readErr := l.cl.GetWorkflowRun(l.ctx, l.plan.Repo, runID); readErr == nil && run.Status == "completed" {
					return l.judgeFinished(runID, run, link)
				}
			}
			short := fmt.Sprintf("the workflow run did not finish within %s: GitHub was asked to cancel it", l.timeout)
			if err != nil && !errors.Is(err, github.ErrRunNotCancellable) {
				l.env.Log("error", "GitHub could not be asked to cancel the run: "+resolve.ErrorDetail("cancelling the run", err))
				short += " (the cancel request failed: the run may still be going)"
			}
			_, _ = l.finishLogs(runID) // the outcome is decided
			return end("failed", short, link)
		}
		run, err := l.cl.GetWorkflowRun(l.ctx, l.plan.Repo, runID)
		wait := l.x.d.PollEvery
		switch {
		case err != nil:
			failures++
			l.env.Log("warn", "Could not read the workflow run: "+resolve.ErrorDetail("reading the run", err))
			if failures >= maxPollFailures {
				return end("unknown", "the workflow run could not be read: its state is not known", link)
			}
			var limited *github.RateLimitError
			if errors.As(err, &limited) && limited.RetryAfter > wait {
				wait = limited.RetryAfter
			}
		case run.Status == "completed":
			return l.judgeFinished(runID, run, link)
		default:
			failures = 0
			if run.Status != status {
				status = run.Status
				l.env.Log("info", "The workflow run is "+strings.ReplaceAll(status, "_", " ")+".")
			}
			if link == "" {
				link = run.HTMLURL
			}
			if jobsStarted(run.Status) {
				// Log problems are lines in the log; they never count as failed polls.
				pass := l.syncLogs(runID, false, time.Time{})
				wait = max(wait, pass.retryAfter)
				if pass.stopped {
					continue // a cancel or the timeout: the top of the loop deals with it
				}
			}
		}
		if err := l.x.d.Clock.Sleep(l.ctx, wait); err != nil {
			l.env.Log("warn", "Stopped while waiting for the workflow run; it is left running.")
			return end("unknown", "stopped while waiting for the workflow run", link)
		}
	}
}

// cancelRun asks GitHub to cancel the run and ends the leg in the given state.
func (l *leg) cancelRun(runID int64, link, short, logLine, state string) queue.Outcome {
	l.env.Log("warn", logLine)
	err := l.cl.CancelWorkflowRun(l.ctx, l.plan.Repo, runID)
	switch {
	case errors.Is(err, github.ErrRunNotCancellable):
		l.env.Log("info", "The run has already finished, so there is nothing to cancel.")
	case err != nil:
		l.env.Log("error", "GitHub could not be asked to cancel the run: "+resolve.ErrorDetail("cancelling the run", err))
		short += " (the cancel request failed: the run may still be going)"
	}
	_, _ = l.finishLogs(runID) // the outcome is decided
	return end(state, short, link)
}

// failedJobConclusions are the conclusions of a job that count as failing.
var failedJobConclusions = map[string]bool{"failure": true, "timed_out": true, "cancelled": true, "startup_failure": true, "action_required": true}

// jobsStarted says whether a run in this status can have jobs worth reading.
func jobsStarted(status string) bool {
	switch status {
	case "queued", "requested", "waiting", "pending", "":
		return false
	}
	return true
}

// judgeFinished copies the logs that are left, then judges the finished run.
func (l *leg) judgeFinished(runID int64, run github.WorkflowRun, link string) queue.Outcome {
	jobs, jobsErr := l.finishLogs(runID)
	return l.judge(runID, run, link, jobs, jobsErr)
}

// judge decides the outcome of a finished run: only success passes. jobs is
// what the last reading of the run's jobs gave, for the names of failed jobs.
func (l *leg) judge(runID int64, run github.WorkflowRun, link string, jobs []github.WorkflowJob, jobsErr error) queue.Outcome {
	if link == "" {
		link = run.HTMLURL
	}
	if run.Conclusion == "success" {
		l.env.Log("ok", fmt.Sprintf("The workflow run succeeded: %s", link))
		out := queue.Outcome{State: "succeeded", Outputs: map[string]string{"run_url": link, "conclusion": run.Conclusion}}
		out.Result, _ = json.Marshal(Result{Repo: l.plan.Repo, Workflow: l.plan.Workflow, Ref: l.plan.Ref, RunID: runID, URL: link, Conclusion: run.Conclusion})
		return out
	}
	short := fmt.Sprintf("the workflow run concluded %q, not success", run.Conclusion)
	if run.Conclusion == "" {
		short = "the workflow run finished without a conclusion, which is not success"
	}
	detail := "run: " + link
	if jobsErr != nil {
		l.env.Log("warn", "Could not read the jobs of the run: "+resolve.ErrorDetail("reading the jobs", jobsErr))
	} else {
		var names []string
		for _, job := range jobs {
			if failedJobConclusions[job.Conclusion] {
				names = append(names, job.Name)
			}
		}
		if len(names) > 0 {
			shown := names
			more := ""
			if len(shown) > shownJobs {
				shown, more = shown[:shownJobs], fmt.Sprintf(" and %d more", len(names)-shownJobs)
			}
			detail = "failed jobs: " + strings.Join(shown, ", ") + more + "; " + detail
			l.env.Log("error", "Failed jobs: "+strings.Join(shown, ", ")+more)
		}
	}
	l.env.Log("error", short+": "+link)
	return end("failed", short, detail)
}
