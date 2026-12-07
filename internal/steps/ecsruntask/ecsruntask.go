// Package ecsruntask is the "ecs-run-task" executor: it runs an ECS service's
// code once with another command (the usual use is a database migration before
// a deploy) and waits for the container to exit.
//
// The task definition is the one the plan pinned, the service's own revision. A
// group with a version gets a new revision with that version's image, built and
// registered the way ecs-deploy does (ecsdeploy.NextTaskDefinition), with the
// same tag-and-adopt rule after a register call that got no answer. The task is
// started with the service's cluster, network configuration, launch type or
// capacity provider strategy and platform version, the command as a container
// override, and tags (and a startedBy value) naming the run and the leg.
//
// A task is never started twice. A RunTask call whose answer never came, an
// operation an earlier attempt left intended, and a runner that died mid-wait
// are all settled by looking for the leg's task: one that exists is adopted and
// waited for; a start that may have happened and shows no task ends the leg
// unknown. A new task is started only when no earlier attempt ever intended to.
//
// The step succeeds when the named container exited with 0, the task was
// stopped only by its own containers or by this leg, and no other essential
// container ended in a way a stop signal does not explain. A stop signal
// explains exit code 143, and 137 without an out-of-memory reason; any other
// non-zero code of another essential container fails the step. A container
// that is not essential does not stop the task: the leg judges it as soon as
// it has an exit code, then stops the task. A task stopped by anything else fails the leg. A
// cancel or the timeout stops only a task nothing has asked to stop yet; a task
// already stopping is waited for and its own stop code and reason decide (this
// leg's stops are recognised by their reason, also after a takeover). The
// timeout counts from the task's start: the run-task answer, or an adopted
// task's createdAt. A task that stops without the container ever running has no
// exit code and fails with the stop reason. On failure the last 50 lines of the
// container's log are copied into the leg log when it uses the awslogs driver.
//
// IAM actions called: ecs:DescribeServices, ecs:DescribeTaskDefinition,
// ecs:ListTaskDefinitions, ecs:RegisterTaskDefinition (with ecs:TagResource),
// ecs:DeregisterTaskDefinition (only for a step with an entrypoint),
// ecs:RunTask, ecs:StopTask, ecs:ListTasks, ecs:DescribeTasks, iam:PassRole for
// the roles of the task definition, and logs:GetLogEvents.
//
// Log lines and outcomes name AWS failures by error code and request id; AWS
// error messages are not copied.
package ecsruntask

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/steps/ecsdeploy"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// ECSAPI is the part of the ECS client the step uses. *ecs.Client satisfies it.
type ECSAPI interface {
	DescribeServices(ctx context.Context, in *ecs.DescribeServicesInput, opts ...func(*ecs.Options)) (*ecs.DescribeServicesOutput, error)
	DescribeTaskDefinition(ctx context.Context, in *ecs.DescribeTaskDefinitionInput, opts ...func(*ecs.Options)) (*ecs.DescribeTaskDefinitionOutput, error)
	ListTaskDefinitions(ctx context.Context, in *ecs.ListTaskDefinitionsInput, opts ...func(*ecs.Options)) (*ecs.ListTaskDefinitionsOutput, error)
	RegisterTaskDefinition(ctx context.Context, in *ecs.RegisterTaskDefinitionInput, opts ...func(*ecs.Options)) (*ecs.RegisterTaskDefinitionOutput, error)
	DeregisterTaskDefinition(ctx context.Context, in *ecs.DeregisterTaskDefinitionInput, opts ...func(*ecs.Options)) (*ecs.DeregisterTaskDefinitionOutput, error)
	RunTask(ctx context.Context, in *ecs.RunTaskInput, opts ...func(*ecs.Options)) (*ecs.RunTaskOutput, error)
	StopTask(ctx context.Context, in *ecs.StopTaskInput, opts ...func(*ecs.Options)) (*ecs.StopTaskOutput, error)
	DescribeTasks(ctx context.Context, in *ecs.DescribeTasksInput, opts ...func(*ecs.Options)) (*ecs.DescribeTasksOutput, error)
	ListTasks(ctx context.Context, in *ecs.ListTasksInput, opts ...func(*ecs.Options)) (*ecs.ListTasksOutput, error)
}

// LogsAPI is the part of the CloudWatch Logs client the step uses to show the
// tail of a failed task's log. *cloudwatchlogs.Client satisfies it.
type LogsAPI interface {
	GetLogEvents(ctx context.Context, in *cloudwatchlogs.GetLogEventsInput, opts ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.GetLogEventsOutput, error)
}

