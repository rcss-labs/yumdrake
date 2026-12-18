package ecsruntask

import (
	"encoding/json"
	"fmt"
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
	out := f.run()
	f.want(out, "succeeded")
	if f.aws.called("ecs:RunTask") != 0 {
		t.Errorf("a second task was started: %v", f.aws.calls)
	}
	// After a takeover the output is the task the leg followed, not one it started.
	if out.Outputs["task_id"] != taskID(arn) || out.Outputs["exit_code"] != "0" {
		t.Errorf("outputs = %v, want the id of %s", out.Outputs, arn)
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

// F2: ECS stops a task only when an essential container exits. A named container
// that is not essential and finished must end the leg at once, and the task, which
// the other containers keep running, is stopped by the leg.
func TestRunTaskJudgesANonEssentialContainerAsSoonAsItExitsAndStopsTheTask(t *testing.T) {
	f := newFixture(t)
	f.plan.Container = "migrator"
	f.timeout = 10 * time.Minute
	f.aws.sideExit = i32(0)
	f.want(f.run(), "succeeded")
	if f.aws.called("ecs:StopTask") != 1 || !strings.Contains(f.log(), "stopping the task") {
		t.Errorf("calls: %v\n%s", f.aws.calls, f.log())
	}
	if waited := f.clock.Now().Sub(t0); waited > time.Minute {
		t.Errorf("the leg waited %s, it should not wait for the timeout", waited)
	}
}

func TestRunTaskANonEssentialContainerThatFailedFailsWithItsCodeAndStopsTheTask(t *testing.T) {
	f := newFixture(t)
	f.plan.Container = "migrator"
	f.aws.sideExit = i32(2)
	out := f.run()
	f.want(out, "failed")
	if out.FailureShort != `container "migrator" exited with code 2` || f.aws.called("ecs:StopTask") != 1 {
		t.Errorf("short %q, calls %v", out.FailureShort, f.aws.calls)
	}
}

// F5: a task stopped by anything but its own containers or this leg is not a
// success, whatever the container's exit code was (a command may exit 0 on SIGTERM).
func TestRunTaskStoppedFromOutsideFailsWithTheStopReasonEvenAfterExitZero(t *testing.T) {
	for _, code := range []ecstypes.TaskStopCode{ecstypes.TaskStopCodeSpotInterruption, ecstypes.TaskStopCodeTerminationNotice, ecstypes.TaskStopCodeUserInitiated} {
		t.Run(string(code), func(t *testing.T) {
			f := newFixture(t)
			f.aws.outsideCode = code
			out := f.run()
			f.want(out, "failed")
			if !strings.Contains(out.FailureShort, string(code)) {
				t.Errorf("short = %q, want the stop code", out.FailureShort)
			}
			f.noRawAWSText(out)
		})
	}
}

// F1: ECS can briefly not know a task it has just started.
func TestRunTaskAMissingAnswerRightAfterTheStartIsRetriedBeforeItEndsUnknown(t *testing.T) {
	f := newFixture(t)
	f.aws.missingPolls = 3
	f.want(f.run(), "succeeded")
}

// The timeout counts from the first start, not from a takeover.
func TestRunTaskTimeoutIsMeasuredFromTheRecordedStartAfterATakeover(t *testing.T) {
	f := newFixture(t)
	f.timeout = 10 * time.Minute
	f.env.Attempt = 2
	f.aws.neverStops = true
	arn := f.startedTask(0)
	f.aws.tasks[arn].neverStops = true
	raw, _ := json.Marshal(progress{TaskDefinition: taskDef, TaskARN: arn, StartedAt: t0.Add(-9*time.Minute - 50*time.Second)})
	f.env.Resumed = raw
	out := f.run()
	f.want(out, "failed")
	if waited := f.clock.Now().Sub(t0); waited > time.Minute {
		t.Errorf("the leg waited %s after a takeover, the timeout was nearly spent", waited)
	}
}

// The log stream name needs the prefix; the region is the container's own.
func TestRunTaskLogTailNeedsAStreamPrefixAndSaysWhyItIsNotShown(t *testing.T) {
	f := newFixture(t)
	f.aws.exit = i32(1)
	f.aws.defs[taskDef].ContainerDefinitions[0].LogConfiguration.Options = map[string]string{"awslogs-group": logGroup}
	f.want(f.run(), "failed")
	if f.aws.called("logs:GetLogEvents") != 0 || !strings.Contains(f.log(), "awslogs-stream-prefix") {
		t.Errorf("calls %v\n%s", f.aws.calls, f.log())
	}
}

func TestRunTaskReadsTheLogFromTheRegionTheContainerNames(t *testing.T) {
	f := newFixture(t)
	f.aws.exit = i32(1)
	f.aws.defs[taskDef].ContainerDefinitions[0].LogConfiguration.Options["awslogs-region"] = "us-east-1"
	f.want(f.run(), "failed")
	if f.logRegion != "us-east-1" || f.aws.called("logs:GetLogEvents") != 1 {
		t.Errorf("region %q, calls %v", f.logRegion, f.aws.calls)
	}
}

// F4: placement is copied; Service Connect is not joined, and the log says so.
func TestRunTaskCopiesThePlacementOfTheServiceAndSaysItDoesNotJoinServiceConnect(t *testing.T) {
	f := newFixture(t)
	f.aws.svc.PlacementConstraints = []ecstypes.PlacementConstraint{{Type: ecstypes.PlacementConstraintTypeMemberOf, Expression: aws.String("attribute:ecs.instance-type =~ m5.*")}}
	f.aws.svc.PlacementStrategy = []ecstypes.PlacementStrategy{{Type: ecstypes.PlacementStrategyTypeSpread, Field: aws.String("instanceId")}}
	f.aws.svc.Deployments = []ecstypes.Deployment{{Status: aws.String("PRIMARY"), ServiceConnectConfiguration: &ecstypes.ServiceConnectConfiguration{Enabled: true}}}
	f.want(f.run(), "succeeded")
	in := f.aws.runInputs[0]
	if len(in.PlacementConstraints) != 1 || aws.ToString(in.PlacementConstraints[0].Expression) != "attribute:ecs.instance-type =~ m5.*" ||
		len(in.PlacementStrategy) != 1 || aws.ToString(in.PlacementStrategy[0].Field) != "instanceId" {
		t.Errorf("placement = %+v %+v", in.PlacementConstraints, in.PlacementStrategy)
	}
	if !strings.Contains(f.log(), "the task does not join Service Connect; it cannot reach other services by their Service Connect names") {
		t.Errorf("no Service Connect line:\n%s", f.log())
	}
}

// An essential container's exit shows up on a task that ECS is already stopping.
// The leg must not stop it again or call it "not essential".
func TestRunTaskEssentialContainerExitOnATaskThatIsAlreadyStoppingIsJudgedAtStopped(t *testing.T) {
	f := newFixture(t)
	f.aws.deprovision = 2
	f.want(f.run(), "succeeded")
	if f.aws.called("ecs:StopTask") != 0 || strings.Contains(f.log(), "not essential") {
		t.Errorf("calls %v\n%s", f.aws.calls, f.log())
	}
}

// A Spot interruption: the command exited 0 on SIGTERM while the task is still
// deprovisioning. The stop code decides, never an exit code, and the leg stops nothing.
func TestRunTaskSpotInterruptedTaskWhoseContainerAlreadyExitedZeroFailsWithoutAStopFromTheLeg(t *testing.T) {
	f := newFixture(t)
	f.aws.deprovision = 2
	f.aws.outsideCode = ecstypes.TaskStopCodeSpotInterruption
	out := f.run()
	f.want(out, "failed")
	if f.aws.called("ecs:StopTask") != 0 || !strings.Contains(out.FailureShort, "SpotInterruption") {
		t.Errorf("short %q, calls %v", out.FailureShort, f.aws.calls)
	}
}

// --- takeovers: the start time ------------------------------------------------------

// A runner that died after settling the task definition and before asking for
// the task left no start: the timeout of the task the takeover starts counts
// from that start, however late the takeover comes.
func TestRunTaskTakeoverLongAfterTheTaskDefinitionWasSettledGivesTheNewTaskItsWholeTimeout(t *testing.T) {
	f := newFixture(t)
	f.timeout = 10 * time.Minute
	f.aws.failAlways["ecs:DescribeServices"] = refusal(400, "AccessDeniedException")
	f.want(f.run(), "failed") // ends after the first checkpoint, before the run-task intent
	if f.aws.called("ecs:RunTask") != 0 || len(f.env.DoKeys()) != 0 {
		t.Fatalf("the first attempt went further than meant: %v", f.aws.calls)
	}
	delete(f.aws.failAlways, "ecs:DescribeServices")
	f.clock.t = f.clock.t.Add(20 * time.Minute)
	f.env.Attempt = 2
	f.aws.runsFor = 6
	f.want(f.run(), "succeeded")
	if f.aws.called("ecs:RunTask") != 1 || f.aws.called("ecs:StopTask") != 0 {
		t.Errorf("calls: %v\n%s", f.aws.calls, f.log())
	}
}

// The answer to RunTask was recorded and the runner died before the checkpoint;
// ListTasks does not show the task yet: the timeout counts from when that answer
// came.
func TestRunTaskTimeoutAfterATakeoverOfAnAnsweredStartCountsFromTheAnswer(t *testing.T) {
	f := newFixture(t)
	f.timeout = 10 * time.Minute
	f.env.Attempt = 2
	f.aws.hideFromList = true
	arn := f.startedTask(0)
	f.aws.tasks[arn].neverStops = true
	f.presetOp("run-task", "run-task:5001", "done", `{"task_arn":"`+arn+`"}`)
	f.env.PresetOps[0].At = t0.Add(-9*time.Minute - 50*time.Second)
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "did not finish within 10m0s") || f.clock.Now().Sub(t0) > time.Minute {
		t.Errorf("short %q after %s", out.FailureShort, f.clock.Now().Sub(t0))
	}
}

// A start whose answer never came, adopted by a takeover: the timeout counts
// from when ECS created the task, not from when the intent was recorded.
func TestRunTaskTimeoutOfAnAdoptedTaskCountsFromItsCreation(t *testing.T) {
	f := newFixture(t)
	f.timeout = 10 * time.Minute
	f.env.Attempt = 2
	f.presetOp("run-task", "run-task:5001", "intended", "")
	arn := f.startedTask(0)
	f.aws.tasks[arn].neverStops = true
	f.aws.tasks[arn].task.CreatedAt = aws.Time(t0.Add(-9*time.Minute - 50*time.Second))
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "did not finish within 10m0s") || f.clock.Now().Sub(t0) > time.Minute {
		t.Errorf("short %q after %s", out.FailureShort, f.clock.Now().Sub(t0))
	}
	if f.aws.called("ecs:RunTask") != 0 {
		t.Errorf("a second task was started: %v", f.aws.calls)
	}
}

