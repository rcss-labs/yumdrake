package githubworkflow

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/github"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
)

const (
	jobA int64 = 9001
	jobB int64 = 9002
)

var day = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

func at(seconds int) time.Time { return day.Add(time.Duration(seconds) * time.Second) }

func jobURL(id int64) string {
	return fmt.Sprintf("https://github.example/example-org/e2e/actions/runs/5150/job/%d", id)
}

func doneStep(n int, name, conclusion string, from, to int) github.WorkflowJobStep {
	return github.WorkflowJobStep{Number: n, Name: name, Status: "completed", Conclusion: conclusion, StartedAt: at(from), CompletedAt: at(to)}
}

func runningStep(n int, name string, from int) github.WorkflowJobStep {
	return github.WorkflowJobStep{Number: n, Name: name, Status: "in_progress", StartedAt: at(from)}
}

func job(id int64, name, status, conclusion string, steps ...github.WorkflowJobStep) github.WorkflowJob {
	return github.WorkflowJob{ID: id, Name: name, Status: status, Conclusion: conclusion, HTMLURL: jobURL(id), Steps: steps}
}

// ghLog is a step log as GitHub serves it: a BOM, then a timestamp on every line.
func ghLog(lines ...string) string {
	var b strings.Builder
	b.WriteString("\ufeff")
	for i, line := range lines {
		fmt.Fprintf(&b, "2026-12-28T12:04:%02d.1401593Z %s\n", i%60, line)
	}
	return b.String()
}

func logOf(text string) func(int) (io.Reader, error) {
	return func(int) (io.Reader, error) { return strings.NewReader(text), nil }
}

func stepKey(jobID int64, n int) string { return fmt.Sprintf("%d/%d", jobID, n) }

// lines returns the logged lines whose text contains sub.
func (f *fixture) lines(sub string) []runnertest.Line {
	var out []runnertest.Line
	for _, l := range f.env.Lines() {
		if strings.Contains(l.Text, sub) {
			out = append(out, l)
		}
	}
	return out
}

func (f *fixture) has(level, text string) bool {
	for _, l := range f.env.Lines() {
		if l.Level == level && l.Text == text {
			return true
		}
	}
	return false
}

func TestTheLogAnnouncesJobsAndStepsOnceAsTheyStartAndEnd(t *testing.T) {
	f := newFixture(t, running(), running(), completed("success"))
	f.gh.jobsAt = func(n int) ([]github.WorkflowJob, error) {
		switch n {
		case 1:
			return []github.WorkflowJob{job(jobA, "restore", "in_progress", "", runningStep(1, "Set up job", 0))}, nil
		case 2:
			return []github.WorkflowJob{job(jobA, "restore", "in_progress", "",
				doneStep(1, "Set up job", "success", 0, 2), runningStep(3, "Post restore", 3))}, nil
		}
		return []github.WorkflowJob{job(jobA, "restore", "completed", "success",
			doneStep(1, "Set up job", "success", 0, 2), doneStep(3, "Post restore", "success", 3, 3+7*60+31),
			doneStep(4, "Cleanup", "failure", 3, 8))}, nil
	}
	f.want(f.run(), "succeeded")
	if got := f.lines("Job restore started"); len(got) != 1 || got[0].Level != "info" || !strings.Contains(got[0].Text, jobURL(jobA)) {
		t.Errorf("job start lines = %v\n%s", got, f.log())
	}
	if got := f.lines("restore / Set up job: started"); len(got) != 1 {
		t.Errorf("step start lines = %v\n%s", got, f.log())
	}
	if got := f.lines("restore / Post restore: started"); len(got) != 1 {
		t.Errorf("step start lines = %v\n%s", got, f.log())
	}
	if !f.has("ok", "restore / Post restore: success (7m 31s)") {
		t.Errorf("no end line for the step:\n%s", f.log())
	}
	if !f.has("ok", "restore / Set up job: success (2s)") {
		t.Errorf("no end line for the first step:\n%s", f.log())
	}
	if !f.has("error", "restore / Cleanup: failure (5s)") {
		t.Errorf("a failed step is not an error line:\n%s", f.log())
	}
	if got := f.lines("restore / Set up job: success"); len(got) != 1 {
		t.Errorf("the end of a step was announced %d times", len(got))
	}
}

