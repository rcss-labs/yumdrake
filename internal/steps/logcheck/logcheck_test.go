package logcheck

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/rcss-labs/yumdrake/internal/manifest"
)

func at(seconds int) time.Time { return t0.Add(time.Duration(seconds) * time.Second) }

// The watch is 5m; the last read starts after it and a minute's settle for late ingestion.
var lastReadAt = at(5*60 + 60)

func TestWatchSucceedsWhenTheCountStaysWithinMaxAndReadsAfterTheWatchEnds(t *testing.T) {
	f := newFixture(t)
	f.plan.MaxMatches = 2
	f.aws.add(groupWeb, "ERROR one", at(30), at(31))
	f.aws.add(groupWeb, "INFO fine", at(40), at(41))
	f.aws.add(groupWeb, "ERROR two", at(100), at(101))
	out := f.run()
	f.want(out, "succeeded")
	if got := f.count(out); got != 2 {
		t.Errorf("matches = %d, want 2", got)
	}
	if last := f.aws.lastRead(); last.at.Before(lastReadAt) {
		t.Errorf("the last read began at %v, before the watch had ended and settled (%v)", last.at, lastReadAt)
	}
	// Every read asks for the step's pattern, from the leg's start at the earliest, to the end of the watch.
	for _, read := range f.aws.reads {
		if read.pattern != "ERROR" || read.end != at(300).UnixMilli() || read.start < t0.UnixMilli() {
			t.Errorf("read = %+v", read)
		}
	}
	if !strings.Contains(f.log(), "2 log lines matched") {
		t.Errorf("the count is not in the log:\n%s", f.log())
	}
}

func TestWatchFailsAsSoonAsTheCountIsAboveMax(t *testing.T) {
	f := newFixture(t)
	f.plan.MaxMatches = 1
	for _, s := range []int{20, 21, 22} {
		f.aws.add(groupWeb, "ERROR x", at(s), at(s))
	}
	out := f.run()
	f.want(out, "failed")
	if want := `3 log lines matched "ERROR" in /ecs/api, more than the 1 allowed`; out.FailureShort != want {
		t.Errorf("short = %q, want %q", out.FailureShort, want)
	}
	if f.clock.Now().After(at(60)) {
		t.Errorf("the leg went on until %v although the count was above max at 20s", f.clock.Now())
	}
	if got := f.count(out); got != 3 {
		t.Errorf("matches = %d", got)
	}
}

func TestMaxDefaultsToNoMatchAllowed(t *testing.T) {
	f := newFixture(t)
	f.aws.add(groupWeb, "ERROR once", at(100), at(100))
	out := f.run()
	f.want(out, "failed")
	if want := `1 log lines matched "ERROR" in /ecs/api, more than the 0 allowed`; out.FailureShort != want {
		t.Errorf("short = %q, want %q", out.FailureShort, want)
	}
}

// Review focus 1: events are counted once however the windows overlap, the
// pages split them or CloudWatch shows them late.
func TestEventsAreCountedOnceAcrossOverlappingWindowsPagesAndLateIngestion(t *testing.T) {
	f := newFixture(t)
	f.plan.MaxMatches = 100
	f.aws.pageSize = 2
	f.aws.emptyFirstPage = true // a page with a token and no events, as CloudWatch gives while it searches
	f.aws.add(groupWeb, "ERROR a", at(10), at(10))
	f.aws.add(groupWeb, "ERROR b", at(11), at(11))
	f.aws.add(groupWeb, "ERROR c", at(12), at(12))
	f.aws.add(groupWeb, "ERROR late", at(60), at(100)) // stamped at 60s, shown from 100s
	f.aws.add(groupWeb, "ERROR later", at(200), at(290))
	f.aws.add(groupWeb, "ERROR same instant 1", at(250), at(250))
	f.aws.add(groupWeb, "ERROR same instant 2", at(250), at(250))
	out := f.run()
	f.want(out, "succeeded")
	if got := f.count(out); got != 7 {
		t.Errorf("matches = %d, want 7 (each event once)", got)
	}
	// The windows do overlap: a later read starts before the one before it began.
	var overlapped bool
	for i := 1; i < len(f.aws.reads); i++ {
		if f.aws.reads[i].start < f.aws.reads[i-1].at.UnixMilli() {
			overlapped = true
		}
	}
	if !overlapped {
		t.Errorf("reads never overlapped, so late events could be missed: %+v", f.aws.reads)
	}
}

