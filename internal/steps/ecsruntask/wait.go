package ecsruntask

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

// The reasons this leg gives when it stops the task. A takeover reads them back
// from the stopped task to know the stop was its own.
const (
	reasonCancel  = "yumdrake: the step was cancelled"
	reasonTimeout = "yumdrake: the step's timeout passed"
	reasonDone    = "yumdrake: the container finished and is not essential"
)

// chosenExit is the exit code of the container the step runs, nil while it has
// not stopped (or never ran).
func (l *leg) chosenExit(task ecstypes.Task) *int32 {
	for _, c := range task.Containers {
		if aws.ToString(c.Name) == l.plan.Container {
			return c.ExitCode
		}
	}
	return nil
}

// stopSignalled reports whether a container's end is what a stop signal leaves:
// exit 143 (SIGTERM) or 137 (SIGKILL), unless ECS says it ran out of memory.
func stopSignalled(c ecstypes.Container) bool {
	switch aws.ToInt32(c.ExitCode) {
	case 143:
		return true
	case 137:
		return !strings.HasPrefix(aws.ToString(c.Reason), "OutOfMemoryError")
	}
	return false
}

// otherEssentialFailed fails the leg when another essential container of the
// task ended in a way a stop signal does not explain: a sidecar that crashed
// made ECS stop the task and send the chosen container SIGTERM, so its exit 0
// is no proof the command finished. It needs no memory of earlier reads, so a
// takeover judges the same way. A container without an exit code, one the task
// definition does not list (ECS's own) and one that is not essential are not
// judged; the task definition is read only when there is something to judge.
// Nil means no such container.
func (l *leg) otherEssentialFailed(task ecstypes.Task) *queue.Outcome {
	var suspects []ecstypes.Container
	for _, c := range task.Containers {
		if aws.ToString(c.Name) != l.plan.Container && c.ExitCode != nil && *c.ExitCode != 0 && !stopSignalled(c) {
			suspects = append(suspects, c)
		}
	}
	if len(suspects) == 0 {
		return nil
	}
	def := aws.ToString(task.TaskDefinitionArn)
	if def == "" {
		def = l.res.TaskDefinition
	}
	// The task has stopped and nothing is at risk: keep trying as long as the
	// other reads do before giving up.
	var described *ecs.DescribeTaskDefinitionOutput
	var err error
	for since := l.x.d.Clock.Now(); ; {
		err = l.readRetry(func(ctx context.Context) (err error) {
			described, err = l.cl.ECS.DescribeTaskDefinition(ctx, &ecs.DescribeTaskDefinitionInput{TaskDefinition: aws.String(def)})
			return err
		})
		if err == nil && described.TaskDefinition != nil {
			break
		}
		if l.ctx.Err() != nil || l.x.d.Clock.Now().Sub(since) >= readFailureLimit || l.x.d.Clock.Sleep(l.ctx, l.x.d.PollEvery) != nil {
			l.env.Log("error", fmt.Sprintf("Container %q exited with code 0, but another container exited with an error and the task definition could not be read to tell whether it is essential (%s).", l.plan.Container, codeOf(err)))
			return l.stopped("unknown", "could not tell whether a failed container of the task is essential", resolve.ErrorDetail("ecs:DescribeTaskDefinition", err))
		}
	}
	for _, s := range suspects {
		name, code := aws.ToString(s.Name), *s.ExitCode
		for _, c := range described.TaskDefinition.ContainerDefinitions {
			// A container definition without the flag is essential.
			if aws.ToString(c.Name) != name || (c.Essential != nil && !*c.Essential) {
				continue
			}
			l.env.Log("error", fmt.Sprintf("Container %q exited with code 0, but essential container %q exited with code %d, which a stop signal does not explain; ECS stopped the task because of it, so the exit code does not show the command finished.", l.plan.Container, name, code))
			return l.stopped("failed", fmt.Sprintf("essential container %q exited with code %d", name, code), fmt.Sprintf("container %q exited with code 0 after the task was stopped because of it", l.plan.Container))
		}
	}
	return nil
}

