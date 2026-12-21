package livecheck

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	cwtypes "github.com/aws/aws-sdk-go-v2/service/cloudwatch/types"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	logstypes "github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
	lambdatypes "github.com/aws/aws-sdk-go-v2/service/lambda/types"
	"github.com/aws/smithy-go"

	"github.com/rcss-labs/yumdrake/internal/awsx/discovery"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

const (
	account = "111111111111"
	region  = "eu-west-1"
	ecsARN  = "arn:aws:ecs:eu-west-1:111111111111:service/main/api"
)

var now = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// fake stands in for discovery and for every AWS client at once.
type fake struct {
	mu sync.Mutex

	sessions     []string
	discoverErr  error
	ecsErr       error
	lambdaErr    error
	metricsErr   error
	logsErr      error
	service      *ecstypes.Service
	taskDefs     map[string]*ecstypes.TaskDefinition
	stopped      []ecstypes.Task
	functions    map[string]*lambda.GetFunctionConfigurationOutput
	aliases      []lambdatypes.AliasConfiguration
	metricValues map[string]float64
	// events by log group, oldest first; pages of pageSize are served with tokens.
	events map[string][]logstypes.FilteredLogEvent

	listTasksIn   *ecs.ListTasksInput
	logCalls      []*cloudwatchlogs.FilterLogEventsInput
	metricQueries []cwtypes.MetricDataQuery
}

func (f *fake) For(_ context.Context, _, _, session string) (aws.Config, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessions = append(f.sessions, session)
	return aws.Config{}, f.discoverErr
}

func (f *fake) DescribeServices(_ context.Context, _ *ecs.DescribeServicesInput, _ ...func(*ecs.Options)) (*ecs.DescribeServicesOutput, error) {
	if f.ecsErr != nil {
		return nil, f.ecsErr
	}
	if f.service == nil {
		return &ecs.DescribeServicesOutput{Failures: []ecstypes.Failure{{Reason: aws.String("MISSING")}}}, nil
	}
	return &ecs.DescribeServicesOutput{Services: []ecstypes.Service{*f.service}}, nil
}

func (f *fake) DescribeTaskDefinition(_ context.Context, in *ecs.DescribeTaskDefinitionInput, _ ...func(*ecs.Options)) (*ecs.DescribeTaskDefinitionOutput, error) {
	if f.ecsErr != nil {
		return nil, f.ecsErr
	}
	return &ecs.DescribeTaskDefinitionOutput{TaskDefinition: f.taskDefs[aws.ToString(in.TaskDefinition)]}, nil
}

func (f *fake) ListTasks(_ context.Context, in *ecs.ListTasksInput, _ ...func(*ecs.Options)) (*ecs.ListTasksOutput, error) {
	f.listTasksIn = in
	if f.ecsErr != nil {
		return nil, f.ecsErr
	}
	arns := make([]string, len(f.stopped))
	for i, task := range f.stopped {
		arns[i] = aws.ToString(task.TaskArn)
	}
	return &ecs.ListTasksOutput{TaskArns: arns}, nil
}

func (f *fake) DescribeTasks(_ context.Context, _ *ecs.DescribeTasksInput, _ ...func(*ecs.Options)) (*ecs.DescribeTasksOutput, error) {
	return &ecs.DescribeTasksOutput{Tasks: f.stopped}, nil
}

func (f *fake) GetFunctionConfiguration(_ context.Context, in *lambda.GetFunctionConfigurationInput, _ ...func(*lambda.Options)) (*lambda.GetFunctionConfigurationOutput, error) {
	if f.lambdaErr != nil {
		return nil, f.lambdaErr
	}
	return f.functions[aws.ToString(in.FunctionName)], nil
}

func (f *fake) ListAliases(_ context.Context, _ *lambda.ListAliasesInput, _ ...func(*lambda.Options)) (*lambda.ListAliasesOutput, error) {
	if f.lambdaErr != nil {
		return nil, f.lambdaErr
	}
	return &lambda.ListAliasesOutput{Aliases: f.aliases}, nil
}

func (f *fake) GetMetricData(_ context.Context, in *cloudwatch.GetMetricDataInput, _ ...func(*cloudwatch.Options)) (*cloudwatch.GetMetricDataOutput, error) {
	if f.metricsErr != nil {
		return nil, f.metricsErr
	}
	f.metricQueries = in.MetricDataQueries
	var out cloudwatch.GetMetricDataOutput
	for _, q := range in.MetricDataQueries {
		out.MetricDataResults = append(out.MetricDataResults, cwtypes.MetricDataResult{
			Id: q.Id, Values: []float64{f.metricValues[aws.ToString(q.Id)]}})
	}
	return &out, nil
}

