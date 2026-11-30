//go:build integration && floci

package ecsservice_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	aas "github.com/aws/aws-sdk-go-v2/service/applicationautoscaling"
	aastypes "github.com/aws/aws-sdk-go-v2/service/applicationautoscaling/types"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/ecsservice"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/test/awstest"
)

const flociRegion = "us-east-1"

// flociService is a running one-task service in a random account.
type flociService struct {
	w       *awstest.World
	acct    *awstest.Account
	arn     string
	cluster string
	cfg     aws.Config
	legs    int64
}

func newFlociService(t *testing.T) *flociService {
	t.Helper()
	w := awstest.New(t)
	acct := w.Account(awstest.RandomAccountID())
	sfx := awstest.RandomSuffix()
	repo := "yd-web-" + sfx
	uri, _ := acct.Repo(flociRegion, repo, "v1")
	s := &flociService{w: w, acct: acct, cluster: "yd-c-" + sfx, cfg: acct.AWSConfig(flociRegion)}
	s.arn, _ = acct.Service(flociRegion, s.cluster, "web", uri+":v1")
	return s
}

func (s *flociService) ecs() *ecs.Client { return ecs.NewFromConfig(s.cfg) }

func (s *flociService) describe(t *testing.T) ecstypes.Service {
	t.Helper()
	out, err := s.ecs().DescribeServices(context.Background(), &ecs.DescribeServicesInput{
		Cluster: aws.String(s.cluster), Services: []string{"web"}, Include: []ecstypes.ServiceField{ecstypes.ServiceFieldTags},
	})
	if err != nil || len(out.Services) != 1 {
		t.Fatalf("DescribeServices: %v", err)
	}
	return out.Services[0]
}

func (s *flociService) tag(t *testing.T) string {
	for _, tag := range s.describe(t).Tags {
		if aws.ToString(tag.Key) == "yumdrake:resume" {
			return aws.ToString(tag.Value)
		}
	}
	return ""
}

func (s *flociService) scalableTarget(t *testing.T) *aastypes.ScalableTarget {
	t.Helper()
	out, err := aas.NewFromConfig(s.cfg).DescribeScalableTargets(context.Background(), &aas.DescribeScalableTargetsInput{
		ServiceNamespace: aastypes.ServiceNamespaceEcs, ResourceIds: []string{"service/" + s.cluster + "/web"},
	})
	if err != nil {
		t.Fatalf("DescribeScalableTargets: %v", err)
	}
	if len(out.ScalableTargets) == 0 {
		return nil
	}
	return &out.ScalableTargets[0]
}

