package ecsruntask

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	logtypes "github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

const (
	account    = "111111111111"
	region     = "eu-west-1"
	serviceARN = "arn:aws:ecs:eu-west-1:111111111111:service/prod/web"
	family     = "web"
	taskDef    = "arn:aws:ecs:eu-west-1:111111111111:task-definition/web:7"
	repoURI    = "111111111111.dkr.ecr.eu-west-1.amazonaws.com/web"
	digest     = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	logGroup   = "/ecs/web"
)

var t0 = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

// refusal is an HTTP answer with a status: 4xx is a definite refusal.
func refusal(status int, code string) error {
	return &awshttp.ResponseError{RequestID: "req-" + code, ResponseError: &smithyhttp.ResponseError{
		Response: &smithyhttp.Response{Response: &http.Response{StatusCode: status}},
		Err:      &smithy.GenericAPIError{Code: code, Message: "secret detail"},
	}}
}

var errDropped = errors.New("connection reset by peer")

// fakeClock is virtual time: Sleep moves it forward.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
	return nil
}

// fakeTask is a task the fake knows, with the polls left before it stops.
type fakeTask struct {
	task      ecstypes.Task
	tags      []ecstypes.Tag
	pollsLeft int
	// onStop is how the task ends when its time comes: the container's exit
	// code (nil: it never ran) and the task's stopped reason.
	exit        *int32
	stopReason  string
	neverStops  bool // runs until StopTask
	stoppedByUs bool
	stopText    string // the reason the StopTask call gave
	// sideExit: the chosen container exits with this code while the task goes on
	// running (a container that is not essential).
	sideExit *int32
	// outsideCode: the task is stopped by something other than its containers
	// (a Spot interruption, someone else) with the container's exit code kept.
	outsideCode ecstypes.TaskStopCode
	// deprovision: that many reads show the task already stopping (desired
	// STOPPED, DEPROVISIONING, with its stop code and the container's exit code)
	// before it is STOPPED, as ECS does.
	deprovision int
	stopping    bool
	// stoppingPolls: a task this leg already asked to stop shows that many reads
	// as stopping (desired STOPPED, DEPROVISIONING) before it is STOPPED.
	stoppingPolls int
	// others are the task's other containers; their exit codes appear when the
	// task is STOPPED.
	others []otherContainer
}

// otherContainer is a container of the task besides the chosen one.
type otherContainer struct {
	name   string
	exit   *int32
	reason string // the container's reason when it is STOPPED
}

// fakeAWS is an in-memory ECS: one service, task definitions, tasks and logs.
type fakeAWS struct {
	mu    sync.Mutex
	clock *fakeClock

	svc     ecstypes.Service
	defs    map[string]ecstypes.TaskDefinition // by ARN
	tags    map[string][]ecstypes.Tag          // task definition tags by ARN
	order   []string                           // task definition ARNs, oldest first
	tasks   map[string]*fakeTask
	taskSeq int
	calls   []string

	// What a started task does.
	exit        *int32
	stopReason  string
	sideExit    *int32
	outsideCode ecstypes.TaskStopCode
	// missingPolls: that many reads of a task by its ARN say MISSING first, as
	// ECS does for a task it has only just started.
	missingPolls int
	deprovision  int
	others       []otherContainer
	runsFor      int  // polls before the task stops
	neverStops   bool // runs until StopTask
	runFailures  []ecstypes.Failure
	logLines     []string
	logErr       error

	failNext     map[string][]error
	failAlways   map[string]error
	applyThenErr map[string]error // the change is applied, then this error is returned
	// hideFromList makes ListTasks answer nothing, as ECS does for a moment.
	hideFromList bool
	onCall       func(api string)

	runInputs  []*ecs.RunTaskInput
	registered []*ecs.RegisterTaskDefinitionInput
	// deregistered are the task definitions DeregisterTaskDefinition was called with, in order.
	deregistered []string
}

func i32(n int32) *int32 { return &n }

