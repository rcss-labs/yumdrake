package livecheck

import (
	"context"
	"errors"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	cwtypes "github.com/aws/aws-sdk-go-v2/service/cloudwatch/types"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
	"github.com/aws/aws-sdk-go-v2/service/lambda"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/awsx/discovery"
)

// errorCode is the AWS error code of err, and never its message, which can
// carry request details. The same rule as the running versions.
func errorCode(err error) string {
	var coded interface{ ErrorCode() string }
	switch {
	case errors.Is(err, discovery.ErrNotConnected):
		return codeNotConnected
	case errors.As(err, &coded) && coded.ErrorCode() != "":
		return coded.ErrorCode()
	case errors.Is(err, context.DeadlineExceeded):
		return "Timeout"
	default:
		return "RequestFailed"
	}
}

// clip keeps at most max characters of s, whole characters only, and marks a cut.
func clip(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	runes := []rune(s)
	return string(runes[:max]) + "…"
}

// shortTaskDefinition turns a task definition ARN into family:revision.
func shortTaskDefinition(arn string) string {
	if _, rest, ok := strings.Cut(arn, "task-definition/"); ok {
		return rest
	}
	return arn
}

// Health reads the ECS service and the Lambda functions of the target. It
// returns an error only when the context ends first; an AWS failure is the
// Error code of the section it hit.
func (s *Service) Health(ctx context.Context, t Target) (Health, error) {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	out := Health{Lambda: []LambdaHealth{}, ReadAt: s.cfg.Now()}
	var wg sync.WaitGroup
	if t.Env.HasECS() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h := s.ecsHealth(ctx, t)
			out.ECS = &h
		}()
	}
	var names []string
	var region string
	if t.Env.Lambda != nil {
		names, region = functionNames(t), t.Env.Lambda.Region
		out.Lambda = make([]LambdaHealth, len(names))
		for i, name := range names {
			wg.Add(1)
			go func() {
				defer wg.Done()
				out.Lambda[i] = s.lambdaHealth(ctx, t.Account, region, name)
			}()
		}
	}
	wg.Wait()
	if err := ctx.Err(); err != nil && errors.Is(err, context.Canceled) {
		return Health{}, err
	}
	return out, nil
}

func functionNames(t Target) []string {
	var names []string
	if t.Env.Lambda.Function != "" {
		names = append(names, t.Env.Lambda.Function)
	}
	names = append(names, t.Env.Lambda.Functions...)
	return names[:min(len(names), maxFunctions)]
}

func (s *Service) ecsHealth(ctx context.Context, t Target) ECSHealth {
	h := ECSHealth{Deployments: []Deployment{}, Events: []Event{}}
	ref, err := awsx.ParseECSService(t.Env.ECSService)
	if err != nil {
		h.Error = "InvalidConfiguration"
		return h
	}
	cfg, err := s.cfg.Discovery.For(ctx, ref.Account, ref.Region, sessionName)
	if err != nil {
		h.Error = errorCode(err)
		return h
	}
	res, err := s.cfg.NewECS(cfg).DescribeServices(ctx, &ecs.DescribeServicesInput{
		Cluster: aws.String(ref.Cluster), Services: []string{ref.Service}})
	if err != nil {
		h.Error = errorCode(err)
		return h
	}
	if len(res.Services) == 0 || aws.ToString(res.Services[0].Status) == "INACTIVE" {
		h.Error = "ServiceNotFound"
		return h
	}
	svc := res.Services[0]
	h.Status, h.Desired, h.Running, h.Pending = aws.ToString(svc.Status), svc.DesiredCount, svc.RunningCount, svc.PendingCount
	if dc := svc.DeploymentConfiguration; dc != nil && dc.DeploymentCircuitBreaker != nil {
		h.CircuitBreaker = &CircuitBreaker{Enabled: dc.DeploymentCircuitBreaker.Enable, Rollback: dc.DeploymentCircuitBreaker.Rollback}
	}
	var primary string
	for _, d := range svc.Deployments {
		if aws.ToString(d.Status) == "PRIMARY" {
			primary = aws.ToString(d.TaskDefinition)
		}
	}
	for _, d := range svc.Deployments {
		h.Deployments = append(h.Deployments, Deployment{
			ID: aws.ToString(d.Id), Status: aws.ToString(d.Status), RolloutState: string(d.RolloutState),
			RolloutStateReason: clip(aws.ToString(d.RolloutStateReason), maxTextLength),
			TaskDefinition:     shortTaskDefinition(aws.ToString(d.TaskDefinition)),
			Desired:            d.DesiredCount, Running: d.RunningCount, Pending: d.PendingCount, Failed: d.FailedTasks,
			CreatedAt: aws.ToTime(d.CreatedAt),
		})
		if d.RolloutState == ecstypes.DeploymentRolloutStateFailed && primary != "" && aws.ToString(d.TaskDefinition) != primary {
			h.RolledBack = true
		}
	}
	for _, e := range svc.Events[:min(len(svc.Events), maxEvents)] {
		h.Events = append(h.Events, Event{At: aws.ToTime(e.CreatedAt), Message: clip(aws.ToString(e.Message), maxTextLength)})
	}
	return h
}

