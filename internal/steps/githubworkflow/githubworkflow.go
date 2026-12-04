// Package githubworkflow is the "github-workflow" step: start a GitHub Actions
// workflow, find the run that start made, wait for it to finish, and pass only
// when its conclusion is success.
//
// The start is the one change a leg makes and it goes through Env.Do once. A
// start that gets no answer may have started the workflow, so it is never sent
// again: the leg looks for the run it would have made for a minute, follows it
// if there is exactly one candidate, and otherwise ends unknown for a person to
// decide. The same holds for a later attempt that finds the start intended and
// not recorded. A start GitHub refused (a 4xx answer) started nothing, so a
// deliberate second try (a "check again") uses a new key.
//
// A run is taken for ours only when it is a workflow_dispatch run of the same
// workflow and ref, started by the connection's own account, created at or
// after the request, and not among the runs that were there before the request
// was sent. When GitHub returns the run's id with the answer, none of that is
// needed. The id is recorded before the wait, so a restart or a takeover goes
// on with the same run.
//
// The inputs are data: they travel in the body of the start request and never
// reach the address, which is built from the repository, workflow and ref of
// the plan.
//
// GitHub permissions used: Actions read and write on the repository.
package githubworkflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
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
// enough for a later attempt to look for the run without sending it again.
type startIntent struct {
	Repo     string `json:"repo"`
	Workflow string `json:"workflow"`
	Ref      string `json:"ref"`
	// InputsSHA256 stands for the inputs, which may hold what a person typed.
	InputsSHA256 string `json:"inputs_sha256"`
	// Actor is the login the connection's runs show.
	Actor string `json:"actor"`
	// RequestedAt is when the request was made (whole seconds, GitHub's
	// precision); a run created before is not ours.
	RequestedAt time.Time `json:"requested_at"`
	// KnownRuns are the runs of the same kind that were there before.
	KnownRuns []int64 `json:"known_runs"`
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
	started time.Time
}

func end(state, short, detail string) queue.Outcome {
	return queue.Outcome{State: state, FailureShort: short, FailureDetail: detail}
}