func TestAnEventShownAfterTheWatchEndedButBeforeTheLastReadIsCounted(t *testing.T) {
	f := newFixture(t)
	f.aws.add(groupWeb, "ERROR at the very end", at(299), at(305)) // stamped inside the watch, shown 5s after it
	f.want(f.run(), "failed")

	g := newFixture(t)
	g.aws.add(groupWeb, "ERROR after the watch", at(301), at(301)) // stamped after the watch: not part of it
	g.want(g.run(), "succeeded")
}

// An event stamped inside the watch can become visible a good while after it
// ends: the settle is a minute, not seconds.
func TestAnEventShownFortySecondsAfterTheWatchEndedIsStillCounted(t *testing.T) {
	f := newFixture(t)
	f.aws.add(groupWeb, "ERROR late arrival", at(299), at(340))
	out := f.run()
	f.want(out, "failed")
	if f.count(out) != 1 {
		t.Errorf("matches = %d", f.count(out))
	}
}

// Review focus 3: the start time is the leg's start, kept when a runner dies.
func TestAReplacementRunnerKeepsTheStartAndTheCountAndDoesNotCountTwice(t *testing.T) {
	f := newFixture(t)
	f.plan.MaxMatches = 100
	f.aws.add(groupWeb, "ERROR before the takeover", at(20), at(20))
	f.aws.add(groupWeb, "ERROR after the takeover", at(200), at(200))
	ctx, die := context.WithCancel(context.Background())
	f.ctx = ctx
	f.clock.onSleep = func(c *fakeClock, n int) error {
		if n == 6 { // the runner dies about 75s in
			die()
		}
		return nil
	}
	f.want(f.run(), "unknown")
	diedAt := f.clock.Now()

	// A new runner takes the leg; its own clock reads later than the leg's start.
	f.env.Attempt = 2
	f.ctx, f.clock.onSleep = context.Background(), nil
	f.clock.mu.Lock()
	f.clock.t = diedAt.Add(30 * time.Second)
	f.clock.mu.Unlock()
	out := f.run()
	f.want(out, "succeeded")
	if got := f.count(out); got != 2 {
		t.Errorf("matches = %d, want 2 (the one before the takeover counted once)", got)
	}
	if f.aws.lastRead().at.Before(lastReadAt) || f.clock.Now().After(lastReadAt.Add(30*time.Second)) {
		t.Errorf("the watch ended at %v, want about %v: it counts from the leg's first start", f.clock.Now(), lastReadAt)
	}
	for _, read := range f.aws.reads {
		if read.start < t0.UnixMilli() || read.end != at(300).UnixMilli() {
			t.Errorf("read window %+v is not anchored at the leg's start", read)
		}
	}
}

