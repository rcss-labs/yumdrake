package ecsruntask

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/steps/ecsdeploy"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

// --- the task definition ------------------------------------------------------------

// settleTaskDefinition decides which revision the task runs and sets
// l.res.TaskDefinition. Without a version it is the revision the plan pinned.
// With one, a revision with the version's image is registered from it the way
// ecs-deploy does, unless an earlier attempt of this leg already registered one
// (found by its run and leg tags) and then that one is adopted. A step with an
// entrypoint always gets a revision of its own, with the entrypoint set on the
// chosen container (and the version's image, when there is a version).
func (l *leg) settleTaskDefinition() *queue.Outcome {
	withEntrypoint := len(l.plan.Entrypoint) > 0
	if !l.plan.NewRevision && !withEntrypoint {
		l.res.TaskDefinition = l.plan.TaskDefinition
		return nil
	}
	family := ecsdeploy.FamilyOf(l.plan.TaskDefinition)
	if family == "" {
		l.env.Log("error", "The task definition in the plan is not usable.")
		return l.stopped("failed", "the task definition in the plan is not usable", "")
	}
	interrupted := l.hasOp(opRegister)
	arn, out := l.lookupTagged(family, interrupted)
	if out != nil {
		return out
	}
	if arn != "" {
		return l.adopt(arn)
	}
	if l.env.CancelRequested(l.ctx) {
		return l.stopped("cancelled", "cancelled before the task was started", "")
	}

	callCtx, cancel := l.callContext()
	prev, err := l.cl.ECS.DescribeTaskDefinition(callCtx, &ecs.DescribeTaskDefinitionInput{
		TaskDefinition: aws.String(l.plan.TaskDefinition), Include: []ecstypes.TaskDefinitionField{ecstypes.TaskDefinitionFieldTags},
	})
	cancel()
	if err != nil || prev.TaskDefinition == nil {
		return l.readFailed("the task definition", "ecs:DescribeTaskDefinition", err)
	}
	stamp := ecsdeploy.Stamp{Version: l.service.Version, ManifestID: l.m.ID, RunID: l.task.Run.ID, LegID: l.task.Leg.ID}
	var next *ecs.RegisterTaskDefinitionInput
	if l.plan.NewRevision {
		var err error
		next, err = ecsdeploy.NextTaskDefinition(*prev.TaskDefinition, prev.Tags, l.service.ECRRepository, l.service.ImageDigest, stamp)
		if err != nil {
			l.env.Log("error", "The task definition for the version could not be built: "+err.Error())
			if errors.Is(err, ecsdeploy.ErrNoMatchingContainer) {
				return l.stopped("failed", "no container uses the service's repository", err.Error())
			}
			return l.stopped("failed", "the task definition for the version could not be built", err.Error())
		}
	} else {
		stamp.Version = tagValue(prev.Tags, ecsdeploy.TagVersion) // no version here: the revision keeps the one it was copied from
		next = ecsdeploy.CopyTaskDefinition(*prev.TaskDefinition, prev.Tags, stamp)
	}
	if withEntrypoint && !setEntrypoint(next.ContainerDefinitions, l.plan.Container, l.plan.Entrypoint) {
		l.env.Log("error", fmt.Sprintf("The task definition has no container %q.", l.plan.Container))
		return l.stopped("failed", fmt.Sprintf("the task definition has no container %q", l.plan.Container), "")
	}

	key := opRegister + ":" + strconv.FormatInt(l.task.Leg.ID, 10)
	a := l.registerOnce(next, key)
	if errors.Is(a.err, runnerAmbiguous) {
		arn, out := l.lookupTagged(family, true)
		if out != nil {
			return out
		}
		if arn != "" {
			return l.adopt(arn)
		}
		a = l.registerOnce(next, fmt.Sprintf("%s:retry-%d", key, l.task.Leg.Attempt))
	}
	if out := l.refused(a, "registering of a task definition", "ecs:RegisterTaskDefinition"); out != nil {
		return out
	}
	var stored struct {
		ARN string `json:"task_definition_arn"`
	}
	_ = json.Unmarshal(a.result, &stored)
	if stored.ARN == "" {
		l.env.Log("error", "The registered revision could not be read back from the operation record.")
		return l.stopped("unknown", "could not read the registered revision", "")
	}
	l.res.TaskDefinition, l.oneOff = stored.ARN, withEntrypoint
	switch {
	case l.plan.NewRevision && withEntrypoint:
		l.env.Log("ok", "Registered "+stored.ARN+" with the image of the version and the entrypoint.")
	case withEntrypoint:
		l.env.Log("ok", "Registered "+stored.ARN+" with the entrypoint.")
	default:
		l.env.Log("ok", "Registered "+stored.ARN+" with the image of the version.")
	}
	return nil
}