func TestACompletedStepsLogIsCopiedWithMarkersAndColoursCleaned(t *testing.T) {
	f := newFixture(t, completed("success"))
	f.gh.jobs = []github.WorkflowJob{job(jobA, "restore", "completed", "success", doneStep(2, "Build", "failure", 0, 5))}
	f.gh.logAt = map[string]func(int) (io.Reader, error){stepKey(jobA, 2): logOf(ghLog(
		"##[group]Run npm test",
		"\x1b[36;1mnpm test\x1b[0m",
		"##[endgroup]",
		"##[command]/usr/bin/git fetch",
		"##[warning]Node 16 is deprecated",
		"##[error]Process completed with exit code 1.",
		"",
	))}
	f.want(f.run(), "succeeded")
	want := []struct{ level, text string }{
		{"info", "Log of restore / Build (times are UTC):"},
		{"info", "[restore / Build] 12:04:00 > Run npm test"},
		{"info", "[restore / Build] 12:04:01 npm test"},
		{"info", "[restore / Build] 12:04:03 $ /usr/bin/git fetch"},
		{"warn", "[restore / Build] 12:04:04 Node 16 is deprecated"},
		{"error", "[restore / Build] 12:04:05 Process completed with exit code 1."},
	}
	var got []runnertest.Line
	for _, l := range f.env.Lines() {
		if strings.Contains(l.Text, "Log of restore / Build") || strings.HasPrefix(l.Text, "[restore / Build]") {
			got = append(got, l)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("copied %d lines, want %d:\n%s", len(got), len(want), f.log())
	}
	for i, w := range want {
		if got[i].Level != w.level || got[i].Text != w.text {
			t.Errorf("line %d = %s %q, want %s %q", i, got[i].Level, got[i].Text, w.level, w.text)
		}
	}
	for _, l := range f.env.Lines() {
		if strings.ContainsAny(l.Text, "\ufeff\x1b") {
			t.Errorf("a BOM or colour code is left in %q", l.Text)
		}
	}
	if f.gh.logReads[stepKey(jobA, 2)] != 1 {
		t.Errorf("the log was requested %d times", f.gh.logReads[stepKey(jobA, 2)])
	}
}

func TestASkippedStepIsOneLineAndItsLogIsNotRequested(t *testing.T) {
	f := newFixture(t, completed("success"))
	skipped := github.WorkflowJobStep{Number: 2, Name: "Deploy", Status: "completed", Conclusion: "skipped"}
	f.gh.jobs = []github.WorkflowJob{job(jobA, "restore", "completed", "success", skipped)}
	f.want(f.run(), "succeeded")
	if got := f.lines("restore / Deploy"); len(got) != 1 || got[0].Level != "info" || got[0].Text != "restore / Deploy: skipped" {
		t.Errorf("lines = %v", got)
	}
	if len(f.gh.logOrder) != 0 {
		t.Errorf("logs requested: %v", f.gh.logOrder)
	}
}

func TestParallelJobsNeverInterleaveAStepsLines(t *testing.T) {
	f := newFixture(t, completed("success"))
	f.gh.jobs = []github.WorkflowJob{
		job(jobA, "api", "completed", "success", doneStep(1, "Test", "success", 0, 9), doneStep(2, "Report", "success", 9, 10)),
		job(jobB, "web", "completed", "success", doneStep(1, "Test", "success", 0, 8)),
	}
	many := func(prefix string) string {
		var l []string
		for i := 0; i < 1200; i++ {
			l = append(l, fmt.Sprintf("%s %d", prefix, i))
		}
		return ghLog(l...)
	}
	f.gh.logAt = map[string]func(int) (io.Reader, error){
		stepKey(jobA, 1): logOf(many("api-test")), stepKey(jobA, 2): logOf(many("api-report")), stepKey(jobB, 1): logOf(many("web-test")),
	}
	f.want(f.run(), "succeeded")
	var order []string // the labels of the copied lines, runs collapsed
	for _, l := range f.env.Lines() {
		if !strings.HasPrefix(l.Text, "[") {
			continue
		}
		label := l.Text[:strings.Index(l.Text, "]")+1]
		if len(order) == 0 || order[len(order)-1] != label {
			order = append(order, label)
		}
	}
	if fmt.Sprint(order) != "[[api / Test] [api / Report] [web / Test]]" {
		t.Errorf("the steps' lines are not one block each, in order: %v", order)
	}
	for _, l := range f.env.Lines() {
		if strings.Contains(l.Text, "api-test") && !strings.HasPrefix(l.Text, "[api / Test]") {
			t.Errorf("a line of one step carries another's label: %q", l.Text)
		}
	}
}

func TestALogNotYetAvailableIsTriedAgainOnLaterPolls(t *testing.T) {
	f := newFixture(t, running(), running(), running(), completed("success"))
	f.gh.jobs = []github.WorkflowJob{job(jobA, "restore", "in_progress", "", doneStep(1, "Build", "success", 0, 5))}
	f.gh.logAt = map[string]func(int) (io.Reader, error){stepKey(jobA, 1): func(n int) (io.Reader, error) {
		if n < 3 {
			return nil, fmt.Errorf("github: GET: %w", github.ErrNotFound)
		}
		return strings.NewReader(ghLog("hello")), nil
	}}
	f.want(f.run(), "succeeded")
	if got := f.lines("hello"); len(got) != 1 {
		t.Errorf("the line was copied %d times\n%s", len(got), f.log())
	}
	if n := f.gh.logReads[stepKey(jobA, 1)]; n != 3 {
		t.Errorf("requests = %d, want 3 (two 404s, then the log)", n)
	}
	if got := f.lines("could not be read"); len(got) != 0 {
		t.Errorf("a log that came in time is reported as lost: %v", got)
	}
}

func TestALogThatCannotBeReadInTheEndIsOneWarningWithTheJobLinkAndTheOutcomeStands(t *testing.T) {
	f := newFixture(t, running(), completed("success"))
	f.gh.jobs = []github.WorkflowJob{job(jobA, "restore", "completed", "success", doneStep(1, "Build", "success", 0, 5))}
	// No log for the step: always 404.
	before := f.clock.Now()
	f.want(f.run(), "succeeded")
	warns := f.lines("Build")
	var lost []runnertest.Line
	for _, l := range warns {
		if l.Level == "warn" && strings.Contains(l.Text, "could not be read") {
			lost = append(lost, l)
		}
	}
	if len(lost) != 1 || !strings.Contains(lost[0].Text, jobURL(jobA)) || !strings.Contains(lost[0].Text, "restore / Build") {
		t.Errorf("warnings = %v\n%s", lost, f.log())
	}
	if spent := f.clock.Now().Sub(before); spent > 90*time.Second {
		t.Errorf("the end of the leg was held up %v", spent)
	}
}

func TestAnUnreadableLogEndsWithoutHoldingTheLegForLongerThanAboutAMinute(t *testing.T) {
	f := newFixture(t, completed("success"))
	var steps []github.WorkflowJobStep
	for n := 1; n <= 40; n++ {
		steps = append(steps, doneStep(n, fmt.Sprintf("Step %d", n), "success", 0, 1))
	}
	f.gh.jobs = []github.WorkflowJob{job(jobA, "restore", "completed", "success", steps...)}
	before := f.clock.Now()
	f.want(f.run(), "succeeded")
	if spent := f.clock.Now().Sub(before); spent < 30*time.Second || spent > 75*time.Second {
		t.Errorf("waited %v for logs that never came, want about a minute", spent)
	}
	if got := f.lines("could not be read"); len(got) != 40 {
		t.Errorf("warnings = %d, want one per step", len(got))
	}
}

func TestALogThatAppearsAfterTheRunEndedIsStillCopied(t *testing.T) {
	f := newFixture(t, completed("success"))
	f.gh.jobs = []github.WorkflowJob{job(jobA, "restore", "completed", "success", doneStep(1, "Build", "success", 0, 5))}
	f.gh.logAt = map[string]func(int) (io.Reader, error){stepKey(jobA, 1): func(n int) (io.Reader, error) {
		if n < 3 {
			return nil, fmt.Errorf("github: GET: %w", github.ErrNotFound)
		}
		return strings.NewReader(ghLog("late line")), nil
	}}
	f.want(f.run(), "succeeded")
	if len(f.lines("late line")) != 1 || len(f.lines("could not be read")) != 0 {
		t.Errorf("log:\n%s", f.log())
	}
}

func TestLogProblemsNeverChangeTheOutcomeOrCountAsFailedPolls(t *testing.T) {
	polls := []github.WorkflowRun{}
	for i := 0; i < 30; i++ {
		polls = append(polls, running())
	}
	polls = append(polls, completed("success"))
	for name, setup := range map[string]func(*fakeGitHub){
		"the jobs cannot be read": func(g *fakeGitHub) {
			g.jobsAt = func(int) ([]github.WorkflowJob, error) {
				return nil, errors.New("github: GET jobs: unexpected status 502")
			}
		},
		"the logs cannot be read": func(g *fakeGitHub) {
			g.jobs = []github.WorkflowJob{job(jobA, "restore", "in_progress", "", doneStep(1, "Build", "success", 0, 5))}
			g.logAt = map[string]func(int) (io.Reader, error){stepKey(jobA, 1): func(int) (io.Reader, error) {
				return nil, errors.New("github: GET log: unexpected status 502")
			}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, polls...)
			setup(f.gh)
			f.want(f.run(), "succeeded")
		})
	}
	// And a run that failed stays failed whatever the logs do.
	f := newFixture(t, completed("failure"))
	f.gh.jobs = []github.WorkflowJob{job(jobA, "restore", "completed", "failure", doneStep(1, "Build", "failure", 0, 5))}
	f.gh.logAt = map[string]func(int) (io.Reader, error){stepKey(jobA, 1): func(int) (io.Reader, error) { return nil, errors.New("boom") }}
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureDetail, "restore") {
		t.Errorf("the failed jobs are not named: %q", out.FailureDetail)
	}
}

