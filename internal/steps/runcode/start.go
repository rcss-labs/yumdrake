package runcode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

// attempt is one call of Env.Do.
type attempt struct {
	err    error // from Do
	fnRan  bool
	fnErr  error // what fn returned, nil on success
	refuse bool  // fnErr is a definite refusal
	op     []byte
}

// once makes one change through Env.Do. A 4xx answer is a refusal; any other
// error leaves the change maybe applied.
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
	a.err, a.op = err, op.Result
	return a
}

// isThrottle reports whether err is AWS asking the caller to slow down. ECS
// answers that with HTTP 400, so it is retried, never taken as a refusal.
func isThrottle(err error) bool {
	_, throttled := retry.DefaultThrottleErrorCodes[resolve.ErrorCode(err)]
	return throttled
}

// refusedStart turns a failed change into an outcome.
func (l *leg) refusedStart(a attempt, label, api string) *queue.Outcome {
	var out queue.Outcome
	switch {
	case errors.Is(a.err, runner.ErrPreviouslyFailed):
		l.env.Log("error", fmt.Sprintf("An earlier attempt's request to %s was refused and is not repeated.", label))
		out = end("failed", fmt.Sprintf("an earlier attempt's request to %s was refused", label), "")
	case a.refuse:
		code := codeOf(a.fnErr)
		l.env.Log("error", fmt.Sprintf("%s was refused (%s)%s.", api, code, l.pl.where()))
		out = end("failed", code+" on "+api+l.pl.where(), resolve.ErrorDetail(api, a.fnErr)+l.passRoleHint(api))
	case !a.fnRan:
		l.env.Log("error", fmt.Sprintf("The request to %s could not be recorded.", label))
		out = end("unknown", "could not record the request to "+label, resolve.ErrorDetail("recording the request", a.err))
	default:
		l.env.Log("error", fmt.Sprintf("It is not known whether the request to %s went through.", label))
		out = end("unknown", "could not confirm the request to "+label, resolve.ErrorDetail(api, a.err))
	}
	return &out
}

// opFor returns the recorded operation with this key, if any.
func (l *leg) opFor(key string) (opRecord, bool) {
	for _, op := range l.ops {
		if op.Key == key {
			return op, true
		}
	}
	return opRecord{}, false
}

// runTaskResult is what the run-task operation records.
type runTaskResult struct {
	TaskARN string `json:"task_arn,omitempty"`
	// Failure is ECS's reason when it started no task.
	Failure string `json:"failure,omitempty"`
}

