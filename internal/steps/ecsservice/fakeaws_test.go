package ecsservice

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	aas "github.com/aws/aws-sdk-go-v2/service/applicationautoscaling"
	aastypes "github.com/aws/aws-sdk-go-v2/service/applicationautoscaling/types"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
	elb "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
	elbtypes "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2/types"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/steps/resumestate"
)

const (
	account    = "111111111111"
	region     = "eu-west-1"
	serviceARN = "arn:aws:ecs:eu-west-1:111111111111:service/prod/web"
	taskDef    = "arn:aws:ecs:eu-west-1:111111111111:task-definition/web:7"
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

// fakeAWS is an in-memory ECS service with an optional scalable target and load
// balancer target groups, behind the three client interfaces. Changes take
// effect in the answers after a number of polls, like a real rollout.
type fakeAWS struct {
	mu    sync.Mutex
	clock *fakeClock

	svc       ecstypes.Service
	tags      map[string]string
	target    *aastypes.ScalableTarget
	stopped   []ecstypes.Task
	groups    map[string][]elbtypes.TargetHealthStateEnum
	calls     []string // "<api>" and "<api> <detail>", in order
	deploySeq int

	// settleIn polls after a change, it takes full effect (running == desired,
	// rollout COMPLETED, old deployments gone).
	settleIn int
	settle   func(f *fakeAWS)
	// hideNewFor polls after a forced deployment the answers still show the old
	// deployment alone (as a read before the new one is visible would).
	hideNewFor int
	hidden     *ecstypes.Deployment

	// failures: the next errors each API returns, in order; nil entries pass.
	failNext map[string][]error
	// failAlways makes the API fail on every call.
	failAlways map[string]error
	// afterThenErr: the change is applied and then this error is returned.
	applyThenErr map[string]error
	// onCall runs at the start of every call, before it is answered.
	onCall func(api string)
}

func newFakeAWS(clock *fakeClock) *fakeAWS {
	f := &fakeAWS{clock: clock, tags: map[string]string{}, failNext: map[string][]error{}, failAlways: map[string]error{}, applyThenErr: map[string]error{},
		groups: map[string][]elbtypes.TargetHealthStateEnum{}}
	created := t0.Add(-24 * time.Hour)
	f.svc = ecstypes.Service{
		ServiceName: aws.String("web"), ServiceArn: aws.String(serviceARN), Status: aws.String("ACTIVE"), TaskDefinition: aws.String(taskDef),
		DesiredCount: 2, RunningCount: 2,
		Deployments: []ecstypes.Deployment{{Id: aws.String("ecs-svc/old"), Status: aws.String("PRIMARY"), TaskDefinition: aws.String(taskDef),
			RolloutState: ecstypes.DeploymentRolloutStateCompleted, CreatedAt: &created, DesiredCount: 2, RunningCount: 2}},
	}
	return f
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

// called counts the calls that start with prefix.
func (f *fakeAWS) called(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if len(c) >= len(prefix) && c[:len(prefix)] == prefix {
			n++
		}
	}
	return n
}

// order lists the APIs named in only, in the order they were called.
func (f *fakeAWS) order(only ...string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		for _, o := range only {
			if len(c) >= len(o) && c[:len(o)] == o {
				out = append(out, c)
			}
		}
	}
	return out
}

func (f *fakeAWS) tick() {
	if f.hidden != nil && f.hideNewFor > 0 {
		f.hideNewFor--
		if f.hideNewFor == 0 {
			f.hidden = nil
		}
	}
	if f.settle == nil {
		return
	}
	if f.settleIn > 0 {
		f.settleIn--
		return
	}
	f.settle(f)
	f.settle = nil
}

func (f *fakeAWS) DescribeServices(_ context.Context, in *ecs.DescribeServicesInput, _ ...func(*ecs.Options)) (*ecs.DescribeServicesOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	withTags := len(in.Include) > 0
	api := "ecs:DescribeServices"
	if withTags {
		api += "+tags"
	}
	if err := f.call(api); err != nil {
		return nil, err
	}
	f.tick()
	svc := f.svc
	if f.hidden != nil && f.hideNewFor > 0 {
		svc.Deployments = []ecstypes.Deployment{*f.hidden}
	}
	svc.Tags = nil
	if withTags {
		keys := make([]string, 0, len(f.tags))
		for k := range f.tags {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			svc.Tags = append(svc.Tags, ecstypes.Tag{Key: aws.String(k), Value: aws.String(f.tags[k])})
		}
	}
	return &ecs.DescribeServicesOutput{Services: []ecstypes.Service{svc}}, nil
}

