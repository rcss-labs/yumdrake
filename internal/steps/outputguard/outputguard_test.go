package outputguard

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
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

func asked(calls *int, holds func(string) bool, err error) SecretCheck {
	return func(context.Context, []byte) (func(string) bool, error) { *calls++; return holds, err }
}

func TestASecretOfTheRunIsNeverStoredAsAnOutput(t *testing.T) {
	const secret = "s3cr3t-value"
	calls := 0
	check := asked(&calls, func(text string) bool { return strings.Contains(text, secret) }, nil)
	got, env := run(t, queue.Outcome{State: "succeeded", Outputs: map[string]string{"status": "200", "result": `{"pw":"` + secret + `"}`}}, check)
	if _, kept := got.Outputs["result"]; kept || got.State != "succeeded" || got.Outputs["status"] != "200" {
		t.Fatalf("outcome = %+v: the value must have no key, the status stays", got)
	}
	if text := logged(env); !strings.Contains(text, `Output "result" holds the value of a secret`) || strings.Contains(text, secret) {
		t.Errorf("log = %q", text)
	}
}

func TestWhenTheSecretsCannotBeReadTheOutsideValueIsNotStoredButTheLegStillSucceeds(t *testing.T) {
	calls := 0
	check := asked(&calls, nil, errors.New(`secret "db" could not be read (ThrottlingException)`))
	got, env := run(t, queue.Outcome{State: "succeeded", Outputs: map[string]string{"status": "200", "result": "ok"}}, check)
	if _, kept := got.Outputs["result"]; kept || got.State != "succeeded" || got.Outputs["status"] != "200" {
		t.Fatalf("outcome = %+v", got)
	}
	if text := logged(env); !strings.Contains(text, "could not be checked") || !strings.Contains(text, `"result"`) || strings.Contains(text, "=ok") {
		t.Errorf("log = %q", text)
	}
}

func TestAnActionWithNothingFromOutsideReadsNoSecretAndAShortSecretBlanksNothing(t *testing.T) {
	calls := 0
	check := asked(&calls, func(text string) bool { return strings.Contains(text, "prod") }, nil)
	env := &runnertest.Env{}
	g := Guard("ecs-deploy", fixed(queue.Outcome{State: "succeeded", Outputs: map[string]string{"task_definition": "myapp-prod:12", "image_digest": "sha256:aa"}}), check)
	got := g.Execute(context.Background(), env, claimed())
	if calls != 0 || got.Outputs["task_definition"] != "myapp-prod:12" || got.Outputs["image_digest"] != "sha256:aa" {
		t.Errorf("secret reads = %d, outputs = %v", calls, got.Outputs)
	}
	// An empty answer from outside has nothing to compare either.
	got, _ = run(t, queue.Outcome{State: "succeeded", Outputs: map[string]string{"status": "200"}}, check)
	if calls != 0 || got.Outputs["result"] != "" || len(got.Outputs) != 2 {
		t.Errorf("secret reads = %d, outputs = %v", calls, got.Outputs)
	}
}

// Only a leg of a step has outputs: a restore leg that ends up behind the
// guard (a restore run's ecs-deploy leg is one) must not store any.
func TestALegThatIsNotAStepLegStoresNoOutputs(t *testing.T) {
	task := claimed()
	task.Leg.Kind = "restore"
	got := Guard("lambda-deploy", fixed(queue.Outcome{State: "succeeded", Outputs: map[string]string{"version": "7"}}), nil).Execute(context.Background(), &runnertest.Env{}, task)
	if got.State != "succeeded" || len(got.Outputs) != 0 {
		t.Errorf("outcome = %+v", got)
	}
}

// A step of the on_failure phase is a step like any other: its leg is a step
// leg run by the same executor, so its outputs are settled the same way.
func TestALegOfAFailureStepGivesItsOutputs(t *testing.T) {
	task := claimed()
	task.Step = &store.RunStep{Name: "tell-oncall", Use: "lambda-invoke", Phase: store.PhaseOnFailure}
	got := Guard("lambda-invoke", fixed(queue.Outcome{State: "succeeded", Outputs: map[string]string{"status": "200", "result": "ok"}}), nil).Execute(context.Background(), &runnertest.Env{}, task)
	if got.Outputs["status"] != "200" || got.Outputs["result"] != "ok" {
		t.Errorf("outputs = %v", got.Outputs)
	}
}

// A leg of a step of on_failure, on_success or always is a step leg like any
// other: the guard keeps its outputs, so a step of those blocks can pass a value
// to the steps that wait for it in the same block.
func TestTheLegsOfTheBlocksAfterTheRunKeepTheirOutputsToo(t *testing.T) {
	for _, phase := range []string{store.PhaseRun, store.PhaseOnFailure, store.PhaseOnSuccess, store.PhaseAlways} {
		task := claimed()
		task.Step = &store.RunStep{Name: "notify", Use: "lambda-invoke", Phase: phase}
		got := Guard("lambda-invoke", fixed(queue.Outcome{State: "succeeded", Outputs: map[string]string{"status": "200"}}), nil).
			Execute(context.Background(), &runnertest.Env{}, task)
		if got.Outputs["status"] != "200" {
			t.Errorf("%s: outputs = %v, want status kept", phase, got.Outputs)
		}
	}
}

// rdsLeg is a step leg of an rds-action step whose plan says do.
func rdsLeg(t *testing.T, do string) queue.Claimed {
	t.Helper()
	raw, err := json.Marshal(manifest.Manifest{Services: []manifest.Service{{Name: "orders", Steps: []manifest.StepPlan{{Name: "db", Use: "rds-action", Do: do}}}}})
	if err != nil {
		t.Fatal(err)
	}
	return queue.Claimed{
		Leg:  store.Leg{Kind: "step", Service: "orders"},
		Run:  store.Run{Manifest: raw},
		Step: &store.RunStep{Name: "db", Use: "rds-action"},
	}
}

// rds-action gives outputs for do: snapshot only, and the guard learns the do from the plan.
func TestAnRDSLegStoresTheSnapshotOutputOnlyForDoSnapshot(t *testing.T) {
	inner := fixed(queue.Outcome{State: "succeeded", Outputs: map[string]string{"snapshot": "yumdrake-1-orders", "stray": "x"}})
	env := &runnertest.Env{}
	got := Guard("rds-action", inner, nil).Execute(context.Background(), env, rdsLeg(t, "snapshot"))
	if len(got.Outputs) != 1 || got.Outputs["snapshot"] != "yumdrake-1-orders" {
		t.Errorf("do: snapshot outputs = %v", got.Outputs)
	}
	if !strings.Contains(logged(env), "Outputs: snapshot=yumdrake-1-orders") {
		t.Errorf("log = %q", logged(env))
	}

	for _, do := range []string{"stop", "start", "reboot"} {
		env := &runnertest.Env{}
		got := Guard("rds-action", inner, nil).Execute(context.Background(), env, rdsLeg(t, do))
		if got.State != "succeeded" || len(got.Outputs) != 0 {
			t.Errorf("do: %s outputs = %v, want none", do, got.Outputs)
		}
		if strings.Contains(logged(env), "Outputs:") {
			t.Errorf("do: %s logged an Outputs line: %q", do, logged(env))
		}
	}
}