// Clients are the AWS clients for one account and region.
type Clients struct {
	ECS  ECSAPI
	Logs LogsAPI
}

// NewClients builds the SDK clients over cfg. When o names an endpoint (a
// local emulator) every client is pointed at it.
func NewClients(cfg aws.Config, o awsx.Options) Clients {
	var endpoint *string
	if o.EndpointURL != "" {
		endpoint = aws.String(o.EndpointURL)
	}
	return Clients{
		ECS: ecs.NewFromConfig(cfg, func(opts *ecs.Options) {
			if endpoint != nil {
				opts.BaseEndpoint = endpoint
			}
		}),
		Logs: cloudwatchlogs.NewFromConfig(cfg, func(opts *cloudwatchlogs.Options) {
			if endpoint != nil {
				opts.BaseEndpoint = endpoint
			}
		}),
	}
}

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

// Deps are what the executor needs from the outside.
type Deps struct {
	// AWS returns an SDK configuration with the deployment credentials of an
	// account. session names the assumed role session.
	AWS func(ctx context.Context, accountID, region, session string) (aws.Config, error)
	// Clients builds the AWS clients; nil means NewClients(cfg, Options).
	Clients func(cfg aws.Config) Clients
	// LogsClient builds the Logs client for the region a container's awslogs
	// options name when it is not the service's; nil means a real client.
	LogsClient     func(cfg aws.Config, region string) LogsAPI
	Options        awsx.Options
	PollEvery      time.Duration // default 5s
	DefaultTimeout time.Duration // default 15m
	Clock          Clock         // nil means real time
}

// Result is the leg's result.
type Result struct {
	TaskDefinition string `json:"task_definition,omitempty"`
	TaskARN        string `json:"task_arn,omitempty"`
	// Adopted says the revision was registered by an earlier attempt.
	Adopted  bool   `json:"adopted,omitempty"`
	ExitCode *int32 `json:"exit_code,omitempty"`
}

// progress is the leg's checkpoint: what a takeover must not make again.
type progress struct {
	TaskDefinition string `json:"task_definition,omitempty"`
	TaskARN        string `json:"task_arn,omitempty"`
	// StartedAt is when the task was started (the run-task answer, or an adopted
	// task's createdAt): the timeout counts from it, also after a takeover. It is
	// only ever saved together with TaskARN.
	StartedAt time.Time `json:"started_at,omitzero"`
	// RegisteredOneOff says TaskDefinition is a revision this leg registered (or
	// adopted) for the step's entrypoint, so whoever ends the leg deregisters it.
	RegisteredOneOff bool `json:"registered_one_off,omitempty"`
}

const (
	sessionPrefix    = "yumdrake-runner-run-"
	opRegister       = "register-task-definition"
	opRunTask        = "run-task"
	opStopTask       = "stop-task"
	findAttempts     = 4
	readFailureLimit = 2 * time.Minute
	stopGrace        = 3 * time.Minute
	maxListPages     = 10
	// LogTailLines is how many lines of a failed task's log the leg log shows.
	LogTailLines = 50
	maxLineBytes = 1000
	// logSettle is the wait between a task stopping and the read of its log: the
	// log driver delivers a little behind the container.
	logSettle = 2 * time.Second
)

type executor struct{ d Deps }

// New returns the "ecs-run-task" executor.
func New(d Deps) runner.Executor {
	if d.Clients == nil {
		options := d.Options
		d.Clients = func(cfg aws.Config) Clients { return NewClients(cfg, options) }
	}
	if d.LogsClient == nil {
		options := d.Options
		d.LogsClient = func(cfg aws.Config, region string) LogsAPI {
			return cloudwatchlogs.NewFromConfig(cfg, func(o *cloudwatchlogs.Options) {
				o.Region = region
				if options.EndpointURL != "" {
					o.BaseEndpoint = aws.String(options.EndpointURL)
				}
			})
		}
	}
	if d.PollEvery <= 0 {
		d.PollEvery = 5 * time.Second
	}
	if d.DefaultTimeout <= 0 {
		d.DefaultTimeout = 15 * time.Minute
	}
	if d.Clock == nil {
		d.Clock = realClock{}
	}
	return &executor{d: d}
}