func (f *fake) FilterLogEvents(_ context.Context, in *cloudwatchlogs.FilterLogEventsInput, _ ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.FilterLogEventsOutput, error) {
	f.logCalls = append(f.logCalls, in)
	if f.logsErr != nil {
		return nil, f.logsErr
	}
	all := f.events[aws.ToString(in.LogGroupName)]
	start := 0
	if in.NextToken != nil {
		if _, err := fmt.Sscanf(aws.ToString(in.NextToken), "%d", &start); err != nil {
			return nil, err
		}
	}
	end := min(start+pageSize, len(all))
	out := &cloudwatchlogs.FilterLogEventsOutput{Events: all[start:end]}
	if end < len(all) {
		out.NextToken = aws.String(fmt.Sprint(end))
	}
	return out, nil
}

func (f *fake) service_() *Service {
	return New(Config{
		Discovery:     f,
		NewECS:        func(aws.Config) ECS { return f },
		NewLambda:     func(aws.Config) Lambda { return f },
		NewCloudWatch: func(aws.Config) CloudWatch { return f },
		NewLogs:       func(aws.Config) Logs { return f },
		Now:           func() time.Time { return now },
	})
}

func ecsTarget() Target {
	return Target{Service: "api", Account: account, Env: spec.ServiceEnv{ECSService: ecsARN}}
}

func lambdaTarget(names ...string) Target {
	return Target{Service: "fn", Account: account, Env: spec.ServiceEnv{Lambda: &spec.LambdaBlock{Functions: names, Region: region}}}
}

type apiError struct{ code string }

func (e apiError) Error() string                 { return "secret request detail for " + e.code }
func (e apiError) ErrorCode() string             { return e.code }
func (e apiError) ErrorMessage() string          { return "do not show" }
func (e apiError) ErrorFault() smithy.ErrorFault { return smithy.FaultClient }

func deployment(id, status, rollout, reason, taskDef string) ecstypes.Deployment {
	return ecstypes.Deployment{
		Id: aws.String(id), Status: aws.String(status), RolloutState: ecstypes.DeploymentRolloutState(rollout),
		RolloutStateReason: aws.String(reason), TaskDefinition: aws.String(taskDef),
		DesiredCount: 2, RunningCount: 2, CreatedAt: aws.Time(now.Add(-time.Hour)),
	}
}

const (
	tdOld = "arn:aws:ecs:eu-west-1:111111111111:task-definition/api:5"
	tdNew = "arn:aws:ecs:eu-west-1:111111111111:task-definition/api:6"
)

func TestHealthDetectsARollback(t *testing.T) {
	f := &fake{service: &ecstypes.Service{
		Status: aws.String("ACTIVE"), DesiredCount: 2, RunningCount: 2, PendingCount: 0,
		DeploymentConfiguration: &ecstypes.DeploymentConfiguration{
			DeploymentCircuitBreaker: &ecstypes.DeploymentCircuitBreaker{Enable: true, Rollback: true}},
		Deployments: []ecstypes.Deployment{
			deployment("ecs-svc/2", "PRIMARY", "COMPLETED", "ECS deployment completed", tdOld),
			deployment("ecs-svc/1", "INACTIVE", "FAILED", "ECS deployment circuit breaker: tasks failed to start", tdNew),
		},
	}}
	for i := range 30 {
		f.service.Events = append(f.service.Events, ecstypes.ServiceEvent{
			CreatedAt: aws.Time(now.Add(-time.Duration(i) * time.Minute)), Message: aws.String(fmt.Sprintf("event %d", i))})
	}
	got, err := f.service_().Health(context.Background(), ecsTarget())
	if err != nil {
		t.Fatalf("Health: %v", err)
	}
	if got.ECS == nil || got.ECS.Error != "" {
		t.Fatalf("ECS = %+v, want a clean read", got.ECS)
	}
	if !got.ECS.RolledBack {
		t.Error("RolledBack = false, want true: a deployment failed and the primary runs an older task definition")
	}
	if len(got.ECS.Deployments) != 2 || got.ECS.Deployments[1].RolloutState != "FAILED" ||
		got.ECS.Deployments[1].RolloutStateReason != "ECS deployment circuit breaker: tasks failed to start" ||
		got.ECS.Deployments[1].TaskDefinition != "api:6" {
		t.Errorf("deployments = %+v", got.ECS.Deployments)
	}
	if got.ECS.CircuitBreaker == nil || !got.ECS.CircuitBreaker.Rollback {
		t.Errorf("circuit breaker = %+v, want enabled with rollback", got.ECS.CircuitBreaker)
	}
	if got.ECS.Desired != 2 || got.ECS.Running != 2 || got.ECS.Status != "ACTIVE" {
		t.Errorf("counts = %+v", got.ECS)
	}
	if len(got.ECS.Events) != 20 || got.ECS.Events[0].Message != "event 0" {
		t.Errorf("events = %d (first %q), want the newest 20", len(got.ECS.Events), got.ECS.Events[0].Message)
	}
	if len(f.sessions) == 0 || f.sessions[0] != "yumdrake-orchestrator-livecheck" {
		t.Errorf("sessions = %v, want the livecheck session", f.sessions)
	}
	if len(got.Lambda) != 0 {
		t.Errorf("Lambda = %+v, want none for an ECS-only service", got.Lambda)
	}
}