func (s *Service) lambdaHealth(ctx context.Context, account, region, name string) LambdaHealth {
	h := LambdaHealth{Function: name, Region: region, Aliases: []Alias{}}
	cfg, err := s.cfg.Discovery.For(ctx, account, region, sessionName)
	if err != nil {
		h.Error = errorCode(err)
		return h
	}
	client := s.cfg.NewLambda(cfg)
	conf, err := client.GetFunctionConfiguration(ctx, &lambda.GetFunctionConfigurationInput{FunctionName: aws.String(name)})
	if err != nil {
		h.Error = errorCode(err)
		return h
	}
	if conf != nil {
		h.State, h.StateReason = string(conf.State), clip(aws.ToString(conf.StateReason), maxTextLength)
		h.LastUpdateStatus = string(conf.LastUpdateStatus)
		h.LastUpdateStatusReason = clip(aws.ToString(conf.LastUpdateStatusReason), maxTextLength)
		h.Runtime, h.Version, h.LastModified = string(conf.Runtime), aws.ToString(conf.Version), aws.ToString(conf.LastModified)
	}
	if aliases, err := client.ListAliases(ctx, &lambda.ListAliasesInput{FunctionName: aws.String(name), MaxItems: aws.Int32(50)}); err == nil {
		for _, a := range aliases.Aliases {
			alias := Alias{Name: aws.ToString(a.Name), Version: aws.ToString(a.FunctionVersion)}
			if a.RoutingConfig != nil {
				for version, weight := range a.RoutingConfig.AdditionalVersionWeights {
					alias.AdditionalVersion, alias.AdditionalWeight = version, weight
				}
			}
			h.Aliases = append(h.Aliases, alias)
		}
	} else {
		h.Error = errorCode(err) // the configuration was read; say the aliases were not
	}
	h.Metrics, err = s.lambdaMetrics(ctx, cfg, name)
	if err != nil {
		h.MetricsError = errorCode(err)
	}
	return h
}

func metricQuery(id, metric, stat string, name string) cwtypes.MetricDataQuery {
	return cwtypes.MetricDataQuery{Id: aws.String(id), ReturnData: aws.Bool(true), MetricStat: &cwtypes.MetricStat{
		Period: aws.Int32(metricsPeriodSecs), Stat: aws.String(stat),
		Metric: &cwtypes.Metric{Namespace: aws.String("AWS/Lambda"), MetricName: aws.String(metric),
			Dimensions: []cwtypes.Dimension{{Name: aws.String("FunctionName"), Value: aws.String(name)}}}}}
}

// lambdaMetrics reads the last hour: counts are summed over the periods, the
// duration is the highest 95th percentile of any period.
func (s *Service) lambdaMetrics(ctx context.Context, cfg aws.Config, name string) (*LambdaMetrics, error) {
	end := s.cfg.Now()
	res, err := s.cfg.NewCloudWatch(cfg).GetMetricData(ctx, &cloudwatch.GetMetricDataInput{
		StartTime: aws.Time(end.Add(-metricsWindow)), EndTime: aws.Time(end),
		MetricDataQueries: []cwtypes.MetricDataQuery{
			metricQuery("invocations", "Invocations", "Sum", name),
			metricQuery("errors", "Errors", "Sum", name),
			metricQuery("throttles", "Throttles", "Sum", name),
			metricQuery("duration_p95", "Duration", "p95", name),
		}})
	if err != nil {
		return nil, err
	}
	m := &LambdaMetrics{}
	for _, r := range res.MetricDataResults {
		var sum, highest float64
		for _, v := range r.Values {
			sum += v
			highest = max(highest, v)
		}
		switch aws.ToString(r.Id) {
		case "invocations":
			m.Invocations = sum
		case "errors":
			m.Errors = sum
		case "throttles":
			m.Throttles = sum
		case "duration_p95":
			m.DurationP95Ms = highest
		}
	}
	return m, nil
}

// StoppedTasks lists the most recent stopped tasks of the target's ECS service.
func (s *Service) StoppedTasks(ctx context.Context, t Target) (StoppedTasks, error) {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	out := StoppedTasks{Tasks: []StoppedTask{}, ReadAt: s.cfg.Now()}
	ref, err := awsx.ParseECSService(t.Env.ECSService)
	if err != nil {
		out.Error = "InvalidConfiguration"
		return out, nil
	}
	cfg, err := s.cfg.Discovery.For(ctx, ref.Account, ref.Region, sessionName)
	if err != nil {
		out.Error = errorCode(err)
		return out, nil
	}
	client := s.cfg.NewECS(cfg)
	list, err := client.ListTasks(ctx, &ecs.ListTasksInput{
		Cluster: aws.String(ref.Cluster), ServiceName: aws.String(ref.Service),
		DesiredStatus: ecstypes.DesiredStatusStopped, MaxResults: aws.Int32(maxStoppedTasks)})
	if err != nil {
		out.Error = errorCode(err)
		return out, nil
	}
	if len(list.TaskArns) == 0 {
		return out, nil
	}
	described, err := client.DescribeTasks(ctx, &ecs.DescribeTasksInput{Cluster: aws.String(ref.Cluster), Tasks: list.TaskArns})
	if err != nil {
		out.Error = errorCode(err)
		return out, nil
	}
	for _, task := range described.Tasks {
		id := aws.ToString(task.TaskArn)
		if i := strings.LastIndex(id, "/"); i >= 0 {
			id = id[i+1:]
		}
		st := StoppedTask{ID: id, TaskDefinition: shortTaskDefinition(aws.ToString(task.TaskDefinitionArn)),
			StopCode: string(task.StopCode), StoppedReason: clip(aws.ToString(task.StoppedReason), maxTextLength),
			CreatedAt: aws.ToTime(task.CreatedAt), StartedAt: task.StartedAt, StoppedAt: task.StoppedAt,
			Containers: []StoppedContainer{}}
		for _, c := range task.Containers {
			st.Containers = append(st.Containers, StoppedContainer{Name: aws.ToString(c.Name), ExitCode: c.ExitCode,
				Reason: clip(aws.ToString(c.Reason), maxTextLength)})
		}
		out.Tasks = append(out.Tasks, st)
	}
	return out, nil
}
