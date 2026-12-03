package ecsruntask

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
)

func TestRunTaskExitingWithZeroSucceedsAndStartsOneTaskWithTheServicesSettings(t *testing.T) {
	f := newFixture(t)
	f.plan.Command = []string{"./manage", "migrate", "--name=a b", "{literal}", "x  y"}
	f.want(f.run(), "succeeded")
	if f.aws.called("ecs:RunTask") != 1 || f.aws.called("ecs:RegisterTaskDefinition") != 0 {
		t.Errorf("calls: %v", f.aws.calls)
	}
	in := f.aws.runInputs[0]
	if aws.ToString(in.Cluster) != "prod" || aws.ToString(in.TaskDefinition) != taskDef || aws.ToInt32(in.Count) != 1 {
		t.Errorf("cluster %q, task definition %q, count %d", aws.ToString(in.Cluster), aws.ToString(in.TaskDefinition), aws.ToInt32(in.Count))
	}
	if in.LaunchType != ecstypes.LaunchTypeFargate || aws.ToString(in.PlatformVersion) != "1.4.0" || len(in.CapacityProviderStrategy) != 0 {
		t.Errorf("launch %q, platform %q, strategy %v", in.LaunchType, aws.ToString(in.PlatformVersion), in.CapacityProviderStrategy)
	}
	vpc := in.NetworkConfiguration.AwsvpcConfiguration
	if strings.Join(vpc.Subnets, ",") != "subnet-a,subnet-b" || strings.Join(vpc.SecurityGroups, ",") != "sg-1" || vpc.AssignPublicIp != ecstypes.AssignPublicIpDisabled {
		t.Errorf("network = %+v", vpc)
	}
	// Review focus 5: the command reaches the container as the list the plan holds, item for item.
	override := in.Overrides.ContainerOverrides[0]
	if aws.ToString(override.Name) != "app" || strings.Join(override.Command, "\x00") != strings.Join(f.plan.Command, "\x00") || len(override.Command) != 5 {
		t.Errorf("override = %+v", override)
	}
	if tagOf(in, "yumdrake:run") != "1042" || tagOf(in, "yumdrake:leg") != "5001" {
		t.Errorf("tags = %+v", in.Tags)
	}
}

func TestRunTaskCopiesACapacityProviderStrategyInsteadOfALaunchType(t *testing.T) {
	f := newFixture(t)
	f.aws.svc.LaunchType = ""
	f.aws.svc.CapacityProviderStrategy = []ecstypes.CapacityProviderStrategyItem{{CapacityProvider: aws.String("FARGATE_SPOT"), Weight: 1}}
	f.want(f.run(), "succeeded")
	in := f.aws.runInputs[0]
	if in.LaunchType != "" || len(in.CapacityProviderStrategy) != 1 || aws.ToString(in.CapacityProviderStrategy[0].CapacityProvider) != "FARGATE_SPOT" {
		t.Errorf("launch %q, strategy %+v", in.LaunchType, in.CapacityProviderStrategy)
	}
}

func TestRunTaskRunsTheCurrentRevisionUnchangedWithoutAVersion(t *testing.T) {
	f := newFixture(t)
	f.want(f.run(), "succeeded")
	if f.aws.called("ecs:RegisterTaskDefinition") != 0 || aws.ToString(f.aws.runInputs[0].TaskDefinition) != taskDef {
		t.Errorf("calls: %v", f.aws.calls)
	}
}

