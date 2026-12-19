// Package lambdacheck is the "lambda-check" step: a read-only gate on the
// CloudWatch metrics and alarms of the functions of the service's lambda block
// (or the subset the step names), for the step's qualifier, over the step's
// window. It evaluates with lambdametrics, once, or with wait: true every
// minute until the check passes or the step's timeout ends. It changes
// nothing, takes no lock and is not restorable. Its outputs are the measured
// values (the worst over the functions).
//
// IAM actions called: cloudwatch:GetMetricData and cloudwatch:DescribeAlarms.
package lambdacheck

import (
	"context"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/lambdametrics"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
)

// Clock lets tests run the waits without real time.
type Clock interface {
	Now() time.Time
	// Sleep waits d or until ctx ends, and returns ctx's error in that case.
	Sleep(ctx context.Context, d time.Duration) error
}

// Deps are what the executor needs from the outside.
type Deps struct {
	// AWS returns an SDK configuration with the deployment credentials of an
	// account. session names the assumed role session.
	AWS func(ctx context.Context, accountID, region, session string) (aws.Config, error)
	// CloudWatch builds the CloudWatch client; nil means the SDK client
	// (pointed at Options.EndpointURL when set).
	CloudWatch func(cfg aws.Config) lambdametrics.CloudWatchAPI
	// Evaluator builds the evaluator over the client; nil means lambdametrics.New.
	Evaluator func(api lambdametrics.CloudWatchAPI) lambdametrics.Evaluator
	Options   awsx.Options
	// PollEvery is the wait between evaluations with wait: true; default 1m.
	PollEvery time.Duration
	// DefaultTimeout bounds a wait: true check whose step sets no timeout; default 15m.
	DefaultTimeout time.Duration
	Clock          Clock // nil means real time
}

type executor struct{ d Deps }

// New returns the "lambda-check" executor.
func New(d Deps) runner.Executor { return &executor{d: d} }

// Execute runs the step for one service.
func (x *executor) Execute(_ context.Context, env runner.Env, _ queue.Claimed) queue.Outcome {
	env.Log("error", "The lambda-check step is not built yet.")
	return queue.Outcome{State: "failed", FailureShort: "the lambda-check step is not built yet"}
}