// run executes one step of the given action against the service with real time.
func (s *flociService) run(t *testing.T, step spec.Step) (queue.Outcome, *runnertest.Env) {
	t.Helper()
	s.legs++
	raw, err := json.Marshal(manifest.Manifest{ID: "floci-manifest", RunID: 9201, AWSAccount: s.acct.ID, Services: []manifest.Service{{
		Name: "web", Group: "g", ECSService: s.arn,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	step.Name = "the-step"
	snapshot, _ := json.Marshal(spec.Job{ID: "job", Steps: []spec.Step{step}})
	task := queue.Claimed{
		Leg:  store.Leg{ID: 9300 + s.legs, RunID: 9201, Kind: "step", Service: "web", Attempt: 1},
		Run:  store.Run{ID: 9201, AWSAccount: s.acct.ID, Manifest: raw, JobSnapshot: snapshot},
		Step: &store.RunStep{Name: step.Name, Use: step.Use, Timeout: 3 * time.Minute},
	}
	deps := ecsservice.Deps{
		AWS:       func(context.Context, string, string, string) (aws.Config, error) { return s.cfg, nil },
		Options:   awsx.Options{EndpointURL: s.w.Endpoint},
		PollEvery: 2 * time.Second, StableFor: 2 * time.Second,
	}
	var executor runner.Executor
	switch step.Use {
	case "ecs-restart":
		executor = ecsservice.NewRestart(deps)
	case "verify":
		executor = ecsservice.NewVerify(deps)
	case "ecs-shutdown":
		executor = ecsservice.NewShutdown(deps)
	case "ecs-resume":
		executor = ecsservice.NewResume(deps)
	}
	env := &runnertest.Env{Attempt: 1}
	return executor.Execute(context.Background(), env, task), env
}

func logOf(env *runnertest.Env) string {
	var b strings.Builder
	for _, l := range env.Lines() {
		b.WriteString(l.Level + ": " + l.Text + "\n")
	}
	return b.String()
}

func mustSucceed(t *testing.T, out queue.Outcome, env *runnertest.Env) {
	t.Helper()
	if out.State != "succeeded" {
		t.Fatalf("outcome = %q %q: %s\n%s", out.State, out.FailureShort, out.FailureDetail, logOf(env))
	}
}

func TestRestartAgainstFloci(t *testing.T) {
	s := newFlociService(t)
	before := s.describe(t).Deployments[0].Id
	out, env := s.run(t, spec.Step{Use: "ecs-restart"})
	mustSucceed(t, out, env)
	svc := s.describe(t)
	if len(svc.Deployments) != 1 || aws.ToString(svc.Deployments[0].Id) == aws.ToString(before) || svc.RunningCount != 1 {
		t.Errorf("deployments = %+v, running %d: want one new deployment and the task running", svc.Deployments, svc.RunningCount)
	}
}

func TestVerifyAgainstFloci(t *testing.T) {
	s := newFlociService(t)
	out, env := s.run(t, spec.Step{Use: "verify", StableFor: 2 * time.Second})
	mustSucceed(t, out, env)
	if len(env.OpsSnapshot()) != 0 {
		t.Errorf("verify recorded operations: %+v", env.OpsSnapshot())
	}
}

func TestShutdownAndResumeAgainstFlociWithAutoScaling(t *testing.T) {
	s := newFlociService(t)
	rid := "service/" + s.cluster + "/web"
	if _, err := aas.NewFromConfig(s.cfg).RegisterScalableTarget(context.Background(), &aas.RegisterScalableTargetInput{
		ServiceNamespace: aastypes.ServiceNamespaceEcs, ScalableDimension: aastypes.ScalableDimensionECSServiceDesiredCount, ResourceId: aws.String(rid),
		MinCapacity: aws.Int32(1), MaxCapacity: aws.Int32(3),
	}); err != nil {
		t.Fatalf("RegisterScalableTarget: %v", err)
	}

	out, env := s.run(t, spec.Step{Use: "ecs-shutdown"})
	mustSucceed(t, out, env)
	if got, want := s.tag(t), "count=1/min=1/max=3/suspended=000/run=9201"; got != want {
		t.Errorf("tag = %q, want %q", got, want)
	}
	svc := s.describe(t)
	target := s.scalableTarget(t)
	if svc.DesiredCount != 0 || svc.RunningCount != 0 || target == nil || aws.ToInt32(target.MinCapacity) != 0 || aws.ToInt32(target.MaxCapacity) != 3 {
		t.Fatalf("after shutdown: desired %d running %d target %+v", svc.DesiredCount, svc.RunningCount, target)
	}
	if st := target.SuspendedState; st == nil || !aws.ToBool(st.DynamicScalingInSuspended) || !aws.ToBool(st.DynamicScalingOutSuspended) || !aws.ToBool(st.ScheduledScalingSuspended) {
		t.Errorf("scaling was not suspended: %+v", target.SuspendedState)
	}

	out, env = s.run(t, spec.Step{Use: "ecs-resume"})
	mustSucceed(t, out, env)
	svc = s.describe(t)
	target = s.scalableTarget(t)
	if svc.DesiredCount != 1 || svc.RunningCount != 1 || s.tag(t) != "" {
		t.Errorf("after resume: desired %d running %d tag %q", svc.DesiredCount, svc.RunningCount, s.tag(t))
	}
	if target == nil || aws.ToInt32(target.MinCapacity) != 1 || aws.ToInt32(target.MaxCapacity) != 3 || aws.ToBool(target.SuspendedState.DynamicScalingInSuspended) {
		t.Errorf("scaling was not restored: %+v", target)
	}
}

func TestShutdownAndResumeAgainstFlociWithoutAutoScaling(t *testing.T) {
	s := newFlociService(t)
	out, env := s.run(t, spec.Step{Use: "ecs-shutdown"})
	mustSucceed(t, out, env)
	if got := s.tag(t); got != "count=1/run=9201" {
		t.Errorf("tag = %q", got)
	}
	out, env = s.run(t, spec.Step{Use: "ecs-resume"})
	mustSucceed(t, out, env)
	if svc := s.describe(t); svc.DesiredCount != 1 || svc.RunningCount != 1 {
		t.Errorf("after resume: desired %d running %d", svc.DesiredCount, svc.RunningCount)
	}
}
