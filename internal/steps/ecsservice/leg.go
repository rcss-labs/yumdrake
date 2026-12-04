// Package ecsservice holds the four step actions that act on an ECS service
// without deploying a version, and what they share: ecs-restart (a new
// deployment of the same task definition), verify (wait until the service has
// been healthy for a while), ecs-shutdown (record the task count and the auto
// scaling, scale to zero) and ecs-resume (put them back).
//
// Every change goes through Env.Do under a name that is not "update-service"
// or "put-config", so none of these runs is offered a Restore. After a crash an
// executor finds out what happened by asking AWS, as ecsdeploy does: an
// intended change whose result was never recorded is looked for in the live
// state, and made again only when it is not there. A change that may have been
// applied never ends a leg "failed" (its locks would be released); a 4xx answer
// is a definite refusal.
//
// Log lines and outcomes name AWS failures by error code and request id; AWS
// error messages are not copied.
//
// IAM actions called: ecs:DescribeServices, ecs:UpdateService, ecs:ListTasks,
// ecs:DescribeTasks, ecs:TagResource, ecs:UntagResource and
// ecs:ListTagsForResource (on the service), application-autoscaling:
// DescribeScalableTargets and RegisterScalableTarget, and
// elasticloadbalancing:DescribeTargetHealth.
package ecsservice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	aas "github.com/aws/aws-sdk-go-v2/service/applicationautoscaling"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/hostrules"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/steps/resumestate"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// Operation names. None of them is "update-service" or "put-config".
const (
	opForceNewDeployment = "force-new-deployment"
	opSaveResumeState    = "save-resume-state"
	opLowerScaling       = "lower-scaling"
	opSetDesiredCount    = "set-desired-count"
	opRestoreScaling     = "restore-scaling"
	opClearResumeState   = "clear-resume-state"
	opSetScaling         = "set-scaling"
	opTightenScaling     = "set-scaling-tighten"
)