func TestARateLimitedLogStopsFurtherLogRequestsAndSlowsThePolls(t *testing.T) {
	f := newFixture(t, running(), running(), completed("success"))
	f.gh.jobs = []github.WorkflowJob{job(jobA, "restore", "in_progress", "",
		doneStep(1, "One", "success", 0, 1), doneStep(2, "Two", "success", 1, 2))}
	f.gh.logAt = map[string]func(int) (io.Reader, error){
		stepKey(jobA, 1): func(n int) (io.Reader, error) {
			if n == 1 {
				return nil, &github.RateLimitError{RetryAfter: 2 * time.Minute}
			}
			return strings.NewReader(ghLog("one")), nil
		},
		stepKey(jobA, 2): logOf(ghLog("two")),
	}
	var requestsAtSecondPoll int
	var secondPollAt time.Time
	f.gh.onPoll = func(n int) {
		if n == 2 {
			requestsAtSecondPoll, secondPollAt = len(f.gh.logOrder), f.clock.Now()
		}
	}
	f.want(f.run(), "succeeded")
	if requestsAtSecondPoll != 1 {
		t.Errorf("%d log requests were made after GitHub said to wait", requestsAtSecondPoll)
	}
	if secondPollAt.Sub(t0) < 2*time.Minute {
		t.Errorf("the next poll came after %v, want at least the 2m GitHub asked for", secondPollAt.Sub(t0))
	}
	if len(f.lines("[restore / One]")) != 1 {
		t.Errorf("log:\n%s", f.log())
	}
	if len(f.lines("[restore / Two]")) != 1 {
		t.Errorf("log:\n%s", f.log())
	}
}