// --- a task that is already stopping ----------------------------------------------

// A cancel or the timeout on a task something else is already stopping sends no
// stop of its own; the task's real stop decides.
func TestRunTaskCancelOnATaskAlreadyStoppingSendsNoStopAndJudgesItsRealStop(t *testing.T) {
	cases := []struct {
		name  string
		setup func(f *fixture)
	}{
		{
			name: "cancel",
			setup: func(f *fixture) {
				f.aws.deprovision = 3
				f.aws.onCall = func(api string) {
					for _, task := range f.aws.tasks {
						if api == "ecs:DescribeTasks" && task.stopping {
							f.env.SetCancel(true)
						}
					}
				}
			},
		},
		{
			name: "timeout",
			setup: func(f *fixture) {
				f.timeout = time.Minute
				f.aws.runsFor = 11
				f.aws.deprovision = 6
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			tc.setup(f)
			f.want(f.run(), "succeeded")
			if f.aws.called("ecs:StopTask") != 0 {
				t.Errorf("calls: %v\n%s", f.aws.calls, f.log())
			}
		})
	}
}

// An earlier attempt read a non-essential container's exit 0, asked ECS to stop
// the task and died. A takeover past the timeout, or with a cancel, must neither
// stop it again nor turn the success into a timeout or a cancel.
func TestRunTaskTakeoverOfATaskThisLegIsStoppingAsDoneIsASuccessDespiteTimeoutOrCancel(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cancel bool
	}{{"timeout passed", false}, {"cancel requested", true}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.plan.Container = "migrator"
			f.timeout = 10 * time.Minute
			arn := f.stoppedByEarlierAttempt(reasonDone, i32(0), 4)
			f.aws.tasks[arn].task.Containers[0].Name = aws.String("migrator")
			f.resumeAt(arn, t0.Add(-20*time.Minute))
			f.env.SetCancel(tc.cancel)
			f.want(f.run(), "succeeded")
			if f.aws.called("ecs:StopTask") != 0 {
				t.Errorf("calls: %v\n%s", f.aws.calls, f.log())
			}
		})
	}
}