const (
	sessionPrefix  = "yumdrake-runner-run-"
	maxTaskPages   = 10
	clockSkew      = time.Minute
	verifyStableIn = 30 * time.Second // default stable_for of a verify step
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

// Deps are what the executors need from the outside.
type Deps struct {
	// AWS returns an SDK configuration with the deployment credentials of an
	// account. session names the assumed role session.
	AWS func(ctx context.Context, accountID, region, session string) (aws.Config, error)
	// Clients builds the AWS clients; nil means NewClients(cfg, Options).
	Clients        func(cfg aws.Config) Clients
	Options        awsx.Options
	PollEvery      time.Duration // default 5s
	DefaultTimeout time.Duration // default 15m
	// StableFor is how long a restart or resume must look complete before it is
	// reported; default 15s, as for ecs-deploy. verify has its own stable_for.
	StableFor time.Duration
	Clock     Clock // nil means real time

	// VerifyURLDeny and VerifyURLAllow are the operator's limits on the URLs a
	// verify step may call (YUMDRAKE_VERIFY_URL_DENY and _ALLOW), on top of the
	// built-in refusals. A URL whose host name matches a deny entry, or whose
	// connected address lies in a deny CIDR, is refused at once. When
	// VerifyURLAllow is not empty only a host name that matches it, or an
	// address inside one of its CIDRs, is allowed. Deny wins over allow.
	VerifyURLDeny, VerifyURLAllow hostrules.Rules

	// urlNet is how verify reaches a URL. It is not exported and never set by
	// configuration: only tests in this package change it.
	urlNet urlNetwork
}

// Result is the leg's result.
type Result struct {
	DeploymentID string `json:"deployment_id,omitempty"` // restart: the deployment it created or adopted
	Adopted      bool   `json:"adopted,omitempty"`
	Count        int32  `json:"count,omitempty"` // shutdown: the count recorded; resume: the count it put back
}

type executor struct {
	d       Deps
	changes bool // the action changes the service; a cancel before its first change ends the leg cancelled
	run     func(*leg) queue.Outcome
}

func newExecutor(d Deps, changes bool, run func(*leg) queue.Outcome) runner.Executor {
	if d.Clients == nil {
		options := d.Options
		d.Clients = func(cfg aws.Config) Clients { return NewClients(cfg, options) }
	}
	if d.PollEvery <= 0 {
		d.PollEvery = 5 * time.Second
	}
	if d.StableFor <= 0 {
		d.StableFor = 15 * time.Second
	}
	if d.DefaultTimeout <= 0 {
		d.DefaultTimeout = 15 * time.Minute
	}
	if d.Clock == nil {
		d.Clock = realClock{}
	}
	return &executor{d: d, changes: changes, run: run}
}

// leg is one execution of a step.
type leg struct {
	x       *executor
	ctx     context.Context
	env     runner.Env
	task    queue.Claimed
	service manifest.Service
	ref     awsx.ECSServiceRef
	cl      Clients
	step    spec.Step // the step's parameters, from the run's job snapshot
	// plan is what the plan resolved for the step on this service (placeholders
	// filled in); the zero value when the manifest has none.
	plan    manifest.StepPlan
	ops     []store.Op
	timeout time.Duration
	// probe is the URL check of a verify step; urlOnly says the service has no
	// ECS fields, so the URL is all there is to check.
	probe   *urlProbe
	urlOnly bool

	res          Result
	cancelLogged bool
	// pending names the operations an earlier attempt left intended and this
	// attempt has not yet reconciled against AWS.
	pending map[string]bool
}

// Execute runs the step for one service.
func (x *executor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	l := &leg{x: x, ctx: ctx, env: env, task: task, timeout: x.d.DefaultTimeout}
	if task.Step != nil && task.Step.Timeout > 0 {
		l.timeout = task.Step.Timeout
	}
	if task.Step != nil {
		l.step = stepParameters(task.Run.JobSnapshot, task.Step.Name)
	}

	var m manifest.Manifest
	found := json.Unmarshal(task.Run.Manifest, &m) == nil
	if found {
		found = false
		for _, s := range m.Services {
			if s.Name == task.Leg.Service {
				l.service, found = s, true
				break
			}
		}
	}
	if !found {
		env.Log("error", "The run's manifest has no entry for this service.")
		return l.end("failed", "the run's manifest has no entry for this service", "")
	}
	if task.Step != nil {
		for _, planned := range l.service.Steps {
			if planned.Name == task.Step.Name {
				l.plan = planned
			}
		}
	}
	if task.Step != nil && task.Step.Use == "verify" {
		if out := l.prepareURL(); out != nil {
			return *out
		}
	}
	if l.urlOnly {
		// A service without ECS fields has nothing in ECS to read: the URL is the whole check.
		l.pending = map[string]bool{}
		return x.run(l)
	}
	ref, err := awsx.ParseECSService(l.service.ECSService)
	if err != nil {
		env.Log("error", "The service identifier in the manifest is not usable.")
		return l.end("failed", "the service identifier in the manifest is not usable", "")
	}
	l.ref = ref

	l.pending = map[string]bool{}
	var ops []store.Op
	if x.changes { // a step that changes nothing has no operations and holds no locks
		ops, err = env.Ops(ctx)
		if err != nil {
			env.Log("error", "The leg's earlier operations could not be read.")
			return l.end("unknown", "could not read the leg's earlier operations", resolve.ErrorDetail("reading operations", err))
		}
	}
	l.ops = ops
	for _, op := range ops {
		if op.State == "intended" {
			l.pending[op.Name] = true
		}
	}
	if x.changes && len(ops) == 0 && env.CancelRequested(ctx) {
		env.Log("warn", "Cancelled before anything was changed.")
		return l.end("cancelled", "cancelled before the service was changed", "")
	}

	cfg, err := x.d.AWS(ctx, task.Run.AWSAccount, ref.Region, sessionPrefix+strconv.FormatInt(task.Run.ID, 10))
	if err != nil {
		env.Log("error", fmt.Sprintf("Could not get credentials for account %s.", task.Run.AWSAccount))
		return l.end("failed", "could not get credentials for account "+task.Run.AWSAccount, resolve.ErrorDetail("sign-in", err))
	}
	l.cl = x.d.Clients(cfg)
	return x.run(l)
}

// stepParameters finds the step in the run's job snapshot. A snapshot or step
// that cannot be read leaves every parameter at its default.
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

// --- reads ------------------------------------------------------------------------

// callContext bounds one AWS call, so a stalled connection cannot hold the leg.
func (l *leg) callContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(l.ctx, resolve.CallTimeout)
}

