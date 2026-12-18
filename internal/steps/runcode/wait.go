package runcode

import (
	"context"
	"fmt"
	"regexp"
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

// What a wait ends with.
const (
	verdictExited = iota // the code exited 0
	verdictOutcome
	verdictInterrupted
	verdictFetchFailed // the task could not fetch its script: nothing of the code ran
)

type verdict struct {
	kind    int
	outcome queue.Outcome
	exit    *int
}

func ended(state, short, detail string) verdict {
	return verdict{kind: verdictOutcome, outcome: end(state, short, detail)}
}

// wait polls the task until it stops, copies its log, honours the step's
// timeout and a cancel, and says how it ended.
func (l *leg) wait(arn string, spot int) verdict {
	clock := l.x.d.Clock
	var failingSince time.Time
	var stopAt time.Time
	stopSent, timedOut, cancelled, cancelNoted := false, false, false, false
	var runningSince time.Time
	for {
		if l.ctx.Err() != nil {
			l.env.Log("warn", "Stopped while waiting; the outcome is not known.")
			return ended("unknown", "stopped while waiting for the code", "the task may still be running")
		}
		task, found, err := l.describeTask(arn)
		switch {
		case err != nil && l.ctx.Err() == nil:
			if failingSince.IsZero() {
				failingSince = clock.Now()
				l.env.Log("warn", fmt.Sprintf("The task could not be read (%s); trying again.", codeOf(err)))
			}
			if clock.Now().Sub(failingSince) >= readFailureLimit {
				l.env.Log("error", "The task could not be read for "+readFailureLimit.String()+"; the outcome is not known.")
				return ended("unknown", "could not read the task for "+readFailureLimit.String(), resolve.ErrorDetail("ecs:DescribeTasks", err))
			}
		case err != nil:
			continue
		case !found:
			l.env.Log("error", "ECS no longer knows the task.")
			return ended("unknown", "ECS no longer knows the task", "it may have run to the end without its result being seen")
		default:
			failingSince = time.Time{}
			l.copyLogs(arn)
			// The task fetches its script first thing after it starts running; a
			// poll later, or once it has stopped, the script is not needed.
			switch aws.ToString(task.LastStatus) {
			case "RUNNING":
				if runningSince.IsZero() {
					runningSince = clock.Now()
				} else if clock.Now().Sub(runningSince) >= l.x.d.PollEvery {
					l.removeScripts()
				}
			case "STOPPED":
				l.removeScripts()
			}
			if aws.ToString(task.LastStatus) == "STOPPED" {
				_ = clock.Sleep(l.ctx, logSettle)
				l.copyLogs(arn)
				return l.judge(task, timedOut, cancelled)
			}
			now := clock.Now()
			switch {
			case stopSent && now.Sub(stopAt) > stopGrace:
				l.env.Log("error", "The task did not stop when asked to.")
				return ended("unknown", "could not confirm the task stopped", "it was asked to stop and still runs")
			case !stopSent && l.finishOnCancel && !cancelNoted && l.env.CancelRequested(l.ctx):
				cancelNoted = true
				l.env.Log("warn", "A cancel was requested; the task is not stopped, since the step finishes what it started.")
			case !stopSent && !l.finishOnCancel && l.env.CancelRequested(l.ctx):
				cancelled, stopSent, stopAt = true, true, now
				l.env.Log("warn", "A cancel was requested; stopping the task.")
				l.stopTask(arn, spot, "yumdrake: the step was cancelled")
			case !stopSent && now.After(l.deadline):
				timedOut, stopSent, stopAt = true, true, now
				l.env.Log("error", "The code did not finish within "+l.timeout.String()+"; stopping the task.")
				l.stopTask(arn, spot, "yumdrake: the step's timeout passed")
			}
		}
		if err := clock.Sleep(l.ctx, l.x.d.PollEvery); err != nil {
			continue
		}
	}
}

// logSettle is the wait between a task stopping and the last read of its log:
// the log driver delivers a little behind the container.
const logSettle = 2 * time.Second

func (l *leg) describeTask(arn string) (ecstypes.Task, bool, error) {
	var out *ecs.DescribeTasksOutput
	err := l.readRetry(func(ctx context.Context) (err error) {
		out, err = l.pl.ecs.DescribeTasks(ctx, &ecs.DescribeTasksInput{Cluster: aws.String(l.pl.cluster), Tasks: []string{arn}})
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
func (l *leg) stopTask(arn string, spot int, reason string) {
	ran := false
	call := func(ctx context.Context) (any, error) {
		ran = true
		_, err := l.pl.ecs.StopTask(ctx, &ecs.StopTaskInput{Cluster: aws.String(l.pl.cluster), Task: aws.String(arn), Reason: aws.String(reason)})
		return nil, err
	}
	key := fmt.Sprintf("%s:%d:%d:%d", opStopTask, l.task.Leg.ID, l.task.Leg.Attempt, spot) + l.tryTag()
	a := l.once(opStopTask, key, map[string]string{"reason": reason}, call)
	if a.fnErr != nil {
		l.env.Log("warn", "The request to stop the task failed ("+codeOf(a.fnErr)+").")
	}
	if !ran { // recorded before by an attempt that did not see it through: stopping again is harmless
		callCtx, cancel := l.callContext()
		defer cancel()
		if _, err := l.pl.ecs.StopTask(callCtx, &ecs.StopTaskInput{Cluster: aws.String(l.pl.cluster), Task: aws.String(arn), Reason: aws.String(reason)}); err != nil {
			l.env.Log("warn", "The request to stop the task failed ("+codeOf(err)+").")
		}
	}
}

// judge says how a stopped task ended.
func (l *leg) judge(task ecstypes.Task, timedOut, cancelled bool) verdict {
	stopCode := task.StopCode
	var exit *int
	var containerReason string
	for _, c := range task.Containers {
		if aws.ToString(c.Name) == containerName {
			if c.ExitCode != nil {
				code := int(*c.ExitCode)
				exit = &code
			}
			containerReason = safeReason(aws.ToString(c.Reason), 80)
		}
	}
	reason := safeReason(aws.ToString(task.StoppedReason), 120)
	ours := stopCode == ecstypes.TaskStopCodeUserInitiated
	switch {
	case l.pl.spot() && (stopCode == ecstypes.TaskStopCodeSpotInterruption || stopCode == ecstypes.TaskStopCodeTerminationNotice):
		return verdict{kind: verdictInterrupted}
	case exit != nil && *exit == 0:
		return verdict{kind: verdictExited, exit: exit}
	case cancelled && ours:
		l.env.Log("warn", "The task was stopped because the step was cancelled.")
		return ended("cancelled", "cancelled while the code was running", "the task was stopped; nothing it produced was kept")
	case timedOut && ours:
		l.env.Log("error", "The code did not finish within "+l.timeout.String()+"; the task was stopped.")
		return ended("failed", "the code did not finish within "+l.timeout.String(), "the task was stopped")
	case exit != nil && *exit == StatusFetch && !l.st.FetchRetried:
		// The task started too late for its script's short-lived link, or could
		// not reach S3 at that moment. The code has not run, so once more is safe.
		return verdict{kind: verdictFetchFailed}
	case exit != nil:
		return l.exitFailure(*exit)
	case ours:
		l.env.Log("error", "The task was stopped by someone else.")
		return ended("failed", "the task was stopped by someone else", "its stop code is UserInitiated")
	}
	text := "the task did not run the code: " + string(stopCode)
	if reason != "" {
		text += " (" + reason + ")"
	}
	l.env.Log("error", "The task stopped before the code ran: "+string(stopCode)+" "+reason+".")
	return ended("failed", text, containerReason)
}

func (l *leg) exitFailure(status int) verdict {
	l.res.ExitStatus = &status
	switch status {
	case StatusFetch:
		l.env.Log("error", "The task could not fetch its script.")
		return ended("failed", "the task could not fetch its start-up script", "the link to it may have expired or the subnets cannot reach S3")
	case StatusDownload:
		l.env.Log("error", "The task could not set up the workspace files.")
		return ended("failed", "the task could not download the workspace files the code needs", "the image needs sh, tar and curl (and awk and mkfifo for a step that uses secrets), and the subnets need a route to S3; the log says which")
	case StatusKeep:
		if l.declaresOutputs() {
			l.env.Log("error", "The code finished, but a path to keep or the outputs file was not usable.")
			return ended("failed", "the code finished but a path to keep or the outputs file was missing, held a link, was too large or could not be uploaded", "the log says which")
		}
		l.env.Log("error", "The code finished, but a path to keep was not usable.")
		return ended("failed", "the code finished but a path to keep was missing, held a link, or could not be uploaded", "the log says which")
	case StatusCodeCollides:
		l.env.Log("error", "The code exited with a status between 96 and 99.")
		return ended("failed", "the code exited with a status between 96 and 99", "the log shows the status")
	}
	l.env.Log("error", fmt.Sprintf("The code exited with status %d.", status))
	detail := ""
	if status == 137 {
		detail = "status 137 means the task was killed, usually because it ran out of memory: raise memory"
	}
	return ended("failed", fmt.Sprintf("the code exited with status %d", status), detail)
}

// ---- the task's log ------------------------------------------------------------------

// logCopier is the state of copying the task's log into the leg log.
type logCopier struct {
	token  *string
	seen   int // events read from the start of the stream
	lines  int
	bytes  int
	full   bool
	broken bool
}

var (
	linkPattern  = regexp.MustCompile(`https?://[^\s'"<>]+`)
	paramPattern = regexp.MustCompile(`(?i)X-Amz-[A-Za-z0-9-]+=[^\s&'"]*`)
)

// redact takes anything that looks like a link or a signature out of text.
func redact(text string, links []string) string {
	for _, link := range links {
		text = strings.ReplaceAll(text, link, "<link>")
	}
	text = linkPattern.ReplaceAllString(text, "<link>")
	return paramPattern.ReplaceAllString(text, "<removed>")
}

// copyLogs copies new lines of the task's log into the leg log. It never fails
// the step: a log that cannot be read is said once.
func (l *leg) copyLogs(arn string) {
	if l.logs.full || l.logs.broken {
		return
	}
	group := l.pl.logGroup
	stream := fmt.Sprintf("%s/%s/%s", logStreamPref, containerName, arn[strings.LastIndex(arn, "/")+1:])
	for page := 0; page < 20; page++ {
		var out *cloudwatchlogs.GetLogEventsOutput
		err := l.readRetry(func(ctx context.Context) (err error) {
			out, err = l.pl.logs.GetLogEvents(ctx, &cloudwatchlogs.GetLogEventsInput{
				LogGroupName: aws.String(group), LogStreamName: aws.String(stream), StartFromHead: aws.Bool(true),
				NextToken: l.logs.token, Limit: aws.Int32(1000),
			})
			return err
		})
		if err != nil {
			if resolve.ErrorCode(err) == "ResourceNotFoundException" {
				return // nothing logged yet
			}
			if !isThrottle(err) {
				l.logs.broken = true
				l.env.Log("warn", "The task's log could not be read ("+codeOf(err)+")"+l.pl.where()+"; the step goes on without it.")
			}
			return
		}
		for _, event := range out.Events {
			l.logs.seen++
			if l.logs.seen <= l.st.LogEvents {
				continue // an earlier attempt of this leg copied it
			}
			if !l.addLogLine(aws.ToString(event.Message), group, stream) {
				return
			}
		}
		moved := out.NextForwardToken != nil && (l.logs.token == nil || *out.NextForwardToken != *l.logs.token)
		l.logs.token = out.NextForwardToken
		if len(out.Events) == 0 || !moved {
			break
		}
	}
	if l.logs.seen > l.st.LogEvents {
		l.st.LogEvents = l.logs.seen
		_ = l.env.Checkpoint(l.ctx, l.st) // only keeps a takeover from copying lines twice
	}
}

// plainLine makes one line of the task's output safe to show in a terminal:
// control characters other than tab (ESC, CR, BEL and the C1 range, which
// start escape and OSC sequences) and bytes that are not valid UTF-8 are
// dropped, and a line over maxLogLineSize bytes is cut with an ellipsis. The
// code is not trusted, so what it prints must not move an operator's cursor,
// rewrite the screen or reach the clipboard.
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
		if b.Len()+utf8.RuneLen(r) > maxLogLineSize {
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

// addLogLine copies one event; false means the bound was reached.
func (l *leg) addLogLine(message, group, stream string) bool {
	for _, line := range strings.Split(strings.TrimRight(message, "\r\n"), "\n") {
		line = strings.TrimRight(line, "\r")
		if l.logs.lines >= maxLogLines || l.logs.bytes >= maxLogBytes {
			l.logs.full = true
			l.env.Log("warn", fmt.Sprintf("log truncated: the task wrote more than %d lines or %d KiB; the rest is only in CloudWatch Logs (group %s, stream %s).", maxLogLines, maxLogBytes>>10, group, stream))
			return false
		}
		line = plainLine(redact(l.masks.apply(line), l.links))
		l.logs.lines++
		l.logs.bytes += len(line)
		l.env.Log("info", line)
	}
	return true
}

// scrub is the last guard: nothing that looks like a link leaves in an outcome.
func (l *leg) scrub(out queue.Outcome) queue.Outcome {
	out.FailureShort = redact(l.masks.apply(out.FailureShort), l.links)
	out.FailureDetail = redact(l.masks.apply(out.FailureDetail), l.links)
	return out
}