func TestReadFailuresAreRetriedAndASuccessNeverRestsOnAMissedRead(t *testing.T) {
	t.Run("a throttled read is retried", func(t *testing.T) {
		f := newFixture(t)
		f.aws.failReads = func(_ int, now time.Time) error {
			if now.After(at(30)) && now.Before(at(90)) {
				return apiError{"ThrottlingException"}
			}
			return nil
		}
		f.plan.MaxMatches = 5
		f.aws.add(groupWeb, "ERROR once", at(60), at(60))
		out := f.run()
		f.want(out, "succeeded")
		if f.count(out) != 1 {
			t.Errorf("matches = %d", f.count(out))
		}
	})
	t.Run("a connection error is retried", func(t *testing.T) {
		f := newFixture(t)
		f.aws.failReads = func(_ int, now time.Time) error {
			if now.After(at(30)) && now.Before(at(90)) {
				return errors.New("connection reset by peer")
			}
			return nil
		}
		f.want(f.run(), "succeeded")
	})
	t.Run("reads that fail for more than 2 minutes in a row fail the leg", func(t *testing.T) {
		f := newFixture(t)
		f.aws.failReads = func(_ int, now time.Time) error {
			if now.After(at(30)) {
				return apiError{"ThrottlingException"}
			}
			return nil
		}
		out := f.run()
		f.want(out, "failed")
		if !strings.Contains(out.FailureShort+out.FailureDetail, "ThrottlingException") {
			t.Errorf("the reason is missing: %q %q", out.FailureShort, out.FailureDetail)
		}
		if strings.Contains(out.FailureShort+out.FailureDetail+f.log(), "secret detail") {
			t.Errorf("an AWS error message leaked:\n%s", f.log())
		}
		if f.clock.Now().Before(at(30+120)) || f.clock.Now().After(at(30+120+60)) {
			t.Errorf("gave up at %v, want about 2 minutes after the first failure", f.clock.Now())
		}
	})
	t.Run("a watch whose last read fails is not a success", func(t *testing.T) {
		f := newFixture(t)
		f.aws.failReads = func(_ int, now time.Time) error {
			if !now.Before(at(300)) {
				return apiError{"ServiceUnavailableException"}
			}
			return nil
		}
		f.want(f.run(), "failed")
	})
	t.Run("a run of failures shorter than 2 minutes is forgotten after a good read", func(t *testing.T) {
		f := newFixture(t)
		f.aws.failReads = func(_ int, now time.Time) error {
			for _, from := range []int{15, 150} {
				if !now.Before(at(from)) && now.Before(at(from+100)) {
					return apiError{"ThrottlingException"}
				}
			}
			return nil
		}
		f.want(f.run(), "succeeded")
	})
}

// A read error that waiting cannot cure fails the leg at the first read, naming
// the service's error code.
func TestPermanentReadErrorsFailTheLegAtOnce(t *testing.T) {
	for _, code := range []string{"InvalidParameterException", "AccessDeniedException", "ResourceNotFoundException"} {
		t.Run(code, func(t *testing.T) {
			f := newFixture(t)
			f.aws.failReads = func(int, time.Time) error { return apiError{code} }
			out := f.run()
			f.want(out, "failed")
			if !strings.Contains(out.FailureShort+out.FailureDetail, code) || strings.Contains(out.FailureShort+out.FailureDetail+f.log(), "secret detail") {
				t.Errorf("reason %q %q", out.FailureShort, out.FailureDetail)
			}
			if f.aws.calls != 1 || f.clock.sleeps != 0 {
				t.Errorf("calls %d, sleeps %d: the leg went on after a permanent error", f.aws.calls, f.clock.sleeps)
			}
		})
	}
}

// A server fault, or a 5xx status whose code the step does not know (a gateway
// error), is trouble on the other side that waiting may cure.
func TestServerTroubleOfAnUnknownCodeIsRetried(t *testing.T) {
	gateway := &awshttp.ResponseError{ResponseError: &smithyhttp.ResponseError{
		Response: &smithyhttp.Response{Response: &http.Response{StatusCode: 502}}, Err: apiError{"BadGateway"}}}
	for name, failure := range map[string]error{"a server fault of an unknown code": apiError{"SomethingBrokeException"}, "a 502 of an unknown code": gateway} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.aws.failReads = func(_ int, now time.Time) error {
				if now.After(at(30)) && now.Before(at(90)) {
					return failure
				}
				return nil
			}
			f.want(f.run(), "succeeded")
		})
	}
}