func TestHealthIsNotARollbackWhenTheFailedDeploymentIsStillPrimary(t *testing.T) {
	f := &fake{service: &ecstypes.Service{Status: aws.String("ACTIVE"), Deployments: []ecstypes.Deployment{
		deployment("ecs-svc/2", "PRIMARY", "IN_PROGRESS", "", tdNew),
		deployment("ecs-svc/1", "ACTIVE", "COMPLETED", "", tdOld),
	}}}
	got, _ := f.service_().Health(context.Background(), ecsTarget())
	if got.ECS == nil || got.ECS.RolledBack {
		t.Errorf("RolledBack = true for a rollout still in progress")
	}
}

func TestHealthReportsAnAWSErrorByCodeOnly(t *testing.T) {
	f := &fake{ecsErr: apiError{"AccessDeniedException"}}
	got, err := f.service_().Health(context.Background(), ecsTarget())
	if err != nil {
		t.Fatalf("Health: %v", err)
	}
	if got.ECS == nil || got.ECS.Error != "AccessDeniedException" {
		t.Fatalf("ECS = %+v, want error AccessDeniedException", got.ECS)
	}
	if len(got.ECS.Deployments) != 0 || got.ECS.Events == nil {
		t.Errorf("a failed read carries no data, and lists are never nil: %+v", got.ECS)
	}
}

func TestHealthReportsAnAccountThatIsNotConnected(t *testing.T) {
	f := &fake{discoverErr: discovery.ErrNotConnected}
	got, _ := f.service_().Health(context.Background(), ecsTarget())
	if got.ECS == nil || got.ECS.Error != "NotConnected" {
		t.Errorf("ECS = %+v, want error NotConnected", got.ECS)
	}
}

func TestHealthReadsALambdaFunction(t *testing.T) {
	f := &fake{
		functions: map[string]*lambda.GetFunctionConfigurationOutput{"billing": {
			FunctionName: aws.String("billing"), State: lambdatypes.StateActive,
			LastUpdateStatus: lambdatypes.LastUpdateStatusFailed, LastUpdateStatusReason: aws.String("The image could not be pulled"),
			Runtime: lambdatypes.RuntimePython312, Version: aws.String("$LATEST"), LastModified: aws.String("2026-12-01T11:00:00.000+0000")}},
		aliases: []lambdatypes.AliasConfiguration{{Name: aws.String("live"), FunctionVersion: aws.String("7"),
			RoutingConfig: &lambdatypes.AliasRoutingConfiguration{AdditionalVersionWeights: map[string]float64{"8": 0.1}}}},
		metricValues: map[string]float64{"invocations": 120, "errors": 9, "throttles": 2, "duration_p95": 840},
	}
	got, err := f.service_().Health(context.Background(), lambdaTarget("billing"))
	if err != nil {
		t.Fatalf("Health: %v", err)
	}
	if got.ECS != nil || len(got.Lambda) != 1 {
		t.Fatalf("health = %+v, want one Lambda section and no ECS", got)
	}
	fn := got.Lambda[0]
	if fn.Function != "billing" || fn.LastUpdateStatus != "Failed" || fn.LastUpdateStatusReason != "The image could not be pulled" || fn.State != "Active" {
		t.Errorf("function = %+v", fn)
	}
	if len(fn.Aliases) != 1 || fn.Aliases[0].Name != "live" || fn.Aliases[0].Version != "7" || fn.Aliases[0].AdditionalVersion != "8" || fn.Aliases[0].AdditionalWeight != 0.1 {
		t.Errorf("aliases = %+v", fn.Aliases)
	}
	if fn.Metrics == nil || fn.Metrics.Invocations != 120 || fn.Metrics.Errors != 9 || fn.Metrics.Throttles != 2 || fn.Metrics.DurationP95Ms != 840 {
		t.Errorf("metrics = %+v", fn.Metrics)
	}
}