func TestRunTaskWithAVersionRegistersARevisionWithItsImageAndRunsThat(t *testing.T) {
	f := newFixture(t)
	f.withNewRevision()
	f.want(f.run(), "succeeded")
	if f.aws.called("ecs:RegisterTaskDefinition") != 1 || len(f.aws.registered) != 1 {
		t.Fatalf("calls: %v", f.aws.calls)
	}
	reg := f.aws.registered[0]
	if got := aws.ToString(reg.ContainerDefinitions[0].Image); got != repoURI+"@"+digest {
		t.Errorf("image = %q", got)
	}
	var tags []string
	for _, tag := range reg.Tags {
		tags = append(tags, aws.ToString(tag.Key)+"="+aws.ToString(tag.Value))
	}
	for _, want := range []string{"yumdrake:version=1.4.2", "yumdrake:run=1042", "yumdrake:leg=5001"} {
		if !strings.Contains(strings.Join(tags, " "), want) {
			t.Errorf("tags %v lack %s", tags, want)
		}
	}
	if got := aws.ToString(f.aws.runInputs[0].TaskDefinition); got != "arn:aws:ecs:eu-west-1:111111111111:task-definition/web:2" {
		t.Errorf("the task ran %q, not the new revision", got)
	}
}

func TestRunTaskAdoptsTheRevisionAnEarlierAttemptRegisteredInsteadOfRegisteringAnother(t *testing.T) {
	f := newFixture(t)
	f.withNewRevision()
	f.env.Attempt = 2
	f.presetOp("register-task-definition", "register-task-definition:5001", "intended", "")
	const earlier = "arn:aws:ecs:eu-west-1:111111111111:task-definition/web:8"
	f.aws.addDef(earlier, f.aws.defs[taskDef], stampTags(runID, legID, "migrate"))
	f.want(f.run(), "succeeded")
	if f.aws.called("ecs:RegisterTaskDefinition") != 0 || aws.ToString(f.aws.runInputs[0].TaskDefinition) != earlier {
		t.Errorf("calls: %v; ran %q", f.aws.calls, aws.ToString(f.aws.runInputs[0].TaskDefinition))
	}
}

func TestRunTaskFailsTheWholeStepWhenNoContainerUsesTheServicesRepository(t *testing.T) {
	f := newFixture(t)
	f.withNewRevision()
	f.aws.defs[taskDef].ContainerDefinitions[0].Image = aws.String("other.example/img:1")
	out := f.run()
	f.want(out, "failed")
	if f.aws.called("ecs:RunTask") != 0 || f.aws.called("ecs:RegisterTaskDefinition") != 0 {
		t.Errorf("calls: %v", f.aws.calls)
	}
}

func TestRunTaskNonZeroExitFailsWithTheCodeAndTheLogTail(t *testing.T) {
	f := newFixture(t)
	f.aws.exit = i32(3)
	f.aws.logLines = []string{"Applying migration 0001", "boom"}
	out := f.run()
	f.want(out, "failed")
	if out.FailureShort != `container "app" exited with code 3` {
		t.Errorf("short = %q", out.FailureShort)
	}
	log := f.log()
	if !strings.Contains(log, "Applying migration 0001") || !strings.Contains(log, "boom") {
		t.Errorf("the log tail is not in the leg log:\n%s", log)
	}
	if f.aws.called("logs:GetLogEvents "+logGroup+" web/app/") != 1 {
		t.Errorf("calls: %v", f.aws.calls)
	}
}

func TestRunTaskLogTailIsTheLast50Lines(t *testing.T) {
	f := newFixture(t)
	f.aws.exit = i32(1)
	for i := 0; i < 80; i++ {
		f.aws.logLines = append(f.aws.logLines, "line "+string(rune('A'+i%26))+strings.Repeat("x", i))
	}
	f.want(f.run(), "failed")
	shown := 0
	for _, l := range f.env.Lines() {
		if strings.HasPrefix(l.Text, "line ") {
			shown++
		}
	}
	if shown != 50 {
		t.Errorf("shown %d lines, want 50", shown)
	}
}

func TestRunTaskUnreadableLogIsSaidAndDoesNotChangeTheOutcome(t *testing.T) {
	f := newFixture(t)
	f.aws.exit = i32(2)
	f.aws.logErr = refusal(400, "AccessDeniedException")
	out := f.run()
	f.want(out, "failed")
	if out.FailureShort != `container "app" exited with code 2` || !strings.Contains(f.log(), "log could not be read") {
		t.Errorf("short %q\n%s", out.FailureShort, f.log())
	}
	f.noRawAWSText(out)
}