// wait polls the task until it stops, honours the step's timeout (counted from
// the start) and a cancel, and judges how it ended. A container that is not
// essential does not stop the task when it exits, so the leg judges as soon as
// the container has an exit code and stops the task.
//
// The leg sends a stop only to a task whose desired status is still RUNNING. A
// task something has already asked to stop (its own containers, ECS, someone
// else, or an earlier attempt of this leg) is waited for, and its real stop code
// and reason decide the verdict.
func (l *leg) wait() queue.Outcome {
	clock := l.x.d.Clock
	arn := l.res.TaskARN
	// stopAt is when this leg sent a stop, or found the stop it wanted to send
	// already under way; the task must be STOPPED within stopGrace of it.
	var failingSince, stopAt time.Time
	var earlyExit *int32
	for {
		if l.ctx.Err() != nil {
			l.env.Log("warn", "Stopped while waiting; the outcome is not known.")
			return l.end("unknown", "stopped while waiting for the task", "the task may still be running")
		}
		task, found, err := l.describeTask(arn)
		switch {
		case err != nil && l.ctx.Err() != nil:
			continue
		case err != nil || !found:
			// A task this leg started or adopted is there; ECS can briefly not
			// know one it has just started, so MISSING is a failed read first.
			if failingSince.IsZero() {
				failingSince = clock.Now()
				if err != nil {
					l.env.Log("warn", fmt.Sprintf("The task could not be read (%s); trying again.", codeOf(err)))
				} else {
					l.env.Log("warn", "ECS does not know the task yet; trying again.")
				}
			}
			if clock.Now().Sub(failingSince) >= readFailureLimit {
				if err == nil {
					l.env.Log("error", "ECS no longer knows the task.")
					return l.end("unknown", "ECS no longer knows the task", "it may have run to the end without its result being seen")
				}
				l.env.Log("error", "The task could not be read for "+readFailureLimit.String()+"; the outcome is not known.")
				return l.end("unknown", "could not read the task for "+readFailureLimit.String(), resolve.ErrorDetail("ecs:DescribeTasks", err))
			}
		default:
			failingSince = time.Time{}
			if l.startedAt.IsZero() {
				// No start time was recorded with the task: ECS's own is the start.
				l.startedAt = clock.Now()
				if task.CreatedAt != nil {
					l.startedAt = *task.CreatedAt
				}
			}
			if aws.ToString(task.LastStatus) == "STOPPED" {
				return l.judge(task, earlyExit)
			}
			now := clock.Now()
			// Nothing has asked the task to stop yet; otherwise (an essential
			// container's exit, a Spot interruption, someone's stop, an earlier
			// attempt's stop) the leg waits and the real stop decides.
			running := aws.ToString(task.DesiredStatus) == "RUNNING" && task.StopCode == ""
			if code := l.chosenExit(task); code != nil && stopAt.IsZero() && running {
				// Read before the stop, and remember the stop is this leg's.
				earlyExit, stopAt = code, now
				l.env.Log("info", fmt.Sprintf("Container %q exited with code %d while the task is still running (it is not essential, so ECS leaves the task running); stopping the task.", l.plan.Container, *code))
				l.stopTask(arn, reasonDone)
			}
			switch {
			case !stopAt.IsZero() && now.Sub(stopAt) > stopGrace:
				l.env.Log("error", "The task did not stop when asked to.")
				return l.end("unknown", "could not confirm the task stopped", "it was asked to stop and still runs")
			case stopAt.IsZero() && l.env.CancelRequested(l.ctx):
				stopAt = now
				if !running {
					l.env.Log("warn", "A cancel was requested; the task is already stopping, so the step waits for it to stop.")
					break
				}
				l.env.Log("warn", "A cancel was requested; stopping the task.")
				l.stopTask(arn, reasonCancel)
			case stopAt.IsZero() && now.After(l.startedAt.Add(l.timeout)):
				stopAt = now
				if !running {
					l.env.Log("warn", "The step's timeout of "+l.timeout.String()+" passed; the task is already stopping, so the step waits for it to stop.")
					break
				}
				l.env.Log("error", "The task did not finish within "+l.timeout.String()+"; stopping the task.")
				l.stopTask(arn, reasonTimeout)
			}
		}
		if err := clock.Sleep(l.ctx, l.x.d.PollEvery); err != nil {
			continue
		}
	}
}

func (l *leg) describeTask(arn string) (ecstypes.Task, bool, error) {
	var out *ecs.DescribeTasksOutput
	err := l.readRetry(func(ctx context.Context) (err error) {
		out, err = l.cl.ECS.DescribeTasks(ctx, &ecs.DescribeTasksInput{Cluster: aws.String(l.ref.Cluster), Tasks: []string{arn}})
		return err
	})
	if err != nil {
		return ecstypes.Task{}, false, err
	}
	for _, task := range out.Tasks {
		if aws.ToString(task.TaskArn) == arn {
			return task, true, nil
		}
	}
	return ecstypes.Task{}, false, nil
}

