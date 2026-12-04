package githubworkflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/github"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	repo     = "example-org/e2e"
	workflow = "smoke.yml"
	runID    = 77
	legID    = 902
	ghRunID  = 5150
	runLink  = "https://github.example/example-org/e2e/actions/runs/5150"
)

var t0 = time.Date(2026, 12, 4, 10, 0, 0, 500_000_000, time.UTC)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
	return nil
}

type startCall struct {
	Repo, Workflow, Ref string
	Inputs              map[string]string
}

// fakeGitHub is a scripted GitHub: start answers, the runs a search sees (by
// the number of searches made so far), and the state of the run by poll.
type fakeGitHub struct {
	mu sync.Mutex

	actor    string
	actorErr error

	startRun github.StartedRun
	startErr error
	starts   []startCall

	// searches[i] is what the (i+1)th FindWorkflowRuns sees; the last repeats.
	searches   [][]github.WorkflowRun
	searchErr  error
	searched   []time.Time // the since of each search
	searchedBy []string

	// polls[i] is what the (i+1)th GetWorkflowRun answers; the last repeats.
	polls    []github.WorkflowRun
	pollErrs []error // an error for the poll of that index, nil for none
	pollIDs  []int64

	// onPoll, when set, runs at the start of each poll with its number.
	onPoll func(n int)

	jobs    []github.WorkflowJob
	jobsErr error

	cancels   []int64
	cancelErr error
}

func (g *fakeGitHub) ActorLogin(context.Context) (string, error) { return g.actor, g.actorErr }

func (g *fakeGitHub) StartWorkflow(_ context.Context, r, file, ref string, inputs map[string]string) (github.StartedRun, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.starts = append(g.starts, startCall{r, file, ref, inputs})
	return g.startRun, g.startErr
}

func (g *fakeGitHub) FindWorkflowRuns(_ context.Context, r, file, ref, actor string, since time.Time) ([]github.WorkflowRun, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.searched = append(g.searched, since)
	g.searchedBy = append(g.searchedBy, actor)
	if g.searchErr != nil {
		return nil, g.searchErr
	}
	if len(g.searches) == 0 {
		return nil, nil
	}
	return g.searches[min(len(g.searched), len(g.searches))-1], nil
}

func (g *fakeGitHub) GetWorkflowRun(_ context.Context, r string, id int64) (github.WorkflowRun, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pollIDs = append(g.pollIDs, id)
	n := len(g.pollIDs)
	if g.onPoll != nil {
		g.onPoll(n)
	}
	if n <= len(g.pollErrs) && g.pollErrs[n-1] != nil {
		return github.WorkflowRun{}, g.pollErrs[n-1]
	}
	run := g.polls[min(n, len(g.polls))-1]
	run.ID = id
	if run.HTMLURL == "" {
		run.HTMLURL = runLink
	}
	return run, nil
}

func (g *fakeGitHub) WorkflowRunJobs(context.Context, string, int64) ([]github.WorkflowJob, error) {
	return g.jobs, g.jobsErr
}

func (g *fakeGitHub) CancelWorkflowRun(_ context.Context, _ string, id int64) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.cancels = append(g.cancels, id)
	return g.cancelErr
}

func running() github.WorkflowRun { return github.WorkflowRun{Status: "in_progress"} }
func completed(conclusion string) github.WorkflowRun {
	return github.WorkflowRun{Status: "completed", Conclusion: conclusion}
}

type fixture struct {
	t       *testing.T
	gh      *fakeGitHub
	env     *runnertest.Env
	clock   *fakeClock
	plan    manifest.StepPlan
	timeout time.Duration
	factory func(ctx context.Context, owner string) (Client, error)
}

func newFixture(t *testing.T, polls ...github.WorkflowRun) *fixture {
	t.Helper()
	f := &fixture{t: t, env: &runnertest.Env{Attempt: 1}, clock: &fakeClock{t: t0},
		gh: &fakeGitHub{actor: "yumdrake-bot", startRun: github.StartedRun{RunID: ghRunID, HTMLURL: runLink}, polls: polls},
		plan: manifest.StepPlan{Name: "e2e", Use: "github-workflow", Repo: repo, Workflow: workflow, Ref: "main",
			Inputs: map[string]string{"env": "prod-1", "version": "1.2.3"}}}
	if len(polls) == 0 {
		f.gh.polls = []github.WorkflowRun{completed("success")}
	}
	return f
}