func newFakeAWS(clock *fakeClock) *fakeAWS {
	f := &fakeAWS{clock: clock, defs: map[string]ecstypes.TaskDefinition{}, tags: map[string][]ecstypes.Tag{}, tasks: map[string]*fakeTask{},
		failNext: map[string][]error{}, failAlways: map[string]error{}, applyThenErr: map[string]error{}, runsFor: 2, exit: i32(0)}
	f.svc = ecstypes.Service{
		ServiceName: aws.String("web"), ServiceArn: aws.String(serviceARN), Status: aws.String("ACTIVE"), TaskDefinition: aws.String(taskDef),
		LaunchType: ecstypes.LaunchTypeFargate, PlatformVersion: aws.String("1.4.0"),
		NetworkConfiguration: &ecstypes.NetworkConfiguration{AwsvpcConfiguration: &ecstypes.AwsVpcConfiguration{
			Subnets: []string{"subnet-a", "subnet-b"}, SecurityGroups: []string{"sg-1"}, AssignPublicIp: ecstypes.AssignPublicIpDisabled,
		}},
	}
	f.addDef(taskDef, ecstypes.TaskDefinition{
		TaskDefinitionArn: aws.String(taskDef), Family: aws.String(family),
		ContainerDefinitions: []ecstypes.ContainerDefinition{{
			Name: aws.String("app"), Image: aws.String(repoURI + ":1.3.0"), Essential: aws.Bool(true),
			LogConfiguration: &ecstypes.LogConfiguration{LogDriver: ecstypes.LogDriverAwslogs, Options: map[string]string{"awslogs-group": logGroup, "awslogs-stream-prefix": "web"}},
		}},
	}, nil)
	return f
}

func (f *fakeAWS) addDef(arn string, def ecstypes.TaskDefinition, tags []ecstypes.Tag) {
	f.defs[arn] = def
	f.tags[arn] = tags
	f.order = append(f.order, arn)
}

func (f *fakeAWS) call(api string, detail ...any) error {
	entry := api
	if len(detail) > 0 {
		entry += " " + fmt.Sprint(detail...)
	}
	f.calls = append(f.calls, entry)
	if f.onCall != nil {
		f.mu.Unlock()
		f.onCall(api)
		f.mu.Lock()
	}
	if err := f.failAlways[api]; err != nil {
		return err
	}
	if q := f.failNext[api]; len(q) > 0 {
		f.failNext[api] = q[1:]
		return q[0]
	}
	return nil
}