// The step's own limit on pages cannot be cured by waiting either.
func TestTooManyPagesIsPermanent(t *testing.T) {
	f := newFixture(t)
	f.aws.pageSize = 1
	f.plan.MaxMatches = maxPages * 2
	f.aws.add(groupWeb, "ERROR a", at(10), t0)
	f.aws.add(groupWeb, "ERROR b", at(11), t0)
	f.aws.forceMorePages = true
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort+out.FailureDetail+f.log(), "more pages") || f.clock.sleeps != 0 {
		t.Errorf("sleeps %d, outcome %q %q", f.clock.sleeps, out.FailureShort, out.FailureDetail)
	}
}

// Looking for the log groups: a denied read fails at once, throttling is retried.
func TestTheSearchForLogGroupsFailsAtOnceOnAPermanentError(t *testing.T) {
	f := newFixture(t)
	f.aws.ecsErr = apiError{"AccessDeniedException"}
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort+out.FailureDetail, "AccessDeniedException") || f.aws.ecsCalls != 1 || f.clock.sleeps != 0 {
		t.Errorf("ECS calls %d, sleeps %d, outcome %q %q", f.aws.ecsCalls, f.clock.sleeps, out.FailureShort, out.FailureDetail)
	}
}

// A runner that loses its lease in the middle of the last read must not report
// a result, whatever the read returned.
func TestALeaseLostInsideTheLastReadIsUnknown(t *testing.T) {
	f := newFixture(t)
	ctx, stop := context.WithCancel(context.Background())
	f.ctx = ctx
	f.aws.failReads = func(_ int, now time.Time) error {
		if !now.Before(lastReadAt) {
			stop()
			return ctx.Err()
		}
		return nil
	}
	f.want(f.run(), "unknown")
}

// The step stops on the page where the count passes max, and each page that
// counted something is saved before the next is asked for.
func TestTheStepStopsOnThePageWherePassesMaxAndSavesEveryPage(t *testing.T) {
	f := newFixture(t)
	f.aws.pageSize = 2
	f.plan.MaxMatches = 3
	for i := range 10 {
		f.aws.add(groupWeb, "ERROR n", at(10+i), t0)
	}
	var savedAtCall []int
	f.aws.onCall = func(n int) {
		var saved struct{ Count int }
		_ = json.Unmarshal(f.env.Resumed, &saved)
		savedAtCall = append(savedAtCall, saved.Count)
	}
	out := f.run()
	f.want(out, "failed")
	if f.aws.calls != 2 || f.count(out) != 4 {
		t.Errorf("calls %d, matches %d: want to stop on page 2 with 4 counted", f.aws.calls, f.count(out))
	}
	if len(savedAtCall) != 2 || savedAtCall[1] != 2 {
		t.Errorf("progress saved when each page was asked for: %v, want page 1's 2 counted to be saved before page 2", savedAtCall)
	}
}

// Looking for the log groups is no reason to ignore a cancel.
func TestCancelStopsTheSearchForLogGroups(t *testing.T) {
	f := newFixture(t)
	f.aws.ecsErr = apiError{"ThrottlingException"}
	f.clock.onSleep = func(_ *fakeClock, n int) error {
		if n == 2 {
			f.env.SetCancel(true)
		}
		return nil
	}
	f.want(f.run(), "cancelled")
	if f.clock.Now().After(at(60)) {
		t.Errorf("kept looking until %v after the cancel", f.clock.Now())
	}
}

// Review focus 2: no log group is a failure, never a success.
func TestNoLogGroupFailsTheLeg(t *testing.T) {
	t.Run("the task definition has no awslogs container", func(t *testing.T) {
		f := newFixture(t)
		f.aws.taskDefs[taskDefNow] = ecstypes.TaskDefinition{ContainerDefinitions: []ecstypes.ContainerDefinition{{Name: aws.String("app")}}}
		out := f.run()
		f.want(out, "failed")
		if !strings.Contains(out.FailureShort, "no log group") || f.aws.readCount() != 0 {
			t.Errorf("short = %q, reads = %d", out.FailureShort, f.aws.readCount())
		}
	})
	t.Run("the plan names none", func(t *testing.T) {
		f := newFixture(t)
		f.withBlock()
		out := f.run()
		f.want(out, "failed")
		if !strings.Contains(out.FailureShort, "no log group") {
			t.Errorf("short = %q", out.FailureShort)
		}
	})
	t.Run("the service cannot be read for 2 minutes", func(t *testing.T) {
		f := newFixture(t)
		f.aws.ecsErr = apiError{"ServiceUnavailableException"}
		out := f.run()
		f.want(out, "failed")
		if f.aws.readCount() != 0 || f.clock.Now().Before(at(120)) {
			t.Errorf("reads = %d, gave up at %v", f.aws.readCount(), f.clock.Now())
		}
	})
}

