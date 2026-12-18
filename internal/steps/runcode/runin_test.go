package runcode

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/rcss-labs/yumdrake/internal/config"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	// environmentAccount is the account of the harness's run.
	environmentAccount = "222222222222"
	envJobARN          = "arn:aws:secretsmanager:eu-central-1:222222222222:secret:yumdrake-jobs/db_dump-AbC123"
	envJobARN2         = "arn:aws:secretsmanager:eu-central-1:222222222222:secret:yumdrake-jobs/api_key-XyZ789"
)

// remoteAccount is the environment's account as the runner reaches it through
// the deployment role: its own ECS, Logs and Secrets Manager.
type remoteAccount struct {
	mu      sync.Mutex
	ecs     *fakeECS
	logs    *fakeLogs
	sm      *fakeSecrets
	signIns []string // "account region session"
	// signInErr, when set, fails every sign-in.
	signInErr error
	// onSignIn, when set, runs at the start of every sign-in.
	onSignIn func()
	// built are the configs the clients were built from.
	built []aws.Config
}

func (r *remoteAccount) credentials(_ context.Context, account, region, session string) (aws.Config, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.onSignIn != nil {
		r.onSignIn()
	}
	r.signIns = append(r.signIns, strings.Join([]string{account, region, session}, " "))
	if r.signInErr != nil {
		return aws.Config{}, r.signInErr
	}
	return aws.Config{AppID: account, Region: region}, nil
}

func (r *remoteAccount) clients(cfg aws.Config) (ECSAPI, LogsAPI, SecretsAPI) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.built = append(r.built, cfg)
	return r.ecs, r.logs, r.sm
}

var aiUse1 = spec.RunLocation{
	Region: "us-east-1", Cluster: "ai-cluster", Subnets: []string{"subnet-r1", "subnet-r2"}, SecurityGroups: []string{"sg-r"},
	ExecutionRole: "arn:aws:iam::222222222222:role/ai-exec", TaskRole: "arn:aws:iam::222222222222:role/ai-task",
	LogGroup: "/ai/run-code", CapacityProvider: "FARGATE", AssignPublicIP: true,
}

// withRunLocation makes the step run in the location "ai-use1" of the run's
// account and gives that account its own fakes. The runner's own run-code
// settings are left empty on purpose: a run_in step needs none.
func withRunLocation(location spec.RunLocation) func(*harness) {
	return func(h *harness) {
		h.step.RunIn = "ai-use1"
		h.locations = map[string]spec.RunLocation{"ai-use1": location}
		h.cfg, h.region = config.RunCode{}, ""
		remote := &remoteAccount{logs: &fakeLogs{}, sm: &fakeSecrets{values: map[string]string{}}}
		remote.ecs = &fakeECS{h: h, logs: remote.logs}
		h.remote = remote
	}
}

func (h *harness) ownAccountUntouched(t *testing.T) {
	t.Helper()
	switch {
	case len(h.ecs.runCalls) != 0 || h.ecs.registered != 0 || h.ecs.stopCalls != 0 || len(h.ecs.listCalls) != 0:
		t.Errorf("the own account's ECS was called: run %d, registered %d, stop %d, list %d", len(h.ecs.runCalls), h.ecs.registered, h.ecs.stopCalls, len(h.ecs.listCalls))
	case h.logs.calls != 0:
		t.Errorf("the own account's log was read %d times", h.logs.calls)
	case len(h.sm.calls) != 0:
		t.Errorf("the own identity read a secret: %v", h.sm.calls)
	}
}