func TestAStepLogIsCutAtTenThousandLinesWithTheNumberLeftAndTheLink(t *testing.T) {
	f := newFixture(t, completed("success"))
	f.gh.jobs = []github.WorkflowJob{job(jobA, "restore", "completed", "success", doneStep(1, "Build", "success", 0, 5))}
	var big []string
	for i := 0; i < 10_050; i++ {
		big = append(big, fmt.Sprintf("row %d", i))
	}
	f.gh.logAt = map[string]func(int) (io.Reader, error){stepKey(jobA, 1): logOf(ghLog(big...))}
	f.want(f.run(), "succeeded")
	if got := len(f.lines("[restore / Build] ")) - len(f.lines("more lines")); got != 10_000 {
		t.Errorf("copied %d lines, want 10000", got)
	}
	more := f.lines("more lines")
	if len(more) != 1 || more[0].Level != "warn" || !strings.Contains(more[0].Text, "50 more lines") || !strings.Contains(more[0].Text, jobURL(jobA)) {
		t.Errorf("summary = %v", more)
	}
}

// endless is a log that never ends, one short line at a time.
type endless struct{ n int }

func (e *endless) Read(p []byte) (int, error) {
	e.n++
	return copy(p, fmt.Sprintf("2026-12-28T12:04:17.1401593Z row %d\n", e.n)), nil
}