// describe reads the service. withTags also asks for its tags, which needs
// ecs:ListTagsForResource.
func (l *leg) describe(withTags bool) (ecstypes.Service, error) {
	callCtx, cancel := l.callContext()
	defer cancel()
	in := &ecs.DescribeServicesInput{Cluster: aws.String(l.ref.Cluster), Services: []string{l.ref.Service}}
	if withTags {
		in.Include = []ecstypes.ServiceField{ecstypes.ServiceFieldTags}
	}
	out, err := l.cl.ECS.DescribeServices(callCtx, in)
	if err != nil {
		return ecstypes.Service{}, err
	}
	for _, s := range out.Services {
		if aws.ToString(s.ServiceName) == l.ref.Service || aws.ToString(s.ServiceArn) == l.service.ECSService || len(out.Services) == 1 {
			return s, nil
		}
	}
	return ecstypes.Service{}, errors.New("the service was not in the answer")
}

// readScaling returns the scaling of the service's scalable target, nil when it
// has none.
func (l *leg) readScaling() (*resumestate.Scaling, error) {
	callCtx, cancel := l.callContext()
	defer cancel()
	out, err := l.cl.Scaling.DescribeScalableTargets(callCtx, &aas.DescribeScalableTargetsInput{
		ServiceNamespace:  resumestate.ScalableNamespace,
		ScalableDimension: resumestate.ScalableDimension,
		ResourceIds:       []string{resumestate.ScalableTargetID(l.ref)},
	})
	if err != nil {
		return nil, err
	}
	for _, t := range out.ScalableTargets {
		if aws.ToString(t.ResourceId) == resumestate.ScalableTargetID(l.ref) {
			s := resumestate.ScalingOf(t)
			return &s, nil
		}
	}
	return nil, nil
}

// savedRecord is the decoded yumdrake:resume tag of svc: nil when there is
// none, an error when the value cannot be read.
func savedRecord(svc ecstypes.Service) (*resumestate.Record, error) {
	for _, t := range svc.Tags {
		if aws.ToString(t.Key) != resumestate.ResumeTagKey {
			continue
		}
		r, err := resumestate.DecodeRecord(aws.ToString(t.Value))
		if err != nil {
			return nil, err
		}
		return &r, nil
	}
	return nil, nil
}

func hasResumeTag(svc ecstypes.Service) bool {
	for _, t := range svc.Tags {
		if aws.ToString(t.Key) == resumestate.ResumeTagKey {
			return true
		}
	}
	return false
}

func tagValue(svc ecstypes.Service, key string) string {
	for _, t := range svc.Tags {
		if aws.ToString(t.Key) == key {
			return aws.ToString(t.Value)
		}
	}
	return ""
}

// stoppedTasks returns the tasks the deployment started (all the service's tasks
// when deploymentID is empty) that stopped at or after since, newest first. unread describes a failed read, in which case the round
// must not count towards a stable window.
func (l *leg) stoppedTasks(deploymentID string, since time.Time) (tasks []ecstypes.Task, unread string, cause error) {
	var arns []string
	var token *string
	for page := 0; page < maxTaskPages; page++ {
		callCtx, cancel := l.callContext()
		in := &ecs.ListTasksInput{
			Cluster: aws.String(l.ref.Cluster), ServiceName: aws.String(l.ref.Service),
			DesiredStatus: ecstypes.DesiredStatusStopped, NextToken: token,
		}
		list, err := l.cl.ECS.ListTasks(callCtx, in)
		cancel()
		if err != nil {
			return nil, resolve.ErrorDetail("ecs:ListTasks", err), err
		}
		arns = append(arns, list.TaskArns...)
		if token = list.NextToken; token == nil {
			break
		}
	}
	for chunk := range slices.Chunk(arns, 100) {
		callCtx, cancel := l.callContext()
		out, err := l.cl.ECS.DescribeTasks(callCtx, &ecs.DescribeTasksInput{Cluster: aws.String(l.ref.Cluster), Tasks: chunk})
		cancel()
		if err != nil {
			return nil, resolve.ErrorDetail("ecs:DescribeTasks", err), err
		}
		for _, t := range out.Tasks {
			// ListTasks cannot combine a service name with a startedBy filter, so the
			// deployment's tasks are picked out here.
			if deploymentID != "" && aws.ToString(t.StartedBy) != deploymentID {
				continue
			}
			if t.StoppedAt != nil && t.StoppedAt.Before(since) {
				continue
			}
			tasks = append(tasks, t)
		}
	}
	sort.SliceStable(tasks, func(i, j int) bool {
		a, b := tasks[i].StoppedAt, tasks[j].StoppedAt
		switch {
		case a == nil:
			return false
		case b == nil:
			return true
		}
		return a.After(*b)
	})
	return tasks, "", nil
}