func TestRunInUsesLocation(t *testing.T) {
	envSecret := withSecret("DUMP_KEY", "db_dump", envJobARN, "dump-key-value-1")
	h := newHarness(t, withRunLocation(aiUse1), envSecret)
	h.sm.values = nil // the own identity holds nothing: every read must go to the account
	h.remote.sm.values[envJobARN] = "dump-key-value-1"
	h.remote.ecs.scripts = []script{{exit: exitOf(0), stopCode: ecstypes.TaskStopCodeEssentialContainerExited, produce: true, logs: []string{"dumping dump-key-value-1 now", "done"}}}

	wantState(t, h.execute(), "succeeded")

	remote := h.remote
	if len(remote.ecs.defs) != 1 || remote.ecs.registered != 1 {
		t.Fatalf("registered = %d, families = %d", remote.ecs.registered, len(remote.ecs.defs))
	}
	for family, def := range remote.ecs.defs {
		container := def.ContainerDefinitions[0]
		if aws.ToString(def.ExecutionRoleArn) != aiUse1.ExecutionRole || aws.ToString(def.TaskRoleArn) != aiUse1.TaskRole {
			t.Errorf("roles = %s / %s", aws.ToString(def.ExecutionRoleArn), aws.ToString(def.TaskRoleArn))
		}
		options := container.LogConfiguration.Options
		if options["awslogs-group"] != "/ai/run-code" || options["awslogs-region"] != "us-east-1" {
			t.Errorf("log configuration = %v (family %s)", options, family)
		}
		if len(container.Secrets) != 1 || aws.ToString(container.Secrets[0].ValueFrom) != envJobARN {
			t.Errorf("secrets = %+v", container.Secrets)
		}
	}
	if len(remote.ecs.runCalls) != 1 {
		t.Fatalf("RunTask calls = %d", len(remote.ecs.runCalls))
	}
	call := remote.ecs.runCalls[0]
	vpc := call.NetworkConfiguration.AwsvpcConfiguration
	if aws.ToString(call.Cluster) != "ai-cluster" || *call.CapacityProviderStrategy[0].CapacityProvider != "FARGATE" ||
		!slices.Equal(vpc.Subnets, aiUse1.Subnets) || !slices.Equal(vpc.SecurityGroups, aiUse1.SecurityGroups) || vpc.AssignPublicIp != ecstypes.AssignPublicIpEnabled {
		t.Errorf("RunTask = cluster %s, %+v, network %+v", aws.ToString(call.Cluster), call.CapacityProviderStrategy, vpc)
	}
	if remote.logs.calls == 0 {
		t.Error("the task's log was not read from the account's Logs")
	}
	if len(remote.sm.calls) != 1 || remote.sm.calls[0].ARN != envJobARN || remote.sm.calls[0].Region != "eu-central-1" {
		t.Errorf("secret reads in the account = %v", remote.sm.calls)
	}
	// The workspace stays in the runner's bucket and reaches the task through its own presigner.
	if len(h.presign.issued) == 0 {
		t.Error("no presigned link was made by the runner's presigner")
	}
	h.ownAccountUntouched(t)
	if !strings.Contains(h.lines(), "dumping *** now") || strings.Contains(h.lines(), "dump-key-value-1") {
		t.Errorf("the account's secret was not masked in the log:\n%s", h.lines())
	}
	for _, signIn := range remote.signIns {
		if !strings.HasPrefix(signIn, environmentAccount+" ") || !strings.HasSuffix(signIn, " yumdrake-runner-run-5") {
			t.Errorf("sign-in %q", signIn)
		}
	}
	if !slices.Contains(remote.signIns, environmentAccount+" us-east-1 yumdrake-runner-run-5") {
		t.Errorf("no sign-in for the location's region: %v", remote.signIns)
	}
}

func TestWithoutRunInUnchanged(t *testing.T) {
	h := newHarness(t, func(h *harness) {
		// The account's fakes exist, but a step without run_in never reaches them.
		h.remote = &remoteAccount{ecs: &fakeECS{h: h}, logs: &fakeLogs{}, sm: &fakeSecrets{}}
		h.locations = map[string]spec.RunLocation{"ai-use1": aiUse1}
	})
	wantState(t, h.execute(), "succeeded")

	if len(h.remote.signIns) != 0 || len(h.remote.built) != 0 || len(h.remote.ecs.runCalls) != 0 || h.remote.logs.calls != 0 {
		t.Errorf("the account was reached: %v", h.remote.signIns)
	}
	if h.ecs.registered != 1 || len(h.ecs.runCalls) != 1 {
		t.Fatalf("registered %d, runs %d", h.ecs.registered, len(h.ecs.runCalls))
	}
	for _, def := range h.ecs.defs {
		options := def.ContainerDefinitions[0].LogConfiguration.Options
		if aws.ToString(def.ExecutionRoleArn) != h.cfg.ExecutionRoleARN || def.TaskRoleArn != nil || options["awslogs-group"] != "/yd/run-code" || options["awslogs-region"] != "eu-west-1" {
			t.Errorf("definition = roles %s/%v, log %v", aws.ToString(def.ExecutionRoleArn), def.TaskRoleArn, options)
		}
	}
	if aws.ToString(h.ecs.runCalls[0].Cluster) != "yd-builds" {
		t.Errorf("cluster = %s", aws.ToString(h.ecs.runCalls[0].Cluster))
	}
}