func (f *fixture) run() queue.Outcome {
	f.t.Helper()
	raw, err := json.Marshal(manifest.Manifest{ID: "m1", RunID: runID,
		Services: []manifest.Service{{Name: "site", Steps: []manifest.StepPlan{f.plan}}}})
	if err != nil {
		f.t.Fatal(err)
	}
	task := queue.Claimed{
		Leg:  store.Leg{ID: legID, RunID: runID, Kind: "step", Service: "site", Attempt: f.env.Attempt},
		Run:  store.Run{ID: runID, Manifest: raw},
		Step: &store.RunStep{Name: "e2e", Use: "github-workflow", Timeout: f.timeout},
	}
	factory := f.factory
	if factory == nil {
		factory = func(_ context.Context, owner string) (Client, error) {
			if owner != "example-org" {
				f.t.Errorf("connection asked for owner %q", owner)
			}
			return f.gh, nil
		}
	}
	return New(Deps{GitHub: factory, PollEvery: 10 * time.Second, Clock: f.clock}).Execute(context.Background(), f.env, task)
}

func (f *fixture) want(out queue.Outcome, state string) {
	f.t.Helper()
	if out.State != state {
		f.t.Fatalf("outcome = %q %q (%s), want %q\nlog:\n%s", out.State, out.FailureShort, out.FailureDetail, state, f.log())
	}
}

func (f *fixture) log() string {
	var b strings.Builder
	for _, l := range f.env.Lines() {
		b.WriteString(l.Level + ": " + l.Text + "\n")
	}
	return b.String()
}

func (f *fixture) starts() int { return len(f.gh.starts) }

// again is a new attempt of the same leg that sees what the first one recorded.
func (f *fixture) again() *fixture {
	next := &fixture{t: f.t, gh: f.gh, clock: f.clock, plan: f.plan, timeout: f.timeout, factory: f.factory,
		env: &runnertest.Env{Attempt: f.env.Attempt + 1, PresetOps: f.env.OpsSnapshot(), Resumed: f.env.Resumed}}
	return next
}

func TestARunThatSucceedsPassesAndTheLogShowsItsLink(t *testing.T) {
	f := newFixture(t, github.WorkflowRun{Status: "queued"}, running(), completed("success"))
	out := f.run()
	f.want(out, "succeeded")
	if f.starts() != 1 {
		t.Fatalf("starts = %d", f.starts())
	}
	want := startCall{repo, workflow, "main", map[string]string{"env": "prod-1", "version": "1.2.3"}}
	if got := f.gh.starts[0]; got.Repo != want.Repo || got.Workflow != want.Workflow || got.Ref != want.Ref || fmt.Sprint(got.Inputs) != fmt.Sprint(want.Inputs) {
		t.Errorf("start = %+v, want %+v", got, want)
	}
	if !strings.Contains(f.log(), runLink) {
		t.Errorf("the log does not show the link:\n%s", f.log())
	}
	var res Result
	if err := json.Unmarshal(out.Result, &res); err != nil || res.RunID != ghRunID || res.Conclusion != "success" || res.URL != runLink {
		t.Errorf("result = %+v (%v)", res, err)
	}
	if got := f.env.DoKeys(); len(got) != 1 || got[0] != fmt.Sprintf("start:%d", legID) {
		t.Errorf("Do keys = %v", got)
	}
	if len(f.gh.pollIDs) != 3 || f.gh.pollIDs[0] != ghRunID {
		t.Errorf("polls = %v", f.gh.pollIDs)
	}
	if len(f.gh.searched) != 1 {
		t.Errorf("only the snapshot before the start is searched when GitHub names the run: %d searches", len(f.gh.searched))
	}
}

