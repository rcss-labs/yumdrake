package runnerapp

import (
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"

	"context"
	"fmt"
	"github.com/rcss-labs/yumdrake/internal/approval"
	"github.com/rcss-labs/yumdrake/internal/config"
	"github.com/rcss-labs/yumdrake/internal/hostrules"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/safenet"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/httprequest"
	"github.com/rcss-labs/yumdrake/internal/steps/lambdainvoke"
	"github.com/rcss-labs/yumdrake/internal/steps/outputguard"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/steps/runcode"
	"github.com/rcss-labs/yumdrake/internal/steps/ssmcommand"
	"github.com/rcss-labs/yumdrake/internal/store"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
)

type recordingRegistrar map[string]runner.Executor

func (r recordingRegistrar) Register(kind string, e runner.Executor) { r[kind] = e }

type plainExecutor struct{}

func (plainExecutor) Execute(context.Context, runner.Env, queue.Claimed) queue.Outcome {
	return queue.Outcome{State: "succeeded"}
}

func TestEveryActionWithFixedOutputsIsGuardedAndNoOtherIs(t *testing.T) {
	registered := recordingRegistrar{}
	g := guardingRegistrar{Registrar: registered}
	withOutputs := []string{"lambda-deploy", "lambda-invoke", "ecs-run-task", "ecs-deploy", "s3-publish", "ecr-promote", "git-checkout", "github-workflow", "rds-action"}
	if len(spec.FixedOutputs("ssm-command", "")) > 0 { // once the spec lists its outputs
		withOutputs = append(withOutputs, "ssm-command")
	}
	others := []string{"run-code", "verify", "slack-message", "restore-lambda", "restore-publish", "ecs-restart", "resolve"}
	for _, kind := range append(append([]string{}, withOutputs...), others...) {
		g.Register(kind, plainExecutor{})
	}
	for _, kind := range withOutputs {
		shared, ok := registered[kind].(sharedSecretRead)
		if !ok || !strings.Contains(fmt.Sprintf("%T", shared.inner), "outputguard.") {
			t.Errorf("%s is registered as %T, not behind the output guard", kind, registered[kind])
		}
	}
	for _, kind := range others {
		if _, plain := registered[kind].(plainExecutor); !plain {
			t.Errorf("%s is wrapped although it has no fixed outputs: %T", kind, registered[kind])
		}
	}
}

// secretsManager counts the reads of each secret.
type secretsManager struct {
	mu    sync.Mutex
	reads int
}

func (s *secretsManager) GetSecretValue(context.Context, *secretsmanager.GetSecretValueInput, ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	return &secretsmanager.GetSecretValueOutput{SecretString: aws.String("hunter2-value")}, nil
}

type answeringLambda struct {
	resolve.LambdaAPI
	body string
}

func (a answeringLambda) Invoke(context.Context, *lambda.InvokeInput, ...func(*lambda.Options)) (*lambda.InvokeOutput, error) {
	return &lambda.InvokeOutput{StatusCode: 200, Payload: []byte(a.body)}, nil
}