func (f *fakeAWS) UpdateService(_ context.Context, in *ecs.UpdateServiceInput, _ ...func(*ecs.Options)) (*ecs.UpdateServiceOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	detail := ""
	if in.DesiredCount != nil {
		detail = fmt.Sprintf("desired=%d", *in.DesiredCount)
	}
	if in.ForceNewDeployment {
		detail = "force"
	}
	if err := f.call("ecs:UpdateService", detail); err != nil {
		return nil, err
	}
	if in.DesiredCount != nil {
		f.setDesired(*in.DesiredCount)
	}
	if in.ForceNewDeployment {
		f.forceDeployment()
	}
	out := &ecs.UpdateServiceOutput{Service: &ecstypes.Service{Deployments: append([]ecstypes.Deployment(nil), f.svc.Deployments...)}}
	if err := f.applyThenErr["ecs:UpdateService"]; err != nil {
		delete(f.applyThenErr, "ecs:UpdateService")
		return nil, err
	}
	return out, nil
}

func (f *fakeAWS) setDesired(n int32) {
	f.svc.DesiredCount = n
	for i := range f.svc.Deployments {
		f.svc.Deployments[i].DesiredCount = n
	}
	f.settleIn = 1
	f.settle = func(f *fakeAWS) {
		f.svc.RunningCount = n
		f.svc.PendingCount = 0
		for i := range f.svc.Deployments {
			f.svc.Deployments[i].RunningCount = n
			f.svc.Deployments[i].RolloutState = ecstypes.DeploymentRolloutStateCompleted
		}
	}
	if n > 0 {
		for i := range f.svc.Deployments {
			f.svc.Deployments[i].RolloutState = ecstypes.DeploymentRolloutStateInProgress
		}
	}
}

// forceDeployment adds a new PRIMARY deployment of the same task definition; the
// old one stays ACTIVE until the new one completes.
func (f *fakeAWS) forceDeployment() {
	f.deploySeq++
	created := f.clock.Now()
	old := f.svc.Deployments
	oldPrimary := old[0]
	for i := range old {
		old[i].Status = aws.String("ACTIVE")
	}
	fresh := ecstypes.Deployment{Id: aws.String(fmt.Sprintf("ecs-svc/new%d", f.deploySeq)), Status: aws.String("PRIMARY"), TaskDefinition: aws.String(taskDef),
		RolloutState: ecstypes.DeploymentRolloutStateInProgress, CreatedAt: &created, DesiredCount: f.svc.DesiredCount}
	f.svc.Deployments = append([]ecstypes.Deployment{fresh}, old...)
	f.hidden = &oldPrimary
	f.hidden.Status = aws.String("PRIMARY")
	f.settleIn = 2
	f.hideNewFor = 2
	f.settle = func(f *fakeAWS) {
		d := fresh
		d.RolloutState, d.RunningCount = ecstypes.DeploymentRolloutStateCompleted, f.svc.DesiredCount
		f.svc.Deployments = []ecstypes.Deployment{d}
		f.svc.RunningCount = f.svc.DesiredCount
	}
}

func (f *fakeAWS) TagResource(_ context.Context, in *ecs.TagResourceInput, _ ...func(*ecs.Options)) (*ecs.TagResourceOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("ecs:TagResource", aws.ToString(in.ResourceArn)); err != nil {
		return nil, err
	}
	for _, t := range in.Tags {
		f.tags[aws.ToString(t.Key)] = aws.ToString(t.Value)
	}
	if err := f.applyThenErr["ecs:TagResource"]; err != nil {
		delete(f.applyThenErr, "ecs:TagResource")
		return nil, err
	}
	return &ecs.TagResourceOutput{}, nil
}