func TestAStepLogIsReadOnlyUpToASizeLimit(t *testing.T) {
	f := newFixture(t, completed("success"))
	f.gh.jobs = []github.WorkflowJob{job(jobA, "restore", "completed", "success", doneStep(1, "Build", "success", 0, 5))}
	f.gh.logAt = map[string]func(int) (io.Reader, error){stepKey(jobA, 1): func(int) (io.Reader, error) { return &endless{}, nil }}
	f.want(f.run(), "succeeded") // returns at all: the read stopped
	more := f.lines("more lines")
	if len(more) != 1 || !strings.Contains(more[0].Text, "32 MiB") || !strings.Contains(more[0].Text, jobURL(jobA)) {
		t.Errorf("summary = %v", more)
	}
}

func TestALongLineIsCutBeforeItIsHeldInMemory(t *testing.T) {
	f := newFixture(t, completed("success"))
	f.gh.jobs = []github.WorkflowJob{job(jobA, "restore", "completed", "success", doneStep(1, "Build", "success", 0, 5))}
	f.gh.logAt = map[string]func(int) (io.Reader, error){stepKey(jobA, 1): logOf(ghLog(strings.Repeat("x", 5<<20), "after"))}
	f.want(f.run(), "succeeded")
	for _, l := range f.env.Lines() {
		if len(l.Text) > 20*1024 {
			t.Errorf("a line of %d bytes was passed on", len(l.Text))
		}
	}
	if len(f.lines("after")) != 1 {
		t.Errorf("the line after the long one is lost:\n%s", head(f.log()))
	}
}

func TestWritesArePacedByTheLogQueueSoABigLogCannotStopTheLeg(t *testing.T) {
	f := newFixture(t, completed("success"))
	f.gh.jobs = []github.WorkflowJob{job(jobA, "restore", "completed", "success",
		doneStep(1, "One", "success", 0, 1), doneStep(2, "Two", "success", 1, 2))}
	var big []string
	for i := 0; i < 10_000; i++ {
		big = append(big, fmt.Sprintf("row %d", i))
	}
	text := ghLog(big...)
	f.gh.logAt = map[string]func(int) (io.Reader, error){stepKey(jobA, 1): logOf(text), stepKey(jobA, 2): logOf(text)}
	// A database that takes 1000 lines a second; the queue holds 10000.
	peak := 0
	f.env.Backlog = func() int {
		queued := len(f.env.Lines()) - int(f.clock.Now().Sub(t0).Seconds()*1000)
		if queued < 0 {
			queued = 0
		}
		peak = max(peak, queued)
		return queued
	}
	f.want(f.run(), "succeeded")
	if peak >= 10_000-1000 {
		t.Errorf("the queue reached %d of 10000 lines", peak)
	}
	if got := len(f.lines("[restore / ")); got != 20_000 {
		t.Errorf("copied %d lines, want 20000", got)
	}
}

func TestWritesAreSpreadOverTimeWhenTheEnvironmentCannotSayHowFullTheQueueIs(t *testing.T) {
	f := newFixture(t, completed("success"))
	f.gh.jobs = []github.WorkflowJob{job(jobA, "restore", "completed", "success", doneStep(1, "One", "success", 0, 1))}
	var big []string
	for i := 0; i < 10_000; i++ {
		big = append(big, fmt.Sprintf("row %d", i))
	}
	f.gh.logAt = map[string]func(int) (io.Reader, error){stepKey(jobA, 1): logOf(ghLog(big...))}
	f.want(f.run(), "succeeded")
	if spent := f.clock.Now().Sub(t0); spent < 3*time.Second {
		t.Errorf("10000 lines were written in %v: no pacing", spent)
	}
}