func TestHealthKeepsLambdaConfigurationWhenOnlyMetricsAreDenied(t *testing.T) {
	f := &fake{
		functions:  map[string]*lambda.GetFunctionConfigurationOutput{"billing": {State: lambdatypes.StateActive}},
		metricsErr: apiError{"AccessDeniedException"},
	}
	got, _ := f.service_().Health(context.Background(), lambdaTarget("billing"))
	fn := got.Lambda[0]
	if fn.Error != "" || fn.State != "Active" || fn.Metrics != nil || fn.MetricsError != "AccessDeniedException" {
		t.Errorf("function = %+v, want the configuration with a metrics error code", fn)
	}
}

func TestStoppedTasksShowExitCodesAndReasons(t *testing.T) {
	code := int32(137)
	f := &fake{stopped: []ecstypes.Task{{
		TaskArn: aws.String("arn:aws:ecs:eu-west-1:111111111111:task/main/0123456789abcdef"), TaskDefinitionArn: aws.String(tdNew),
		StopCode: ecstypes.TaskStopCodeEssentialContainerExited, StoppedReason: aws.String("Essential container in task exited"),
		CreatedAt: aws.Time(now.Add(-10 * time.Minute)), StoppedAt: aws.Time(now.Add(-5 * time.Minute)),
		Containers: []ecstypes.Container{
			{Name: aws.String("app"), ExitCode: &code, Reason: aws.String("OutOfMemoryError: Container killed due to memory usage")},
			{Name: aws.String("sidecar")},
		},
	}}}
	got, err := f.service_().StoppedTasks(context.Background(), ecsTarget())
	if err != nil {
		t.Fatalf("StoppedTasks: %v", err)
	}
	in := f.listTasksIn
	if in == nil || in.DesiredStatus != ecstypes.DesiredStatusStopped || aws.ToString(in.ServiceName) != "api" || aws.ToString(in.Cluster) != "main" || aws.ToInt32(in.MaxResults) != 10 {
		t.Errorf("ListTasks input = %+v, want stopped tasks of service api in cluster main, at most 10", in)
	}
	if len(got.Tasks) != 1 {
		t.Fatalf("tasks = %+v", got.Tasks)
	}
	task := got.Tasks[0]
	if task.ID != "0123456789abcdef" || task.TaskDefinition != "api:6" || task.StopCode != "EssentialContainerExited" ||
		task.StoppedReason != "Essential container in task exited" || task.StoppedAt == nil {
		t.Errorf("task = %+v", task)
	}
	if len(task.Containers) != 2 || task.Containers[0].ExitCode == nil || *task.Containers[0].ExitCode != 137 ||
		!strings.HasPrefix(task.Containers[0].Reason, "OutOfMemoryError") || task.Containers[1].ExitCode != nil {
		t.Errorf("containers = %+v", task.Containers)
	}
}

func TestStoppedTasksReportAnAWSErrorByCode(t *testing.T) {
	f := &fake{ecsErr: apiError{"AccessDeniedException"}}
	got, _ := f.service_().StoppedTasks(context.Background(), ecsTarget())
	if got.Error != "AccessDeniedException" || got.Tasks == nil {
		t.Errorf("stopped = %+v, want the code and an empty list", got)
	}
}

func logTarget(group string) Target {
	return Target{Service: "api", Account: account, Env: spec.ServiceEnv{ECSService: ecsARN, Logs: &spec.LogsBlock{Group: group, Region: region}}}
}

func eventAt(offset time.Duration, message string) logstypes.FilteredLogEvent {
	return logstypes.FilteredLogEvent{Timestamp: aws.Int64(now.Add(offset).UnixMilli()), Message: aws.String(message), LogStreamName: aws.String("stream")}
}