func (f *fakeAWS) UntagResource(_ context.Context, in *ecs.UntagResourceInput, _ ...func(*ecs.Options)) (*ecs.UntagResourceOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("ecs:UntagResource", aws.ToString(in.ResourceArn)); err != nil {
		return nil, err
	}
	for _, k := range in.TagKeys {
		delete(f.tags, k)
	}
	return &ecs.UntagResourceOutput{}, nil
}

func (f *fakeAWS) ListTasks(_ context.Context, in *ecs.ListTasksInput, _ ...func(*ecs.Options)) (*ecs.ListTasksOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("ecs:ListTasks"); err != nil {
		return nil, err
	}
	var arns []string
	for _, t := range f.stopped {
		if in.StartedBy == nil || aws.ToString(t.StartedBy) == *in.StartedBy {
			arns = append(arns, aws.ToString(t.TaskArn))
		}
	}
	return &ecs.ListTasksOutput{TaskArns: arns}, nil
}

func (f *fakeAWS) DescribeTasks(_ context.Context, in *ecs.DescribeTasksInput, _ ...func(*ecs.Options)) (*ecs.DescribeTasksOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("ecs:DescribeTasks"); err != nil {
		return nil, err
	}
	var out []ecstypes.Task
	for _, t := range f.stopped {
		for _, arn := range in.Tasks {
			if aws.ToString(t.TaskArn) == arn {
				out = append(out, t)
			}
		}
	}
	return &ecs.DescribeTasksOutput{Tasks: out}, nil
}

func (f *fakeAWS) DescribeScalableTargets(_ context.Context, _ *aas.DescribeScalableTargetsInput, _ ...func(*aas.Options)) (*aas.DescribeScalableTargetsOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("aas:DescribeScalableTargets"); err != nil {
		return nil, err
	}
	if f.target == nil {
		return &aas.DescribeScalableTargetsOutput{}, nil
	}
	return &aas.DescribeScalableTargetsOutput{ScalableTargets: []aastypes.ScalableTarget{*f.target}}, nil
}

func (f *fakeAWS) RegisterScalableTarget(_ context.Context, in *aas.RegisterScalableTargetInput, _ ...func(*aas.Options)) (*aas.RegisterScalableTargetOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("aas:RegisterScalableTarget", fmt.Sprintf("min=%d max=%d", aws.ToInt32(in.MinCapacity), aws.ToInt32(in.MaxCapacity))); err != nil {
		return nil, err
	}
	f.target = &aastypes.ScalableTarget{
		ResourceId: in.ResourceId, MinCapacity: in.MinCapacity, MaxCapacity: in.MaxCapacity, SuspendedState: in.SuspendedState,
	}
	if err := f.applyThenErr["aas:RegisterScalableTarget"]; err != nil {
		delete(f.applyThenErr, "aas:RegisterScalableTarget")
		return nil, err
	}
	return &aas.RegisterScalableTargetOutput{}, nil
}

func (f *fakeAWS) DescribeTargetHealth(_ context.Context, in *elb.DescribeTargetHealthInput, _ ...func(*elb.Options)) (*elb.DescribeTargetHealthOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("elb:DescribeTargetHealth"); err != nil {
		return nil, err
	}
	var out elb.DescribeTargetHealthOutput
	for _, s := range f.groups[aws.ToString(in.TargetGroupArn)] {
		out.TargetHealthDescriptions = append(out.TargetHealthDescriptions, elbtypes.TargetHealthDescription{TargetHealth: &elbtypes.TargetHealth{State: s}})
	}
	return &out, nil
}

// withScalableTarget gives the fake a scalable target with these values.
func (f *fakeAWS) withScalableTarget(s resumestate.Scaling) {
	f.target = &aastypes.ScalableTarget{
		ResourceId: aws.String(resumestate.ScalableTargetID(mustRef())), MinCapacity: aws.Int32(s.Min), MaxCapacity: aws.Int32(s.Max), SuspendedState: resumestate.SuspendedState(s),
	}
}

func (f *fakeAWS) scaling() *resumestate.Scaling {
	if f.target == nil {
		return nil
	}
	s := resumestate.ScalingOf(*f.target)
	return &s
}

func (f *fakeAWS) tag() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tags[resumestate.ResumeTagKey]
}

func mustRef() awsx.ECSServiceRef {
	ref, err := awsx.ParseECSService(serviceARN)
	if err != nil {
		panic(err)
	}
	return ref
}