func TestAStepsLogIsNotCopiedTwiceAfterARestart(t *testing.T) {
	f := newFixture(t, running())
	f.gh.jobs = []github.WorkflowJob{job(jobA, "restore", "in_progress", "",
		doneStep(1, "Build", "success", 0, 5), runningStep(2, "Test", 6))}
	f.gh.logAt = map[string]func(int) (io.Reader, error){stepKey(jobA, 1): logOf(ghLog("built it"))}
	bad := errors.New("github: GET: unexpected status 502")
	f.gh.pollErrs = []error{nil, bad, bad, bad, bad, bad, bad, bad, bad, bad, bad, bad}
	f.want(f.run(), "unknown")
	if len(f.lines("built it")) != 1 {
		t.Fatalf("first attempt:\n%s", f.log())
	}
	g := f.again()
	g.gh.pollErrs = nil
	g.gh.polls = []github.WorkflowRun{completed("success")}
	g.gh.jobs = []github.WorkflowJob{job(jobA, "restore", "completed", "success",
		doneStep(1, "Build", "success", 0, 5), doneStep(2, "Test", "success", 6, 9))}
	g.gh.logAt[stepKey(jobA, 2)] = logOf(ghLog("tested it"))
	g.want(g.run(), "succeeded")
	if g.gh.logReads[stepKey(jobA, 1)] != 1 {
		t.Errorf("the finished step's log was requested %d times in all", g.gh.logReads[stepKey(jobA, 1)])
	}
	if len(g.lines("built it")) != 0 || len(g.lines("Job restore started")) != 0 || len(g.lines("restore / Build: success")) != 0 {
		t.Errorf("the second attempt repeated lines:\n%s", g.log())
	}
	if len(g.lines("tested it")) != 1 || len(g.lines("restore / Test: success")) != 1 {
		t.Errorf("the second attempt lost lines:\n%s", g.log())
	}
}

func TestACheckpointFromBeforeLogsWereCopiedStillDecodesAndTheLogsAreCopied(t *testing.T) {
	f := newFixture(t, completed("success"))
	f.env.Resumed = []byte(`{"run_id":4001,"url":"` + runLink + `","follow_started":"2026-12-04T10:00:00Z"}`)
	f.gh.jobs = []github.WorkflowJob{job(jobA, "restore", "completed", "success", doneStep(1, "Build", "success", 0, 5))}
	f.gh.logAt = map[string]func(int) (io.Reader, error){stepKey(jobA, 1): logOf(ghLog("built it"))}
	f.want(f.run(), "succeeded")
	if len(f.lines("built it")) != 1 {
		t.Errorf("log:\n%s", f.log())
	}
}

func TestACopyThatWasCutByARestartContinuesAfterTheLinesAlreadyWritten(t *testing.T) {
	f := newFixture(t, completed("success"))
	f.env.Resumed = []byte(fmt.Sprintf(`{"run_id":4001,"url":%q,"follow_started":"2026-12-28T12:00:00Z",`+
		`"log_progress":{"%d":"s","%d.1":"e"},"log_partial":{"%d.1":600}}`, runLink, jobA, jobA, jobA))
	f.clock.t = at(30)
	f.gh.jobs = []github.WorkflowJob{job(jobA, "restore", "completed", "success", doneStep(1, "Build", "success", 0, 5))}
	var rows []string
	for i := 0; i < 1000; i++ {
		rows = append(rows, fmt.Sprintf("row %d", i))
	}
	f.gh.logAt = map[string]func(int) (io.Reader, error){stepKey(jobA, 1): logOf(ghLog(rows...))}
	f.want(f.run(), "succeeded")
	if len(f.lines(" row ")) != 400 || len(f.lines("row 599")) != 0 || len(f.lines("row 600")) != 1 || len(f.lines("row 999")) != 1 {
		t.Errorf("copied %d lines after the restart, want rows 600 to 999 only", len(f.lines(" row ")))
	}
	if len(f.lines("Build: success")) != 0 {
		t.Errorf("the end of the step was announced again:\n%s", head(f.log()))
	}
}

