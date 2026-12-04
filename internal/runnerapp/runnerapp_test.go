package runnerapp

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
)

type recordingRegistrar map[string]runner.Executor

func (r recordingRegistrar) Register(kind string, e runner.Executor) { r[kind] = e }

type plainExecutor struct{}

func (plainExecutor) Execute(context.Context, runner.Env, queue.Claimed) queue.Outcome {
	return queue.Outcome{State: "succeeded"}
}

func TestEveryActionWithFixedOutputsIsGuardedAndNoOtherIs(t *testing.T) {
	registered := recordingRegistrar{}
	g := guardingRegistrar{Registrar: registered}
	withOutputs := []string{"lambda-deploy", "lambda-invoke", "ecs-run-task", "ecs-deploy", "s3-publish", "ecr-promote", "git-checkout", "github-workflow"}
	others := []string{"run-code", "verify", "slack-message", "restore-lambda", "restore-publish", "ecs-restart", "resolve"}
	for _, kind := range append(append([]string{}, withOutputs...), others...) {
		g.Register(kind, plainExecutor{})
	}
	for _, kind := range withOutputs {
		if !strings.Contains(fmt.Sprintf("%T", registered[kind]), "outputguard.") {
			t.Errorf("%s is registered as %T, not behind the output guard", kind, registered[kind])
		}
	}
	for _, kind := range others {
		if _, plain := registered[kind].(plainExecutor); !plain {
			t.Errorf("%s is wrapped although it has no fixed outputs: %T", kind, registered[kind])
		}
	}
}