func TestTheLogGroupsAreTheCurrentTaskDefinitionsWhenTheLegStartsAndAllAreCounted(t *testing.T) {
	f := newFixture(t)
	f.plan.MaxMatches = 10
	f.plan.LogGroups = []manifest.LogGroup{{Group: "/what/the/plan/saw", Region: region}} // not used
	f.aws.serviceTaskDef = "arn:aws:ecs:eu-west-1:111111111111:task-definition/api:9"
	f.aws.taskDefs[f.aws.serviceTaskDef] = ecstypes.TaskDefinition{ContainerDefinitions: []ecstypes.ContainerDefinition{
		awslogsContainer("app", groupWeb, ""), awslogsContainer("proxy", "/ecs/proxy", "eu-central-1"), awslogsContainer("again", groupWeb, ""),
	}}
	f.aws.add(groupWeb, "ERROR a", at(10), at(10))
	f.aws.add("/ecs/proxy", "ERROR b", at(20), at(20))
	f.aws.add("/ecs/proxy", "ERROR c", at(21), at(21))
	f.aws.add("/what/the/plan/saw", "ERROR not read", at(30), at(30))
	out := f.run()
	f.want(out, "succeeded")
	if got := f.count(out); got != 3 {
		t.Errorf("matches = %d, want the total over both groups", got)
	}
	seen := map[string]bool{}
	for _, read := range f.aws.reads {
		seen[read.group] = true
	}
	if len(seen) != 2 || !seen[groupWeb] || !seen["/ecs/proxy"] {
		t.Errorf("groups read = %v", seen)
	}
	if got := strings.Join(f.regions, ","); !strings.Contains(got, "eu-central-1") || !strings.Contains(got, "eu-west-1") {
		t.Errorf("credentials were asked for %q", got)
	}
}

func TestAGroupFromALogsBlockIsReadWithoutTouchingECS(t *testing.T) {
	f := newFixture(t)
	f.withBlock(manifest.LogGroup{Group: "/custom/app", Region: "eu-central-1"})
	f.plan.MaxMatches = 1
	f.aws.add("/custom/app", "ERROR a", at(10), at(10))
	f.aws.add("/custom/app", "ERROR b", at(11), at(11))
	out := f.run()
	f.want(out, "failed")
	if f.aws.ecsCalls != 0 {
		t.Errorf("ECS was called %d times", f.aws.ecsCalls)
	}
	if want := `2 log lines matched "ERROR" in /custom/app, more than the 1 allowed`; out.FailureShort != want {
		t.Errorf("short = %q", out.FailureShort)
	}
}

func TestCancelStopsTheWatch(t *testing.T) {
	t.Run("before anything was read", func(t *testing.T) {
		f := newFixture(t)
		f.env.Cancel = true
		f.want(f.run(), "cancelled")
		if f.aws.readCount() != 0 || f.aws.ecsCalls != 0 {
			t.Errorf("reads %d, ECS calls %d", f.aws.readCount(), f.aws.ecsCalls)
		}
	})
	t.Run("in the middle", func(t *testing.T) {
		f := newFixture(t)
		f.clock.onSleep = func(_ *fakeClock, n int) error {
			if n == 3 {
				f.env.SetCancel(true)
			}
			return nil
		}
		f.want(f.run(), "cancelled")
		if f.clock.Now().After(at(60)) {
			t.Errorf("went on until %v after the cancel", f.clock.Now())
		}
	})
}