// Review focus 2: only success passes.
func TestOnlySuccessPassesAndEveryOtherConclusionFails(t *testing.T) {
	for _, conclusion := range []string{"failure", "cancelled", "skipped", "timed_out", "neutral", "action_required", "startup_failure", "stale", ""} {
		t.Run("conclusion "+conclusion, func(t *testing.T) {
			f := newFixture(t, completed(conclusion))
			f.gh.jobs = []github.WorkflowJob{{Name: "build", Conclusion: "success"}, {Name: "browser tests", Conclusion: "failure"}, {Name: "api tests", Conclusion: "timed_out"}, {Name: "docs", Conclusion: "skipped"}}
			out := f.run()
			f.want(out, "failed")
			if conclusion != "" && !strings.Contains(out.FailureShort, `"`+conclusion+`"`) {
				t.Errorf("FailureShort = %q", out.FailureShort)
			}
			if !strings.Contains(out.FailureDetail, "browser tests") || !strings.Contains(out.FailureDetail, "api tests") || strings.Contains(out.FailureDetail, "docs") || strings.Contains(out.FailureDetail, "build") {
				t.Errorf("the failed jobs are not named exactly: %q", out.FailureDetail)
			}
			if !strings.Contains(out.FailureDetail+f.log(), runLink) {
				t.Errorf("no link:\n%s\n%s", out.FailureDetail, f.log())
			}
		})
	}
}

func TestAFailedRunWhoseJobsCannotBeReadStillFails(t *testing.T) {
	f := newFixture(t, completed("failure"))
	f.gh.jobsErr = errors.New("github: GET jobs: unexpected status 502")
	f.want(f.run(), "failed")
}

func TestWhenGitHubDoesNotNameTheRunItIsFoundAndRecordedBeforeWaiting(t *testing.T) {
	f := newFixture(t, running(), completed("success"))
	f.gh.startRun = github.StartedRun{} // 204: no run id
	f.gh.searches = [][]github.WorkflowRun{
		{{ID: 4000, CreatedAt: t0.Add(-time.Hour)}}, // the snapshot: an older run
		nil, // not there yet
		{{ID: 4000, CreatedAt: t0.Add(-time.Hour)}, {ID: 4001, CreatedAt: t0.Add(2 * time.Second), HTMLURL: runLink}},
	}
	out := f.run()
	f.want(out, "succeeded")
	if f.starts() != 1 {
		t.Errorf("starts = %d", f.starts())
	}
	if f.gh.pollIDs[0] != 4001 {
		t.Errorf("followed run %d, want the new one 4001 and not the older 4000", f.gh.pollIDs[0])
	}
	// The run was recorded before the first poll.
	var cp checkpoint
	if found, err := f.env.Resume(&cp); err != nil || !found || cp.RunID != 4001 {
		t.Errorf("checkpoint = %+v, found %v, err %v", cp, found, err)
	}
	for _, since := range f.gh.searched[1:] {
		if !since.Equal(t0.Truncate(time.Second)) {
			t.Errorf("searched for runs created since %v, want the request time %v", since, t0.Truncate(time.Second))
		}
	}
	if f.gh.searchedBy[1] != "yumdrake-bot" {
		t.Errorf("searched by %q", f.gh.searchedBy[1])
	}
}

// Review focus 1: a run of someone else's, or an older one, is never taken.
func TestARunThatIsNotOursIsNeverAdopted(t *testing.T) {
	cases := map[string][][]github.WorkflowRun{
		"only the run that was there before the start": {
			{{ID: 4000, CreatedAt: t0.Add(2 * time.Second)}},
			{{ID: 4000, CreatedAt: t0.Add(2 * time.Second)}},
		},
		"only a run created before the request": {
			nil,
			{{ID: 4002, CreatedAt: t0.Add(-5 * time.Second)}},
		},
		"two new runs, one of them maybe someone else's": {
			nil,
			{{ID: 4001, CreatedAt: t0.Add(2 * time.Second)}, {ID: 4003, CreatedAt: t0.Add(3 * time.Second)}},
		},
	}
	for name, searches := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.gh.startRun = github.StartedRun{}
			f.gh.searches = searches
			out := f.run()
			f.want(out, "unknown")
			if len(f.gh.pollIDs) != 0 {
				t.Errorf("followed run %v", f.gh.pollIDs)
			}
			if f.starts() != 1 {
				t.Errorf("starts = %d", f.starts())
			}
		})
	}
}