// F3: a takeover recognises this leg's own stop by its reason, on a task that is
// stopped and on one still stopping.
func TestRunTaskTakeoverRecognisesTheStopAnEarlierAttemptMade(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		exit         *int32
		state, short string
	}{
		{"done", reasonDone, i32(0), "succeeded", ""},
		{"cancel", reasonCancel, nil, "cancelled", "cancelled while the task was running"},
		{"timeout", reasonTimeout, nil, "failed", "the task did not finish within 10m0s"},
	} {
		for _, stopping := range []int{0, 3} {
			t.Run(fmt.Sprintf("%s/stopping-%d", tc.name, stopping), func(t *testing.T) {
				f := newFixture(t)
				f.timeout = 10 * time.Minute
				arn := f.stoppedByEarlierAttempt(tc.reason, tc.exit, stopping)
				f.resumeAt(arn, t0.Add(-time.Minute))
				out := f.run()
				f.want(out, tc.state)
				if out.FailureShort != tc.short || f.aws.called("ecs:StopTask") != 0 {
					t.Errorf("short %q, calls %v\n%s", out.FailureShort, f.aws.calls, f.log())
				}
			})
		}
	}
}

// --- other essential containers ----------------------------------------------------

// withProxy adds a "proxy" container to the task definition and the task;
// essential nil leaves the flag out, which makes it essential.
func (f *fixture) withProxy(essential *bool, exit int32, reason string) {
	defs := f.aws.defs[taskDef]
	defs.ContainerDefinitions = append(defs.ContainerDefinitions, ecstypes.ContainerDefinition{Name: aws.String("proxy"), Image: aws.String("proxy:1"), Essential: essential})
	f.aws.defs[taskDef] = defs
	f.aws.others = []otherContainer{{name: "proxy", exit: i32(exit), reason: reason}}
}

