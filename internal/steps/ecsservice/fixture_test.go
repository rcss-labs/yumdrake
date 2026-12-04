package ecsservice

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/rcss-labs/yumdrake/internal/hostrules"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	runID = 1042
	legID = 5001
)

// fixture runs one executor against the in-memory service.
type fixture struct {
	t     *testing.T
	aws   *fakeAWS
	env   *runnertest.Env
	clock *fakeClock
	// step is the step of the job snapshot; Use is set by run.
	step spec.Step
	// timeout is the step's timeout; 0 leaves it to the executor's default.
	timeout time.Duration
	// versionless: the manifest service has no version, as the new actions' plans.
	awsErr error
	// planURL, when set, is the URL of the step's plan instead of the step's url:
	// the address a health step took from the service's block.
	planURL string
	// noECS makes the manifest service one without ECS fields.
	noECS bool
	// urlNet is how the URL check reaches the network.
	urlNet urlNetwork
	// verifyDeny and verifyAllow are the operator's limits given through Deps.
	verifyDeny, verifyAllow hostrules.Rules
	// set is the filled-in sizes of an ecs-scale step's plan.
	set *manifest.GroupSizes
	// awsAsked counts the requests for credentials.
	awsAsked int
	// try is which try of a retried step the leg is on; 0 is the first.
	try int
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	clock := &fakeClock{t: t0}
	return &fixture{t: t, aws: newFakeAWS(clock), env: &runnertest.Env{Attempt: 1}, clock: clock, step: spec.Step{Name: "the-step"}}
}

func (f *fixture) run(use string) queue.Outcome {
	f.t.Helper()
	f.step.Use = use
	svc := manifest.Service{Name: "web", Group: "g", ECSService: serviceARN, PreviousTaskDefinition: taskDef}
	if f.noECS {
		svc.ECSService, svc.PreviousTaskDefinition = "", ""
	}
	planned := f.step.URL
	if f.planURL != "" {
		planned = f.planURL
	}
	svc.Steps = []manifest.StepPlan{{Name: f.step.Name, Use: use, URL: planned, Health: f.step.Health, ExpectStatus: f.step.EffectiveExpectStatus(), ExpectText: f.step.ExpectText, Set: f.set}}
	raw, err := json.Marshal(manifest.Manifest{ID: "manifest-1", RunID: runID, AWSAccount: account, Services: []manifest.Service{svc}})
	if err != nil {
		f.t.Fatal(err)
	}
	snapshot, err := json.Marshal(spec.Job{ID: "job", Steps: []spec.Step{f.step}})
	if err != nil {
		f.t.Fatal(err)
	}
	task := queue.Claimed{
		Leg:  store.Leg{ID: legID, RunID: runID, Kind: "step", Service: "web", Attempt: f.env.Attempt, Try: f.try},
		Run:  store.Run{ID: runID, AWSAccount: account, Manifest: raw, JobSnapshot: snapshot},
		Step: &store.RunStep{Name: f.step.Name, Use: use, Timeout: f.timeout},
	}
	d := Deps{
		AWS: func(_ context.Context, acct, r, session string) (aws.Config, error) {
			f.awsAsked++
			if acct != account || r != region || !strings.HasPrefix(session, "yumdrake-runner-run-") {
				f.t.Errorf("credentials asked for %s in %s as %s", acct, r, session)
			}
			return aws.Config{}, f.awsErr
		},
		Clients:   func(aws.Config) Clients { return Clients{ECS: f.aws, Scaling: f.aws, ELB: f.aws} },
		PollEvery: 5 * time.Second, DefaultTimeout: 10 * time.Minute, StableFor: 15 * time.Second, Clock: f.clock,
		urlNet: f.urlNet, VerifyURLDeny: f.verifyDeny, VerifyURLAllow: f.verifyAllow,
	}
	var executor runner.Executor
	switch use {
	case "ecs-restart":
		executor = NewRestart(d)
	case "verify":
		executor = NewVerify(d)
	case "ecs-shutdown":
		executor = NewShutdown(d)
	case "ecs-resume":
		executor = NewResume(d)
	case "ecs-scale":
		executor = NewScale(d)
	default:
		f.t.Fatalf("no executor for %q", use)
	}
	return executor.Execute(context.Background(), f.env, task)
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

// noRawAWSText fails when the outcome or the log carries the secret text the
// fake puts in every AWS error message.
func (f *fixture) noRawAWSText(out queue.Outcome) {
	f.t.Helper()
	if all := out.FailureShort + out.FailureDetail + f.log(); strings.Contains(all, "secret detail") {
		f.t.Errorf("an AWS error message leaked into the outcome or log:\n%s %s\n%s", out.FailureShort, out.FailureDetail, f.log())
	}
}

// presetOp adds an operation an earlier attempt recorded.
func (f *fixture) presetOp(name, key, state string, at time.Time) {
	f.env.PresetOps = append(f.env.PresetOps, store.Op{ID: int64(len(f.env.PresetOps) + 1), Seq: len(f.env.PresetOps) + 1, Name: name, Key: key, State: state, At: at})
}