func (f *fakeAWS) called(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (f *fakeAWS) DescribeServices(_ context.Context, _ *ecs.DescribeServicesInput, _ ...func(*ecs.Options)) (*ecs.DescribeServicesOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("ecs:DescribeServices"); err != nil {
		return nil, err
	}
	return &ecs.DescribeServicesOutput{Services: []ecstypes.Service{f.svc}}, nil
}

func (f *fakeAWS) DescribeTaskDefinition(_ context.Context, in *ecs.DescribeTaskDefinitionInput, _ ...func(*ecs.Options)) (*ecs.DescribeTaskDefinitionOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("ecs:DescribeTaskDefinition"); err != nil {
		return nil, err
	}
	arn := aws.ToString(in.TaskDefinition)
	def, ok := f.defs[arn]
	if !ok {
		return nil, refusal(400, "ClientException")
	}
	return &ecs.DescribeTaskDefinitionOutput{TaskDefinition: &def, Tags: f.tags[arn]}, nil
}

func (f *fakeAWS) ListTaskDefinitions(_ context.Context, in *ecs.ListTaskDefinitionsInput, _ ...func(*ecs.Options)) (*ecs.ListTaskDefinitionsOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("ecs:ListTaskDefinitions"); err != nil {
		return nil, err
	}
	var arns []string
	for i := len(f.order) - 1; i >= 0; i-- {
		if aws.ToString(f.defs[f.order[i]].Family) == aws.ToString(in.FamilyPrefix) {
			arns = append(arns, f.order[i])
		}
	}
	return &ecs.ListTaskDefinitionsOutput{TaskDefinitionArns: arns}, nil
}

func (f *fakeAWS) RegisterTaskDefinition(_ context.Context, in *ecs.RegisterTaskDefinitionInput, _ ...func(*ecs.Options)) (*ecs.RegisterTaskDefinitionOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("ecs:RegisterTaskDefinition"); err != nil {
		return nil, err
	}
	f.registered = append(f.registered, in)
	n := 0
	for _, def := range f.defs {
		if aws.ToString(def.Family) == aws.ToString(in.Family) {
			n++
		}
	}
	arn := fmt.Sprintf("arn:aws:ecs:eu-west-1:111111111111:task-definition/%s:%d", aws.ToString(in.Family), n+1)
	def := ecstypes.TaskDefinition{TaskDefinitionArn: aws.String(arn), Family: in.Family, ContainerDefinitions: in.ContainerDefinitions}
	f.addDef(arn, def, in.Tags)
	if err := f.applyThenErr["ecs:RegisterTaskDefinition"]; err != nil {
		delete(f.applyThenErr, "ecs:RegisterTaskDefinition")
		return nil, err
	}
	return &ecs.RegisterTaskDefinitionOutput{TaskDefinition: &def}, nil
}

func (f *fakeAWS) DeregisterTaskDefinition(_ context.Context, in *ecs.DeregisterTaskDefinitionInput, _ ...func(*ecs.Options)) (*ecs.DeregisterTaskDefinitionOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("ecs:DeregisterTaskDefinition"); err != nil {
		return nil, err
	}
	f.deregistered = append(f.deregistered, aws.ToString(in.TaskDefinition))
	return &ecs.DeregisterTaskDefinitionOutput{}, nil
}

func (f *fakeAWS) RunTask(_ context.Context, in *ecs.RunTaskInput, _ ...func(*ecs.Options)) (*ecs.RunTaskOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("ecs:RunTask"); err != nil {
		return nil, err
	}
	f.runInputs = append(f.runInputs, in)
	if len(f.runFailures) > 0 {
		return &ecs.RunTaskOutput{Failures: f.runFailures}, nil
	}
	f.taskSeq++
	arn := fmt.Sprintf("arn:aws:ecs:eu-west-1:111111111111:task/prod/%032d", f.taskSeq)
	name := "app"
	if len(in.Overrides.ContainerOverrides) > 0 {
		name = aws.ToString(in.Overrides.ContainerOverrides[0].Name)
	}
	task := ecstypes.Task{
		TaskArn: aws.String(arn), TaskDefinitionArn: in.TaskDefinition, StartedBy: in.StartedBy, LastStatus: aws.String("PROVISIONING"), DesiredStatus: aws.String("RUNNING"),
		Containers: []ecstypes.Container{{Name: aws.String(name)}}, CreatedAt: aws.Time(f.clock.Now()),
	}
	for _, o := range f.others {
		task.Containers = append(task.Containers, ecstypes.Container{Name: aws.String(o.name)})
	}
	f.tasks[arn] = &fakeTask{task: task, tags: in.Tags, pollsLeft: f.runsFor, exit: f.exit, stopReason: f.stopReason, neverStops: f.neverStops || f.sideExit != nil, sideExit: f.sideExit, outsideCode: f.outsideCode, deprovision: f.deprovision, others: f.others}
	if err := f.applyThenErr["ecs:RunTask"]; err != nil {
		delete(f.applyThenErr, "ecs:RunTask")
		return nil, err
	}
	return &ecs.RunTaskOutput{Tasks: []ecstypes.Task{task}}, nil
}

func (f *fakeAWS) StopTask(_ context.Context, in *ecs.StopTaskInput, _ ...func(*ecs.Options)) (*ecs.StopTaskOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("ecs:StopTask"); err != nil {
		return nil, err
	}
	if t := f.tasks[aws.ToString(in.Task)]; t != nil {
		if t.stopping {
			// ECS keeps the stop code the task was first given.
			return &ecs.StopTaskOutput{}, nil
		}
		t.stoppedByUs, t.neverStops, t.pollsLeft = true, false, 0
		t.stopText = aws.ToString(in.Reason)
	}
	return &ecs.StopTaskOutput{}, nil
}

// settleTask moves a task along by one poll.
func (f *fakeAWS) settleTask(t *fakeTask) {
	if t.neverStops {
		t.task.LastStatus = aws.String("RUNNING")
		if t.sideExit != nil {
			if t.pollsLeft > 0 {
				t.pollsLeft--
			} else {
				t.task.Containers[0].ExitCode = t.sideExit
			}
		}
		return
	}
	if t.pollsLeft > 0 {
		t.pollsLeft--
		t.task.LastStatus = aws.String("RUNNING")
		return
	}
	if t.stoppedByUs && t.stoppingPolls > 0 {
		t.stoppingPolls--
		t.task.LastStatus, t.task.DesiredStatus = aws.String("DEPROVISIONING"), aws.String("STOPPED")
		t.task.StopCode, t.task.StoppedReason = ecstypes.TaskStopCodeUserInitiated, aws.String(t.stopText)
		return
	}
	if t.deprovision > 0 && !t.stoppedByUs {
		t.deprovision--
		t.stopping = true
		t.task.LastStatus, t.task.DesiredStatus = aws.String("DEPROVISIONING"), aws.String("STOPPED")
		t.task.StopCode = ecstypes.TaskStopCodeEssentialContainerExited
		if t.outsideCode != "" {
			t.task.StopCode = t.outsideCode
		}
		t.task.Containers[0].ExitCode = t.exit
		return
	}
	t.task.LastStatus, t.task.DesiredStatus = aws.String("STOPPED"), aws.String("STOPPED")
	for _, o := range t.others {
		for i := range t.task.Containers {
			if aws.ToString(t.task.Containers[i].Name) == o.name {
				t.task.Containers[i].ExitCode = o.exit
				if o.reason != "" {
					t.task.Containers[i].Reason = aws.String(o.reason)
				}
			}
		}
	}
	switch {
	case t.stoppedByUs:
		t.task.StopCode = ecstypes.TaskStopCodeUserInitiated
		t.task.StoppedReason = aws.String(t.stopText)
		if t.sideExit == nil {
			t.task.Containers[0].ExitCode = i32(137)
		}
	case t.outsideCode != "":
		t.task.StopCode = t.outsideCode
		t.task.StoppedReason = aws.String("Spot interruption: secret detail")
		if t.stopReason != "" {
			t.task.StoppedReason = aws.String(t.stopReason)
		}
		t.task.Containers[0].ExitCode = t.exit
	case t.exit == nil:
		t.task.StopCode = ecstypes.TaskStopCodeTaskFailedToStart
		t.task.StoppedReason = aws.String(t.stopReason)
		t.task.Containers[0].ExitCode = nil
		t.task.Containers[0].Reason = aws.String("CannotPullContainerError: secret registry detail")
	default:
		t.task.StopCode = ecstypes.TaskStopCodeEssentialContainerExited
		t.task.StoppedReason = aws.String("Essential container in task exited")
		t.task.Containers[0].ExitCode = t.exit
	}
}

func (f *fakeAWS) DescribeTasks(_ context.Context, in *ecs.DescribeTasksInput, _ ...func(*ecs.Options)) (*ecs.DescribeTasksOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("ecs:DescribeTasks"); err != nil {
		return nil, err
	}
	out := &ecs.DescribeTasksOutput{}
	for _, arn := range in.Tasks {
		t := f.tasks[arn]
		if t != nil && len(in.Include) == 0 && f.missingPolls > 0 {
			f.missingPolls--
			t = nil
		}
		if t == nil {
			out.Failures = append(out.Failures, ecstypes.Failure{Arn: aws.String(arn), Reason: aws.String("MISSING")})
			continue
		}
		f.settleTask(t)
		task := t.task
		task.Tags = nil
		if len(in.Include) > 0 {
			task.Tags = t.tags
		}
		out.Tasks = append(out.Tasks, task)
	}
	return out, nil
}

func (f *fakeAWS) ListTasks(_ context.Context, in *ecs.ListTasksInput, _ ...func(*ecs.Options)) (*ecs.ListTasksOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("ecs:ListTasks"); err != nil {
		return nil, err
	}
	var arns []string
	if !f.hideFromList {
		for arn, t := range f.tasks {
			stopped := aws.ToString(t.task.LastStatus) == "STOPPED"
			if in.DesiredStatus == ecstypes.DesiredStatusStopped {
				if !stopped {
					continue
				}
			} else if stopped {
				continue
			}
			if in.StartedBy != nil && aws.ToString(t.task.StartedBy) != aws.ToString(in.StartedBy) {
				continue
			}
			arns = append(arns, arn)
		}
	}
	sort.Strings(arns)
	return &ecs.ListTasksOutput{TaskArns: arns}, nil
}

func (f *fakeAWS) GetLogEvents(_ context.Context, in *cloudwatchlogs.GetLogEventsInput, _ ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.GetLogEventsOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("logs:GetLogEvents", aws.ToString(in.LogGroupName)+" "+aws.ToString(in.LogStreamName)); err != nil {
		return nil, err
	}
	if f.logErr != nil {
		return nil, f.logErr
	}
	lines := f.logLines
	if limit := int(aws.ToInt32(in.Limit)); limit > 0 && len(lines) > limit {
		lines = lines[len(lines)-limit:]
	}
	out := &cloudwatchlogs.GetLogEventsOutput{}
	for _, line := range lines {
		out.Events = append(out.Events, logtypes.OutputLogEvent{Message: aws.String(line)})
	}
	return out, nil
}

// tagOf reads a tag of a RunTask input.
func tagOf(in *ecs.RunTaskInput, key string) string {
	for _, t := range in.Tags {
		if aws.ToString(t.Key) == key {
			return aws.ToString(t.Value)
		}
	}
	return ""
}