// F4: a sidecar that crashed stops the task, and the command exits 0 on the
// SIGTERM ECS sends it. That is not a success. A container definition without
// the essential flag is essential.
func TestRunTaskExitZeroAfterAnotherEssentialContainerFailedFailsNamingThatContainer(t *testing.T) {
	f := newFixture(t)
	f.withProxy(nil, 1, "")
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, `"proxy"`) || !strings.Contains(out.FailureShort, "code 1") {
		t.Errorf("short = %q", out.FailureShort)
	}
}

// ECS reports the sidecars' codes from its stop in the same read as the chosen
// container's 0: 143 and 137 are what a stop signal leaves and do not count, and
// the task definition is not read for them.
func TestRunTaskCodesAStopSignalExplainsDoNotFailTheStep(t *testing.T) {
	for _, code := range []int32{143, 137} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			f := newFixture(t)
			f.withProxy(aws.Bool(true), code, "")
			f.want(f.run(), "succeeded")
			if n := f.aws.called("ecs:DescribeTaskDefinition"); n != 0 {
				t.Errorf("the task definition was read %d times", n)
			}
		})
	}
}

// 137 with an out-of-memory reason is a crash, not a stop.
func TestRunTaskAnEssentialContainerKilledForMemoryFailsTheStep(t *testing.T) {
	f := newFixture(t)
	f.withProxy(aws.Bool(true), 137, "OutOfMemoryError: Container killed due to memory usage")
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, `"proxy"`) || !strings.Contains(out.FailureShort, "code 137") {
		t.Errorf("short = %q", out.FailureShort)
	}
}