func TestALeaseLostMidWatchIsUnknownNotAResult(t *testing.T) {
	f := newFixture(t)
	ctx, stop := context.WithCancel(context.Background())
	f.ctx = ctx
	f.clock.onSleep = func(*fakeClock, int) error { stop(); return nil }
	f.want(f.run(), "unknown")
}

// Characters that reorder or hide text (bidi controls, zero-width marks: category Cf) are not shown.
func TestFormatCharactersAreNotShown(t *testing.T) {
	f := newFixture(t)
	f.plan.MaxMatches = 5
	f.aws.add(groupWeb, "ERROR a\u202eevil\u2066b\u200bc\ufeffd", at(10), at(10))
	f.want(f.run(), "succeeded")
	if !strings.Contains(f.log(), "Match 1: ERROR aevilbcd") {
		t.Errorf("the line was not plain:\n%q", f.log())
	}
}

// Review focus 4: at most 5 matching lines are shown, each cut to 300
// characters, and nothing else from the log is kept.
func TestOnlyTheFirstFiveMatchingLinesAreShownCutAndNothingElseIsStored(t *testing.T) {
	f := newFixture(t)
	f.plan.MaxMatches = 100
	for i := range 8 {
		f.aws.add(groupWeb, "ERROR \x1b[31m "+strings.Repeat("x", 400)+" tail\n", at(10+i), at(10+i))
	}
	f.aws.add(groupWeb, "INFO secret-looking-line password=hunter2", at(30), at(30))
	f.aws.add(groupWeb, "ERROR short line", at(50), at(50))
	out := f.run()
	f.want(out, "succeeded")
	var shown []string
	for _, line := range f.env.Lines() {
		if text, ok := strings.CutPrefix(line.Text, "Match "); ok {
			shown = append(shown, text)
		}
	}
	if len(shown) != 5 {
		t.Fatalf("shown %d lines, want 5:\n%s", len(shown), f.log())
	}
	for _, text := range shown {
		_, line, _ := strings.Cut(text, ": ")
		if utf8.RuneCountInString(line) > 301 || !strings.HasSuffix(line, "…") || strings.ContainsRune(line, 0x1b) || strings.Contains(line, "tail") {
			t.Errorf("line %q is not cut and plain", line)
		}
	}
	stored := string(f.env.Resumed) + string(out.Result)
	if strings.Contains(stored, "xxxx") || strings.Contains(stored, "hunter2") || strings.Contains(stored, "short line") {
		t.Errorf("log text reached the checkpoint or the result: %s", stored)
	}
	if strings.Contains(f.log(), "hunter2") {
		t.Errorf("a line that does not match was logged")
	}
}

func TestAPlanWithoutAUsableEntryFails(t *testing.T) {
	for name, mutate := range map[string]func(*manifest.StepPlan){
		"no pattern":   func(p *manifest.StepPlan) { p.Pattern = "" },
		"no watch":     func(p *manifest.StepPlan) { p.Watch = 0 },
		"unreadable":   func(p *manifest.StepPlan) { p.Unreadable = true },
		"another step": func(p *manifest.StepPlan) { p.Name = "other" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			mutate(&f.plan)
			f.want(f.run(), "failed")
			if f.aws.readCount() != 0 {
				t.Error("a log was read")
			}
		})
	}
}

func TestTheCheckpointHoldsOnlyWhatATakeoverNeeds(t *testing.T) {
	f := newFixture(t)
	f.plan.MaxMatches = 100
	f.aws.add(groupWeb, "ERROR x", at(10), at(10))
	f.want(f.run(), "succeeded")
	var saved map[string]json.RawMessage
	if err := json.Unmarshal(f.env.Resumed, &saved); err != nil {
		t.Fatal(err)
	}
	for key := range saved {
		switch key {
		case "started_at", "groups", "read_from", "count", "shown", "seen":
		default:
			t.Errorf("unexpected checkpoint key %q", key)
		}
	}
}