func TestRunTaskWithoutTheAwslogsDriverSaysThereIsNoLog(t *testing.T) {
	f := newFixture(t)
	f.aws.exit = i32(2)
	f.aws.defs[taskDef].ContainerDefinitions[0].LogConfiguration = nil
	f.want(f.run(), "failed")
	if f.aws.called("logs:GetLogEvents") != 0 || !strings.Contains(f.log(), "awslogs") {
		t.Errorf("calls %v\n%s", f.aws.calls, f.log())
	}
}

// Review focus 2: a task that stops without the container ever starting has no exit code.
func TestRunTaskThatStopsBeforeTheContainerStartedFailsWithTheStopReasonNotExitZero(t *testing.T) {
	f := newFixture(t)
	f.aws.exit = nil
	f.aws.stopReason = "CannotPullContainerError: pull access denied"
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "the task stopped before container \"app\" ran") || !strings.Contains(out.FailureShort, "TaskFailedToStart") || !strings.Contains(out.FailureShort, "CannotPullContainerError") {
		t.Errorf("short = %q", out.FailureShort)
	}
	if strings.Contains(out.FailureShort, "code 0") {
		t.Errorf("a missing exit code was read as 0: %q", out.FailureShort)
	}
	f.noRawAWSText(out)
}

func TestRunTaskECSStartingNoTaskFailsWithItsReason(t *testing.T) {
	f := newFixture(t)
	f.aws.runFailures = []ecstypes.Failure{{Reason: aws.String("RESOURCE:MEMORY")}}
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "RESOURCE") {
		t.Errorf("short = %q", out.FailureShort)
	}
}

func TestRunTaskRefusedStartFailsAndNamesTheCall(t *testing.T) {
	f := newFixture(t)
	f.aws.failAlways["ecs:RunTask"] = refusal(400, "AccessDeniedException")
	out := f.run()
	f.want(out, "failed")
	if out.FailureShort != "AccessDeniedException on ecs:RunTask" {
		t.Errorf("short = %q", out.FailureShort)
	}
	f.noRawAWSText(out)
}

// Review focus 1, first half: the answer to RunTask never came, yet the task exists.
func TestRunTaskWhoseAnswerNeverCameAdoptsTheTaggedTaskAndNeverStartsASecond(t *testing.T) {
	f := newFixture(t)
	f.aws.applyThenErr["ecs:RunTask"] = errDropped
	f.want(f.run(), "succeeded")
	if f.aws.called("ecs:RunTask") != 1 || len(f.aws.tasks) != 1 {
		t.Errorf("RunTask %d times, %d tasks\n%s", f.aws.called("ecs:RunTask"), len(f.aws.tasks), f.log())
	}
}

func TestRunTaskWhoseAnswerNeverCameAndNoTaskExistsIsUnknownAndNeverStartsASecond(t *testing.T) {
	f := newFixture(t)
	f.aws.failNext["ecs:RunTask"] = []error{errDropped}
	f.want(f.run(), "unknown")
	if f.aws.called("ecs:RunTask") != 1 {
		t.Errorf("RunTask %d times", f.aws.called("ecs:RunTask"))
	}
}

// Review focus 1, second half: a runner took over after the call was intended.
func TestRunTaskTakeoverAfterAnIntendedStartAdoptsTheTaskWithoutCallingRunTask(t *testing.T) {
	f := newFixture(t)
	f.env.Attempt = 2
	f.presetOp("run-task", "run-task:5001", "intended", "")
	arn := f.startedTask(1)
	f.want(f.run(), "succeeded")
	if f.aws.called("ecs:RunTask") != 0 {
		t.Errorf("a second task was started: %v", f.aws.calls)
	}
	// The adopted task is the one the leg waited for.
	f.aws.mu.Lock()
	defer f.aws.mu.Unlock()
	if aws.ToString(f.aws.tasks[arn].task.LastStatus) != "STOPPED" {
		t.Errorf("the earlier task was not waited for to its end")
	}
}