// Attempt 1 saw the chosen container exit 0 with the sidecar still running and
// died; ECS stopped the sidecar with 143. The takeover sees both and succeeds.
func TestRunTaskTakeoverOfAStoppedTaskWithASidecarStoppedBySignalSucceeds(t *testing.T) {
	f := newFixture(t)
	f.withProxy(aws.Bool(true), 143, "")
	arn := f.startedTask(0)
	task := f.aws.tasks[arn]
	task.others = f.aws.others
	task.task.Containers = append(task.task.Containers, ecstypes.Container{Name: aws.String("proxy")})
	f.resumeAt(arn, t0.Add(-time.Minute))
	f.want(f.run(), "succeeded")
}

// A throttled spell on the task definition read does not end the leg: the task
// has stopped and nothing is at risk, so the read is tried for up to 2 minutes.
func TestRunTaskThrottledTaskDefinitionReadForTheSidecarCheckIsRetried(t *testing.T) {
	f := newFixture(t)
	f.withProxy(nil, 1, "")
	for i := 0; i < 9; i++ {
		f.aws.failNext["ecs:DescribeTaskDefinition"] = append(f.aws.failNext["ecs:DescribeTaskDefinition"], refusal(400, "ThrottlingException"))
	}
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, `"proxy"`) {
		t.Errorf("short = %q", out.FailureShort)
	}
}

// A task definition that never becomes readable ends the leg unknown after the
// 2-minute bound, with about one read per poll rather than a spin.
func TestRunTaskUnreadableTaskDefinitionForTheSidecarCheckGivesUpAfterTwoMinutes(t *testing.T) {
	f := newFixture(t)
	f.withProxy(nil, 1, "")
	f.aws.failAlways["ecs:DescribeTaskDefinition"] = refusal(400, "AccessDeniedException")
	var firstRead time.Time
	f.aws.onCall = func(api string) {
		if api != "ecs:DescribeTaskDefinition" {
			return
		}
		if firstRead.IsZero() {
			firstRead = f.clock.Now()
		}
		if len(f.aws.calls) > 200 {
			// A spin or an unbounded retry: move time on so the wait ends and
			// the checks below report it.
			f.clock.t = f.clock.t.Add(time.Hour)
		}
	}
	out := f.run()
	f.want(out, "unknown")
	if out.FailureShort != "could not tell whether a failed container of the task is essential" {
		t.Errorf("short = %q", out.FailureShort)
	}
	if waited := f.clock.Now().Sub(firstRead); waited < 2*time.Minute || waited > 2*time.Minute+30*time.Second {
		t.Errorf("gave up %s after the first read", waited)
	}
	if n := f.aws.called("ecs:DescribeTaskDefinition"); n > 30 {
		t.Errorf("the task definition was read %d times", n)
	}
}

// An earlier attempt stopped the task as done after the chosen container exited
// 0 with every essential container still running; the sidecars' codes from that
// stop are not judged, whatever they are.
func TestRunTaskTakeoverOfATaskStoppedAsDoneIgnoresTheCodesItsStopCaused(t *testing.T) {
	f := newFixture(t)
	f.plan.Container = "migrator"
	f.withProxy(aws.Bool(true), 1, "")
	arn := f.stoppedByEarlierAttempt(reasonDone, i32(0), 0)
	task := f.aws.tasks[arn]
	task.task.Containers[0].Name = aws.String("migrator")
	task.others = f.aws.others
	task.task.Containers = append(task.task.Containers, ecstypes.Container{Name: aws.String("proxy")})
	f.resumeAt(arn, t0.Add(-time.Minute))
	f.want(f.run(), "succeeded")
}

func TestRunTaskANonEssentialContainerThatFailedDoesNotFailTheStep(t *testing.T) {
	f := newFixture(t)
	f.withProxy(aws.Bool(false), 1, "")
	f.want(f.run(), "succeeded")
}

// The grace after a cancel on a task already stopping bounds the wait.
func TestRunTaskCancelOnATaskThatNeverFinishesStoppingEndsUnknownAfterTheGrace(t *testing.T) {
	f := newFixture(t)
	f.aws.deprovision = 1 << 20
	var cancelledAt time.Time
	describes := 0
	f.aws.onCall = func(api string) {
		if api != "ecs:DescribeTasks" {
			return
		}
		if describes++; describes > 500 {
			// An unbounded wait: end it through the read-failure limit, which
			// the timing check below then reports.
			f.aws.failAlways["ecs:DescribeTasks"] = refusal(400, "WaitDidNotEnd")
		}
		for _, task := range f.aws.tasks {
			if task.stopping && cancelledAt.IsZero() {
				f.env.SetCancel(true)
				cancelledAt = f.clock.Now()
			}
		}
	}
	out := f.run()
	f.want(out, "unknown")
	if waited := f.clock.Now().Sub(cancelledAt); waited < stopGrace || waited > stopGrace+time.Minute || f.aws.called("ecs:StopTask") != 0 {
		t.Errorf("ended %s after the cancel, StopTask called %d times", waited, f.aws.called("ecs:StopTask"))
	}
}