func TestRunInStopOnCancel(t *testing.T) {
	h := newHarness(t, withRunLocation(aiUse1))
	h.remote.ecs.scripts = []script{{polls: 100000, exit: exitOf(0), stopCode: ecstypes.TaskStopCodeEssentialContainerExited}}
	h.env.AfterDo = func(e *runnertest.Env) {
		if len(h.remote.ecs.runCalls) == 1 {
			e.SetCancel(true)
		}
	}
	wantState(t, h.execute(), "cancelled")
	if h.remote.ecs.stopCalls != 1 {
		t.Errorf("stop calls through the account's client = %d", h.remote.ecs.stopCalls)
	}
	h.ownAccountUntouched(t)
}

func TestRunInRoleCannotPass(t *testing.T) {
	h := newHarness(t, withRunLocation(aiUse1))
	h.remote.ecs.scripts = []script{{refuse: true}}
	out := h.execute()
	wantState(t, out, "failed")
	for _, want := range []string{"AccessDeniedException", `run location "ai-use1"`} {
		if !strings.Contains(out.FailureShort, want) {
			t.Errorf("failure %q lacks %q", out.FailureShort, want)
		}
	}
	if len(h.remote.ecs.runCalls) != 1 {
		t.Errorf("RunTask was called %d times: a refusal is not repeated", len(h.remote.ecs.runCalls))
	}
	if strings.Contains(out.FailureShort+out.FailureDetail+h.lines(), "secret detail") {
		t.Error("AWS's message text reached the outcome or the log")
	}
}

func TestRunInNeedsAKnownLocationAndCredentials(t *testing.T) {
	t.Run("the snapshot has no such location", func(t *testing.T) {
		h := newHarness(t, withRunLocation(aiUse1))
		h.locations = map[string]spec.RunLocation{"other": aiUse1}
		out := h.execute()
		wantState(t, out, "failed")
		if !strings.Contains(out.FailureShort, `run location "ai-use1"`) || len(h.remote.ecs.runCalls) != 0 {
			t.Errorf("failure = %q, runs = %d", out.FailureShort, len(h.remote.ecs.runCalls))
		}
	})
	t.Run("the deployment role cannot be assumed", func(t *testing.T) {
		h := newHarness(t, withRunLocation(aiUse1))
		h.remote.signInErr = fmt.Errorf("not connected")
		out := h.execute()
		wantState(t, out, "failed")
		if !strings.Contains(out.FailureShort, "could not get credentials for account "+environmentAccount) {
			t.Errorf("failure = %q", out.FailureShort)
		}
		h.ownAccountUntouched(t)
	})
	t.Run("no way to sign in at all", func(t *testing.T) {
		h := newHarness(t, withRunLocation(aiUse1))
		h.remote = nil
		wantState(t, h.execute(), "failed")
		h.ownAccountUntouched(t)
	})
}

func TestSpotRetriesNeedASpotCapacityProvider(t *testing.T) {
	for provider, wantRuns := range map[string]int{"FARGATE": 1, "FARGATE_SPOT": 2} {
		t.Run(provider, func(t *testing.T) {
			location := aiUse1
			location.CapacityProvider = provider
			h := newHarness(t, withRunLocation(location))
			h.remote.ecs.scripts = []script{spotInterrupted(), exited(0)}
			out := h.execute()
			if len(h.remote.ecs.runCalls) != wantRuns {
				t.Errorf("RunTask calls = %d, want %d (%s / %s)", len(h.remote.ecs.runCalls), wantRuns, out.FailureShort, out.State)
			}
		})
	}
}

// runSecretManifest has one step with a secret of the runner's own account and
// one with a secret of the environment's account.
func runSecretManifest(t *testing.T) []byte {
	t.Helper()
	m := manifest.Manifest{RunID: 5, AWSAccount: environmentAccount, Services: []manifest.Service{{Name: "web", Steps: []manifest.StepPlan{
		{Name: "prepare", Use: "run-code", Secrets: []manifest.PlannedSecret{{Env: "NPM_TOKEN", Name: "npm_token", ARN: npmARN}}},
		{Name: "dump", Use: "run-code", Secrets: []manifest.PlannedSecret{{Env: "DUMP_KEY", Name: "db_dump", ARN: envJobARN}}},
	}}}}
	return mustJSON(t, m)
}