// stopTask asks ECS to stop the task. A failure is logged and not fatal: the
// wait goes on and ends unknown when the task does not stop.
func (l *leg) stopTask(arn, reason string) {
	key := fmt.Sprintf("%s:%d:%d", opStopTask, l.task.Leg.ID, l.task.Leg.Attempt)
	a := l.once(opStopTask, key, map[string]string{"reason": reason}, func(ctx context.Context) (any, error) {
		_, err := l.cl.ECS.StopTask(ctx, &ecs.StopTaskInput{Cluster: aws.String(l.ref.Cluster), Task: aws.String(arn), Reason: aws.String(reason)})
		return nil, err
	})
	if a.fnErr != nil {
		l.env.Log("warn", "The request to stop the task failed ("+codeOf(a.fnErr)+").")
	}
}

// judge says how a stopped task ended. Only an exit code of 0 from the named
// container is success: a container that never ran has no exit code, and a
// missing code is never read as 0.
//
// Success also needs the task not to have been stopped by anything but its own
// containers exiting or this leg (a Spot interruption, a termination notice or
// someone else's stop fails the leg whatever the exit code: a command may exit 0
// on SIGTERM), and no other essential container to have ended in a way a stop
// signal does not explain (see otherEssentialFailed). earlyExit is the code read before this leg stopped
// a task whose container is not essential.
//
// Which of this leg's stops ended the task is read from the task's stop reason
// alone, so a takeover judges an earlier attempt's stop the same way, and a
// later attempt's cancel or timeout does not change it.
func (l *leg) judge(task ecstypes.Task, earlyExit *int32) queue.Outcome {
	exit := l.chosenExit(task)
	var containerReason string
	for _, c := range task.Containers {
		if aws.ToString(c.Name) == l.plan.Container {
			containerReason = safeReason(aws.ToString(c.Reason), 80)
		}
	}
	if earlyExit != nil {
		exit = earlyExit
	}
	reason := aws.ToString(task.StoppedReason)
	ours := "" // the reason of this leg's stop that ended the task, if one did
	if task.StopCode == ecstypes.TaskStopCodeUserInitiated && (reason == reasonCancel || reason == reasonTimeout || reason == reasonDone) {
		ours = reason
	}
	fromOutside := task.StopCode != "" && task.StopCode != ecstypes.TaskStopCodeEssentialContainerExited && ours == ""
	switch {
	case ours == reasonCancel:
		l.env.Log("warn", "The task was stopped because the step was cancelled.")
		return l.end("cancelled", "cancelled while the task was running", "the task was stopped; what it had done is not undone")
	case ours == reasonTimeout:
		l.env.Log("error", "The task did not finish within "+l.timeout.String()+"; it was stopped.")
		l.showLogTail(task)
		return l.end("failed", "the task did not finish within "+l.timeout.String(), "the task was stopped")
	case exit != nil && *exit == 0 && !fromOutside:
		l.res.ExitCode = exit
		// This leg's "done" stop is only sent while every essential container
		// still runs, so the other codes of such a task come from that stop.
		if ours != reasonDone {
			if out := l.otherEssentialFailed(task); out != nil {
				l.showLogTail(task)
				return *out
			}
		}
		l.env.Log("ok", fmt.Sprintf("Container %q exited with code 0.", l.plan.Container))
		return l.end("succeeded", "", "")
	case exit != nil && fromOutside:
		l.res.ExitCode = exit
		text := fmt.Sprintf("the task was stopped by %s", task.StopCode)
		if why := safeReason(reason, 120); why != "" {
			text += " (" + why + ")"
		}
		l.env.Log("error", fmt.Sprintf("%s; container %q had exit code %d, which does not count for a task stopped from outside.", text, l.plan.Container, *exit))
		l.showLogTail(task)
		return l.end("failed", text, fmt.Sprintf("container %q had exit code %d, which does not count for a task stopped from outside", l.plan.Container, *exit))
	case exit != nil:
		l.res.ExitCode = exit
		l.env.Log("error", fmt.Sprintf("Container %q exited with code %d.", l.plan.Container, *exit))
		l.showLogTail(task)
		detail := ""
		if *exit == 137 {
			detail = "code 137 means the container was killed, usually because it ran out of memory"
		}
		return l.end("failed", fmt.Sprintf("container %q exited with code %d", l.plan.Container, *exit), detail)
	}
	// No exit code: the container never ran (the image could not be pulled, no
	// capacity, the task was stopped from outside).
	text := fmt.Sprintf("the task stopped before container %q ran: %s", l.plan.Container, task.StopCode)
	if reason := safeReason(aws.ToString(task.StoppedReason), 120); reason != "" {
		text += " (" + reason + ")"
	}
	l.env.Log("error", text+".")
	return l.end("failed", text, containerReason)
}