// Only a user-initiated stop with the leg's text is the leg's stop: ECS stopping
// the task for its own reason is not, whatever the reason's text.
func TestRunTaskAStopByECSWithTheLegsTextIsNotTakenForTheLegsStop(t *testing.T) {
	f := newFixture(t)
	f.aws.outsideCode = ecstypes.TaskStopCodeSpotInterruption
	f.aws.stopReason = reasonCancel
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "SpotInterruption") {
		t.Errorf("short = %q", out.FailureShort)
	}
}

const oneOffRevision = "arn:aws:ecs:eu-west-1:111111111111:task-definition/web:2"

func TestEntrypointRegistersRevision(t *testing.T) {
	f := newFixture(t)
	f.plan.Entrypoint = []string{"poetry"}
	f.plan.Command = []string{"run", "migrations"}
	f.want(f.run(), "succeeded")
	if len(f.aws.registered) != 1 || f.aws.called("ecs:RunTask") != 1 {
		t.Fatalf("calls: %v", f.aws.calls)
	}
	container := f.aws.registered[0].ContainerDefinitions[0]
	if strings.Join(container.EntryPoint, " ") != "poetry" || aws.ToString(container.Image) != repoURI+":1.3.0" {
		t.Errorf("entrypoint %v, image %q", container.EntryPoint, aws.ToString(container.Image))
	}
	if len(f.aws.defs[taskDef].ContainerDefinitions[0].EntryPoint) != 0 {
		t.Errorf("the service's own revision was changed")
	}
	in := f.aws.runInputs[0]
	if aws.ToString(in.TaskDefinition) != oneOffRevision || strings.Join(in.Overrides.ContainerOverrides[0].Command, " ") != "run migrations" {
		t.Errorf("task definition %q, override %+v", aws.ToString(in.TaskDefinition), in.Overrides.ContainerOverrides[0])
	}
	if tagValue(f.aws.registered[0].Tags, "yumdrake:run") != "1042" || tagValue(f.aws.registered[0].Tags, "yumdrake:leg") != "5001" {
		t.Errorf("tags = %+v", f.aws.registered[0].Tags)
	}
	if f.aws.called("ecs:UpdateService") != 0 {
		t.Errorf("the service was updated: %v", f.aws.calls)
	}
}

func TestEntrypointRevisionImageAndVersionTag(t *testing.T) {
	cases := []struct {
		name            string
		withNewRevision bool
		wantImage       string
		noVersionTag    bool
	}{
		{
			name:            "with a version the image is pinned by digest",
			withNewRevision: true,
			wantImage:       repoURI + "@" + digest,
		},
		{
			name:         "a revision copied from one without a version tag gets none",
			noVersionTag: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			if tc.withNewRevision {
				f.withNewRevision()
			}
			f.plan.Entrypoint = []string{"poetry"}
			f.want(f.run(), "succeeded")
			if len(f.aws.registered) != 1 {
				t.Fatalf("calls: %v", f.aws.calls)
			}
			container := f.aws.registered[0].ContainerDefinitions[0]
			if strings.Join(container.EntryPoint, " ") != "poetry" {
				t.Errorf("entrypoint %v", container.EntryPoint)
			}
			if tc.wantImage != "" && aws.ToString(container.Image) != tc.wantImage {
				t.Errorf("image %q, want %q", aws.ToString(container.Image), tc.wantImage)
			}
			if tc.noVersionTag {
				for _, tag := range f.aws.registered[0].Tags {
					if aws.ToString(tag.Key) == "yumdrake:version" {
						t.Errorf("version tag %q on a revision copied from one without", aws.ToString(tag.Value))
					}
				}
			}
		})
	}
}