func TestNoRunWithinAMinuteEndsUnknownAfterOneStart(t *testing.T) {
	f := newFixture(t)
	f.gh.startRun = github.StartedRun{}
	out := f.run()
	f.want(out, "unknown")
	if f.starts() != 1 {
		t.Errorf("starts = %d", f.starts())
	}
	if waited := f.clock.Now().Sub(t0); waited < 60*time.Second || waited > 75*time.Second {
		t.Errorf("waited %v for the run to appear, want about 60s", waited)
	}
}

// Review focus 1: the start is sent at most once, even across restarts.
func TestAnUnansweredStartIsNeverSentAgainButItsRunIsLookedFor(t *testing.T) {
	f := newFixture(t, completed("success"))
	f.gh.startRun, f.gh.startErr = github.StartedRun{}, fmt.Errorf("github: POST: connection reset: %w", github.ErrDispatchUnanswered)
	f.gh.searches = [][]github.WorkflowRun{nil, nil, {{ID: 4001, CreatedAt: t0.Add(time.Second)}}}
	out := f.run()
	f.want(out, "succeeded")
	if f.starts() != 1 || f.gh.pollIDs[0] != 4001 {
		t.Errorf("starts = %d, polls = %v", f.starts(), f.gh.pollIDs)
	}
}

func TestAnUnansweredStartWithNoRunEndsUnknownAndLaterAttemptsDoNotSendItAgain(t *testing.T) {
	f := newFixture(t, completed("success"))
	f.gh.startErr = fmt.Errorf("github: POST: unexpected status 502: %w", github.ErrDispatchUnanswered)
	first := f.run()
	f.want(first, "unknown")
	for attempt := 2; attempt <= 3; attempt++ {
		f = f.again()
		out := f.run()
		f.want(out, "unknown")
		if f.starts() != 1 {
			t.Fatalf("attempt %d: the start was sent %d times", attempt, f.starts())
		}
	}
	// ... and a later attempt that finds the run follows it.
	f = f.again()
	f.gh.searches = [][]github.WorkflowRun{{{ID: 4001, CreatedAt: t0.Add(time.Second)}}}
	f.want(f.run(), "succeeded")
	if f.starts() != 1 || f.gh.pollIDs[0] != 4001 {
		t.Errorf("starts = %d, polls = %v", f.starts(), f.gh.pollIDs)
	}
}

func TestAContextThatEndedDuringTheStartCountsAsUnanswered(t *testing.T) {
	f := newFixture(t)
	f.gh.startErr = context.DeadlineExceeded
	f.want(f.run(), "unknown")
	f = f.again()
	f.want(f.run(), "unknown")
	if f.starts() != 1 {
		t.Errorf("starts = %d", f.starts())
	}
}

func TestARefusedStartFailsWithGitHubsReasonAndAPersonCanTryAgain(t *testing.T) {
	f := newFixture(t)
	f.gh.startErr = &github.DispatchRejectedError{Status: 422, Message: "Required input 'suite' not provided"}
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort+out.FailureDetail, "Required input 'suite' not provided") || !strings.Contains(out.FailureShort, "422") {
		t.Errorf("%q / %q", out.FailureShort, out.FailureDetail)
	}
	// Nothing was started, so a deliberate second try (a "check again") may send it.
	f = f.again()
	f.gh.startErr = nil
	f.want(f.run(), "succeeded")
	if f.starts() != 2 {
		t.Errorf("starts = %d, want the refused one and the new one", f.starts())
	}
	if keys := f.env.DoKeys(); len(keys) != 1 || keys[0] != fmt.Sprintf("start:%d:t2", legID) {
		t.Errorf("Do keys = %v", keys)
	}
}

func TestARateLimitedStartFailsAndNothingIsStarted(t *testing.T) {
	f := newFixture(t)
	f.gh.startErr = &github.RateLimitError{RetryAfter: time.Minute}
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "rate limit") {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
}