// A registered lambda-invoke executor masks the function's answer in the log
// with the secrets of the run, keeps the answer out of the outputs, and reads
// each secret once for the whole leg.
func TestTheRegisteredLambdaInvokeMasksTheAnswerAndReadsEachSecretOnce(t *testing.T) {
	sm := &secretsManager{}
	registered := recordingRegistrar{}
	g := guardingRegistrar{Registrar: registered, secrets: outputguard.SecretCheck(runcode.RunSecretCheck(sm))}
	deps := lambdaInvokeDeps(lambdainvoke.Deps{
		AWS: func(context.Context, string, string, string) (aws.Config, error) { return aws.Config{}, nil },
		Clients: func(aws.Config) lambdainvoke.Clients {
			return lambdainvoke.Clients{Lambda: answeringLambda{body: `{"ok":true,"pw":"hunter2-value"}`}}
		},
	}, sm)
	g.Register("lambda-invoke", lambdainvoke.New(deps))

	m := manifest.Manifest{Services: []manifest.Service{{Name: "orders", Steps: []manifest.StepPlan{
		{Name: "build", Use: "run-code", Secrets: []manifest.PlannedSecret{{Env: "PW", Name: "pw", ARN: "arn:aws:secretsmanager:eu-west-1:123456789012:secret:yumdrake-jobs/pw-AbC123"}}},
		{Name: "call", Use: "lambda-invoke", Payload: "{}", Lambda: &manifest.PlannedLambda{Function: "fn", Region: "eu-west-1"}},
	}}}}
	raw, _ := json.Marshal(m)
	task := queue.Claimed{
		Leg:  store.Leg{ID: 1, Kind: "step", Service: "orders"},
		Run:  store.Run{ID: 1, AWSAccount: "123456789012", Manifest: raw},
		Step: &store.RunStep{Name: "call", Use: "lambda-invoke"},
	}
	env := &runnertest.Env{Attempt: 1}
	out := registered["lambda-invoke"].Execute(context.Background(), env, task)
	if out.State != "succeeded" {
		t.Fatalf("outcome = %+v", out)
	}
	var log []string
	for _, line := range env.Lines() {
		log = append(log, line.Text)
	}
	if text := strings.Join(log, "\n"); strings.Contains(text, "hunter2-value") || !strings.Contains(text, `"pw":"***"`) {
		t.Errorf("the answer is not masked in the log:\n%s", text)
	}
	if _, kept := out.Outputs["result"]; kept || out.Outputs["status"] != "200" {
		t.Errorf("outputs = %v: the answer held a secret", out.Outputs)
	}
	if sm.reads != 1 {
		t.Errorf("the secret was read %d times, want once for the leg", sm.reads)
	}
}

// A registered http-request executor reads the step's secret, sends it, and
// masks an answer that echoes it before it is logged or stored.
func TestTheRegisteredHTTPRequestMasksAnEchoedSecretAndReadsItFromTheRunnersIdentity(t *testing.T) {
	var seen string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Get("Authorization")
		_, _ = io.WriteString(w, "you sent "+r.Header.Get("Authorization")) //nolint:gosec // a test server that echoes on purpose, as plain text
	}))
	t.Cleanup(srv.Close)
	allow, err := hostrules.Parse([]string{"intranet.test"})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Runner{HTTPRequestAllow: allow}
	sm := &secretsManager{}
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	deps := httpRequestDeps(httprequest.Deps{Network: safenet.Network{AllowLoopback: true}, RootCAs: roots}, cfg, sm)
	if !deps.Network.PrivateAllow.MatchHost("intranet.test") {
		t.Error("YUMDRAKE_HTTP_REQUEST_ALLOW does not reach the executor's network rules")
	}
	if deps.Secrets == nil || deps.Masker == nil {
		t.Fatalf("deps = %+v: the secrets reader and the masker are not wired", deps)
	}
	registered := recordingRegistrar{}
	guardingRegistrar{Registrar: registered, secrets: outputguard.SecretCheck(runcode.RunSecretCheck(sm))}.Register("http-request", httprequest.New(deps))

	m := manifest.Manifest{Services: []manifest.Service{{Name: "orders", Steps: []manifest.StepPlan{
		{Name: "tell", Use: "http-request", Method: "POST", URL: srv.URL + "/api", ExpectStatus: 200,
			Secrets: []manifest.PlannedSecret{{Env: "Authorization", Name: "pw", ARN: "arn:aws:secretsmanager:eu-west-1:123456789012:secret:yumdrake-jobs/pw-AbC123"}}},
	}}}}
	raw, _ := json.Marshal(m)
	task := queue.Claimed{
		Leg:  store.Leg{ID: 1, Kind: "step", Service: "orders"},
		Run:  store.Run{ID: 1, AWSAccount: "123456789012", Manifest: raw},
		Step: &store.RunStep{Name: "tell", Use: "http-request"},
	}
	env := &runnertest.Env{Attempt: 1}
	out := registered["http-request"].Execute(context.Background(), env, task)
	if out.State != "succeeded" {
		t.Fatalf("outcome = %+v", out)
	}
	if seen != "hunter2-value" {
		t.Errorf("the server saw Authorization %q: the secret is sent as it is", seen)
	}
	var texts []string
	for _, line := range env.Lines() {
		texts = append(texts, line.Text)
	}
	for _, op := range env.OpsSnapshot() {
		texts = append(texts, string(op.Result))
	}
	for _, value := range out.Outputs {
		texts = append(texts, value)
	}
	if all := strings.Join(texts, "\n"); strings.Contains(all, "hunter2-value") || !strings.Contains(all, "you sent ***") {
		t.Errorf("the echoed secret is not masked everywhere:\n%s", all)
	}
}