func TestEntrypointOnlyChangesTheChosenContainer(t *testing.T) {
	f := newFixture(t)
	def := f.aws.defs[taskDef]
	def.ContainerDefinitions = append(def.ContainerDefinitions, ecstypes.ContainerDefinition{Name: aws.String("sidecar"), Image: aws.String("other/img:1"), Essential: aws.Bool(false), EntryPoint: []string{"keep"}})
	f.aws.defs[taskDef] = def
	f.plan.Entrypoint = []string{"poetry"}
	f.want(f.run(), "succeeded")
	if len(f.aws.registered) != 1 {
		t.Fatalf("calls: %v", f.aws.calls)
	}
	got := f.aws.registered[0].ContainerDefinitions
	if strings.Join(got[0].EntryPoint, " ") != "poetry" || strings.Join(got[1].EntryPoint, " ") != "keep" {
		t.Errorf("entrypoints: %v, %v", got[0].EntryPoint, got[1].EntryPoint)
	}
}

func TestOneOffRevisionDeregistered(t *testing.T) {
	cases := []struct {
		name  string
		setup func(f *fixture)
		state string
	}{
		{"exit 0", func(*fixture) {}, "succeeded"},
		{"exit 3", func(f *fixture) { f.aws.exit = i32(3) }, "failed"},
		{"cancel", func(f *fixture) {
			f.aws.neverStops = true
			f.aws.onCall = func(api string) {
				if api == "ecs:DescribeTasks" && f.aws.taskSeq > 0 {
					f.env.SetCancel(true)
				}
			}
		}, "cancelled"},
		{"ECS started no task", func(f *fixture) {
			f.aws.runFailures = []ecstypes.Failure{{Reason: aws.String("RESOURCE:MEMORY")}}
		}, "failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.plan.Entrypoint = []string{"poetry"}
			tc.setup(f)
			f.want(f.run(), tc.state)
			if len(f.aws.deregistered) != 1 || f.aws.deregistered[0] != oneOffRevision {
				t.Errorf("deregistered %v\n%s", f.aws.deregistered, f.log())
			}
		})
	}
}

func TestARevisionTheStepDidNotRegisterForAnEntrypointIsNeverDeregistered(t *testing.T) {
	plain := newFixture(t)
	plain.want(plain.run(), "succeeded")
	versioned := newFixture(t)
	versioned.withNewRevision()
	versioned.want(versioned.run(), "succeeded")
	if plain.aws.called("ecs:DeregisterTaskDefinition") != 0 || versioned.aws.called("ecs:DeregisterTaskDefinition") != 0 {
		t.Errorf("plain: %v, versioned: %v", plain.aws.calls, versioned.aws.calls)
	}
}

func TestDeregisterFailureKeepsResult(t *testing.T) {
	f := newFixture(t)
	f.plan.Entrypoint = []string{"poetry"}
	f.aws.failAlways["ecs:DeregisterTaskDefinition"] = refusal(400, "AccessDeniedException")
	out := f.run()
	f.want(out, "succeeded")
	if want := "could not deregister the one-off task definition " + oneOffRevision + ": AccessDeniedException"; !strings.Contains(f.log(), want) {
		t.Errorf("log lacks %q:\n%s", want, f.log())
	}
	f.noRawAWSText(out)
}

func TestUnknownEndAfterTheTaskStartedDeregistersOnce(t *testing.T) {
	f := newFixture(t)
	f.plan.Entrypoint = []string{"poetry"}
	f.aws.failAlways["ecs:DescribeTasks"] = errDropped // the leg loses sight of the running task
	f.want(f.run(), "unknown")
	if len(f.aws.deregistered) != 1 || f.aws.deregistered[0] != oneOffRevision {
		t.Errorf("deregistered %v\n%s", f.aws.deregistered, f.log())
	}
}

func TestUnknownEndBeforeAnyTaskIsKnownKeepsTheRevision(t *testing.T) {
	f := newFixture(t)
	f.plan.Entrypoint = []string{"poetry"}
	f.aws.failAlways["ecs:RunTask"] = errDropped // the answer never comes; no task is found
	f.want(f.run(), "unknown")
	if f.aws.called("ecs:RegisterTaskDefinition") != 1 || len(f.aws.deregistered) != 0 {
		t.Errorf("calls %v, deregistered %v", f.aws.calls, f.aws.deregistered)
	}
}

