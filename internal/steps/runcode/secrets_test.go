package runcode

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"

	"github.com/rcss-labs/yumdrake/internal/manifest"
)

const (
	npmARN  = "arn:aws:secretsmanager:eu-west-1:123456789012:secret:yumdrake-jobs/npm_token-AbC123"
	npmARN2 = "arn:aws:secretsmanager:eu-west-1:123456789012:secret:yumdrake-jobs/npm_token-ZzZ999"
	dbARN   = "arn:aws:secretsmanager:us-east-1:123456789012:secret:yumdrake-jobs/db_password-QwE456"
)

// fakeSecrets is Secrets Manager: the value of each ARN, or an error.
type fakeSecrets struct {
	mu     sync.Mutex
	values map[string]string
	errs   map[string]error
	calls  []secretCall
}

type secretCall struct{ ARN, Region string }

func (f *fakeSecrets) GetSecretValue(_ context.Context, in *secretsmanager.GetSecretValueInput, opts ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var o secretsmanager.Options
	for _, opt := range opts {
		opt(&o)
	}
	arn := aws.ToString(in.SecretId)
	f.calls = append(f.calls, secretCall{ARN: arn, Region: o.Region})
	if err := f.errs[arn]; err != nil {
		return nil, err
	}
	value, ok := f.values[arn]
	if !ok {
		return nil, refusal(400, "ResourceNotFoundException")
	}
	return &secretsmanager.GetSecretValueOutput{SecretString: aws.String(value)}, nil
}

// withSecret has the plan pin the secret as env var envName, and Secrets
// Manager hold value for it.
func withSecret(envName, name, arn, value string) func(*harness) {
	return func(h *harness) {
		h.secrets = append(h.secrets, manifest.PlannedSecret{Env: envName, Name: name, ARN: arn})
		if h.sm.values == nil {
			h.sm.values = map[string]string{}
		}
		h.sm.values[arn] = value
	}
}

func TestTheTaskDefinitionGetsTheSecretsAndItsFamilyFollowsTheARNs(t *testing.T) {
	h := newHarness(t, withSecret("NPM_TOKEN", "npm_token", npmARN, "value-one-1234"), withSecret("DB_PASSWORD", "db_password", dbARN, "value-two-5678"))
	wantState(t, h.execute(), "succeeded")
	if h.ecs.registered != 1 {
		t.Fatalf("registered = %d", h.ecs.registered)
	}
	var family string
	for name, def := range h.ecs.defs {
		family = name
		got := map[string]string{}
		for _, s := range def.ContainerDefinitions[0].Secrets {
			got[aws.ToString(s.Name)] = aws.ToString(s.ValueFrom)
		}
		if len(got) != 2 || got["NPM_TOKEN"] != npmARN || got["DB_PASSWORD"] != dbARN {
			t.Errorf("container secrets = %v", got)
		}
		if len(def.ContainerDefinitions[0].Environment) != 0 {
			t.Error("a value was put in the container's environment")
		}
	}

	// The same plan reuses the definition; another ARN is another family.
	h.env.Attempt = 1
	h.leg.ID = 78
	wantState(t, h.execute(), "succeeded")
	if h.ecs.registered != 1 {
		t.Errorf("an identical definition was registered again (%d)", h.ecs.registered)
	}
	h.secrets[0].ARN = npmARN2
	h.sm.values[npmARN2] = "value-one-1234"
	h.leg.ID = 79
	wantState(t, h.execute(), "succeeded")
	if h.ecs.registered != 2 || len(h.ecs.defs) != 2 {
		t.Fatalf("a changed ARN should register a new definition: registered %d, families %d", h.ecs.registered, len(h.ecs.defs))
	}
	for name := range h.ecs.defs {
		if name != family && !strings.HasPrefix(name, "yumdrake-run-code-") {
			t.Errorf("family %q", name)
		}
	}
}

func TestTheValuesAreFetchedFromTheRegionOfTheirARN(t *testing.T) {
	h := newHarness(t, withSecret("NPM_TOKEN", "npm_token", npmARN, "value-one-1234"), withSecret("DB_PASSWORD", "db_password", dbARN, "value-two-5678"))
	wantState(t, h.execute(), "succeeded")
	regions := map[string]string{}
	for _, c := range h.sm.calls {
		regions[c.ARN] = c.Region
	}
	if regions[npmARN] != "eu-west-1" || regions[dbARN] != "us-east-1" {
		t.Errorf("regions = %v", regions)
	}
}