// setEntrypoint replaces the entrypoint of the container called name and says
// whether there is one.
func setEntrypoint(containers []ecstypes.ContainerDefinition, name string, entrypoint []string) bool {
	for i := range containers {
		if aws.ToString(containers[i].Name) == name {
			containers[i].EntryPoint = slices.Clone(entrypoint)
			return true
		}
	}
	return false
}

// deregisterOneOff deregisters the revision registered for the step's
// entrypoint, once. A failure is a log line: the result of the leg stands.
func (l *leg) deregisterOneOff() {
	arn := l.res.TaskDefinition
	l.oneOff = false
	err := l.readRetry(func(ctx context.Context) error {
		_, err := l.cl.ECS.DeregisterTaskDefinition(ctx, &ecs.DeregisterTaskDefinitionInput{TaskDefinition: aws.String(arn)})
		return err
	})
	if err != nil {
		l.env.Log("warn", fmt.Sprintf("could not deregister the one-off task definition %s: %s", arn, codeOf(err)))
		return
	}
	l.env.Log("info", "Deregistered the one-off task definition "+arn+".")
}

func (l *leg) registerOnce(in *ecs.RegisterTaskDefinitionInput, key string) attempt {
	intent := map[string]string{"family": aws.ToString(in.Family)}
	return l.once(opRegister, key, intent, func(ctx context.Context) (any, error) {
		out, err := l.cl.ECS.RegisterTaskDefinition(ctx, in)
		if err != nil {
			return nil, err
		}
		if out.TaskDefinition == nil {
			return nil, errors.New("no task definition in the answer")
		}
		return map[string]string{"task_definition_arn": aws.ToString(out.TaskDefinition.TaskDefinitionArn)}, nil
	})
}

func (l *leg) adopt(arn string) *queue.Outcome {
	l.res.TaskDefinition, l.res.Adopted = arn, true
	l.oneOff = len(l.plan.Entrypoint) > 0
	l.env.Log("info", fmt.Sprintf("adopting %s, registered by an earlier attempt", arn))
	return nil
}

// lookupTagged finds the revision this leg registered. Without an intended
// register no revision of ours can exist, so the newest page is a cheap sanity
// check; paging deep is for an interrupted register, which ends unknown when
// the page limit is reached without a match.
func (l *leg) lookupTagged(family string, interrupted bool) (string, *queue.Outcome) {
	pages := 1
	if interrupted {
		pages = ecsdeploy.MaxLookupPages
	}
	arn, err := ecsdeploy.FindTaggedRevision(l.ctx, l.cl.ECS, family, l.task.Run.ID, l.task.Leg.ID, pages)
	switch {
	case errors.Is(err, ecsdeploy.ErrLookupTooDeep):
		if interrupted {
			l.env.Log("error", fmt.Sprintf("No revision of this leg was found among the newest %d.", ecsdeploy.MaxLookupPages*ecsdeploy.LookupRevisions))
			return "", l.stopped("unknown", "could not find an interrupted register's revision", "The family has more recent revisions than the lookup reads.")
		}
		return "", nil
	case err != nil:
		code := codeOf(err)
		l.env.Log("error", fmt.Sprintf("Task definition revisions could not be listed (%s).", code))
		state := "failed"
		if interrupted || l.ctx.Err() != nil {
			state = "unknown"
		}
		return "", l.stopped(state, code+" on ecs:ListTaskDefinitions", resolve.ErrorDetail("ecs:ListTaskDefinitions", err))
	}
	return arn, nil
}

// --- the task -----------------------------------------------------------------------

// runTaskResult is what the run-task operation records.
type runTaskResult struct {
	TaskARN string `json:"task_arn,omitempty"`
	// Failure is ECS's reason when it started no task.
	Failure string `json:"failure,omitempty"`
}