func TestTakeoverFollowsTheSavedTaskAndDeregistersTheRevisionInTheProgress(t *testing.T) {
	f := newFixture(t)
	f.plan.Entrypoint = []string{"poetry"}
	f.aws.addDef(oneOffRevision, f.aws.defs[taskDef], stampTags(runID, legID, "migrate"))
	f.env.Attempt = 2
	arn := f.startedTask(1)
	raw, _ := json.Marshal(progress{TaskDefinition: oneOffRevision, TaskARN: arn, RegisteredOneOff: true})
	f.env.Resumed = raw
	f.want(f.run(), "succeeded")
	if f.aws.called("ecs:RegisterTaskDefinition") != 0 || f.aws.called("ecs:RunTask") != 0 {
		t.Errorf("the takeover started something again: %v", f.aws.calls)
	}
	if len(f.aws.deregistered) != 1 || f.aws.deregistered[0] != oneOffRevision {
		t.Errorf("deregistered %v", f.aws.deregistered)
	}
}

func TestTakeoverThatLostItsCheckpointAdoptsTheTaggedRevisionAndDeregistersIt(t *testing.T) {
	cases := []struct {
		name             string
		entrypoint       bool
		withNewRevision  bool
		tagged           string
		wantRan          string
		wantDeregistered string
	}{
		{
			name:            "a version: the run uses the revision an earlier attempt registered",
			withNewRevision: true,
			tagged:          "arn:aws:ecs:eu-west-1:111111111111:task-definition/web:8",
			wantRan:         "arn:aws:ecs:eu-west-1:111111111111:task-definition/web:8",
		},
		{
			name:             "an entrypoint: the one-off revision is adopted and deregistered",
			entrypoint:       true,
			tagged:           oneOffRevision,
			wantDeregistered: oneOffRevision,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			if tc.withNewRevision {
				f.withNewRevision()
			}
			if tc.entrypoint {
				f.plan.Entrypoint = []string{"poetry"}
			}
			f.env.Attempt = 2
			f.presetOp("register-task-definition", "register-task-definition:5001", "intended", "")
			f.aws.addDef(tc.tagged, f.aws.defs[taskDef], stampTags(runID, legID, "migrate"))
			f.want(f.run(), "succeeded")
			if f.aws.called("ecs:RegisterTaskDefinition") != 0 {
				t.Errorf("calls: %v", f.aws.calls)
			}
			if tc.wantRan != "" && aws.ToString(f.aws.runInputs[0].TaskDefinition) != tc.wantRan {
				t.Errorf("calls: %v; ran %q", f.aws.calls, aws.ToString(f.aws.runInputs[0].TaskDefinition))
			}
			if tc.wantDeregistered != "" && (len(f.aws.deregistered) != 1 || f.aws.deregistered[0] != tc.wantDeregistered) {
				t.Errorf("deregistered %v", f.aws.deregistered)
			}
		})
	}
}

// A runner that takes over a leg whose cancel was already requested still finds
// the task an earlier attempt started (a done run-task operation): it stops that
// task and waits for it, and starts no second one.
func TestRunTaskTakeoverWithACancelStopsTheTaskTheEarlierAttemptStarted(t *testing.T) {
	f := newFixture(t)
	f.env.Attempt = 2
	f.env.SetCancel(true)
	arn := f.startedTask(100000)
	f.presetOp("run-task", "run-task:5001", "done", `{"task_arn":"`+arn+`"}`)
	f.want(f.run(), "cancelled")
	if f.aws.called("ecs:StopTask") != 1 {
		t.Errorf("StopTask %d times: %v", f.aws.called("ecs:StopTask"), f.aws.calls)
	}
	if f.aws.called("ecs:RunTask") != 0 {
		t.Errorf("a second task was started: %v", f.aws.calls)
	}
	f.aws.mu.Lock()
	defer f.aws.mu.Unlock()
	if aws.ToString(f.aws.tasks[arn].task.LastStatus) != "STOPPED" {
		t.Errorf("the earlier task was not waited for to its end")
	}
}