func TestARestartContinuesWithTheRunItRecorded(t *testing.T) {
	f := newFixture(t, running())
	bad := errors.New("github: GET: unexpected status 502")
	f.gh.pollErrs = []error{bad, bad, bad, bad, bad, bad, bad, bad, bad, bad, bad, bad}
	// The first attempt cannot read the run and ends unknown.
	f.want(f.run(), "unknown")
	f = f.again()
	f.gh.pollErrs = nil
	f.gh.polls = []github.WorkflowRun{completed("success")}
	f.want(f.run(), "succeeded")
	if f.starts() != 1 {
		t.Errorf("starts = %d", f.starts())
	}
	if last := f.gh.pollIDs[len(f.gh.pollIDs)-1]; last != ghRunID {
		t.Errorf("followed run %d", last)
	}
}

func TestACheckpointWithTheRunIsEnoughToContinueWithoutTheStartRecord(t *testing.T) {
	f := newFixture(t, completed("success"))
	f.env.Resumed = []byte(`{"run_id":4001,"url":"` + runLink + `"}`)
	f.want(f.run(), "succeeded")
	if f.starts() != 0 || len(f.env.DoKeys()) != 0 || f.gh.pollIDs[0] != 4001 {
		t.Errorf("starts %d, keys %v, polls %v", f.starts(), f.env.DoKeys(), f.gh.pollIDs)
	}
	if len(f.gh.searched) != 0 {
		t.Errorf("searched %d times", len(f.gh.searched))
	}
}

func TestADoneStartRecordWithoutARunIdFindsTheRunAgainWithoutStarting(t *testing.T) {
	f := newFixture(t, completed("success"))
	intent, _ := json.Marshal(startIntent{Actor: "yumdrake-bot", RequestedAt: t0.Truncate(time.Second), KnownRuns: []int64{4000}})
	f.env.PresetOps = []store.Op{{Name: OpStart, Key: fmt.Sprintf("start:%d", legID), State: "done", Intent: intent, Result: []byte(`{}`)}}
	f.gh.searches = [][]github.WorkflowRun{{{ID: 4000, CreatedAt: t0.Add(time.Second)}, {ID: 4004, CreatedAt: t0.Add(time.Second)}}}
	f.want(f.run(), "succeeded")
	if f.starts() != 0 || f.gh.pollIDs[0] != 4004 {
		t.Errorf("starts %d, polls %v", f.starts(), f.gh.pollIDs)
	}
}

func TestACancelAsksGitHubToCancelTheRunAndEndsCancelled(t *testing.T) {
	f := newFixture(t, running())
	f.gh.onPoll = func(n int) {
		if n >= 2 {
			f.env.SetCancel(true)
		}
	}
	out := f.run()
	f.want(out, "cancelled")
	if len(f.gh.cancels) != 1 || f.gh.cancels[0] != ghRunID {
		t.Errorf("cancels = %v", f.gh.cancels)
	}
	if f.starts() != 1 {
		t.Errorf("starts = %d", f.starts())
	}
}

func TestACancelBeforeTheStartSendsNothing(t *testing.T) {
	f := newFixture(t)
	f.env.SetCancel(true)
	f.want(f.run(), "cancelled")
	if f.starts() != 0 || len(f.gh.cancels) != 0 {
		t.Errorf("starts %d, cancels %v", f.starts(), f.gh.cancels)
	}
}

func TestACancelOfARunThatAlreadyFinishedStillEndsCancelled(t *testing.T) {
	f := newFixture(t, running())
	f.gh.cancelErr = fmt.Errorf("github: POST: %w", github.ErrRunNotCancellable)
	f.env.SetCancel(true)
	f.env.PresetOps = []store.Op{{Name: OpStart, Key: fmt.Sprintf("start:%d", legID), State: "done", Intent: []byte(`{}`), Result: []byte(fmt.Sprintf(`{"run_id":%d,"url":%q}`, ghRunID, runLink))}}
	f.want(f.run(), "cancelled")
	if len(f.gh.cancels) != 1 {
		t.Errorf("cancels = %v", f.gh.cancels)
	}
}

