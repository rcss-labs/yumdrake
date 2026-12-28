package githubworkflow

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/internal/github"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

// This file copies what the workflow run's jobs and steps printed into the
// leg's log. Every poll reads the run's jobs once. A step that starts or ends
// is announced; the log of a step that is completed is read (one request per
// step, GitHub has it while the job still runs) and written line by line.
// Nothing here can change the outcome of the leg: a problem with the logs is a
// line in the log, never a failed poll.

const (
	// maxLogLines is the most lines copied from one step's log.
	maxLogLines = 10_000
	// maxLogBytes is the most bytes read from one step's log.
	maxLogBytes = 32 << 20
	// maxLineBytes is the longest line held; the rest of a longer line is dropped.
	maxLineBytes = 16 << 10
	// chunkLines and chunkBytes bound what is held before it is written.
	chunkLines = 500
	chunkBytes = 256 << 10
	// chunkPause spaces the chunks when the log cannot say how full its queue
	// is: 500 lines every 250 ms is 2000 lines a second.
	chunkPause = 250 * time.Millisecond
	// backlogHigh is the queued line count above which writing waits. The
	// queue holds 10,000 lines and a full one stops the leg after 5 seconds.
	backlogHigh    = 4000
	backlogPoll    = 200 * time.Millisecond
	backlogGiveUp  = 30 * time.Second
	stepLogTimeout = 2 * time.Minute
	// finalLogBudget is how long the end of the leg waits for logs in all.
	finalLogBudget = time.Minute
	finalLogRound  = 5 * time.Second
	// maxRetryPause is the longest wait before a log that failed is asked for again.
	maxRetryPause = time.Minute
	// finalJobReadFailures is how many reads of the jobs in a row may fail at the
	// end before the leg stops waiting for logs.
	finalJobReadFailures = 3
)

// Progress marks of a step, in order. A job has only "s" and "e".
const (
	markStarted  = "s" // the start was announced
	markEnded    = "e" // the end was announced
	markCopied   = "c" // the log was copied (or there is none to copy)
	partialSplit = "."
)

// logPass is the result of one reading of the jobs.
type logPass struct {
	jobs    []github.WorkflowJob
	jobsErr error
	// pending is the number of completed steps whose log is not copied yet.
	pending int
	// retryAfter is how long GitHub asked for no more requests.
	retryAfter time.Duration
	// stopped is set when the pass ended early: the leg must stop, the leg's
	// context ended, or the log is backed up.
	stopped bool
}

type copyResult int

const (
	copyDone copyResult = iota
	copyLater
	copyRateLimited
	copyStopped
)

// retry is what is known about a step whose log could not be read.
type retry struct {
	attempts int
	notUntil time.Time
}

