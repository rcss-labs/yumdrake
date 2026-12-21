// Package livecheck reads the live state of one service in one environment
// from AWS, on request: how its ECS service or Lambda function is doing, why
// its tasks stopped, and its recent log lines. Nothing is cached, because an
// answer about a deploy that just failed must not be minutes old. It uses only
// the read-only discovery credentials, never the deployment ones.
//
// Every limit is fixed here, so a caller (a person, or the assistant on their
// behalf) cannot ask for more than a bounded amount of data. An AWS error is
// reported by its code and never by its message.
package livecheck

import (
	"context"
	"errors"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	"github.com/aws/aws-sdk-go-v2/service/lambda"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

const (
	// sessionName names the assumed-role session in AWS's logs.
	sessionName = "yumdrake-orchestrator-livecheck"
	// defaultTimeout bounds one whole check.
	defaultTimeout = 10 * time.Second

	maxEvents         = 20  // ECS service events listed
	maxStoppedTasks   = 10  // stopped tasks listed
	maxFunctions      = 10  // Lambda functions of one block that are read
	maxLogGroups      = 5   // log groups read for one call
	maxLogPages       = 3   // FilterLogEvents pages read per log group
	pageSize          = 100 // events asked for per page
	maxTextLength     = 500 // characters kept of an AWS-written reason or event
	metricsWindow     = 60 * time.Minute
	metricsPeriodSecs = 300

	// Log bounds (see LogQuery).
	MinMinutes, MaxMinutes = 1, 60
	MinLines, MaxLines     = 1, 100
	DefaultMinutes         = 15
	DefaultLines           = 50
	MaxLineLength          = 500
	MaxTotalBytes          = 24000
	MaxQueryLength         = 200

	codeNotConnected = "NotConnected"
	codeNoLogs       = "NoLogGroup"
)

// ErrBadQuery means a log query is outside the bounds; the message says which.
var ErrBadQuery = errors.New("livecheck: bad query")

// Discovery builds the discovery configuration of an account;
// *discovery.Provider satisfies it.
type Discovery interface {
	For(ctx context.Context, accountID, region, sessionName string) (aws.Config, error)
}

// ECS is the part of the ECS client that Service uses.
type ECS interface {
	DescribeServices(ctx context.Context, in *ecs.DescribeServicesInput, o ...func(*ecs.Options)) (*ecs.DescribeServicesOutput, error)
	DescribeTaskDefinition(ctx context.Context, in *ecs.DescribeTaskDefinitionInput, o ...func(*ecs.Options)) (*ecs.DescribeTaskDefinitionOutput, error)
	ListTasks(ctx context.Context, in *ecs.ListTasksInput, o ...func(*ecs.Options)) (*ecs.ListTasksOutput, error)
	DescribeTasks(ctx context.Context, in *ecs.DescribeTasksInput, o ...func(*ecs.Options)) (*ecs.DescribeTasksOutput, error)
}

// Lambda is the part of the Lambda client that Service uses.
type Lambda interface {
	GetFunctionConfiguration(ctx context.Context, in *lambda.GetFunctionConfigurationInput, o ...func(*lambda.Options)) (*lambda.GetFunctionConfigurationOutput, error)
	ListAliases(ctx context.Context, in *lambda.ListAliasesInput, o ...func(*lambda.Options)) (*lambda.ListAliasesOutput, error)
}

// CloudWatch is the part of the CloudWatch client that Service uses.
type CloudWatch interface {
	GetMetricData(ctx context.Context, in *cloudwatch.GetMetricDataInput, o ...func(*cloudwatch.Options)) (*cloudwatch.GetMetricDataOutput, error)
}

// Logs is the part of the CloudWatch Logs client that Service uses.
type Logs interface {
	FilterLogEvents(ctx context.Context, in *cloudwatchlogs.FilterLogEventsInput, o ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.FilterLogEventsOutput, error)
}

// Config holds the collaborators of a Service.
type Config struct {
	// Discovery supplies the read-only credentials of each account.
	Discovery Discovery
	// NewECS, NewLambda, NewCloudWatch and NewLogs build clients from a
	// configuration; the defaults are the SDK's. Tests replace them.
	NewECS        func(aws.Config) ECS
	NewLambda     func(aws.Config) Lambda
	NewCloudWatch func(aws.Config) CloudWatch
	NewLogs       func(aws.Config) Logs
	// Now is the clock; the default is time.Now.
	Now func() time.Time
	// Timeout bounds one whole check; the default is 10 seconds.
	Timeout time.Duration
}

// Target is the service in the environment to read.
type Target struct {
	Service string
	// Account is the environment's AWS account (12 digits).
	Account string
	Env     spec.ServiceEnv
}

// Service reads live state.
type Service struct{ cfg Config }

// New returns a Service.
func New(cfg Config) *Service {
	if cfg.NewECS == nil {
		cfg.NewECS = func(c aws.Config) ECS { return ecs.NewFromConfig(c) }
	}
	if cfg.NewLambda == nil {
		cfg.NewLambda = func(c aws.Config) Lambda { return lambda.NewFromConfig(c) }
	}
	if cfg.NewCloudWatch == nil {
		cfg.NewCloudWatch = func(c aws.Config) CloudWatch { return cloudwatch.NewFromConfig(c) }
	}
	if cfg.NewLogs == nil {
		cfg.NewLogs = func(c aws.Config) Logs { return cloudwatchlogs.NewFromConfig(c) }
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultTimeout
	}
	return &Service{cfg: cfg}
}
