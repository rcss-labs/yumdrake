package logcheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	cwtypes "github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
	"github.com/aws/smithy-go"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	runID      = 77
	legID      = 9001
	account    = "111111111111"
	region     = "eu-west-1"
	serviceARN = "arn:aws:ecs:eu-west-1:111111111111:service/prod/api"
	taskDefNow = "arn:aws:ecs:eu-west-1:111111111111:task-definition/api:8"
	groupWeb   = "/ecs/api"
)

var t0 = time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

// fakeClock advances only when the leg sleeps. onSleep, when set, runs before
// each sleep (a test uses it to stop the runner or to ingest events).
type fakeClock struct {
	mu      sync.Mutex
	t       time.Time
	sleeps  int
	onSleep func(c *fakeClock, n int) error
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	c.sleeps++
	n, hook := c.sleeps, c.onSleep
	c.mu.Unlock()
	if hook != nil {
		if err := hook(c, n); err != nil {
			return err
		}
	}
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
	return ctx.Err()
}

type logEvent struct {
	id       string
	at       time.Time // the event's timestamp
	visible  time.Time // when CloudWatch shows it (ingestion delay)
	message  string
	logGroup string
}

type readCall struct {
	group      string
	start, end int64
	pattern    string
	at         time.Time
}

// fakeAWS is an in-memory CloudWatch Logs and ECS.
type fakeAWS struct {
	mu    sync.Mutex
	clock *fakeClock

	events   []logEvent
	pageSize int
	// emptyFirstPage makes every read start with a page that has no events and a token.
	emptyFirstPage bool
	// forceMorePages makes every page carry a token, so the log never ends.
	forceMorePages bool
	// failReads maps the number of the read call (1-based, counted over all calls) to the error it fails with.
	failReads func(n int, now time.Time) error
	reads     []readCall
	// calls counts every FilterLogEvents call, pages included; onCall runs at the start of each.
	calls  int
	onCall func(n int)
	nextID int

	// ECS
	serviceTaskDef string
	taskDefs       map[string]ecstypes.TaskDefinition
	ecsErr         error
	ecsCalls       int
}

func newFakeAWS(clock *fakeClock) *fakeAWS {
	f := &fakeAWS{clock: clock, pageSize: 100, serviceTaskDef: taskDefNow, taskDefs: map[string]ecstypes.TaskDefinition{}}
	f.taskDefs[taskDefNow] = ecstypes.TaskDefinition{ContainerDefinitions: []ecstypes.ContainerDefinition{awslogsContainer("app", groupWeb, "")}}
	return f
}

func awslogsContainer(name, group, region string) ecstypes.ContainerDefinition {
	options := map[string]string{"awslogs-group": group, "awslogs-stream-prefix": "app"}
	if region != "" {
		options["awslogs-region"] = region
	}
	return ecstypes.ContainerDefinition{Name: aws.String(name), LogConfiguration: &ecstypes.LogConfiguration{LogDriver: ecstypes.LogDriverAwslogs, Options: options}}
}

// add puts an event into the log group: stamped at, shown by CloudWatch from visible.
func (f *fakeAWS) add(group, message string, at, visible time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	f.events = append(f.events, logEvent{id: "event-" + strconv.Itoa(f.nextID), at: at, visible: visible, message: message, logGroup: group})
}

func (f *fakeAWS) readCount() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.reads) }

func (f *fakeAWS) lastRead() readCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads[len(f.reads)-1]
}

type apiError struct{ code string }

func (e apiError) Error() string        { return "secret detail of " + e.code }
func (e apiError) ErrorCode() string    { return e.code }
func (e apiError) ErrorMessage() string { return "secret detail" }
func (e apiError) ErrorFault() smithy.ErrorFault {
	switch e.code {
	case "AccessDeniedException", "InvalidParameterException", "ResourceNotFoundException", "BadGateway":
		return smithy.FaultClient
	}
	return smithy.FaultServer
}

func (f *fakeAWS) FilterLogEvents(_ context.Context, in *cloudwatchlogs.FilterLogEventsInput, _ ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.FilterLogEventsOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.clock.Now()
	f.calls++
	if f.onCall != nil {
		f.onCall(f.calls)
	}
	token := aws.ToString(in.NextToken)
	if token == "" {
		f.reads = append(f.reads, readCall{group: aws.ToString(in.LogGroupName), start: aws.ToInt64(in.StartTime), end: aws.ToInt64(in.EndTime), pattern: aws.ToString(in.FilterPattern), at: now})
	}
	if f.failReads != nil {
		if err := f.failReads(len(f.reads), now); err != nil {
			return nil, err
		}
	}
	if aws.ToString(in.LogGroupName) == "" {
		return nil, errors.New("no log group name")
	}
	var matching []logEvent
	for _, e := range f.events {
		ts := e.at.UnixMilli()
		if e.logGroup != aws.ToString(in.LogGroupName) || e.visible.After(now) ||
			ts < aws.ToInt64(in.StartTime) || (in.EndTime != nil && ts > aws.ToInt64(in.EndTime)) ||
			!strings.Contains(e.message, aws.ToString(in.FilterPattern)) {
			continue
		}
		matching = append(matching, e)
	}
	offset := 0
	if token != "" {
		offset, _ = strconv.Atoi(token)
	}
	if f.emptyFirstPage && token == "" {
		return &cloudwatchlogs.FilterLogEventsOutput{NextToken: aws.String("0")}, nil
	}
	offset = min(offset, len(matching))
	end := min(offset+f.pageSize, len(matching))
	out := &cloudwatchlogs.FilterLogEventsOutput{}
	for _, e := range matching[offset:end] {
		out.Events = append(out.Events, cwtypes.FilteredLogEvent{EventId: aws.String(e.id), Timestamp: aws.Int64(e.at.UnixMilli()), Message: aws.String(e.message)})
	}
	if end < len(matching) || f.forceMorePages {
		out.NextToken = aws.String(strconv.Itoa(end))
	}
	return out, nil
}