// leg is one execution of the step.
type leg struct {
	x       *executor
	ctx     context.Context
	env     runner.Env
	task    queue.Claimed
	m       manifest.Manifest
	service manifest.Service
	plan    manifest.StepPlan
	ref     awsx.ECSServiceRef
	cl      Clients
	cfg     aws.Config
	// startedAt is when the task was started, by this attempt or an earlier one;
	// zero until a task exists (and then the wait takes the task's createdAt).
	startedAt time.Time
	// oneOff is set while the leg holds a revision it registered for the step's
	// entrypoint and has not deregistered it yet.
	oneOff  bool
	ops     []store.Op
	timeout time.Duration

	res Result
}

// startedBy is the startedBy value of the leg's task: the run and the leg.
func startedBy(run, legID int64) string {
	return "yumdrake-run-" + strconv.FormatInt(run, 10) + "-leg-" + strconv.FormatInt(legID, 10)
}

// stampTags are the tags of the leg's task, the same keys the revision it
// registers carries.
func stampTags(run, legID int64, step string) []ecstypes.Tag {
	return []ecstypes.Tag{
		{Key: aws.String(ecsdeploy.TagRun), Value: aws.String(strconv.FormatInt(run, 10))},
		{Key: aws.String(ecsdeploy.TagLeg), Value: aws.String(strconv.FormatInt(legID, 10))},
		{Key: aws.String("yumdrake:step"), Value: aws.String(step)},
	}
}