func TestTheCheckpointRecordsWhatWasAnnouncedAndCopied(t *testing.T) {
	f := newFixture(t, completed("success"))
	f.gh.jobs = []github.WorkflowJob{job(jobA, "restore", "completed", "success", doneStep(1, "Build", "success", 0, 5))}
	f.gh.logAt = map[string]func(int) (io.Reader, error){stepKey(jobA, 1): logOf(ghLog("x"))}
	f.want(f.run(), "succeeded")
	var cp map[string]any
	if err := json.Unmarshal(f.env.Resumed, &cp); err != nil {
		t.Fatal(err)
	}
	progress, _ := cp["log_progress"].(map[string]any)
	if progress[fmt.Sprint(jobA)] != "e" || progress[fmt.Sprintf("%d.1", jobA)] != "c" {
		t.Errorf("checkpoint = %s", f.env.Resumed)
	}
	if cp["log_partial"] != nil {
		t.Errorf("a finished copy leaves a partial mark: %s", f.env.Resumed)
	}
}

func TestACancelWhileALogIsCopiedAsksGitHubToCancelAtOnce(t *testing.T) {
	f := newFixture(t, running())
	f.gh.jobs = []github.WorkflowJob{job(jobA, "restore", "in_progress", "", doneStep(1, "Build", "success", 0, 5))}
	var rows []string
	for i := 0; i < 5000; i++ {
		rows = append(rows, fmt.Sprintf("row %d", i))
	}
	f.gh.logAt = map[string]func(int) (io.Reader, error){stepKey(jobA, 1): func(int) (io.Reader, error) {
		f.env.SetCancel(true) // a person cancels while the log is being read
		return strings.NewReader(ghLog(rows...)), nil
	}}
	var writtenAtCancel int
	f.gh.onCancel = func() { writtenAtCancel = len(f.env.Lines()) }
	f.want(f.run(), "cancelled")
	if len(f.gh.cancels) != 1 {
		t.Fatalf("cancels = %v", f.gh.cancels)
	}
	if writtenAtCancel > 1500 {
		t.Errorf("%d lines were written before GitHub was asked to cancel", writtenAtCancel)
	}
}

func TestWhenTheLegEndsByCancelOrTimeoutFinishedStepsAreStillCopied(t *testing.T) {
	for name, setup := range map[string]func(f *fixture){
		"cancel": func(f *fixture) {
			f.gh.onPoll = func(n int) {
				if n >= 2 {
					f.env.SetCancel(true)
				}
			}
		},
		"timeout": func(f *fixture) { f.timeout = time.Minute },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, running())
			setup(f)
			f.gh.jobs = []github.WorkflowJob{job(jobA, "restore", "in_progress", "",
				doneStep(1, "Build", "success", 0, 5), runningStep(2, "Test", 6))}
			cancelled := false
			f.gh.onCancel = func() { cancelled = true }
			f.gh.logAt = map[string]func(int) (io.Reader, error){stepKey(jobA, 1): func(int) (io.Reader, error) {
				if !cancelled {
					return nil, fmt.Errorf("github: GET: %w", github.ErrNotFound)
				}
				return strings.NewReader(ghLog("built it")), nil
			}}
			out := f.run()
			if out.State != "cancelled" && out.State != "failed" {
				t.Fatalf("state %q\n%s", out.State, f.log())
			}
			if len(f.lines("built it")) != 1 {
				t.Errorf("the finished step's log was not copied:\n%s", f.log())
			}
			if len(f.lines("Test: success")) != 0 {
				t.Errorf("a step that did not finish was announced as finished")
			}
		})
	}
}

func TestMoreThanAHundredJobsAndJobsWithTheSameNameAreEachCopiedOnce(t *testing.T) {
	f := newFixture(t, running(), completed("success"))
	var jobs []github.WorkflowJob
	f.gh.logAt = map[string]func(int) (io.Reader, error){}
	for i := int64(0); i < 120; i++ {
		id := 7000 + i
		jobs = append(jobs, job(id, "test", "completed", "success", doneStep(1, "Run", "success", 0, 3)))
		f.gh.logAt[stepKey(id, 1)] = logOf(ghLog(fmt.Sprintf("from job %d", id)))
	}
	f.gh.jobs = jobs
	f.want(f.run(), "succeeded")
	for id := int64(7000); id < 7120; id++ {
		if n := f.gh.logReads[stepKey(id, 1)]; n != 1 {
			t.Fatalf("job %d: log requested %d times", id, n)
		}
		if got := f.lines(fmt.Sprintf("from job %d", id)); len(got) != 1 {
			t.Fatalf("job %d: %d lines", id, len(got))
		}
	}
	// Two jobs of one name must be told apart in the log.
	if a, b := f.lines("from job 7000"), f.lines("from job 7001"); a[0].Text[:strings.Index(a[0].Text, "]")] == b[0].Text[:strings.Index(b[0].Text, "]")] {
		t.Errorf("same label for two jobs: %q and %q", a[0].Text, b[0].Text)
	}
	if f.gh.jobReads != len(f.gh.pollIDs) {
		t.Errorf("%d reads of the jobs for %d polls", f.gh.jobReads, len(f.gh.pollIDs))
	}
}