// --- changes through Env.Do ---------------------------------------------------------

// attempt is one call of Env.Do.
type attempt struct {
	err    error // from Do
	fnRan  bool
	fnErr  error // what fn returned, nil on success
	refuse bool  // fnErr is a definite refusal
	op     store.Op
}

// once makes one change through Env.Do. call is the AWS call; it runs under the
// per-call timeout.
func (l *leg) once(name, key string, intent any, call func(ctx context.Context) (any, error)) attempt {
	var a attempt
	op, err := l.env.Do(l.ctx, name, key, intent, func() (any, error) {
		a.fnRan = true
		callCtx, cancel := l.callContext()
		defer cancel()
		result, err := call(callCtx)
		if err != nil {
			return nil, l.classify(&a, err)
		}
		return result, nil
	})
	a.err, a.op = err, op
	if a.refuse && l.ctx.Err() != nil {
		a.refuse = false
	}
	return a
}

// classify marks a call's error as a refusal (HTTP 4xx: AWS looked at the
// request and said no) or wraps it as maybe applied.
func (l *leg) classify(a *attempt, err error) error {
	if isRefusal(err) {
		a.fnErr, a.refuse = err, true
		return err
	}
	a.fnErr = fmt.Errorf("%w: no answer: %w", runner.ErrMaybeApplied, err)
	return a.fnErr
}

// isRefusal reports whether err is an HTTP 4xx answer.
func isRefusal(err error) bool {
	var response *awshttp.ResponseError
	if !errors.As(err, &response) {
		return false
	}
	status := response.HTTPStatusCode()
	return status >= 400 && status < 500 && status != http.StatusRequestTimeout
}

// isThrottle reports whether err is AWS asking the caller to slow down. ECS and
// ELB answer that with HTTP 400, so on a read it must be retried, not taken as a
// refusal. The codes are the AWS SDK's own list of throttle codes.
func isThrottle(err error) bool {
	_, throttled := retry.DefaultThrottleErrorCodes[resolve.ErrorCode(err)]
	return throttled
}

// refused turns a failed attempt into an outcome; nil means it went through.
// label is what the change is called in text ("update"), api the AWS operation.
func (l *leg) refused(a attempt, label, api string) *queue.Outcome {
	switch {
	case a.err == nil:
		return nil
	case errors.Is(a.err, runner.ErrPreviouslyFailed):
		l.env.Log("error", fmt.Sprintf("An earlier attempt's %s was refused and is not repeated.", label))
		return l.stopped("failed", fmt.Sprintf("an earlier attempt's %s was refused", label), "")
	case a.refuse:
		code := codeOf(a.fnErr)
		l.env.Log("error", fmt.Sprintf("%s was refused (%s).", api, code))
		return l.stopped("failed", code+" on "+api, resolve.ErrorDetail(api, a.fnErr))
	case !a.fnRan:
		l.env.Log("error", fmt.Sprintf("The %s could not be recorded.", label))
		return l.stopped("unknown", "could not record the "+label, resolve.ErrorDetail("recording the "+label, a.err))
	default:
		l.env.Log("error", fmt.Sprintf("It is not known whether the %s went through.", label))
		return l.stopped("unknown", "could not confirm the "+label, resolve.ErrorDetail(api, a.err))
	}
}