func TestARunThatOutlastsTheTimeoutIsCancelledAndFails(t *testing.T) {
	f := newFixture(t, running())
	f.timeout = 5 * time.Minute
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "5m0s") || len(f.gh.cancels) != 1 || f.gh.cancels[0] != ghRunID {
		t.Errorf("FailureShort %q, cancels %v", out.FailureShort, f.gh.cancels)
	}
	if elapsed := f.clock.Now().Sub(t0); elapsed < 5*time.Minute || elapsed > 6*time.Minute {
		t.Errorf("waited %v", elapsed)
	}
}

func TestTheDefaultTimeoutIs30Minutes(t *testing.T) {
	f := newFixture(t, running())
	f.want(f.run(), "failed")
	if elapsed := f.clock.Now().Sub(t0); elapsed < 30*time.Minute || elapsed > 31*time.Minute {
		t.Errorf("waited %v", elapsed)
	}
}

func TestAFewFailedPollsAreToleratedButAnUnreadableRunEndsUnknown(t *testing.T) {
	f := newFixture(t, completed("success"))
	f.gh.pollErrs = []error{errors.New("github: GET: unexpected status 502"), &github.RateLimitError{RetryAfter: 20 * time.Second}, nil}
	f.want(f.run(), "succeeded")

	g := newFixture(t, running())
	bad := errors.New("github: GET: unexpected status 502")
	g.gh.pollErrs = []error{bad, bad, bad, bad, bad, bad, bad, bad, bad, bad, bad, bad}
	out := g.run()
	g.want(out, "unknown")
	if g.starts() != 1 || len(g.gh.cancels) != 0 {
		t.Errorf("starts %d, cancels %v", g.starts(), g.gh.cancels)
	}
}

func TestAnInputIsDataAndCannotChangeWhereTheRequestGoes(t *testing.T) {
	f := newFixture(t)
	f.plan.Inputs = map[string]string{"env": "../../other-org/repo: evil.yml", "ref": "refs/heads/other", "repo": "other/repo", "workflow": "evil.yml"}
	f.want(f.run(), "succeeded")
	got := f.gh.starts[0]
	if got.Repo != repo || got.Workflow != workflow || got.Ref != "main" || got.Inputs["env"] != "../../other-org/repo: evil.yml" || len(got.Inputs) != 4 {
		t.Errorf("start = %+v", got)
	}
}

func TestAPlanThatCannotBeUsedFailsBeforeAnyCall(t *testing.T) {
	for name, mutate := range map[string]func(*manifest.StepPlan){
		"unreadable":  func(p *manifest.StepPlan) { p.Unreadable = true },
		"no repo":     func(p *manifest.StepPlan) { p.Repo = "" },
		"no workflow": func(p *manifest.StepPlan) { p.Workflow = "" },
		"no ref":      func(p *manifest.StepPlan) { p.Ref = "" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			mutate(&f.plan)
			f.want(f.run(), "failed")
			if f.starts() != 0 {
				t.Errorf("starts = %d", f.starts())
			}
		})
	}
}

func TestMissingConnectionOrActorFailsWithNothingStarted(t *testing.T) {
	f := newFixture(t)
	f.factory = func(context.Context, string) (Client, error) {
		return nil, errors.New("no GitHub connection is configured for owner \"example-org\"")
	}
	out := f.run()
	f.want(out, "failed")
	if f.starts() != 0 {
		t.Errorf("starts = %d", f.starts())
	}

	g := newFixture(t)
	g.gh.actorErr = errors.New("github: GET /user: unexpected status 401")
	out = g.run()
	g.want(out, "failed")
	if g.starts() != 0 {
		t.Errorf("starts = %d", g.starts())
	}

	h := newFixture(t)
	h.gh.searchErr = errors.New("github: GET runs: unexpected status 500")
	out = h.run()
	h.want(out, "failed")
	if h.starts() != 0 {
		t.Errorf("a start was sent although the runs before it could not be listed: %d", h.starts())
	}
}

func TestTheOperationsOfTheLegCannotBeReadEndsUnknown(t *testing.T) {
	f := newFixture(t)
	f.env.OpsErr = errors.New("db down")
	f.want(f.run(), "unknown")
	if f.starts() != 0 {
		t.Errorf("starts = %d", f.starts())
	}
}