// startOrAdopt returns the ARN of the task of this Spot attempt: the one an
// earlier attempt of this leg started (found by its startedBy value, never by
// tag, and whether it is still running or already stopped), or a new one.
func (l *leg) startOrAdopt(spot int, inputs []input, vars []Var) (string, *queue.Outcome) {
	l.res.Tasks = spot + 1
	by := startedBy(l.task.Run.ID, l.task.Leg.ID, l.phase, l.task.Leg.Try, spot)
	key := fmt.Sprintf("%s:%d:%d", opRunTask, l.task.Leg.ID, spot) + l.tryTag()

	task, err := l.findTask(by)
	if err != nil {
		return "", l.readFailed("the task", "ecs:ListTasks", err)
	}
	if task != nil {
		l.env.Log("info", "Found the task an earlier attempt started; waiting for it.")
		return aws.ToString(task.TaskArn), nil
	}
	if op, ok := l.opFor(key); ok {
		switch op.State {
		case "done":
			var done runTaskResult
			_ = json.Unmarshal(op.Result, &done)
			if done.TaskARN != "" {
				l.env.Log("info", "An earlier attempt started the task; waiting for it.")
				return done.TaskARN, nil
			}
			return "", l.notStarted(done.Failure)
		case "failed":
			l.env.Log("error", "An earlier attempt's request to start the task was refused and is not repeated.")
			out := end("failed", "an earlier attempt's request to start the task was refused", "")
			return "", &out
		default: // intended: the call may or may not have gone out
			return l.settle(by)
		}
	}
	if l.env.CancelRequested(l.ctx) {
		l.env.Log("warn", "Cancelled before the task was started.")
		out := end("cancelled", "cancelled before the code was started", "")
		return "", &out
	}

	definition, out := l.taskDefinition(spot)
	if out != nil {
		return "", out
	}
	prep, out := l.prepare(spot, inputs, vars)
	if out != nil {
		return "", out
	}
	// What the kept paths hold now and the start time must outlive this attempt
	// before a task exists.
	if out := l.markKeeps(); out != nil {
		return "", out
	}
	if out := l.checkpoint(); out != nil {
		return "", out
	}
	public := ecstypes.AssignPublicIpDisabled
	if l.pl.assignPublicIP {
		public = ecstypes.AssignPublicIpEnabled
	}
	var started runTaskResult
	call := func(ctx context.Context) (any, error) {
		started = runTaskResult{}
		result, err := l.pl.ecs.RunTask(ctx, &ecs.RunTaskInput{
			Cluster:        aws.String(l.pl.cluster),
			TaskDefinition: aws.String(definition),
			Count:          aws.Int32(1),
			StartedBy:      aws.String(by),
			CapacityProviderStrategy: []ecstypes.CapacityProviderStrategyItem{
				{CapacityProvider: aws.String(l.pl.capacityProvider), Weight: 1},
			},
			NetworkConfiguration: &ecstypes.NetworkConfiguration{AwsvpcConfiguration: &ecstypes.AwsVpcConfiguration{
				Subnets: l.pl.subnets, SecurityGroups: l.pl.securityGroups, AssignPublicIp: public,
			}},
			Overrides: &ecstypes.TaskOverride{ContainerOverrides: []ecstypes.ContainerOverride{
				{Name: aws.String(containerName), Command: []string{prep.command}},
			}},
		})
		if err != nil {
			return nil, err
		}
		switch {
		case len(result.Tasks) > 0:
			started.TaskARN = aws.ToString(result.Tasks[0].TaskArn)
		case len(result.Failures) > 0:
			started.Failure = safeReason(aws.ToString(result.Failures[0].Reason), 120)
			if started.Failure == "" {
				started.Failure = safeReason(aws.ToString(result.Failures[0].Detail), 120)
			}
		default:
			started.Failure = "ECS started no task and gave no reason"
		}
		return started, nil
	}
	intent := map[string]any{"started_by": by, "spot": spot, "task_definition": definition, "cluster": l.pl.cluster}
	a := l.once(opRunTask, key, intent, call)
	switch {
	case a.err == nil:
		if !a.fnRan {
			started = runTaskResult{}
			_ = json.Unmarshal(a.op, &started)
		}
		if started.TaskARN == "" {
			return "", l.notStarted(started.Failure)
		}
		l.env.Log("info", fmt.Sprintf("Started the task (attempt %d).", spot+1))
		return started.TaskARN, nil
	case errors.Is(a.err, runner.ErrPreviouslyFailed) || a.refuse:
		return "", l.refusedStart(a, "start the task", "ecs:RunTask")
	case !a.fnRan && !errors.Is(a.err, runner.ErrAmbiguous):
		return "", l.refusedStart(a, "start the task", "ecs:RunTask")
	}
	// The call may have taken effect: look for the task, never start another.
	if a.fnErr != nil {
		l.env.Log("warn", fmt.Sprintf("The answer to the request to start the task did not come (%s); looking for the task.", codeOf(a.fnErr)))
	}
	return l.settle(by)
}

// settle looks for the task of a start that may have gone through. ECS lists a
// new task a moment late, so it looks a few times; a task that is not there
// after that leaves the leg unknown, since starting another could run the code
// twice.
func (l *leg) settle(by string) (string, *queue.Outcome) {
	for i := 0; i < findAttempts; i++ {
		task, err := l.findTask(by)
		if err != nil {
			return "", l.readFailed("the task", "ecs:ListTasks", err)
		}
		if task != nil {
			l.env.Log("info", "Found the task; waiting for it.")
			return aws.ToString(task.TaskArn), nil
		}
		if err := l.x.d.Clock.Sleep(l.ctx, l.x.d.PollEvery); err != nil {
			break
		}
	}
	l.env.Log("error", "It is not known whether the task was started.")
	out := end("unknown", "could not tell whether the task was started", "an earlier request to start it did not finish and no task with its tag was found")
	return "", &out
}

func (l *leg) notStarted(reason string) *queue.Outcome {
	if reason == "" {
		reason = "no reason given"
	}
	l.env.Log("error", "ECS did not start the task ("+reason+").")
	out := end("failed", "ECS could not start the task: "+reason, "check the cluster's capacity provider, the subnets and the task's size")
	return &out
}

