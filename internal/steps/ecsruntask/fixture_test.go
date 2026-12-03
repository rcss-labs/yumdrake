package ecsruntask

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	runID = 1042
	legID = 5001
)

// fixture runs the executor against the in-memory service.
type fixture struct {
	t     *testing.T
	aws   *fakeAWS
	env   *runnertest.Env
	clock *fakeClock
	// plan is the step's plan; run fills the name and use.
	plan manifest.StepPlan
	// version is the service's version in the manifest ("" for a version-less group).
	version string
	timeout time.Duration
	// logRegion is the region the leg built a Logs client for, if any.
	logRegion string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	clock := &fakeClock{t: t0}
	f := &fixture{t: t, clock: clock, aws: newFakeAWS(clock), env: &runnertest.Env{Attempt: 1}}
	f.plan = manifest.StepPlan{Name: "migrate", Use: "ecs-run-task", Command: []string{"./manage", "migrate"}, Container: "app", TaskDefinition: taskDef}
	return f
}

// withNewRevision makes the plan ask for a revision with the version's image.
func (f *fixture) withNewRevision() {
	f.version = "1.4.2"
	f.plan.NewRevision = true
	f.plan.Image = repoURI + "@" + digest
}

func (f *fixture) run() queue.Outcome {
	f.t.Helper()
	svc := manifest.Service{Name: "web", Group: "g", ECSService: serviceARN, ECRRepository: repoURI, PreviousTaskDefinition: taskDef,
		Version: f.version, Steps: []manifest.StepPlan{f.plan}}
	if f.version != "" {
		svc.ImageDigest = digest
	}
	raw, err := json.Marshal(manifest.Manifest{ID: "manifest-1", RunID: runID, AWSAccount: account, Services: []manifest.Service{svc}})
	if err != nil {
		f.t.Fatal(err)
	}
	snapshot, err := json.Marshal(spec.Job{ID: "job", Steps: []spec.Step{{Name: "migrate", Use: "ecs-run-task"}}})
	if err != nil {
		f.t.Fatal(err)
	}
	task := queue.Claimed{
		Leg:  store.Leg{ID: legID, RunID: runID, Kind: "step", Service: "web", Attempt: f.env.Attempt},
		Run:  store.Run{ID: runID, AWSAccount: account, Manifest: raw, JobSnapshot: snapshot},
		Step: &store.RunStep{Name: "migrate", Use: "ecs-run-task", Timeout: f.timeout},
	}
	d := Deps{
		AWS: func(_ context.Context, acct, r, session string) (aws.Config, error) {
			if acct != account || r != region || !strings.HasPrefix(session, "yumdrake-runner-run-") {
				f.t.Errorf("credentials asked for %s in %s as %s", acct, r, session)
			}
			return aws.Config{}, nil
		},
		Clients:    func(aws.Config) Clients { return Clients{ECS: f.aws, Logs: f.aws} },
		LogsClient: func(_ aws.Config, region string) LogsAPI { f.logRegion = region; return f.aws },
		PollEvery:  5 * time.Second, DefaultTimeout: 10 * time.Minute, Clock: f.clock,
	}
	return New(d).Execute(context.Background(), f.env, task)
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

func (f *fixture) noRawAWSText(out queue.Outcome) {
	f.t.Helper()
	if all := out.FailureShort + out.FailureDetail + f.log(); strings.Contains(all, "secret detail") || strings.Contains(all, "secret registry detail") {
		f.t.Errorf("an AWS error message leaked into the outcome or log:\n%s %s\n%s", out.FailureShort, out.FailureDetail, f.log())
	}
}

func (f *fixture) presetOp(name, key, state string, result string) {
	op := store.Op{ID: int64(len(f.env.PresetOps) + 1), Seq: len(f.env.PresetOps) + 1, Name: name, Key: key, State: state, At: t0.Add(-time.Minute)}
	if result != "" {
		op.Result = json.RawMessage(result)
	}
	f.env.PresetOps = append(f.env.PresetOps, op)
}

// startedTask puts a running task of this leg in the fake, as an earlier
// attempt's RunTask left it, and returns its ARN.
func (f *fixture) startedTask(runsFor int) string {
	f.aws.mu.Lock()
	defer f.aws.mu.Unlock()
	f.aws.taskSeq++
	arn := fmt.Sprintf("arn:aws:ecs:eu-west-1:111111111111:task/prod/earlier%d", f.aws.taskSeq)
	f.aws.tasks[arn] = &fakeTask{
		task: ecstypes.Task{TaskArn: aws.String(arn), StartedBy: aws.String(startedBy(runID, legID)), TaskDefinitionArn: aws.String(taskDef),
			LastStatus: aws.String("RUNNING"), DesiredStatus: aws.String("RUNNING"), Containers: []ecstypes.Container{{Name: aws.String("app")}}},
		tags: stampTags(runID, legID, "migrate"), pollsLeft: runsFor, exit: f.aws.exit,
	}
	return arn
}

// stoppedByEarlierAttempt puts a task of this leg in the fake that an earlier
// attempt asked to stop with reason: the chosen container's exit code is exit
// (nil: the stop's 137), and the task reads as stopping for stoppingPolls reads
// before it is STOPPED. It returns the task's ARN.
func (f *fixture) stoppedByEarlierAttempt(reason string, exit *int32, stoppingPolls int) string {
	arn := f.startedTask(0)
	f.aws.mu.Lock()
	defer f.aws.mu.Unlock()
	t := f.aws.tasks[arn]
	t.stoppedByUs, t.stopping, t.stopText, t.stoppingPolls, t.sideExit = true, true, reason, stoppingPolls, exit
	t.task.Containers[0].ExitCode = exit
	return arn
}

// resumeAt makes the leg a takeover of an attempt that checkpointed the task
// as started at startedAt.
func (f *fixture) resumeAt(arn string, startedAt time.Time) {
	f.env.Attempt = 2
	raw, err := json.Marshal(progress{TaskDefinition: taskDef, TaskARN: arn, StartedAt: startedAt})
	if err != nil {
		f.t.Fatal(err)
	}
	f.env.Resumed = raw
}
