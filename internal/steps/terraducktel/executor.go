package terraducktel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	tdt "github.com/rcss-labs/yumdrake/internal/terraducktel"
)

const (
	// DefaultPollEvery is the pause between two reads of the TerraDuckTel run.
	DefaultPollEvery = 15 * time.Second

	defaultPlanTimeout     = 30 * time.Minute
	defaultApprovalTimeout = 24 * time.Hour
	defaultApplyTimeout    = time.Hour

	maxPollFailures = 10
	createTimeout   = 60 * time.Second
	maxErrorOutput  = 2000
)

// realClock is the clock of production; the drift executor shares it.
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

type executor struct {
	d     Deps
	apply bool
}

// NewApply returns the "terraducktel-apply" executor.
func NewApply(d Deps) runner.Executor { return newExecutor(d, true) }

// NewPlan returns the "terraducktel-plan" executor.
func NewPlan(d Deps) runner.Executor { return newExecutor(d, false) }

func newExecutor(d Deps, apply bool) *executor {
	if d.PollEvery <= 0 {
		d.PollEvery = DefaultPollEvery
	}
	if d.Clock == nil {
		d.Clock = realClock{}
	}
	return &executor{d: d, apply: apply}
}

// checkpoint is what a restarted leg continues from.
type checkpoint struct {
	RunID           string    `json:"run_id"`
	Phase           string    `json:"phase"` // plan | approval | apply
	PlanStarted     time.Time `json:"plan_started"`
	ApprovalStarted time.Time `json:"approval_started,omitzero"`
	ApplyStarted    time.Time `json:"apply_started,omitzero"`
	ApprovedBy      string    `json:"approved_by,omitempty"`
	ApprovedOutside string    `json:"approved_outside,omitempty"`
}

type createIntent struct {
	Workspace string   `json:"workspace_id"`
	Command   string   `json:"command"`
	Branch    string   `json:"branch,omitempty"`
	Variables []string `json:"variables,omitempty"` // names only
}

type createResult struct {
	RunID string `json:"run_id"`
}

type leg struct {
	x       *executor
	ctx     context.Context
	env     runner.Env
	task    queue.Claimed
	plan    *manifest.TerraDuckTelPlan
	cl      tdt.API
	res     Result
	cp      checkpoint
	mask    func(string) string
	secrets []tdt.Variable
	changes []Change
	summary string
	sumErr  error
	// failures counts reads of the run that failed in a row.
	failures int
	// runExists says the TerraDuckTel run was already created, so a failed
	// secret read means "not followed" rather than "nothing was started".
	runExists bool
}

func (l *leg) log(level, text string) { l.env.Log(level, l.mask(text)) }

func (l *leg) end(state, short, detail string) queue.Outcome {
	out := queue.Outcome{State: state, FailureShort: l.mask(short), FailureDetail: l.mask(detail)}
	out.Result, _ = json.Marshal(l.res)
	if state == "succeeded" {
		out.Outputs = map[string]string{
			"run_id":       l.res.RunID,
			"run_url":      l.res.RunURL,
			"workspace_id": l.res.WorkspaceID,
			"add":          strconv.Itoa(l.res.Add),
			"change":       strconv.Itoa(l.res.Change),
			"destroy":      strconv.Itoa(l.res.Destroy),
		}
	}
	return out
}

func (l *leg) timeouts() (plan, approval, apply time.Duration) {
	plan, approval, apply = l.plan.PlanTimeout, l.plan.ApprovalTimeout, l.plan.ApplyTimeout
	if plan <= 0 {
		plan = defaultPlanTimeout
	}
	if approval <= 0 {
		approval = defaultApprovalTimeout
	}
	if apply <= 0 {
		apply = defaultApplyTimeout
	}
	return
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
			if step.Name == l.task.Step.Name && !step.Unreadable {
				l.plan = step.TerraDuckTel
				return l.plan != nil
			}
		}
	}
	return false
}

func (l *leg) command() string {
	if l.x.apply {
		return tdt.CommandApply
	}
	return tdt.CommandPlan
}

func (l *leg) createKey() string { return "create-run:" + strconv.FormatInt(l.task.Leg.ID, 10) }

