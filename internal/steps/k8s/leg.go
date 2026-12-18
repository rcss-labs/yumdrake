package k8s

import (
	"context"
	"time"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/steps/taskleg"
)

// Task L (leg): the leg that runs the inspect, approval, act and cleanup phases.

type executor struct {
	d   Deps
	use string
}

func newExecutor(d Deps, use string) *executor {
	if d.Clock == nil {
		d.Clock = taskleg.RealClock()
	}
	if d.PollEvery <= 0 {
		d.PollEvery = 5 * time.Second
	}
	return &executor{d: d, use: use}
}

// Execute runs the step for one service.
func (x *executor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	return taskleg.End("failed", "k8s steps are not implemented yet", "")
}