func TestRunTaskTakeoverAfterAnIntendedStartThatLeftNoTaskIsUnknownNotASecondTask(t *testing.T) {
	f := newFixture(t)
	f.env.Attempt = 2
	f.presetOp("run-task", "run-task:5001", "intended", "")
	f.want(f.run(), "unknown")
	if f.aws.called("ecs:RunTask") != 0 {
		t.Errorf("RunTask was called: %v", f.aws.calls)
	}
}

func TestRunTaskTakeoverAfterADoneStartUsesTheRecordedTask(t *testing.T) {
	f := newFixture(t)
	f.env.Attempt = 2
	arn := f.startedTask(1)
	f.presetOp("run-task", "run-task:5001", "done", `{"task_arn":"`+arn+`"}`)
	f.want(f.run(), "succeeded")
	if f.aws.called("ecs:RunTask") != 0 {
		t.Errorf("calls: %v", f.aws.calls)
	}
}

// Review focus 1, "resumes mid-wait": the checkpoint holds the task, so neither a
// revision nor a task is made again.
func TestRunTaskResumedMidWaitFollowsTheSavedTaskAndMakesNothingNew(t *testing.T) {
	f := newFixture(t)
	f.withNewRevision()
	f.env.Attempt = 2
	arn := f.startedTask(2)
	raw, _ := json.Marshal(progress{TaskDefinition: taskDef, TaskARN: arn})
	f.env.Resumed = raw
	f.want(f.run(), "succeeded")
	for _, api := range []string{"ecs:RunTask", "ecs:RegisterTaskDefinition", "ecs:ListTasks"} {
		if f.aws.called(api) != 0 {
			t.Errorf("%s was called: %v", api, f.aws.calls)
		}
	}
}

func TestRunTaskAForgottenTaskIsUnknown(t *testing.T) {
	f := newFixture(t)
	f.env.Attempt = 2
	raw, _ := json.Marshal(progress{TaskDefinition: taskDef, TaskARN: "arn:aws:ecs:eu-west-1:111111111111:task/prod/gone"})
	f.env.Resumed = raw
	f.want(f.run(), "unknown")
}

func TestRunTaskCancelStopsTheTaskAndSaysSo(t *testing.T) {
	f := newFixture(t)
	f.aws.neverStops = true
	f.aws.onCall = func(api string) {
		if api == "ecs:DescribeTasks" && f.aws.taskSeq > 0 {
			f.env.SetCancel(true)
		}
	}
	out := f.run()
	f.want(out, "cancelled")
	if f.aws.called("ecs:StopTask") != 1 || !strings.Contains(f.log(), "stopping the task") {
		t.Errorf("calls: %v\n%s", f.aws.calls, f.log())
	}
}

func TestRunTaskCancelledBeforeAnythingStartsChangesNothing(t *testing.T) {
	f := newFixture(t)
	f.env.SetCancel(true)
	f.want(f.run(), "cancelled")
	if len(f.aws.calls) != 0 {
		t.Errorf("calls: %v", f.aws.calls)
	}
}

func TestRunTaskTimeoutStopsTheTaskAndFails(t *testing.T) {
	f := newFixture(t)
	f.timeout = time.Minute
	f.aws.neverStops = true
	out := f.run()
	f.want(out, "failed")
	if f.aws.called("ecs:StopTask") != 1 || !strings.Contains(out.FailureShort, "did not finish within 1m0s") {
		t.Errorf("short %q, calls %v", out.FailureShort, f.aws.calls)
	}
}

func TestRunTaskLeavesNoRawAWSTextInTheOutcome(t *testing.T) {
	f := newFixture(t)
	f.aws.failAlways["ecs:DescribeServices"] = refusal(400, "AccessDeniedException")
	out := f.run()
	f.want(out, "failed")
	f.noRawAWSText(out)
}