// Execute runs the step for one service.
func (x *executor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	l := &leg{x: x, ctx: ctx, env: env, task: task, mask: func(s string) string { return s }}
	if !l.readPlan() || l.plan.WorkspaceID == "" || l.plan.Connection == "" || x.d.Client == nil {
		env.Log("error", "The run's plan has no usable entry for this step.")
		return l.end("failed", "the run's plan has no usable entry for this step", "")
	}
	l.res = Result{Connection: l.plan.Connection, WorkspaceID: l.plan.WorkspaceID, Workspace: l.plan.WorkspaceName}
	cl, err := x.d.Client(ctx, l.plan.Connection)
	if err != nil {
		env.Log("error", fmt.Sprintf("There is no usable TerraDuckTel connection %q; nothing was started.", l.plan.Connection))
		return l.end("failed", fmt.Sprintf("no usable TerraDuckTel connection %q: check it in Admin, TerraDuckTel", l.plan.Connection), "")
	}
	l.cl = cl

	if found, err := env.Resume(&l.cp); err == nil && found && l.cp.RunID != "" {
		env.Log("info", "Continuing with the TerraDuckTel run an earlier attempt recorded.")
		if out := l.maskExisting(); out != nil {
			return *out
		}
		l.res.RunID = l.cp.RunID
		l.res.RunURL = cl.RunURL(l.cp.RunID)
		l.res.ApprovedBy, l.res.ApprovedOutside = l.cp.ApprovedBy, l.cp.ApprovedOutside
		l.res.NotUndone = l.cp.Phase == phaseApply
		return l.drive()
	}
	ops, err := env.Ops(ctx)
	if err != nil {
		env.Log("error", "The leg's earlier operations could not be read.")
		return l.end("unknown", "could not read the leg's earlier operations", errText(err))
	}
	existing := false
	for _, op := range ops {
		if op.Key == l.createKey() {
			existing = true
		}
	}
	if !existing {
		if env.CancelRequested(ctx) {
			env.Log("warn", "Cancelled before the TerraDuckTel run was created.")
			return l.end("cancelled", "cancelled before the TerraDuckTel run was created", "")
		}
		if out := l.refuseActive(); out != nil {
			return *out
		}
		vars, out := l.readSecrets()
		if out != nil {
			return *out
		}
		l.secrets = vars
	} else if out := l.maskExisting(); out != nil {
		return *out
	}
	runID, out := l.create()
	if out != nil {
		return *out
	}
	l.res.RunID = runID
	l.res.RunURL = l.cl.RunURL(runID)
	l.cp = checkpoint{RunID: runID, Phase: phasePlan, PlanStarted: x.d.Clock.Now()}
	l.save()
	return l.drive()
}

// maskExisting builds the mask when the TerraDuckTel run already exists (a
// restart): what the run prints may echo a secret, so a run whose secrets
// cannot be read is not followed.
func (l *leg) maskExisting() *queue.Outcome {
	l.runExists = true
	vars, out := l.readSecrets()
	if out == nil {
		l.secrets = vars
		return nil
	}
	l.env.Log("error", "The TerraDuckTel run is not followed: its output could not be masked.")
	unknown := l.end("unknown", "the TerraDuckTel run exists but its secrets could not be read to mask its output, so it is not followed: a person has to look at it", out.FailureShort)
	return &unknown
}

const (
	phasePlan     = "plan"
	phaseApproval = "approval"
	phaseApply    = "apply"
)

func (l *leg) save() {
	if err := l.env.Checkpoint(l.ctx, l.cp); err != nil {
		l.log("warn", "The run could not be recorded for a restart; the create record holds its id.")
	}
}

// refuseActive ends the leg when TerraDuckTel already has an active run on the
// workspace (apply only: a plan run changes nothing).
func (l *leg) refuseActive() *queue.Outcome {
	if !l.x.apply {
		return nil
	}
	runs, err := l.cl.ActiveRuns(l.ctx, l.plan.WorkspaceID)
	if err != nil {
		l.log("error", "TerraDuckTel could not be asked for the workspace's active runs; nothing was started.")
		out := l.end("failed", "could not check TerraDuckTel for active runs on the workspace; nothing was started", errText(err))
		return &out
	}
	if len(runs) == 0 {
		return nil
	}
	links := make([]string, 0, len(runs))
	for _, run := range runs {
		links = append(links, l.cl.RunURL(run.ID))
	}
	l.log("error", "The workspace already has an active run in TerraDuckTel; nothing was started: "+strings.Join(links, ", "))
	out := l.end("failed", fmt.Sprintf("workspace %s already has an active TerraDuckTel run (%s); nothing was started", l.plan.WorkspaceName, strings.Join(links, ", ")), "")
	return &out
}

