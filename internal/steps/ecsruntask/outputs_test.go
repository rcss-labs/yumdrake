package ecsruntask

import "testing"

func TestARunTaskReportsTheTaskItRanAndTheExitCodeOfItsContainer(t *testing.T) {
	f := newFixture(t)
	out := f.run()
	f.want(out, "succeeded")
	f.aws.mu.Lock()
	var arns []string
	for arn := range f.aws.tasks {
		arns = append(arns, arn)
	}
	f.aws.mu.Unlock()
	if len(arns) != 1 {
		t.Fatalf("tasks = %v", arns)
	}
	if len(out.Outputs) != 2 || out.Outputs["task_id"] != taskID(arns[0]) || out.Outputs["exit_code"] != "0" {
		t.Errorf("outputs = %v, want the id of %s and exit code 0", out.Outputs, arns[0])
	}
}

// After a takeover the output is the task the leg followed, not one it started.
func TestAfterATakeoverTheOutputsAreThoseOfTheAdoptedTask(t *testing.T) {
	f := newFixture(t)
	f.env.Attempt = 2
	f.presetOp("run-task", "run-task:5001", "intended", "")
	arn := f.startedTask(1)
	out := f.run()
	f.want(out, "succeeded")
	if f.aws.called("ecs:RunTask") != 0 || out.Outputs["task_id"] != taskID(arn) || out.Outputs["exit_code"] != "0" {
		t.Errorf("outputs = %v, want the id of %s", out.Outputs, arn)
	}
}

func TestARunTaskThatFailedReportsNoOutputs(t *testing.T) {
	f := newFixture(t)
	f.aws.exit = i32(3)
	out := f.run()
	f.want(out, "failed")
	if len(out.Outputs) != 0 {
		t.Errorf("outputs = %v", out.Outputs)
	}
}