func (f *fakeAWS) DescribeServices(_ context.Context, in *ecs.DescribeServicesInput, _ ...func(*ecs.Options)) (*ecs.DescribeServicesOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ecsCalls++
	if f.ecsErr != nil {
		return nil, f.ecsErr
	}
	if aws.ToString(in.Cluster) != "prod" || len(in.Services) != 1 || in.Services[0] != "api" {
		return nil, errors.New("unexpected service")
	}
	return &ecs.DescribeServicesOutput{Services: []ecstypes.Service{{ServiceName: aws.String("api"), TaskDefinition: aws.String(f.serviceTaskDef)}}}, nil
}

func (f *fakeAWS) DescribeTaskDefinition(_ context.Context, in *ecs.DescribeTaskDefinitionInput, _ ...func(*ecs.Options)) (*ecs.DescribeTaskDefinitionOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ecsCalls++
	if f.ecsErr != nil {
		return nil, f.ecsErr
	}
	def, ok := f.taskDefs[aws.ToString(in.TaskDefinition)]
	if !ok {
		return nil, apiError{"ClientException"}
	}
	return &ecs.DescribeTaskDefinitionOutput{TaskDefinition: &def}, nil
}

// fixture runs the executor against the in-memory AWS.
type fixture struct {
	t     *testing.T
	aws   *fakeAWS
	env   *runnertest.Env
	clock *fakeClock
	plan  manifest.StepPlan
	// regions lists the regions credentials were asked for.
	regions []string
	ctx     context.Context
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	clock := &fakeClock{t: t0}
	f := &fixture{t: t, clock: clock, aws: newFakeAWS(clock), env: &runnertest.Env{Attempt: 1}, ctx: context.Background()}
	f.plan = manifest.StepPlan{Name: "watch", Use: "log-check", Pattern: "ERROR", Watch: 5 * time.Minute, LogsFromTaskDefinition: true}
	return f
}

// withBlock makes the plan name the groups, as a logs block does.
func (f *fixture) withBlock(groups ...manifest.LogGroup) {
	f.plan.LogsFromTaskDefinition = false
	f.plan.LogGroups = groups
}

func (f *fixture) run() queue.Outcome {
	f.t.Helper()
	svc := manifest.Service{Name: "api", Group: "g", ECSService: serviceARN, Steps: []manifest.StepPlan{f.plan}}
	raw, err := json.Marshal(manifest.Manifest{ID: "manifest-1", RunID: runID, AWSAccount: account, Services: []manifest.Service{svc}})
	if err != nil {
		f.t.Fatal(err)
	}
	snapshot, err := json.Marshal(spec.Job{ID: "job", Steps: []spec.Step{{Name: "watch", Use: "log-check"}}})
	if err != nil {
		f.t.Fatal(err)
	}
	task := queue.Claimed{
		Leg:  store.Leg{ID: legID, RunID: runID, Kind: "step", Service: "api", Attempt: f.env.Attempt},
		Run:  store.Run{ID: runID, AWSAccount: account, Manifest: raw, JobSnapshot: snapshot},
		Step: &store.RunStep{Name: "watch", Use: "log-check"},
	}
	d := Deps{
		AWS: func(_ context.Context, acct, r, session string) (aws.Config, error) {
			if acct != account || !strings.HasPrefix(session, "yumdrake-runner-logcheck-") {
				f.t.Errorf("credentials asked for %s in %s as %s", acct, r, session)
			}
			f.regions = append(f.regions, r)
			return aws.Config{Region: r}, nil
		},
		Clients:   func(aws.Config, string) Clients { return Clients{ECS: f.aws, Logs: f.aws} },
		PollEvery: 15 * time.Second, Clock: f.clock,
	}
	return New(d).Execute(f.ctx, f.env, task)
}

func (f *fixture) want(out queue.Outcome, state string) {
	f.t.Helper()
	if out.State != state {
		f.t.Fatalf("outcome = %q %q (%s), want %q\nlog:\n%s", out.State, out.FailureShort, out.FailureDetail, state, f.log())
	}
}

func (f *fixture) log() string {
	var b strings.Builder
	for _, l := range f.env.Lines() {
		b.WriteString(l.Level + ": " + l.Text + "\n")
	}
	return b.String()
}

// count reads the matches the outcome reports.
func (f *fixture) count(out queue.Outcome) int {
	f.t.Helper()
	var res struct{ Matches int }
	if err := json.Unmarshal(out.Result, &res); err != nil {
		f.t.Fatalf("result %q: %v", out.Result, err)
	}
	return res.Matches
}

var _ = fmt.Sprintf