// Once the outputs of http-request are declared (spec.FixedOutputs) the
// registrar guards it like every action that has them.
func TestHTTPRequestIsBehindTheOutputGuard(t *testing.T) {
	if len(spec.FixedOutputs("http-request", "")) == 0 {
		t.Skip("the outputs of http-request are not declared yet")
	}
	registered := recordingRegistrar{}
	guardingRegistrar{Registrar: registered}.Register("http-request", plainExecutor{})
	if shared, ok := registered["http-request"].(sharedSecretRead); !ok || !strings.Contains(fmt.Sprintf("%T", shared.inner), "outputguard.") {
		t.Errorf("http-request is registered as %T, not behind the output guard", registered["http-request"])
	}
}

// The registered ssm-command executor masks what the instances print with the
// secrets of the run, reading each secret once.
func TestTheSSMCommandMaskerHidesTheRunsSecrets(t *testing.T) {
	sm := &secretsManager{}
	m := manifest.Manifest{Services: []manifest.Service{{Name: "orders", Steps: []manifest.StepPlan{
		{Name: "build", Use: "run-code", Secrets: []manifest.PlannedSecret{{Env: "PW", Name: "pw", ARN: "arn:aws:secretsmanager:eu-west-1:123456789012:secret:yumdrake-jobs/pw-AbC123"}}},
	}}}}
	raw, _ := json.Marshal(m)
	deps := ssmCommandDeps(ssmcommand.Deps{}, sm)
	if deps.Masker == nil {
		t.Fatal("ssm-command has no masker")
	}
	mask, err := deps.Masker(context.Background(), raw)
	if err != nil || mask == nil {
		t.Fatalf("masker is nil: %v, err %v", mask == nil, err)
	}
	if got := mask("pw is hunter2-value"); got != "pw is ***" {
		t.Errorf("masked = %q", got)
	}
}

func TestTheTerraDuckTelUsesAreRegistered(t *testing.T) {
	registered := recordingRegistrar{}
	registerTerraDuckTel(registered, terraducktelDeps(nil, nil))
	for _, use := range []string{spec.UseTerraDuckTelApply, spec.UseTerraDuckTelPlan, spec.UseTerraDuckTelDrift} {
		if registered[use] == nil {
			t.Errorf("%s is not registered", use)
		}
	}
}

func TestWithoutAnApprovalEngineAnApplyFailsAtTheApprovalPoint(t *testing.T) {
	_, err := unavailableApprovals{}.Open(context.Background(), approval.Leg{RunID: 1, LegID: 2}, approval.Request{Key: "apply"})
	if err == nil || !strings.Contains(err.Error(), "approvals are not available on this runner yet") {
		t.Fatalf("Open error = %v", err)
	}
}

func TestThePlanTimeResolverCanCheckTerraDuckTel(t *testing.T) {
	deps := resolveDeps(config.Runner{}, nil, identity{}, nil, nil, nil)
	if deps.TerraDuckTel == nil {
		t.Fatal("resolve.Deps.TerraDuckTel is not set: terraducktel steps would fail at plan time with \"this runner cannot check TerraDuckTel\"")
	}
}