// ensure makes one change that is safe to repeat. needed reads the live state
// and says whether the change is still to be made: it is asked before the first
// attempt (the change may already be in place) and again when an earlier
// attempt left the change intended and unrecorded, in which case the change is
// repeated under a retry key only if the live state still lacks it.
func (l *leg) ensure(name, label, api string, intent any, needed func() (bool, error), call func(ctx context.Context) (any, error)) *queue.Outcome {
	key := name + ":" + strconv.FormatInt(l.task.Leg.ID, 10)
	todo, err := needed()
	if err != nil {
		return l.readFailed(label, api, err)
	}
	if !todo {
		delete(l.pending, name)
		l.env.Log("info", "The "+label+" is already in place.")
		return nil
	}
	a := l.once(name, key, intent, call)
	if errors.Is(a.err, runner.ErrAmbiguous) {
		todo, err = needed()
		if err != nil {
			return l.readFailed("interrupted "+label, api, err)
		}
		delete(l.pending, name)
		if !todo {
			l.env.Log("ok", "An earlier attempt's "+label+" is in place.")
			return nil
		}
		a = l.once(name, fmt.Sprintf("%s:retry-%d", key, l.task.Leg.Attempt), intent, call)
	}
	if out := l.refused(a, label, api); out != nil {
		return out
	}
	if a.fnRan {
		l.env.Log("info", "Done: "+label+".")
	} else {
		l.env.Log("info", "An earlier attempt did the "+label+".")
	}
	return nil
}

func (l *leg) readFailed(what, api string, err error) *queue.Outcome {
	code := codeOf(err)
	l.env.Log("error", fmt.Sprintf("The state needed for the %s could not be read (%s).", what, code))
	state := "failed"
	if l.ctx.Err() != nil {
		state = "unknown"
	}
	return l.stopped(state, "could not read the service's state: "+code, resolve.ErrorDetail(api, err))
}

// --- helpers ----------------------------------------------------------------------

// opTime is when the operation with this name was first recorded, or the zero
// time when there is none.
func (l *leg) opTime(name string) time.Time {
	for _, op := range l.ops {
		if op.Name == name {
			return op.At
		}
	}
	return time.Time{}
}

func (l *leg) hasOp(name string) bool {
	for _, op := range l.ops {
		if op.Name == name {
			return true
		}
	}
	return false
}

// noteCancel logs once that a cancel was asked for; it changes nothing.
func (l *leg) noteCancel() {
	if l.cancelLogged || !l.env.CancelRequested(l.ctx) {
		return
	}
	l.cancelLogged = true
	l.env.Log("warn", "a cancel was requested; finishing so the outcome is known")
}

func (l *leg) checkpoint(v any) *queue.Outcome {
	if err := l.env.Checkpoint(l.ctx, v); err != nil {
		l.env.Log("error", "Progress could not be saved.")
		return l.stopped("unknown", "could not save progress", resolve.ErrorDetail("saving progress", err))
	}
	return nil
}

func codeOf(err error) string {
	if code := resolve.ErrorCode(err); code != "" {
		return code
	}
	return "RequestFailed"
}

func (l *leg) stopped(state, short, detail string) *queue.Outcome {
	out := l.end(state, short, detail)
	return &out
}

// end builds the outcome. A failure that leaves an earlier attempt's change
// unresolved is reported unknown: failing would release the run's locks over a
// change that may be in place.
func (l *leg) end(state, short, detail string) queue.Outcome {
	if state == "failed" && len(l.pending) > 0 {
		state = "unknown"
	}
	out := queue.Outcome{State: state, FailureShort: short, FailureDetail: detail}
	if l.res != (Result{}) {
		out.Result, _ = json.Marshal(l.res)
	}
	return out
}

func (l *leg) interrupted() queue.Outcome {
	l.env.Log("warn", "Stopped while waiting; the outcome is not known.")
	return l.end("unknown", "stopped while waiting for the service", "")
}