var (
	ansiPattern      = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	timestampPattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T(\d{2}:\d{2}:\d{2})(?:\.\d+)?Z ?`)
)

func progressKey(jobID int64, number int) string {
	return strconv.FormatInt(jobID, 10) + partialSplit + strconv.Itoa(number)
}

func (l *leg) mark(key, value string) {
	if l.cp.Progress == nil {
		l.cp.Progress = map[string]string{}
	}
	l.cp.Progress[key] = value
	l.dirty = true
}

// save records the progress when it changed. A failure is said once; it never
// stops the leg.
func (l *leg) save() {
	if !l.dirty {
		return
	}
	l.dirty = false
	if err := l.env.Checkpoint(l.ctx, l.cp); err != nil && !l.saveWarned && l.ctx.Err() == nil {
		l.saveWarned = true
		l.env.Log("warn", "The progress of the log copy could not be recorded; after a restart some lines may repeat.")
	}
}

// interrupted says whether the leg has to stop what it does and look at the
// run: a person cancelled, the timeout passed or the leg's context ended.
func (l *leg) interrupted() bool {
	return l.ctx.Err() != nil || l.env.CancelRequested(l.ctx) || l.x.d.Clock.Now().Sub(l.started) > l.timeout
}

// syncLogs reads the jobs once, announces what started and ended, and copies
// the log of each step that is completed. With final set (the leg is ending)
// it does not stop for a cancel or the timeout and stops copying at deadline.
func (l *leg) syncLogs(runID int64, final bool, deadline time.Time) logPass {
	var pass logPass
	ctx := l.ctx
	if final {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(l.ctx, max(deadline.Sub(l.x.d.Clock.Now()), time.Second))
		defer cancel()
	}
	jobs, err := l.cl.WorkflowRunJobs(ctx, l.plan.Repo, runID)
	if err != nil {
		pass.jobsErr = err
		var limited *github.RateLimitError
		if errors.As(err, &limited) {
			pass.retryAfter = limited.RetryAfter
		}
		if !l.jobsWarned && l.ctx.Err() == nil {
			l.jobsWarned = true
			l.env.Log("warn", "Could not read the jobs of the run, so the step logs wait: "+resolve.ErrorDetail("reading the jobs", err))
		}
		return pass
	}
	l.jobsWarned = false
	pass.jobs = jobs
	labels := jobLabels(jobs)
	for i, job := range jobs {
		if job.ID <= 0 {
			continue
		}
		jobKey := strconv.FormatInt(job.ID, 10)
		if job.Status != "queued" && job.Status != "" && job.Conclusion != "skipped" && l.cp.Progress[jobKey] == "" {
			text := "Job " + labels[i] + " started"
			if job.HTMLURL != "" {
				text += ": " + job.HTMLURL
			}
			l.env.Log("info", text)
			l.mark(jobKey, markStarted)
		}
		steps := append([]github.WorkflowJobStep(nil), job.Steps...)
		sort.SliceStable(steps, func(a, b int) bool { return steps[a].Number < steps[b].Number })
		for _, step := range steps {
			if pass.stopped {
				break
			}
			l.handleStep(&pass, job, labels[i], step, final, deadline)
		}
		if pass.stopped {
			break
		}
		if job.Status == "completed" && l.cp.Progress[jobKey] != markEnded {
			level, conclusion := conclusionLevel(job.Conclusion)
			l.env.Log(level, "Job "+labels[i]+": "+conclusion)
			l.mark(jobKey, markEnded)
		}
	}
	l.save()
	return pass
}

func (l *leg) handleStep(pass *logPass, job github.WorkflowJob, jobLabel string, step github.WorkflowJobStep, final bool, deadline time.Time) {
	key := progressKey(job.ID, step.Number)
	state := l.cp.Progress[key]
	name := jobLabel + " / " + step.Name
	switch step.Status {
	case "in_progress":
		if state == "" {
			l.env.Log("info", name+": started")
			l.mark(key, markStarted)
		}
		return
	case "completed":
	default:
		return
	}
	if state == markCopied {
		return
	}
	if state != markEnded {
		l.announceEnd(name, step)
		l.mark(key, markEnded)
	}
	if step.Conclusion == "skipped" {
		l.mark(key, markCopied)
		return
	}
	if pass.retryAfter > 0 {
		pass.pending++
		return
	}
	if r := l.retries[key]; !final && r != nil && l.x.d.Clock.Now().Before(r.notUntil) {
		pass.pending++
		return
	}
	switch l.copyLog(job, name, step, key, final, deadline, &pass.retryAfter) {
	case copyDone:
		delete(l.retries, key)
		delete(l.cp.Partial, key)
		l.mark(key, markCopied)
	case copyLater:
		pass.pending++
		r := l.retries[key]
		if r == nil {
			r = &retry{}
			l.retries[key] = r
		}
		r.attempts++
		r.notUntil = l.x.d.Clock.Now().Add(min(time.Duration(r.attempts)*l.x.d.PollEvery, maxRetryPause))
	case copyRateLimited:
		pass.pending++
	case copyStopped:
		pass.pending++
		pass.stopped = true
	}
}

// conclusionLevel is the log level and the word for how a job or step ended.
func conclusionLevel(conclusion string) (level, word string) {
	switch conclusion {
	case "success":
		return "ok", conclusion
	case "failure", "startup_failure":
		return "error", conclusion
	case "cancelled", "timed_out", "action_required":
		return "warn", conclusion
	case "":
		return "info", "completed"
	}
	return "info", conclusion
}

func (l *leg) announceEnd(name string, step github.WorkflowJobStep) {
	level, conclusion := conclusionLevel(step.Conclusion)
	text := name + ": " + conclusion
	if conclusion != "skipped" && !step.StartedAt.IsZero() && !step.CompletedAt.IsZero() && !step.CompletedAt.Before(step.StartedAt) {
		text += " (" + formatDuration(step.CompletedAt.Sub(step.StartedAt)) + ")"
	}
	l.env.Log(level, text)
}

// formatDuration is "7m 31s", "1h 2m 3s" or "5s".
func formatDuration(d time.Duration) string {
	seconds := int(d.Round(time.Second) / time.Second)
	h, m, s := seconds/3600, seconds%3600/60, seconds%60
	switch {
	case h > 0:
		return fmt.Sprintf("%dh %dm %ds", h, m, s)
	case m > 0:
		return fmt.Sprintf("%dm %ds", m, s)
	}
	return fmt.Sprintf("%ds", s)
}

// jobLabels names each job for the log: its name, and for jobs that share a
// name (a matrix) the name and the job's id, so lines are never mixed up.
func jobLabels(jobs []github.WorkflowJob) []string {
	count := map[string]int{}
	for _, job := range jobs {
		count[job.Name]++
	}
	labels := make([]string, len(jobs))
	for i, job := range jobs {
		labels[i] = job.Name
		if count[job.Name] > 1 {
			labels[i] = fmt.Sprintf("%s (job %d)", job.Name, job.ID)
		}
	}
	return labels
}

// logEntry is one line to write. A header is not a line of the step's log.
type logEntry struct {
	level, text string
	header      bool
}

// copyLog reads the log of one completed step and writes its lines in chunks.
func (l *leg) copyLog(job github.WorkflowJob, name string, step github.WorkflowJobStep, key string, final bool, deadline time.Time, retryAfter *time.Duration) copyResult {
	timeout := stepLogTimeout
	if final {
		// All steps share the time that is left at the end of the leg.
		if timeout = deadline.Sub(l.x.d.Clock.Now()); timeout <= 0 {
			return copyLater
		}
	}
	ctx, cancel := context.WithTimeout(l.ctx, timeout)
	defer cancel()
	body, err := l.cl.OpenWorkflowStepLog(ctx, l.plan.Repo, job.ID, step.Number)
	if err != nil {
		var limited *github.RateLimitError
		switch {
		case l.ctx.Err() != nil:
			return copyStopped
		case errors.As(err, &limited):
			*retryAfter = max(limited.RetryAfter, time.Second)
			return copyRateLimited
		}
		return copyLater
	}
	defer func() { _ = body.Close() }()

	skip := l.cp.Partial[key] // lines of this log an earlier try already wrote
	written := skip
	limited := &io.LimitedReader{R: body, N: maxLogBytes + 1}
	reader := bufio.NewReaderSize(limited, 4096)
	label := "[" + name + "] "

	var chunk []logEntry
	chunkSize := 0
	if skip == 0 {
		chunk = append(chunk, logEntry{"info", "Log of " + name + " (times are UTC):", true})
	}
	flush := func() copyResult {
		if len(chunk) == 0 {
			return copyDone
		}
		if res := l.beforeChunk(final, deadline); res != copyDone {
			return res
		}
		for _, e := range chunk {
			l.env.Log(e.level, e.text)
			if !e.header {
				written++
			}
		}
		chunk, chunkSize = chunk[:0], 0
		if l.cp.Partial == nil {
			l.cp.Partial = map[string]int{}
		}
		l.cp.Partial[key] = written
		l.dirty = true
		l.save()
		if _, known := l.backlog(); !known {
			_ = l.x.d.Clock.Sleep(l.ctx, chunkPause)
		}
		return copyDone
	}

	entries, more := 0, 0
	var readErr error
	for {
		raw, err := readLine(reader)
		if len(raw) > 0 || err == nil {
			if level, text, ok := cleanLine(raw); ok {
				entries++
				switch {
				case entries > maxLogLines:
					more++
				case entries > skip:
					chunk = append(chunk, logEntry{level: level, text: label + text})
					chunkSize += len(text)
					if len(chunk) >= chunkLines || chunkSize >= chunkBytes {
						if res := flush(); res != copyDone {
							return res
						}
					}
				}
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				readErr = err
			}
			break
		}
	}
	if res := flush(); res != copyDone {
		return res
	}
	if readErr != nil {
		if l.ctx.Err() != nil {
			return copyStopped
		}
		return copyLater
	}
	link := job.HTMLURL
	switch {
	case limited.N <= 0 && more > 0:
		l.env.Log("warn", fmt.Sprintf("%sAt least %d more lines are not shown: the log is longer than %d MiB. Read the whole log on GitHub: %s", label, more, maxLogBytes>>20, link))
	case limited.N <= 0:
		l.env.Log("warn", fmt.Sprintf("%sThe log is longer than %d MiB; the rest is not shown. Read the whole log on GitHub: %s", label, maxLogBytes>>20, link))
	case more > 0:
		l.env.Log("warn", fmt.Sprintf("%s%d more lines are not shown (the limit is %d lines a step). Read the whole log on GitHub: %s", label, more, maxLogLines, link))
	}
	return copyDone
}

// backlog is how many lines wait to be stored, when the log can say.
func (l *leg) backlog() (int, bool) {
	if b, ok := l.env.(runner.LogBacklogger); ok {
		return b.LogBacklog()
	}
	return 0, false
}

// beforeChunk is the check before each write: stop when the leg must, and wait
// while the log's queue is backed up, so a big log cannot fill it. A queue that
// stays full for 5 seconds stops the leg; waiting here is what prevents it.
func (l *leg) beforeChunk(final bool, deadline time.Time) copyResult {
	if l.ctx.Err() != nil || (!final && l.interrupted()) {
		return copyStopped
	}
	if final && !l.x.d.Clock.Now().Before(deadline) {
		return copyLater
	}
	for waited := time.Duration(0); ; waited += backlogPoll {
		lines, known := l.backlog()
		if !known || lines <= backlogHigh {
			return copyDone
		}
		if waited >= backlogGiveUp || (final && !l.x.d.Clock.Now().Before(deadline)) {
			return copyLater
		}
		if err := l.x.d.Clock.Sleep(l.ctx, backlogPoll); err != nil {
			return copyStopped
		}
		if !final && l.interrupted() {
			return copyStopped
		}
	}
}

// readLine returns the next line without its line end. A line longer than
// maxLineBytes is cut: the rest is read and dropped, never held.
func readLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		if room := maxLineBytes - len(line); room > 0 {
			line = append(line, part[:min(len(part), room)]...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return line, err
	}
}

// cleanLine turns one line of a GitHub log into a level and text for the
// leg's log; ok is false for a line that carries nothing to show.
func cleanLine(raw []byte) (level, text string, ok bool) {
	line := strings.ToValidUTF8(string(raw), "\uFFFD")
	line = strings.TrimPrefix(line, "\ufeff")
	line = ansiPattern.ReplaceAllString(line, "")
	line = strings.TrimRight(line, "\r\n")
	clock := ""
	if m := timestampPattern.FindStringSubmatch(line); m != nil {
		clock, line = m[1], line[len(m[0]):]
	}
	line = strings.Map(func(r rune) rune {
		if r == '\t' || (r >= 0x20 && r != 0x7f) {
			return r
		}
		return -1
	}, line)
	if strings.TrimSpace(line) == "" {
		return "", "", false
	}
	level = "info"
	switch {
	case strings.HasPrefix(line, "##[endgroup]"):
		return "", "", false
	case strings.HasPrefix(line, "##[error]"):
		level, line = "error", strings.TrimPrefix(line, "##[error]")
	case strings.HasPrefix(line, "##[warning]"):
		level, line = "warn", strings.TrimPrefix(line, "##[warning]")
	case strings.HasPrefix(line, "##[group]"):
		line = "> " + strings.TrimPrefix(line, "##[group]")
	case strings.HasPrefix(line, "##[command]"):
		line = "$ " + strings.TrimPrefix(line, "##[command]")
	case strings.HasPrefix(line, "##[notice]"):
		line = strings.TrimPrefix(line, "##[notice]")
	case strings.HasPrefix(line, "##[debug]"):
		line = "[debug] " + strings.TrimPrefix(line, "##[debug]")
	}
	if len(raw) >= maxLineBytes {
		line += " ...[line cut]"
	}
	if clock != "" {
		line = clock + " " + line
	}
	return level, line, true
}

// finishLogs is the last reading of the logs before the leg ends, whatever
// the outcome: it copies the logs of the steps that finished and have not been
// copied. A log that is not there yet (GitHub is a little late) is asked for
// again every few seconds, but the whole of it is bounded, so the outcome is
// not held up. It returns the jobs it last read, for the failure message.
func (l *leg) finishLogs(runID int64) ([]github.WorkflowJob, error) {
	deadline := l.x.d.Clock.Now().Add(finalLogBudget)
	var jobs []github.WorkflowJob
	var jobsErr error
	failures := 0
	for {
		pass := l.syncLogs(runID, true, deadline)
		jobs, jobsErr = pass.jobs, pass.jobsErr
		if jobsErr != nil {
			failures++
		} else {
			failures = 0
		}
		if l.ctx.Err() != nil || pass.stopped || (jobsErr == nil && pass.pending == 0) || failures >= finalJobReadFailures {
			break
		}
		wait := max(finalLogRound, pass.retryAfter)
		if !l.x.d.Clock.Now().Add(wait).Before(deadline) {
			break
		}
		if err := l.x.d.Clock.Sleep(l.ctx, wait); err != nil {
			break
		}
	}
	if jobsErr == nil && l.ctx.Err() == nil {
		l.giveUp(jobs)
	}
	return jobs, jobsErr
}

// giveUp says, once for each step, that a finished step's log could not be read.
func (l *leg) giveUp(jobs []github.WorkflowJob) {
	labels := jobLabels(jobs)
	for i, job := range jobs {
		for _, step := range job.Steps {
			key := progressKey(job.ID, step.Number)
			if step.Status != "completed" || step.Conclusion == "skipped" || l.cp.Progress[key] == markCopied {
				continue
			}
			text := fmt.Sprintf("The log of %s / %s could not be read", labels[i], step.Name)
			if l.cp.Partial[key] > 0 {
				text += " to the end"
			}
			l.env.Log("warn", text+"; see it on GitHub: "+job.HTMLURL)
			l.mark(key, markCopied)
		}
	}
	l.cp.Partial = nil
	l.save()
}