// start starts the task, or adopts the one an earlier attempt started. It sets
// l.res.TaskARN; a non-nil outcome ends the leg.
func (l *leg) start() *queue.Outcome {
	by := startedBy(l.task.Run.ID, l.task.Leg.ID)
	key := opRunTask + ":" + strconv.FormatInt(l.task.Leg.ID, 10)

	if l.hasOp(opRunTask) {
		// An earlier attempt got as far as intending to start the task: it may
		// exist, finished or not.
		task, err := l.findTask(by)
		if err != nil {
			return l.readFailed("the task", "ecs:ListTasks", err)
		}
		if task != nil {
			l.env.Log("info", "Found the task an earlier attempt started; waiting for it.")
			l.res.TaskARN = aws.ToString(task.TaskArn) // the wait takes its createdAt as the start
			return nil
		}
		if op, ok := l.opFor(key); ok {
			switch op.State {
			case "done":
				var done runTaskResult
				_ = json.Unmarshal(op.Result, &done)
				if done.TaskARN != "" {
					l.env.Log("info", "An earlier attempt started the task; waiting for it.")
					// op.At is when the answer was recorded; zero leaves it to the task's createdAt.
					l.res.TaskARN, l.startedAt = done.TaskARN, op.At
					return nil
				}
				return l.notStarted(done.Failure)
			case "failed":
				l.env.Log("error", "An earlier attempt's request to start the task was refused and is not repeated.")
				return l.stopped("failed", "an earlier attempt's request to start the task was refused", "")
			default: // intended: the call may or may not have gone out
				return l.settle(by)
			}
		}
	}
	if l.env.CancelRequested(l.ctx) {
		l.env.Log("warn", "Cancelled before the task was started.")
		return l.stopped("cancelled", "cancelled before the task was started", "")
	}

	input, out := l.runTaskInput(by)
	if out != nil {
		return out
	}
	var started runTaskResult
	call := func(ctx context.Context) (any, error) {
		started = runTaskResult{}
		result, err := l.cl.ECS.RunTask(ctx, input)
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
	intent := map[string]any{"started_by": by, "task_definition": aws.ToString(input.TaskDefinition), "cluster": l.ref.Cluster, "container": l.plan.Container}
	a := l.once(opRunTask, key, intent, call)
	switch {
	case a.err == nil:
		if !a.fnRan {
			started = runTaskResult{}
			_ = json.Unmarshal(a.result, &started)
		}
		if started.TaskARN == "" {
			return l.notStarted(started.Failure)
		}
		l.res.TaskARN = started.TaskARN
		if a.fnRan {
			l.startedAt = l.x.d.Clock.Now() // the answer has just come
		}
		l.env.Log("info", "Started the task "+taskID(started.TaskARN)+".")
		return nil
	case errors.Is(a.err, runnerPreviouslyFailed) || a.refuse:
		return l.refused(a, "request to start the task", "ecs:RunTask")
	case !a.fnRan && !errors.Is(a.err, runnerAmbiguous):
		return l.refused(a, "request to start the task", "ecs:RunTask")
	}
	// The call may have taken effect: look for the task, never start another.
	if a.fnErr != nil {
		l.env.Log("warn", fmt.Sprintf("The answer to the request to start the task did not come (%s); looking for the task.", codeOf(a.fnErr)))
	}
	return l.settle(by)
}

// runTaskInput builds the RunTask call from the service's own settings.
func (l *leg) runTaskInput(by string) (*ecs.RunTaskInput, *queue.Outcome) {
	callCtx, cancel := l.callContext()
	described, err := l.cl.ECS.DescribeServices(callCtx, &ecs.DescribeServicesInput{Cluster: aws.String(l.ref.Cluster), Services: []string{l.ref.Service}})
	cancel()
	if err != nil {
		return nil, l.readFailed("the service", "ecs:DescribeServices", err)
	}
	var svc *ecstypes.Service
	for i := range described.Services {
		if aws.ToString(described.Services[i].ServiceName) == l.ref.Service || aws.ToString(described.Services[i].ServiceArn) == l.service.ECSService || len(described.Services) == 1 {
			svc = &described.Services[i]
		}
	}
	if svc == nil {
		l.env.Log("error", "The service was not found.")
		return nil, l.stopped("failed", "the service was not found", "")
	}
	input := &ecs.RunTaskInput{
		Cluster:              aws.String(l.ref.Cluster),
		TaskDefinition:       aws.String(l.res.TaskDefinition),
		Count:                aws.Int32(1),
		StartedBy:            aws.String(by),
		NetworkConfiguration: svc.NetworkConfiguration,
		PlatformVersion:      svc.PlatformVersion,
		PlacementConstraints: svc.PlacementConstraints,
		PlacementStrategy:    svc.PlacementStrategy,
		Overrides: &ecstypes.TaskOverride{ContainerOverrides: []ecstypes.ContainerOverride{
			{Name: aws.String(l.plan.Container), Command: slices.Clone(l.plan.Command)},
		}},
		Tags: stampTags(l.task.Run.ID, l.task.Leg.ID, l.plan.Name),
	}
	// RunTask takes a launch type or a capacity provider strategy, not both; the
	// strategy is what a service that has one runs by.
	if len(svc.CapacityProviderStrategy) > 0 {
		input.CapacityProviderStrategy = svc.CapacityProviderStrategy
	} else if svc.LaunchType != "" {
		input.LaunchType = svc.LaunchType
	}
	if resolve.UsesServiceConnect(svc) {
		l.env.Log("warn", resolve.ServiceConnectNote)
	}
	return input, nil
}

// settle looks for the task of a start that may have gone through. ECS lists a
// new task a moment late, so it looks a few times; a task that is not there
// after that leaves the leg unknown, since starting another could run the code
// twice.
func (l *leg) settle(by string) *queue.Outcome {
	for i := 0; i < findAttempts; i++ {
		task, err := l.findTask(by)
		if err != nil {
			return l.readFailed("the task", "ecs:ListTasks", err)
		}
		if task != nil {
			l.env.Log("info", "Found the task; waiting for it.")
			l.res.TaskARN = aws.ToString(task.TaskArn) // the wait takes its createdAt as the start
			return nil
		}
		if err := l.x.d.Clock.Sleep(l.ctx, l.x.d.PollEvery); err != nil {
			break
		}
	}
	l.env.Log("error", "It is not known whether the task was started.")
	return l.stopped("unknown", "could not tell whether the task was started", "an earlier request to start it did not finish and no task of this leg was found")
}

func (l *leg) notStarted(reason string) *queue.Outcome {
	if reason == "" {
		reason = "no reason given"
	}
	l.env.Log("error", "ECS did not start the task ("+reason+").")
	return l.stopped("failed", "ECS could not start the task: "+reason, "check the cluster's capacity and the service's subnets")
}

// findTask looks for this leg's task among the running and the stopped ones: a
// task whose run and leg tags are this leg's. The newest wins.
func (l *leg) findTask(by string) (*ecstypes.Task, error) {
	running, err := l.listTasks(&ecs.ListTasksInput{StartedBy: aws.String(by)})
	if err != nil {
		return nil, err
	}
	// ECS refuses startedBy together with any other filter, so the stopped tasks
	// are listed on their own, narrowed by family, and told apart by their tags.
	stopped, err := l.listTasks(&ecs.ListTasksInput{DesiredStatus: ecstypes.DesiredStatusStopped, Family: aws.String(ecsdeploy.FamilyOf(l.plan.TaskDefinition))})
	if err != nil {
		return nil, err
	}
	run, legID := strconv.FormatInt(l.task.Run.ID, 10), strconv.FormatInt(l.task.Leg.ID, 10)
	var newest *ecstypes.Task
	for chunk := range slices.Chunk(append(running, stopped...), 100) {
		var described *ecs.DescribeTasksOutput
		err := l.readRetry(func(ctx context.Context) (err error) {
			described, err = l.cl.ECS.DescribeTasks(ctx, &ecs.DescribeTasksInput{
				Cluster: aws.String(l.ref.Cluster), Tasks: chunk, Include: []ecstypes.TaskField{ecstypes.TaskFieldTags},
			})
			return err
		})
		if err != nil {
			return nil, err
		}
		for i := range described.Tasks {
			t := &described.Tasks[i]
			if tagValue(t.Tags, ecsdeploy.TagRun) != run || tagValue(t.Tags, ecsdeploy.TagLeg) != legID {
				continue
			}
			if newest == nil || (t.CreatedAt != nil && newest.CreatedAt != nil && t.CreatedAt.After(*newest.CreatedAt)) {
				newest = t
			}
		}
	}
	return newest, nil
}

func tagValue(tags []ecstypes.Tag, key string) string {
	for _, t := range tags {
		if aws.ToString(t.Key) == key {
			return aws.ToString(t.Value)
		}
	}
	return ""
}

func (l *leg) listTasks(in *ecs.ListTasksInput) ([]string, error) {
	var arns []string
	in.Cluster = aws.String(l.ref.Cluster)
	for page := 0; page < maxListPages; page++ {
		var list *ecs.ListTasksOutput
		err := l.readRetry(func(ctx context.Context) (err error) {
			list, err = l.cl.ECS.ListTasks(ctx, in)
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

// safeReason keeps what ECS puts before the first colon of a stop or failure
// reason, restricted to plain characters and a length. After the colon ECS
// quotes image names, registries and ARNs, which stay out of logs and outcomes.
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