func TestLogsRefuseQueriesOutsideTheBounds(t *testing.T) {
	for name, q := range map[string]LogQuery{
		"minutes over":   {Minutes: 61},
		"minutes under":  {Minutes: -1},
		"lines over":     {Lines: 101},
		"lines under":    {Lines: -5},
		"match too long": {Match: strings.Repeat("x", 201)},
	} {
		f := &fake{}
		_, err := f.service_().Logs(context.Background(), logTarget("/ecs/api"), q)
		if !errors.Is(err, ErrBadQuery) {
			t.Errorf("%s: err = %v, want ErrBadQuery", name, err)
		}
		if len(f.logCalls) != 0 || len(f.sessions) != 0 {
			t.Errorf("%s: AWS was called for a refused query", name)
		}
	}
}

func TestLogsUseTheDefaultsAndReturnTheNewestLinesOldestFirst(t *testing.T) {
	f := &fake{events: map[string][]logstypes.FilteredLogEvent{}}
	for i := range 80 {
		f.events["/ecs/api"] = append(f.events["/ecs/api"], eventAt(-time.Duration(80-i)*time.Second, fmt.Sprintf("line %d", i)))
	}
	got, err := f.service_().Logs(context.Background(), logTarget("/ecs/api"), LogQuery{})
	if err != nil {
		t.Fatalf("Logs: %v", err)
	}
	in := f.logCalls[0]
	if aws.ToInt64(in.StartTime) != now.Add(-15*time.Minute).UnixMilli() || aws.ToInt64(in.EndTime) != now.UnixMilli() {
		t.Errorf("window = %d..%d, want the last 15 minutes", aws.ToInt64(in.StartTime), aws.ToInt64(in.EndTime))
	}
	if len(got.Lines) != 50 || got.Lines[0].Message != "line 30" || got.Lines[49].Message != "line 79" {
		t.Fatalf("lines = %d (first %q), want the newest 50 in time order", len(got.Lines), got.Lines[0].Message)
	}
	if !got.Truncated {
		t.Error("Truncated = false, but 30 matching lines were left out")
	}
	if len(got.Groups) != 1 || got.Groups[0] != "/ecs/api" {
		t.Errorf("groups = %v", got.Groups)
	}
}

func TestLogsCutLongLinesWithoutSplittingACharacter(t *testing.T) {
	f := &fake{events: map[string][]logstypes.FilteredLogEvent{"/ecs/api": {eventAt(-time.Second, strings.Repeat("é", 800))}}}
	got, _ := f.service_().Logs(context.Background(), logTarget("/ecs/api"), LogQuery{})
	msg := got.Lines[0].Message
	if !utf8.ValidString(msg) || utf8.RuneCountInString(msg) > MaxLineLength+1 || !strings.HasSuffix(msg, "…") {
		t.Errorf("message has %d runes, valid=%v, want at most 500 plus a marker", utf8.RuneCountInString(msg), utf8.ValidString(msg))
	}
}

func TestLogsStayUnderTheByteBudget(t *testing.T) {
	f := &fake{events: map[string][]logstypes.FilteredLogEvent{}}
	for i := range 100 {
		f.events["/ecs/api"] = append(f.events["/ecs/api"], eventAt(-time.Duration(100-i)*time.Second, fmt.Sprintf("%03d", i)+strings.Repeat("a", 497)))
	}
	got, _ := f.service_().Logs(context.Background(), logTarget("/ecs/api"), LogQuery{Lines: 100})
	var total int
	for _, line := range got.Lines {
		total += len(line.Message)
	}
	if total > MaxTotalBytes || len(got.Lines) != 48 || got.Lines[47].Message[:3] != "099" || !got.Truncated {
		t.Errorf("total bytes = %d, lines = %d, want at most 24000 bytes: the 48 newest lines", total, len(got.Lines))
	}
}

func TestLogsReadAtMostThreePagesPerGroup(t *testing.T) {
	f := &fake{events: map[string][]logstypes.FilteredLogEvent{}}
	for i := range 450 {
		f.events["/ecs/api"] = append(f.events["/ecs/api"], eventAt(-time.Duration(450-i)*time.Second/2, fmt.Sprintf("l%d", i)))
	}
	got, _ := f.service_().Logs(context.Background(), logTarget("/ecs/api"), LogQuery{})
	if len(f.logCalls) != 3 {
		t.Errorf("FilterLogEvents calls = %d, want 3", len(f.logCalls))
	}
	if !got.Truncated || !got.WindowNotReached {
		t.Error("a fourth page was left unread: want Truncated and WindowNotReached")
	}
}