// findTask looks for a task by its startedBy value among the running and the
// stopped ones. ECS lists only tasks whose desired status is RUNNING when the
// startedBy filter is used, and refuses that filter together with any other,
// so the stopped ones are listed on their own and told apart by their tag after
// they are described. Several tasks with one tag are not expected; the newest wins.
func (l *leg) findTask(by string) (*ecstypes.Task, error) {
	running, err := l.listTasks(&ecs.ListTasksInput{StartedBy: aws.String(by)})
	if err != nil {
		return nil, err
	}
	// The family narrows the stopped listing; ECS allows it next to desiredStatus
	// and refuses only startedBy together with any other filter.
	stopped, err := l.listTasks(&ecs.ListTasksInput{DesiredStatus: ecstypes.DesiredStatusStopped, Family: aws.String(taskFamily(l.shape()))})
	if err != nil {
		return nil, err
	}
	var newest *ecstypes.Task
	consider := func(arns []string, needTag bool) error {
		for chunk := range slices.Chunk(arns, 100) {
			var described *ecs.DescribeTasksOutput
			err := l.readRetry(func(ctx context.Context) (err error) {
				described, err = l.pl.ecs.DescribeTasks(ctx, &ecs.DescribeTasksInput{Cluster: aws.String(l.pl.cluster), Tasks: chunk})
				return err
			})
			if err != nil {
				return err
			}
			for i := range described.Tasks {
				t := &described.Tasks[i]
				if aws.ToString(t.StartedBy) != by && (needTag || aws.ToString(t.StartedBy) != "") {
					continue
				}
				if newest == nil || (t.CreatedAt != nil && newest.CreatedAt != nil && t.CreatedAt.After(*newest.CreatedAt)) {
					newest = t
				}
			}
		}
		return nil
	}
	if err := consider(running, false); err != nil {
		return nil, err
	}
	if err := consider(stopped, true); err != nil {
		return nil, err
	}
	return newest, nil
}

// listTasks lists the cluster's task ARNs for one filter, page by page.
func (l *leg) listTasks(in *ecs.ListTasksInput) ([]string, error) {
	var arns []string
	in.Cluster = aws.String(l.pl.cluster)
	for page := 0; page < maxListPages; page++ {
		var list *ecs.ListTasksOutput
		err := l.readRetry(func(ctx context.Context) (err error) {
			list, err = l.pl.ecs.ListTasks(ctx, in)
			return err
		})
		if err != nil {
			return nil, err
		}
		arns = append(arns, list.TaskArns...)
		if in.NextToken = list.NextToken; in.NextToken == nil {
			break
		}
	}
	return arns, nil
}

// readRetry repeats a read that failed for a reason that may pass.
func (l *leg) readRetry(call func(ctx context.Context) error) error {
	var err error
	for try := 0; try < 3; try++ {
		if try > 0 {
			if sleepErr := l.x.d.Clock.Sleep(l.ctx, time.Second<<(try-1)); sleepErr != nil {
				return err
			}
		}
		callCtx, cancel := l.callContext()
		err = call(callCtx)
		cancel()
		if err == nil || l.ctx.Err() != nil || (isRefusal(err) && !isThrottle(err)) {
			return err
		}
	}
	return err
}

// safeReason keeps what ECS puts before the first colon of a stop reason or a
// failure reason, restricted to plain characters and a length. ECS writes those
// reasons itself, but after the colon they quote image names, registries and
// ARNs, which stay out of logs and outcomes.
func safeReason(reason string, limit int) string {
	if i := strings.IndexByte(reason, ':'); i >= 0 {
		reason = reason[:i]
	}
	var b strings.Builder
	for _, r := range reason {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == ' ', r == '.', r == '_', r == '-', r == '(', r == ')', r == '/':
			b.WriteRune(r)
		}
		if b.Len() >= limit {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

// passRoleHint says what to check when a run location's ECS call is refused:
// the deployment role must be allowed to hand the location's roles to ECS.
func (l *leg) passRoleHint(api string) string {
	if l.pl.location == "" || (api != "ecs:RunTask" && api != "ecs:RegisterTaskDefinition") {
		return ""
	}
	return "; the deployment role of the account needs iam:PassRole on the location's execution_role and task_role"
}