func TestTheTaskLogIsMaskedBeforeItIsCopiedToTheRunLog(t *testing.T) {
	value := "Zq7!pass-w0rd.XYZ"
	std := base64.StdEncoding.EncodeToString([]byte(value))
	header := base64.StdEncoding.EncodeToString([]byte("user:" + value))
	h := newHarness(t, withSecret("NPM_TOKEN", "npm_token", npmARN, value))
	h.ecs.scripts = []script{{exit: exitOf(0), stopCode: "EssentialContainerExited", produce: true, logs: []string{
		"token is " + value + " ok",
		"again " + value + value,
		"b64 " + std,
		"Authorization: Basic " + header,
		"nothing secret here",
	}}}
	wantState(t, h.execute(), "succeeded")
	text := h.lines()
	for _, leak := range []string{value, std[:10], header[8:20]} {
		if strings.Contains(text, leak) {
			t.Errorf("%q leaked into the run log:\n%s", leak, text)
		}
	}
	for _, want := range []string{"token is *** ok", "again ******", "nothing secret here"} {
		if !strings.Contains(text, want) {
			t.Errorf("the log lacks %q:\n%s", want, text)
		}
	}
}

func TestEachLineOfAMultiLineSecretIsMasked(t *testing.T) {
	value := "-----BEGIN KEY-----\nabcdefghijklmnop\nqrstuvwxyz012345\n-----END KEY-----\n"
	h := newHarness(t, withSecret("KEY", "key", npmARN, value))
	h.ecs.scripts = []script{{exit: exitOf(0), stopCode: "EssentialContainerExited", produce: true, logs: []string{
		"abcdefghijklmnop", "got qrstuvwxyz012345 here", "-----BEGIN KEY-----", "}",
	}}}
	wantState(t, h.execute(), "succeeded")
	text := h.lines()
	for _, leak := range []string{"abcdefghijklmnop", "qrstuvwxyz012345", "BEGIN KEY"} {
		if strings.Contains(text, leak) {
			t.Errorf("%q leaked:\n%s", leak, text)
		}
	}
	if !strings.Contains(text, "info: }") {
		t.Errorf("a line that is not part of the value was changed:\n%s", text)
	}
}

func TestASecretShorterThanFourCharactersFailsTheLegBeforeTheTask(t *testing.T) {
	for _, value := range []string{"abc", ""} {
		h := newHarness(t, withSecret("NPM_TOKEN", "npm_token", npmARN, value))
		out := h.execute()
		wantState(t, out, "failed")
		text := out.FailureShort + " " + out.FailureDetail + h.lines()
		if !strings.Contains(text, "npm_token") || !strings.Contains(text, "shorter than 4") {
			t.Errorf("the message does not say which secret is too short: %q", text)
		}
		if h.ecs.registered != 0 || len(h.ecs.runCalls) != 0 {
			t.Error("a task was started with a secret that cannot be masked")
		}
	}
}

func TestAMaskingValueThatCannotBeFetchedFailsTheLegBeforeTheTask(t *testing.T) {
	h := newHarness(t, withSecret("NPM_TOKEN", "npm_token", npmARN, "value-one-1234"))
	h.sm.errs = map[string]error{npmARN: refusal(403, "AccessDeniedException")}
	out := h.execute()
	wantState(t, out, "failed")
	for _, want := range []string{"npm_token", "AccessDeniedException"} {
		if !strings.Contains(out.FailureShort+" "+out.FailureDetail, want) {
			t.Errorf("the failure does not say %q: %q / %q", want, out.FailureShort, out.FailureDetail)
		}
	}
	text := out.FailureShort + out.FailureDetail + h.lines()
	if strings.Contains(text, "secret detail") || strings.Contains(text, npmARN) {
		t.Errorf("AWS's message text or the ARN reached the outcome or the log:\n%s", text)
	}
	if h.ecs.registered != 0 || len(h.ecs.runCalls) != 0 {
		t.Error("the task was started unmasked")
	}
}

func TestAnAccessDeniedSecretSaysTheRunnersIdentityMayNotReadIt(t *testing.T) {
	h := newHarness(t, withSecret("NPM_TOKEN", "npm_token", npmARN, "value-one-1234"))
	h.sm.errs = map[string]error{npmARN: refusal(403, "AccessDeniedException")}
	out := h.execute()
	wantState(t, out, "failed")
	for _, want := range []string{"npm_token", "may not read", "IAM policy", "tag"} {
		if !strings.Contains(out.FailureShort+" "+out.FailureDetail, want) {
			t.Errorf("the failure does not say %q: %q / %q", want, out.FailureShort, out.FailureDetail)
		}
	}
	if strings.Contains(out.FailureShort+out.FailureDetail+h.lines(), npmARN) {
		t.Error("the ARN reached the outcome or the log")
	}
}

func TestTheCacheKeyIgnoresValuesButNotTheARNs(t *testing.T) {
	key := func(mods ...func(*harness)) string {
		h := newHarness(t, append([]func(*harness){cacheOn()}, mods...)...)
		wantState(t, h.execute(), "succeeded")
		for k := range h.store.objects {
			if strings.HasPrefix(k, "yd/cache/") {
				return strings.Split(k, "/")[2]
			}
		}
		t.Fatal("nothing cached")
		return ""
	}
	base := key(withSecret("NPM_TOKEN", "npm_token", npmARN, "value-one-1234"))
	if again := key(withSecret("NPM_TOKEN", "npm_token", npmARN, "a-different-value")); again != base {
		t.Error("the value is part of the cache key")
	}
	if other := key(withSecret("NPM_TOKEN", "npm_token", npmARN2, "value-one-1234")); other == base {
		t.Error("another ARN, same key")
	}
	if other := key(withSecret("OTHER_NAME", "npm_token", npmARN, "value-one-1234")); other == base {
		t.Error("another variable name, same key")
	}
	if none := key(); none == base {
		t.Error("a step without the secret has the same key")
	}
}

