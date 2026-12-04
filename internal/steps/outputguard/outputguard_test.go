package outputguard

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/store"
)

type fixed queue.Outcome

func (f fixed) Execute(context.Context, runner.Env, queue.Claimed) queue.Outcome {
	return queue.Outcome(f)
}

func claimed() queue.Claimed {
	return queue.Claimed{Leg: store.Leg{Kind: "step"}, Run: store.Run{Manifest: []byte(`{"services":[]}`)}}
}

func run(t *testing.T, outcome queue.Outcome, secrets SecretCheck) (queue.Outcome, *runnertest.Env) {
	t.Helper()
	env := &runnertest.Env{}
	return Guard("lambda-invoke", fixed(outcome), secrets).Execute(context.Background(), env, claimed()), env
}

func logged(env *runnertest.Env) string {
	var text []string
	for _, line := range env.Lines() {
		text = append(text, line.Text)
	}
	return strings.Join(text, "\n")
}

func TestASucceededLegKeepsTheOutputsOfItsActionAndLogsThem(t *testing.T) {
	got, env := run(t, queue.Outcome{State: "succeeded", Outputs: map[string]string{"status": "200", "result": "ok", "stray": "x"}}, nil)
	if got.State != "succeeded" || len(got.Outputs) != 2 || got.Outputs["status"] != "200" || got.Outputs["result"] != "ok" {
		t.Fatalf("outcome = %+v", got)
	}
	if !strings.Contains(logged(env), "Outputs: status=200, result=ok") {
		t.Errorf("log = %q", logged(env))
	}
}

func TestAnOutcomeThatIsNotSucceededIsLeftAlone(t *testing.T) {
	for _, state := range []string{"failed", "unknown", "cancelled"} {
		in := queue.Outcome{State: state, FailureShort: "x", Outputs: map[string]string{"result": "ok"}}
		got, env := run(t, in, nil)
		if got.State != state || got.FailureShort != "x" || len(env.Lines()) != 0 {
			t.Errorf("%s: outcome = %+v, log = %q", state, got, logged(env))
		}
		if len(got.Outputs) != 0 {
			t.Errorf("%s: a leg that did not succeed stores no outputs, got %v", state, got.Outputs)
		}
	}
}

func TestASecretOfTheRunIsNeverStoredAsAnOutput(t *testing.T) {
	const secret = "s3cr3t-value"
	check := func(_ context.Context, manifest []byte) (func(string) bool, error) {
		if !strings.Contains(string(manifest), "services") {
			t.Errorf("the check is given the run's plan, got %s", manifest)
		}
		return func(text string) bool { return strings.Contains(text, secret) }, nil
	}
	got, env := run(t, queue.Outcome{State: "succeeded", Outputs: map[string]string{"status": "200", "result": `{"pw":"` + secret + `"}`}}, check)
	if got.State != "succeeded" || got.Outputs["result"] != "" || got.Outputs["status"] != "200" {
		t.Fatalf("outcome = %+v", got)
	}
	if text := logged(env); !strings.Contains(text, `Output "result" holds the value of a secret`) || strings.Contains(text, secret) {
		t.Errorf("log = %q", text)
	}
}

func TestWhenTheSecretsCannotBeReadNoValueIsStoredButTheLegStillSucceeds(t *testing.T) {
	check := func(context.Context, []byte) (func(string) bool, error) {
		return nil, errors.New(`secret "db" could not be read (AccessDenied)`)
	}
	got, env := run(t, queue.Outcome{State: "succeeded", Outputs: map[string]string{"status": "200", "result": "ok"}}, check)
	if got.State != "succeeded" || got.Outputs["result"] != "" || got.Outputs["status"] != "" {
		t.Fatalf("outcome = %+v", got)
	}
	if text := logged(env); !strings.Contains(text, "could not be checked") || !strings.Contains(text, `secret "db"`) {
		t.Errorf("log = %q", text)
	}
}

func TestTheSecretsAreNotReadForAnActionThatReportsNothingFromOutside(t *testing.T) {
	called := false
	check := func(context.Context, []byte) (func(string) bool, error) { called = true; return nil, nil }
	got, _ := run(t, queue.Outcome{State: "succeeded"}, check)
	if called {
		t.Error("nothing to check: every value is empty")
	}
	if got.State != "succeeded" || got.Outputs["status"] != "" || len(got.Outputs) != 2 {
		t.Errorf("a succeeded leg always has all its outputs, got %+v", got)
	}
}