// Execute runs the step for one service.
func (x *executor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	l := &leg{x: x, ctx: ctx, env: env, task: task, timeout: x.d.DefaultTimeout}
	if task.Step != nil && task.Step.Timeout > 0 {
		l.timeout = task.Step.Timeout
	}
	found := json.Unmarshal(task.Run.Manifest, &l.m) == nil
	if found {
		found = false
		for _, s := range l.m.Services {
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
	if l.plan.Unreadable || len(l.plan.Command) == 0 || l.plan.Container == "" || l.plan.TaskDefinition == "" {
		env.Log("error", "The run's plan has no usable entry for this step.")
		return l.end("failed", "the run's plan has no usable entry for this step", "")
	}
	ref, err := awsx.ParseECSService(l.service.ECSService)
	if err != nil {
		env.Log("error", "The service identifier in the manifest is not usable.")
		return l.end("failed", "the service identifier in the manifest is not usable", "")
	}
	l.ref = ref

	l.ops, err = env.Ops(ctx)
	if err != nil {
		env.Log("error", "The leg's earlier operations could not be read.")
		return l.end("unknown", "could not read the leg's earlier operations", resolve.ErrorDetail("reading operations", err))
	}
	var saved progress
	if _, err := env.Resume(&saved); err != nil {
		env.Log("error", "The leg's saved progress could not be read.")
		return l.end("unknown", "could not read the leg's saved progress", resolve.ErrorDetail("reading progress", err))
	}
	if len(l.ops) == 0 && saved.TaskARN == "" && env.CancelRequested(ctx) {
		env.Log("warn", "Cancelled before anything was started.")
		return l.end("cancelled", "cancelled before the task was started", "")
	}

	cfg, err := x.d.AWS(ctx, task.Run.AWSAccount, ref.Region, sessionPrefix+strconv.FormatInt(task.Run.ID, 10))
	if err != nil {
		env.Log("error", fmt.Sprintf("Could not get credentials for account %s.", task.Run.AWSAccount))
		return l.end("failed", "could not get credentials for account "+task.Run.AWSAccount, resolve.ErrorDetail("sign-in", err))
	}
	l.cfg = cfg
	l.cl = x.d.Clients(cfg)
	if saved.TaskARN != "" {
		l.startedAt = saved.StartedAt
	}

	l.res.TaskDefinition, l.res.TaskARN = saved.TaskDefinition, saved.TaskARN
	l.oneOff = saved.RegisteredOneOff
	if l.res.TaskDefinition == "" {
		if out := l.settleTaskDefinition(); out != nil {
			return *out
		}
		if out := l.checkpoint(); out != nil {
			return *out
		}
	}
	if l.res.TaskARN == "" {
		if out := l.start(); out != nil {
			return *out
		}
		if out := l.checkpoint(); out != nil {
			return *out
		}
	} else {
		l.env.Log("info", "Following the task an earlier attempt started: "+taskID(l.res.TaskARN)+".")
	}
	return l.wait()
}

func (l *leg) checkpoint() *queue.Outcome {
	if err := l.env.Checkpoint(l.ctx, progress{TaskDefinition: l.res.TaskDefinition, TaskARN: l.res.TaskARN, StartedAt: l.startedAt, RegisteredOneOff: l.oneOff}); err != nil {
		l.env.Log("error", "Progress could not be saved.")
		return l.stopped("unknown", "could not save progress", resolve.ErrorDetail("saving progress", err))
	}
	return nil
}

// --- errors and changes through Env.Do ----------------------------------------------

func codeOf(err error) string {
	if code := resolve.ErrorCode(err); code != "" {
		return code
	}
	return "RequestFailed"
}

// isThrottle reports whether err is AWS asking the caller to slow down. ECS
// answers that with HTTP 400, so it is retried, never taken as a refusal.
func isThrottle(err error) bool {
	_, throttled := retry.DefaultThrottleErrorCodes[resolve.ErrorCode(err)]
	return throttled
}

// isRefusal reports whether err is an HTTP 4xx answer: AWS looked at the
// request and said no.
func isRefusal(err error) bool {
	if isThrottle(err) {
		return false
	}
	var response *awshttp.ResponseError
	if !errors.As(err, &response) {
		return false
	}
	status := response.HTTPStatusCode()
	return status >= 400 && status < 500 && status != http.StatusRequestTimeout
}

func (l *leg) callContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(l.ctx, resolve.CallTimeout)
}

// attempt is one call of Env.Do.
type attempt struct {
	err    error // from Do
	fnRan  bool
	fnErr  error // what fn returned, nil on success
	refuse bool  // fnErr is a definite refusal
	result []byte
}

// once makes one change through Env.Do.
func (l *leg) once(name, key string, intent any, call func(ctx context.Context) (any, error)) attempt {
	var a attempt
	op, err := l.env.Do(l.ctx, name, key, intent, func() (any, error) {
		a.fnRan = true
		callCtx, cancel := l.callContext()
		defer cancel()
		result, err := call(callCtx)
		if err != nil {
			a.fnErr = err
			if isRefusal(err) && l.ctx.Err() == nil {
				a.refuse = true
				return nil, err
			}
			return nil, fmt.Errorf("%w: no answer: %w", runner.ErrMaybeApplied, err)
		}
		return result, nil
	})
	a.err, a.result = err, op.Result
	return a
}

// refused turns a failed change into an outcome; nil means it went through.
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

func (l *leg) opFor(key string) (store.Op, bool) {
	for _, op := range l.ops {
		if op.Key == key {
			return op, true
		}
	}
	return store.Op{}, false
}

func (l *leg) hasOp(name string) bool {
	for _, op := range l.ops {
		if op.Name == name {
			return true
		}
	}
	return false
}

func (l *leg) stopped(state, short, detail string) *queue.Outcome {
	out := l.end(state, short, detail)
	return &out
}

func (l *leg) end(state, short, detail string) queue.Outcome {
	// The revision is only needed to start the task. An unknown end before any
	// task is known keeps it, since a takeover may still have to start or find
	// the task; every other end leaves nothing that needs it.
	if l.oneOff && (state != "unknown" || l.res.TaskARN != "") {
		l.deregisterOneOff()
	}
	out := queue.Outcome{State: state, FailureShort: short, FailureDetail: detail}
	if l.res != (Result{}) {
		out.Result, _ = json.Marshal(l.res)
	}
	if state == "succeeded" {
		// The task this leg followed to its end, and how the chosen container
		// ended: what was found, also when an earlier attempt started the task.
		out.Outputs = map[string]string{"task_id": taskID(l.res.TaskARN), "exit_code": ""}
		if l.res.ExitCode != nil {
			out.Outputs["exit_code"] = strconv.Itoa(int(*l.res.ExitCode))
		}
	}
	return out
}

func (l *leg) readFailed(what, api string, err error) *queue.Outcome {
	code := codeOf(err)
	l.env.Log("error", fmt.Sprintf("The state needed for %s could not be read (%s).", what, code))
	state := "failed"
	if l.ctx.Err() != nil {
		state = "unknown"
	}
	return l.stopped(state, "could not read "+what+": "+code, resolve.ErrorDetail(api, err))
}

// taskID is the last part of a task ARN.
func taskID(arn string) string { return arn[strings.LastIndexByte(arn, '/')+1:] }

// Aliases of the runner's contract errors, for the switches in start.go.
var (
	runnerAmbiguous        = runner.ErrAmbiguous
	runnerPreviouslyFailed = runner.ErrPreviouslyFailed
)