// TestTheValueReachesNothingYumdrakeWrites runs a leg whose task prints the
// value in every way a task can and checks every place Yumdrake keeps text.
func TestTheValueReachesNothingYumdrakeWrites(t *testing.T) {
	value := "Zq7!pass-w0rd.XYZ"
	encodings := []string{
		value,
		base64.StdEncoding.EncodeToString([]byte(value)),
		base64.RawStdEncoding.EncodeToString([]byte(value)),
	}
	var slogs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&slogs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	h := newHarness(t, withSecret("NPM_TOKEN", "npm_token", npmARN, value))
	h.ecs.scripts = []script{{exit: exitOf(1), stopCode: "EssentialContainerExited", logs: []string{
		"npm ERR! token " + value, "auth " + encodings[1], "raw " + encodings[2],
	}}}
	out := h.execute()
	wantState(t, out, "failed")

	manifestJSON, _ := json.Marshal(manifest.Manifest{Services: []manifest.Service{{Name: "web", Steps: []manifest.StepPlan{h.plan}}}})
	places := map[string]string{
		"run log":  h.lines(),
		"slog":     slogs.String(),
		"outcome":  out.FailureShort + "\n" + out.FailureDetail + "\n" + string(out.Result),
		"manifest": string(manifestJSON),
		"ops":      string(mustJSON(t, h.env.OpsSnapshot())),
		"script":   strings.Join(scriptTexts(h), "\n"),
		"command":  h.ecs.lastCommand,
	}
	for place, text := range places {
		for _, encoding := range encodings {
			if strings.Contains(text, encoding) {
				t.Errorf("%q is in the %s:\n%s", encoding, place, text)
			}
		}
	}
	if !strings.Contains(places["run log"], "npm ERR! token ***") {
		t.Errorf("the log line was not copied masked:\n%s", places["run log"])
	}
}

func scriptTexts(h *harness) []string {
	var texts []string
	for _, b := range h.store.written {
		texts = append(texts, string(b))
	}
	return texts
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRunnerRechecksSecretAccount(t *testing.T) {
	const own, other = "123456789012", "444455556666"
	if err := SecretAccountMatchesTask(npmARN, "npm_token", "build", own, own); err != nil {
		t.Errorf("a secret in the task's account: %v", err)
	}
	err := SecretAccountMatchesTask(npmARN, "npm_token", "dump", other, own)
	if err == nil || !strings.Contains(err.Error(), `secret "npm_token" is in account 123456789012, but step "dump" runs in account 444455556666`) {
		t.Errorf("a secret in another account: %v", err)
	}

	if err := SecretAccountMatchesTask("my-secret", "npm_token", "build", own, own); err == nil || strings.Contains(err.Error(), "my-secret") {
		t.Errorf("a malformed pinned ARN: %v, want an error that does not repeat it", err)
	}

	// A pinned ARN of another account fails the leg before any task is started
	// and before the secret is read.
	h := newHarness(t, withSecret("NPM_TOKEN", "npm_token", npmARN, "value-one-1234"))
	h.secretsAccount = other
	out := h.execute()
	wantState(t, out, "failed")
	if !strings.Contains(out.FailureShort+" "+out.FailureDetail, `secret "npm_token" is in account 123456789012`) {
		t.Errorf("the failure does not name the secret and its account: %q / %q", out.FailureShort, out.FailureDetail)
	}
	if h.ecs.registered != 0 || len(h.ecs.runCalls) != 0 || len(h.sm.calls) != 0 {
		t.Error("a task was started or a secret read although its account is not the task's")
	}
}

func TestALegWithSecretsFailsWhenTheRunnerHasNoSecretsAccount(t *testing.T) {
	h := newHarness(t, withSecret("NPM_TOKEN", "npm_token", npmARN, "value-one-1234"))
	h.secretsAccount = ""
	out := h.execute()
	wantState(t, out, "failed")
	text := out.FailureShort + " " + out.FailureDetail + h.lines()
	if !strings.Contains(text, "YUMDRAKE_SECRETS_ACCOUNT") || strings.Contains(text, npmARN) || strings.Contains(text, "value-one-1234") {
		t.Errorf("the failure does not name YUMDRAKE_SECRETS_ACCOUNT, or it leaks: %q", text)
	}
	if h.ecs.registered != 0 || len(h.ecs.runCalls) != 0 || len(h.sm.calls) != 0 {
		t.Error("a task was registered or started, or a secret read, without the secrets account")
	}
}

func TestALegWithoutSecretsRunsWithoutASecretsAccount(t *testing.T) {
	h := newHarness(t)
	h.secretsAccount = ""
	wantState(t, h.execute(), "succeeded")
}