func head(text string) string { return text[:min(len(text), 400)] }

func TestAJobThatEndsIsAnnouncedOnceWithItsConclusion(t *testing.T) {
	f := newFixture(t, running(), running(), completed("failure"))
	f.gh.jobs = []github.WorkflowJob{
		job(jobA, "build", "completed", "failure", doneStep(1, "Compile", "failure", 0, 5)),
		job(jobB, "deploy", "completed", "skipped"),
	}
	f.gh.logAt = map[string]func(int) (io.Reader, error){stepKey(jobA, 1): logOf(ghLog("broken"))}
	f.run()
	if got := f.lines("Job build: failure"); len(got) != 1 || got[0].Level != "error" {
		t.Errorf("end of the failed job = %+v, want one error line", got)
	}
	if got := f.lines("Job deploy"); len(got) != 1 || got[0].Text != "Job deploy: skipped" {
		t.Errorf("skipped job = %+v, want only that it was skipped", got)
	}
}

// Every step shares the one minute the end of the leg waits for logs, also when each request is slow.
func TestSlowLogRequestsAtTheEndShareOneMinute(t *testing.T) {
	f := newFixture(t, completed("success"))
	var steps []github.WorkflowJobStep
	f.gh.logAt = map[string]func(int) (io.Reader, error){}
	for n := 1; n <= 10; n++ {
		steps = append(steps, doneStep(n, fmt.Sprintf("Step %d", n), "success", n, n+1))
		f.gh.logAt[stepKey(jobA, n)] = func(int) (io.Reader, error) {
			_ = f.clock.Sleep(t.Context(), 40*time.Second)
			return nil, errors.New("timed out")
		}
	}
	f.gh.jobs = []github.WorkflowJob{job(jobA, "build", "completed", "success", steps...)}
	began := f.clock.Now()
	f.want(f.run(), "succeeded")
	if took := f.clock.Now().Sub(began); took > 2*time.Minute {
		t.Errorf("the end of the leg took %s, want about a minute", took)
	}
	if got := f.lines("could not be read"); len(got) != 10 {
		t.Errorf("warnings = %d, want one for each of the 10 steps", len(got))
	}
}

type cutReader struct {
	r   io.Reader
	err error
}

func (c cutReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if errors.Is(err, io.EOF) {
		err = c.err
	}
	return n, err
}

// A copy that broke off goes on where it stopped, also when another step was copied in between.
func TestACopyThatBrokeOffRepeatsNoLineAfterAnotherStepWasCopied(t *testing.T) {
	f := newFixture(t, running(), running(), running(), completed("success"))
	f.gh.jobs = []github.WorkflowJob{
		job(jobA, "build", "in_progress", "", doneStep(1, "Compile", "success", 0, 5)),
		job(jobB, "test", "in_progress", "", doneStep(1, "Unit", "success", 0, 5)),
	}
	f.gh.logAt = map[string]func(int) (io.Reader, error){
		stepKey(jobA, 1): func(n int) (io.Reader, error) {
			if n == 1 {
				return cutReader{strings.NewReader(ghLog("alpha", "beta")), errors.New("connection reset")}, nil
			}
			return strings.NewReader(ghLog("alpha", "beta", "gamma")), nil
		},
		stepKey(jobB, 1): logOf(ghLog("unit ok")),
	}
	f.want(f.run(), "succeeded")
	for _, word := range []string{"alpha", "beta", "gamma", "unit ok"} {
		if got := f.lines(word); len(got) != 1 {
			t.Errorf("%q was logged %d times, want once", word, len(got))
		}
	}
}