func TestLogsPassTheMatchAsAQuotedTermAndErrorsAsAnAnyOfPattern(t *testing.T) {
	f := &fake{}
	_, _ = f.service_().Logs(context.Background(), logTarget("/ecs/api"), LogQuery{Match: `bad "thing"`})
	if got := aws.ToString(f.logCalls[0].FilterPattern); got != `"bad \"thing\""` {
		t.Errorf("pattern = %s, want the text as one quoted term", got)
	}
	f = &fake{}
	_, _ = f.service_().Logs(context.Background(), logTarget("/ecs/api"), LogQuery{ErrorsOnly: true})
	if got := aws.ToString(f.logCalls[0].FilterPattern); !strings.Contains(got, "?ERROR") || !strings.Contains(got, "?Exception") {
		t.Errorf("pattern = %q, want an any-of error pattern", got)
	}
}

func TestLogsKeepOnlyErrorLinesWhenAMatchIsAlsoGiven(t *testing.T) {
	f := &fake{events: map[string][]logstypes.FilteredLogEvent{"/ecs/api": {
		eventAt(-3*time.Second, "db timeout ok"), eventAt(-2*time.Second, "db timeout ERROR connection lost")}}}
	got, _ := f.service_().Logs(context.Background(), logTarget("/ecs/api"), LogQuery{Match: "db timeout", ErrorsOnly: true})
	if len(got.Lines) != 1 || !strings.Contains(got.Lines[0].Message, "ERROR") {
		t.Errorf("lines = %+v", got.Lines)
	}
}

func TestLogsFindTheGroupsOfTheTaskDefinitionWhenTheInventoryNamesNone(t *testing.T) {
	f := &fake{
		service: &ecstypes.Service{Status: aws.String("ACTIVE"), TaskDefinition: aws.String(tdOld)},
		taskDefs: map[string]*ecstypes.TaskDefinition{tdOld: {ContainerDefinitions: []ecstypes.ContainerDefinition{
			{LogConfiguration: &ecstypes.LogConfiguration{LogDriver: ecstypes.LogDriverAwslogs, Options: map[string]string{"awslogs-group": "/ecs/api", "awslogs-region": region}}},
			{LogConfiguration: &ecstypes.LogConfiguration{LogDriver: ecstypes.LogDriverAwslogs, Options: map[string]string{"awslogs-group": "/ecs/api", "awslogs-region": region}}},
			{LogConfiguration: &ecstypes.LogConfiguration{LogDriver: ecstypes.LogDriverFluentd}},
		}}},
		events: map[string][]logstypes.FilteredLogEvent{"/ecs/api": {eventAt(-time.Second, "hello")}},
	}
	got, err := f.service_().Logs(context.Background(), ecsTarget(), LogQuery{})
	if err != nil || len(got.Lines) != 1 || len(got.Groups) != 1 || got.Groups[0] != "/ecs/api" {
		t.Errorf("logs = %+v, %v, want one group read once", got, err)
	}
}

func TestLogsFallBackToTheFunctionLogGroup(t *testing.T) {
	f := &fake{events: map[string][]logstypes.FilteredLogEvent{"/aws/lambda/billing": {eventAt(-time.Second, "START RequestId")}}}
	got, _ := f.service_().Logs(context.Background(), lambdaTarget("billing"), LogQuery{})
	if len(got.Groups) != 1 || got.Groups[0] != "/aws/lambda/billing" || len(got.Lines) != 1 {
		t.Errorf("logs = %+v", got)
	}
}

func TestLogsReportAnAWSErrorByCode(t *testing.T) {
	f := &fake{logsErr: apiError{"AccessDeniedException"}}
	got, err := f.service_().Logs(context.Background(), logTarget("/ecs/api"), LogQuery{})
	if err != nil || got.Error != "AccessDeniedException" || got.Lines == nil {
		t.Errorf("logs = %+v, %v, want error code AccessDeniedException and an empty list", got, err)
	}
}

func TestLogsSayWhenThereIsNoLogGroup(t *testing.T) {
	f := &fake{}
	got, _ := f.service_().Logs(context.Background(), Target{Service: "site", Account: account, Env: spec.ServiceEnv{}}, LogQuery{})
	if got.Error != "NoLogGroup" {
		t.Errorf("error = %q, want NoLogGroup", got.Error)
	}
}