// definite reports whether an error means the call changed nothing.
func definite(err error) bool {
	var api *tdt.APIError
	return errors.As(err, &api) && api.Status < 500
}

// classify wraps an error of a changing call: only a refusal (4xx) is "not
// applied"; anything else may have taken effect.
func classify(err error) error {
	if definite(err) {
		return err
	}
	return fmt.Errorf("%w: %w", runner.ErrMaybeApplied, err)
}

// maskedError keeps err for errors.Is/As but prints masked text, so what Env.Do
// records of a failed call cannot carry a secret the server echoed.
type maskedError struct {
	err  error
	mask func(string) string
}

func (e maskedError) Error() string { return e.mask(e.err.Error()) }
func (e maskedError) Unwrap() error { return e.err }

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// create makes sure the TerraDuckTel run was created exactly once.
func (l *leg) create() (string, *queue.Outcome) {
	req := tdt.RunRequest{Command: l.command(), Branch: l.plan.Branch}
	names := make([]string, 0, len(l.plan.Variables))
	for name := range l.plan.Variables {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		req.Variables = append(req.Variables, tdt.Variable{Key: name, Value: l.plan.Variables[name]})
	}
	secretNames := make([]string, 0, len(l.secrets))
	for _, v := range l.secrets {
		secretNames = append(secretNames, v.Key)
	}
	req.Variables = append(req.Variables, l.secrets...)
	intent := createIntent{Workspace: l.plan.WorkspaceID, Command: req.Command, Branch: req.Branch, Variables: append(names, secretNames...)}

	var ran bool
	var created tdt.Run
	op, err := l.env.Do(l.ctx, "create-run", l.createKey(), intent, func() (any, error) {
		ran = true
		ctx, cancel := context.WithTimeout(l.ctx, createTimeout)
		defer cancel()
		run, err := l.cl.CreateRun(ctx, l.plan.WorkspaceID, req)
		if err != nil {
			return nil, maskedError{err: classify(err), mask: l.mask}
		}
		created = run
		return createResult{RunID: run.ID}, nil
	})
	switch {
	case err == nil:
		runID := created.ID
		if !ran {
			var result createResult
			if json.Unmarshal(op.Result, &result) != nil {
				return "", l.unknownCreate("the create an earlier attempt recorded cannot be read")
			}
			runID = result.RunID
			l.log("info", "The TerraDuckTel run was created by an earlier attempt; it is not created again.")
		}
		if runID == "" {
			return "", l.unknownCreate("TerraDuckTel's answer to the create named no run")
		}
		return runID, nil
	case errors.Is(err, runner.ErrPreviouslyFailed):
		l.log("error", "An earlier attempt's request to create the run was refused.")
		out := l.end("failed", "an earlier attempt's request to create the TerraDuckTel run was refused; nothing was started", "")
		return "", &out
	case errors.Is(err, runner.ErrAmbiguous), errors.Is(err, runner.ErrMaybeApplied):
		return "", l.unknownCreate("the request to create the TerraDuckTel run got no complete answer")
	case ran && definite(err):
		l.log("error", "TerraDuckTel refused to create the run: "+errText(err))
		out := l.end("failed", "TerraDuckTel refused to create the run; nothing was started", errText(err))
		return "", &out
	}
	out := l.end("unknown", "could not record the create of the TerraDuckTel run", errText(err))
	return "", &out
}

// unknownCreate ends the leg unknown and names the active runs of the
// workspace that could be the one the create made.
func (l *leg) unknownCreate(why string) *queue.Outcome {
	short := why + ": the run may exist, so it was not created again and none is followed; a person has to decide"
	detail := "look at the workspace's runs in TerraDuckTel"
	if runs, err := l.cl.ActiveRuns(l.ctx, l.plan.WorkspaceID); err == nil && len(runs) > 0 {
		links := make([]string, 0, len(runs))
		for i, run := range runs {
			if i == 5 {
				break
			}
			links = append(links, l.cl.RunURL(run.ID))
		}
		detail = "active runs that could be the one it made: " + strings.Join(links, ", ")
	}
	l.log("error", short+" ("+detail+")")
	out := l.end("unknown", short, detail)
	return &out
}

func asErr(err error, target any) bool { return errors.As(err, target) }