func TestRunSecretsAreReadWithTheIdentityOfEachSecretsAccount(t *testing.T) {
	own := &fakeSecrets{values: map[string]string{npmARN: "own-token-1234"}}
	remote := &remoteAccount{sm: &fakeSecrets{values: map[string]string{envJobARN: "env-key-98765"}}, ecs: &fakeECS{}, logs: &fakeLogs{}}
	secrets := NewAccountSecrets(own, "123456789012", remote.credentials, remote.clients)

	holds, err := RunSecretCheck(secrets)(context.Background(), runSecretManifest(t))
	if err != nil || holds == nil {
		t.Fatalf("err = %v", err)
	}
	if !holds("own-token-1234") || !holds("x env-key-98765 y") || holds("harmless") {
		t.Error("the check does not know both values")
	}
	if len(own.calls) != 1 || own.calls[0].ARN != npmARN {
		t.Errorf("own identity read %v", own.calls)
	}
	if len(remote.sm.calls) != 1 || remote.sm.calls[0] != (secretCall{ARN: envJobARN, Region: "eu-central-1"}) {
		t.Errorf("the account's role read %v", remote.sm.calls)
	}
	if len(remote.signIns) != 1 || remote.signIns[0] != environmentAccount+" eu-central-1 yumdrake-runner-run-5" {
		t.Errorf("sign-ins = %v", remote.signIns)
	}

	t.Run("the masker reads each the same way", func(t *testing.T) {
		own.calls, remote.sm.calls = nil, nil
		mask, err := RunSecretMasker(secrets)(context.Background(), runSecretManifest(t))
		if err != nil || mask == nil {
			t.Fatalf("err = %v", err)
		}
		if got := mask("a own-token-1234 b env-key-98765 c"); got != "a *** b *** c" {
			t.Errorf("masked = %q", got)
		}
		if len(own.calls) != 1 || len(remote.sm.calls) != 1 {
			t.Errorf("reads: own %v, account %v", own.calls, remote.sm.calls)
		}
	})
	t.Run("a read the role may not do fails with the code and never the value", func(t *testing.T) {
		remote.sm.errs = map[string]error{envJobARN: refusal(403, "AccessDeniedException")}
		_, err := RunSecretCheck(secrets)(context.Background(), runSecretManifest(t))
		if err == nil || !strings.Contains(err.Error(), "AccessDeniedException") || !strings.Contains(err.Error(), `"db_dump"`) {
			t.Fatalf("err = %v", err)
		}
		if strings.Contains(err.Error(), "own-token-1234") || strings.Contains(err.Error(), "env-key-98765") || strings.Contains(err.Error(), "secret detail") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("an account that cannot be signed in to fails the read", func(t *testing.T) {
		remote.sm.errs = nil
		remote.signInErr = fmt.Errorf("not connected")
		if _, err := RunSecretCheck(secrets)(context.Background(), runSecretManifest(t)); err == nil || !strings.Contains(err.Error(), `"db_dump"`) {
			t.Errorf("err = %v", err)
		}
	})
}

func TestTheLegReadsEachOfItsSecretsWithTheMatchingIdentity(t *testing.T) {
	h := newHarness(t, withRunLocation(aiUse1))
	h.secrets = []manifest.PlannedSecret{
		{Env: "DUMP_KEY", Name: "db_dump", ARN: envJobARN},
		{Env: "API_KEY", Name: "api_key", ARN: envJobARN2},
	}
	h.remote.sm.values[envJobARN], h.remote.sm.values[envJobARN2] = "dump-key-value-1", "api-key-value-22"
	wantState(t, h.execute(), "succeeded")
	if len(h.remote.sm.calls) != 2 {
		t.Errorf("reads in the account = %v", h.remote.sm.calls)
	}
	h.ownAccountUntouched(t)
}

func TestARunInLegRefusesASecretOfAnotherAccount(t *testing.T) {
	h := newHarness(t, withRunLocation(aiUse1), withSecret("NPM_TOKEN", "npm_token", npmARN, "own-token-1234"))
	out := h.execute()
	wantState(t, out, "failed")
	if !strings.Contains(out.FailureShort, "npm_token") || len(h.remote.ecs.runCalls) != 0 {
		t.Errorf("failure = %q", out.FailureShort)
	}
}

func TestRunInReadOfAnotherAccountsSecretDeniedNamesTheDeploymentRole(t *testing.T) {
	h := newHarness(t, withRunLocation(aiUse1))
	h.secrets = []manifest.PlannedSecret{{Env: "DUMP_KEY", Name: "db_dump", ARN: envJobARN}}
	h.remote.sm.errs = map[string]error{envJobARN: refusal(403, "AccessDeniedException")}
	out := h.execute()
	wantState(t, out, "failed")
	text := out.FailureShort + " " + out.FailureDetail + " " + h.lines()
	if !strings.Contains(out.FailureShort, "deployment role of account "+environmentAccount) || !strings.Contains(out.FailureShort, "AccessDeniedException") {
		t.Errorf("failure = %q", out.FailureShort)
	}
	if !strings.Contains(out.FailureDetail, "deployment role of account "+environmentAccount+" needs secretsmanager:GetSecretValue") {
		t.Errorf("detail = %q", out.FailureDetail)
	}
	if strings.Contains(text, "runner's AWS identity") || strings.Contains(text, "runner's role") {
		t.Errorf("the own identity is blamed for a read made by the deployment role:\n%s", text)
	}
}

func TestRunInFailedSignInAfterACancelEndsUnknown(t *testing.T) {
	h := newHarness(t, withRunLocation(aiUse1))
	var cancel context.CancelFunc
	h.ctx, cancel = context.WithCancel(context.Background())
	h.remote.signInErr = fmt.Errorf("interrupted")
	h.remote.onSignIn = cancel
	wantState(t, h.execute(), "unknown")
}

// A second runner that takes over a leg whose task already runs in the location
// must not call that leg failed when it cannot reach the account at that moment:
// the task is neither followed nor stopped, and a retry would start another.
func TestRunInTakeoverThatCannotSignInEndsUnknown(t *testing.T) {
	h := newHarness(t, withRunLocation(aiUse1))
	h.pre = []store.Op{{Name: "run-task", Key: "run-task:77:0", State: "intended"}}
	h.remote.ecs.addTask("yd-rc-5-77-0", exited(0))
	h.remote.signInErr = fmt.Errorf("not connected")
	wantState(t, h.execute(), "unknown")
	if len(h.remote.ecs.runCalls) != 0 || h.remote.ecs.stopCalls != 0 {
		t.Errorf("RunTask %d, StopTask %d: the running task must be left alone", len(h.remote.ecs.runCalls), h.remote.ecs.stopCalls)
	}
	h.ownAccountUntouched(t)
}

func TestRunInTakeoverAdoptsTheTaskInTheLocation(t *testing.T) {
	h := newHarness(t, withRunLocation(aiUse1))
	h.pre = []store.Op{{Name: "run-task", Key: "run-task:77:0", State: "intended"}}
	h.remote.ecs.addTask("yd-rc-5-77-0", exited(0))
	wantState(t, h.execute(), "succeeded")
	if len(h.remote.ecs.runCalls) != 0 {
		t.Errorf("RunTask in the account: %d", len(h.remote.ecs.runCalls))
	}
	if len(h.remote.ecs.listCalls) == 0 {
		t.Error("the location's ECS was not asked for the task")
	}
	h.ownAccountUntouched(t)
}

func TestRunInUnreadableLogWarnsOnceNamingTheLocation(t *testing.T) {
	h := newHarness(t, withRunLocation(aiUse1))
	h.remote.logs.err = refusal(400, "AccessDeniedException")
	wantState(t, h.execute(), "succeeded")
	want := `The task's log could not be read (AccessDeniedException) in run location "ai-use1"; the step goes on without it.`
	warnings := 0
	for _, l := range h.env.Lines() {
		if l.Level == "warn" && l.Text == want {
			warnings++
		}
	}
	if warnings != 1 {
		t.Errorf("warnings = %d, want 1 with %q\n%s", warnings, want, h.lines())
	}
}

// The apply phase of a leg sees only its own phase's operations: the plan
// phase's run-task operation is no sign that the apply started anything, so a
// run location that cannot be found ends the leg failed, not unknown.
func TestRunTaskOnlySeesItsOwnPhasesOperations(t *testing.T) {
	h := newHarness(t, withRunLocation(aiUse1))
	h.locations = map[string]spec.RunLocation{"other": aiUse1}
	h.env.PresetOps = []store.Op{{
		ID: 1, LegID: h.leg.ID, Seq: 1, Name: "run-task", Key: fmt.Sprintf("run-task:%d:0:plan", h.leg.ID),
		State: "done", Result: []byte(`{"task_arn":"arn:plan"}`),
	}}
	task := goodTask()
	task.Phase, task.RunIn = "apply", "ai-use1"
	_, out := h.runTask(task)
	wantTaskState(t, out, "failed")
	if !strings.Contains(out.FailureShort, `run location "ai-use1"`) {
		t.Errorf("failure = %q", out.FailureShort)
	}
}
