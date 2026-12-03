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

// wait polls the task until it stops, honours the step's timeout and a cancel
// (both stop the task), and judges how it ended.
func (l *leg) wait() queue.Outcome {
	clock := l.x.d.Clock
	arn := l.res.TaskARN
	deadline := clock.Now().Add(l.timeout)
	var failingSince, stopAt time.Time
	stopSent, timedOut, cancelled := false, false, false
	for {
		if l.ctx.Err() != nil {
			l.env.Log("warn", "Stopped while waiting; the outcome is not known.")
			return l.end("unknown", "stopped while waiting for the task", "the task may still be running")
		}
		task, found, err := l.describeTask(arn)
		switch {
		case err != nil && l.ctx.Err() != nil:
			continue
		case err != nil:
			if failingSince.IsZero() {
				failingSince = clock.Now()
				l.env.Log("warn", fmt.Sprintf("The task could not be read (%s); trying again.", codeOf(err)))
			}
			if clock.Now().Sub(failingSince) >= readFailureLimit {
				l.env.Log("error", "The task could not be read for "+readFailureLimit.String()+"; the outcome is not known.")
				return l.end("unknown", "could not read the task for "+readFailureLimit.String(), resolve.ErrorDetail("ecs:DescribeTasks", err))
			}
		case !found:
			l.env.Log("error", "ECS no longer knows the task.")
			return l.end("unknown", "ECS no longer knows the task", "it may have run to the end without its result being seen")
		default:
			failingSince = time.Time{}
			if aws.ToString(task.LastStatus) == "STOPPED" {
				return l.judge(task, timedOut, cancelled)
			}
			now := clock.Now()
			switch {
			case stopSent && now.Sub(stopAt) > stopGrace:
				l.env.Log("error", "The task did not stop when asked to.")
				return l.end("unknown", "could not confirm the task stopped", "it was asked to stop and still runs")
			case !stopSent && l.env.CancelRequested(l.ctx):
				cancelled, stopSent, stopAt = true, true, now
				l.env.Log("warn", "A cancel was requested; stopping the task.")
				l.stopTask(arn, "yumdrake: the step was cancelled")
			case !stopSent && now.After(deadline):
				timedOut, stopSent, stopAt = true, true, now
				l.env.Log("error", "The task did not finish within "+l.timeout.String()+"; stopping the task.")
				l.stopTask(arn, "yumdrake: the step's timeout passed")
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
func (l *leg) judge(task ecstypes.Task, timedOut, cancelled bool) queue.Outcome {
	var exit *int32
	var containerReason string
	for _, c := range task.Containers {
		if aws.ToString(c.Name) == l.plan.Container {
			exit = c.ExitCode
			containerReason = safeReason(aws.ToString(c.Reason), 80)
		}
	}
	ours := task.StopCode == ecstypes.TaskStopCodeUserInitiated
	switch {
	case exit != nil && *exit == 0 && (!ours || (!cancelled && !timedOut)):
		l.res.ExitCode = exit
		l.env.Log("ok", fmt.Sprintf("Container %q exited with code 0.", l.plan.Container))
		return l.end("succeeded", "", "")
	case cancelled && ours:
		l.env.Log("warn", "The task was stopped because the step was cancelled.")
		return l.end("cancelled", "cancelled while the task was running", "the task was stopped; what it had done is not undone")
	case timedOut && ours:
		l.env.Log("error", "The task did not finish within "+l.timeout.String()+"; it was stopped.")
		l.showLogTail(task)
		return l.end("failed", "the task did not finish within "+l.timeout.String(), "the task was stopped")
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
		stream := fmt.Sprintf("%s/%s/%s", cfg.Options["awslogs-stream-prefix"], l.plan.Container, taskID(aws.ToString(task.TaskArn)))
		var out *cloudwatchlogs.GetLogEventsOutput
		err := l.readRetry(func(ctx context.Context) (err error) {
			out, err = l.cl.Logs.GetLogEvents(ctx, &cloudwatchlogs.GetLogEventsInput{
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
