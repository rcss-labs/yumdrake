package fake

import (
	"context"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

// A job that reads {steps.x.y} of a pretend step must run with the fake runner
// too, so each fake gives every output its action has.
func TestEveryFakeGivesTheFixedOutputsOfItsAction(t *testing.T) {
	for _, use := range []string{"lambda-deploy", "lambda-invoke", "http-request", "ecs-run-task", "ecs-deploy", "s3-publish", "ecr-promote", "git-checkout", "github-workflow"} {
		t.Run(use, func(t *testing.T) {
			exec := registered(t, Options{StepTime: time.Millisecond, World: NewWorld()})[use]
			claim := stepClaim(use, "1.2.3")
			out := exec.Execute(context.Background(), newRecordingEnv(), claim)
			if out.State != "succeeded" {
				t.Fatalf("outcome = %+v", out)
			}
			names := spec.FixedOutputs(use, "")
			if len(out.Outputs) != len(names) {
				t.Fatalf("outputs = %v, want %v", out.Outputs, names)
			}
			for _, name := range names {
				if out.Outputs[name] == "" {
					t.Errorf("output %q is empty: %v", name, out.Outputs)
				}
			}
		})
	}
}

func TestAFakeThatFailsGivesNoOutputs(t *testing.T) {
	exec := registered(t, Options{StepTime: time.Millisecond, World: NewWorld()})["lambda-deploy"]
	out := exec.Execute(context.Background(), newRecordingEnv(), stepClaim("lambda-deploy", "fail"))
	if out.State != "failed" || len(out.Outputs) != 0 {
		t.Errorf("outcome = %+v", out)
	}
}