// Execute runs the step for one service.
func (x *executor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	l := &leg{x: x, ctx: ctx, env: env, task: task, timeout: spec.DefaultWorkflowTimeout, started: x.d.Clock.Now()}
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
	runID, link, out := l.start(ops)
	if out != nil {
		return *out
	}
	if err := env.Checkpoint(ctx, checkpoint{RunID: runID, URL: link}); err != nil {
		// A restart finds the run again by the recorded start; say so and go on.
		env.Log("warn", "The run could not be recorded for a restart; it is found again from the start record if needed.")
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
// its run. A non-nil outcome ends the leg.
func (l *leg) start(ops []store.Op) (int64, string, *queue.Outcome) {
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

	var intent startIntent
	if existing != nil {
		if json.Unmarshal(existing.Intent, &intent) != nil {
			return 0, "", unknown("the start an earlier attempt recorded cannot be read", "")
		}
	} else {
		var out *queue.Outcome
		if intent, out = l.beforeStart(); out != nil {
			return 0, "", out
		}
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
		if ran {
			result = startResult{RunID: started.RunID, URL: started.HTMLURL}
		} else {
			if json.Unmarshal(op.Result, &result) != nil {
				return 0, "", unknown("the start an earlier attempt recorded cannot be read", "")
			}
			l.env.Log("info", "The workflow was started by an earlier attempt; it is not started again.")
		}
		if result.RunID > 0 {
			return result.RunID, result.URL, nil
		}
		l.env.Log("info", "GitHub accepted the start without naming the run; looking for it.")
		return l.find(intent, "GitHub accepted the start, but no run of it was found within a minute: it may be running or queued, so a person has to check")
	case errors.Is(err, runner.ErrPreviouslyFailed):
		// opWithKey skips failed starts, so this is a race with another attempt.
		return 0, "", unknown("an earlier attempt's start was refused while this attempt began", "")
	case errors.Is(err, runner.ErrAmbiguous):
		l.env.Log("warn", "An earlier attempt sent the start and no answer was recorded; it is not sent again. Looking for its run.")
		return l.find(intent, "an earlier attempt sent the start and no answer was recorded: the workflow may be running, so it was not started again and its run was not found")
	case !ran:
		l.env.Log("error", "The start could not be recorded; the workflow was not started.")
		return 0, "", unknown("could not record the start", resolve.ErrorDetail("recording the start", err))
	case startErr != nil && (github.IsDispatchUnanswered(startErr) || l.ctx.Err() != nil || errors.Is(startErr, context.DeadlineExceeded) || errors.Is(startErr, context.Canceled)):
		l.env.Log("warn", "The start got no answer; it may have started the workflow, so it is not sent again. Looking for its run.")
		return l.find(intent, "the start got no answer and no run of it was found within a minute: the workflow may be running, so it was not started again")
	case startErr != nil:
		return 0, "", l.refused(startErr)
	}
	return 0, "", unknown("could not record the start", resolve.ErrorDetail("recording the start", err))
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

// beforeStart records who the connection is and which runs exist before the
// request, so the run the request makes can be told from every other. Nothing
// has been sent: a failure here ends the leg as failed.
func (l *leg) beforeStart() (startIntent, *queue.Outcome) {
	actor, err := l.cl.ActorLogin(l.ctx)
	if err != nil || actor == "" {
		l.env.Log("error", "Could not tell which GitHub account the connection is; the workflow was not started.")
		return startIntent{}, failed("could not tell which GitHub account the connection is: the workflow was not started", resolve.ErrorDetail("reading the account", err))
	}
	known, err := l.cl.FindWorkflowRuns(l.ctx, l.plan.Repo, l.plan.Workflow, l.plan.Ref, actor, time.Time{})
	if err != nil {
		l.env.Log("error", "Could not list the runs before the start; the workflow was not started.")
		return startIntent{}, failed("could not list the workflow's runs before starting it: the workflow was not started", resolve.ErrorDetail("listing runs", err))
	}
	intent := startIntent{Repo: l.plan.Repo, Workflow: l.plan.Workflow, Ref: l.plan.Ref, Actor: actor,
		InputsSHA256: hashInputs(l.plan.Inputs), RequestedAt: l.x.d.Clock.Now().UTC().Truncate(time.Second)}
	for _, run := range known {
		intent.KnownRuns = append(intent.KnownRuns, run.ID)
	}
	return intent, nil
}

func hashInputs(inputs map[string]string) string {
	names := make([]string, 0, len(inputs))
	for name := range inputs {
		names = append(names, name)
	}
	sort.Strings(names)
	sum := sha256.New()
	for _, name := range names {
		_, _ = fmt.Fprintf(sum, "%d:%s=%d:%s\n", len(name), name, len(inputs[name]), inputs[name])
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// find looks for the run the start made, for up to a minute. It follows only a
// single candidate; two or none end the leg unknown.
func (l *leg) find(intent startIntent, none string) (int64, string, *queue.Outcome) {
	known := map[int64]bool{}
	for _, id := range intent.KnownRuns {
		known[id] = true
	}
	deadline := l.x.d.Clock.Now().Add(findFor)
	for {
		runs, err := l.cl.FindWorkflowRuns(l.ctx, intent.Repo, intent.Workflow, intent.Ref, intent.Actor, intent.RequestedAt)
		if err == nil {
			var candidates []github.WorkflowRun
			for _, run := range runs {
				if !known[run.ID] && !run.CreatedAt.Before(intent.RequestedAt) {
					candidates = append(candidates, run)
				}
			}
			switch len(candidates) {
			case 1:
				l.env.Log("info", fmt.Sprintf("Found the workflow run %d.", candidates[0].ID))
				return candidates[0].ID, candidates[0].HTMLURL, nil
			case 0:
			default:
				l.env.Log("error", "More than one new run could be the one this start made; none is taken.")
				return 0, "", unknown(fmt.Sprintf("%d new runs of the workflow could be the one this start made: a person has to say which", len(candidates)), "")
			}
		} else {
			l.env.Log("warn", "Could not list the runs: "+resolve.ErrorDetail("listing runs", err))
		}
		if !l.x.d.Clock.Now().Before(deadline) {
			l.env.Log("error", "No run of the workflow was found.")
			return 0, "", unknown(none, "")
		}
		if err := l.x.d.Clock.Sleep(l.ctx, findEvery); err != nil {
			return 0, "", unknown("stopped while looking for the workflow's run", "")
		}
	}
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
			out := l.cancelRun(runID, link, fmt.Sprintf("the workflow run did not finish within %s: GitHub was asked to cancel it", l.timeout), "The workflow run is taking too long; asking GitHub to cancel it.", "failed")
			return out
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
			return l.judge(runID, run, link)
		default:
			failures = 0
			if run.Status != status {
				status = run.Status
				l.env.Log("info", "The workflow run is "+strings.ReplaceAll(status, "_", " ")+".")
			}
			if link == "" {
				link = run.HTMLURL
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
	return end(state, short, link)
}

// failedJobConclusions are the conclusions of a job that count as failing.
var failedJobConclusions = map[string]bool{"failure": true, "timed_out": true, "cancelled": true, "startup_failure": true, "action_required": true}

// judge decides the outcome of a finished run: only success passes.
func (l *leg) judge(runID int64, run github.WorkflowRun, link string) queue.Outcome {
	if link == "" {
		link = run.HTMLURL
	}
	if run.Conclusion == "success" {
		l.env.Log("ok", fmt.Sprintf("The workflow run succeeded: %s", link))
		out := queue.Outcome{State: "succeeded"}
		out.Result, _ = json.Marshal(Result{Repo: l.plan.Repo, Workflow: l.plan.Workflow, Ref: l.plan.Ref, RunID: runID, URL: link, Conclusion: run.Conclusion})
		return out
	}
	short := fmt.Sprintf("the workflow run concluded %q, not success", run.Conclusion)
	if run.Conclusion == "" {
		short = "the workflow run finished without a conclusion, which is not success"
	}
	detail := "run: " + link
	jobs, err := l.cl.WorkflowRunJobs(l.ctx, l.plan.Repo, runID)
	if err != nil {
		l.env.Log("warn", "Could not read the jobs of the run: "+resolve.ErrorDetail("reading the jobs", err))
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