// showLogTail copies the last lines of the container's log into the leg log
// when the container uses the awslogs driver. A log that cannot be read is
// said and does not change the outcome.
func (l *leg) showLogTail(task ecstypes.Task) {
	_ = l.x.d.Clock.Sleep(l.ctx, logSettle) // the log driver delivers a little behind the container
	callCtx, cancel := l.callContext()
	defined, err := l.cl.ECS.DescribeTaskDefinition(callCtx, &ecs.DescribeTaskDefinitionInput{TaskDefinition: aws.String(l.res.TaskDefinition)})
	cancel()
	if err != nil || defined.TaskDefinition == nil {
		l.env.Log("warn", "The task's log could not be read: the task definition could not be read ("+codeOf(err)+").")
		return
	}
	for _, c := range defined.TaskDefinition.ContainerDefinitions {
		if aws.ToString(c.Name) != l.plan.Container {
			continue
		}
		cfg := c.LogConfiguration
		if cfg == nil || cfg.LogDriver != ecstypes.LogDriverAwslogs || cfg.Options["awslogs-group"] == "" {
			l.env.Log("info", "The container does not use the awslogs log driver, so its log is not shown here.")
			return
		}
		prefix := cfg.Options["awslogs-stream-prefix"]
		if prefix == "" {
			l.env.Log("info", "The container's log options have no awslogs-stream-prefix, so its log stream cannot be named and its log is not shown here.")
			return
		}
		logs := l.cl.Logs
		if region := cfg.Options["awslogs-region"]; region != "" && region != l.ref.Region {
			logs = l.x.d.LogsClient(l.cfg, region)
		}
		stream := fmt.Sprintf("%s/%s/%s", prefix, l.plan.Container, taskID(aws.ToString(task.TaskArn)))
		var out *cloudwatchlogs.GetLogEventsOutput
		err := l.readRetry(func(ctx context.Context) (err error) {
			out, err = logs.GetLogEvents(ctx, &cloudwatchlogs.GetLogEventsInput{
				LogGroupName: aws.String(cfg.Options["awslogs-group"]), LogStreamName: aws.String(stream),
				StartFromHead: aws.Bool(false), Limit: aws.Int32(LogTailLines),
			})
			return err
		})
		if err != nil {
			l.env.Log("warn", "The task's log could not be read ("+codeOf(err)+"); the failure is reported without it.")
			return
		}
		var lines []string
		for _, event := range out.Events {
			for _, line := range strings.Split(strings.TrimRight(aws.ToString(event.Message), "\r\n"), "\n") {
				lines = append(lines, plainLine(strings.TrimRight(line, "\r")))
			}
		}
		if len(lines) > LogTailLines {
			lines = lines[len(lines)-LogTailLines:]
		}
		l.env.Log("info", fmt.Sprintf("The last %d lines of the container's log:", len(lines)))
		for _, line := range lines {
			l.env.Log("info", line)
		}
		return
	}
	l.env.Log("warn", "The task's log could not be read: the container is not in the task definition.")
}

// plainLine makes one line of the task's output safe to show in a terminal:
// control characters other than tab and bytes that are not valid UTF-8 are
// dropped, and a line over maxLineBytes is cut with an ellipsis.
func plainLine(line string) string {
	var b strings.Builder
	cut := false
	for i, r := range line {
		if r == utf8.RuneError {
			if _, size := utf8.DecodeRuneInString(line[i:]); size == 1 {
				continue
			}
		}
		if (r < 0x20 && r != '\t') || (r >= 0x7f && r <= 0x9f) {
			continue
		}
		if b.Len()+utf8.RuneLen(r) > maxLineBytes {
			cut = true
			break
		}
		b.WriteRune(r)
	}
	if cut {
		b.WriteString("…")
	}
	return b.String()
}
