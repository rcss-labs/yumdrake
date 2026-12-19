package engine

import (
	"slices"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

func lambdaLock(function string) string {
	return "lambda:" + testAccount + ":eu-central-1:" + function
}

// lambdaStepsFixture is a service "orders" with the given lambda block and one
// step of the group.
func lambdaStepsFixture(block *spec.LambdaBlock, steps ...spec.Step) (spec.Job, spec.Inventory, Selection) {
	inv := spec.Inventory{
		Environments: []spec.Environment{{Name: "dev", Label: "nonprod", AWSAccount: testAccount}},
		Services: map[string]spec.Service{
			"orders": {Name: "orders", Environments: map[string]spec.ServiceEnv{"dev": {Lambda: block}}},
		},
	}
	for i := range steps {
		steps[i].Group = "stack"
	}
	job := spec.Job{
		ID: "fns", Labels: []string{"nonprod"},
		Groups: []spec.Group{{ID: "stack", Services: []string{"orders"}}},
		Steps:  steps,
	}
	return job, inv, Selection{"stack": {Services: map[string]string{"orders": ""}}}
}

func lambdaLocksOf(t *testing.T, built Built, step string) []string {
	t.Helper()
	var locks []string
	for _, lock := range built.StepResources[step] {
		if strings.HasPrefix(lock, "lambda:") {
			locks = append(locks, lock)
		}
	}
	slices.Sort(locks)
	return locks
}

func TestBuildLocksEveryFunctionOfTheStepsThatChangeThem(t *testing.T) {
	several := &spec.LambdaBlock{Functions: []string{"orders-b", "orders-a"}, Region: "eu-central-1"}
	both := []string{lambdaLock("orders-a"), lambdaLock("orders-b")}
	cases := []struct {
		name  string
		block *spec.LambdaBlock
		step  spec.Step
		want  []string
	}{
		{"deploy locks every function", several, spec.Step{Name: "s", Use: "lambda-deploy", From: "s3://builds/orders.zip"}, both},
		{"alias locks every function", several, spec.Step{Name: "s", Use: spec.ActionLambdaAlias, Alias: "live", Lambda: &spec.LambdaStep{To: &spec.LambdaTarget{Version: "3"}}}, both},
		{"shift locks every function", several, spec.Step{Name: "s", Use: spec.ActionLambdaShift, Alias: "live", Lambda: &spec.LambdaStep{To: &spec.LambdaTarget{Version: "3"}, Steps: []int{100}}}, both},
		{"alias on a subset locks that subset", several, spec.Step{Name: "s", Use: spec.ActionLambdaAlias, Alias: "live", Lambda: &spec.LambdaStep{Functions: []string{"orders-b"}, To: &spec.LambdaTarget{Version: "3"}}}, []string{lambdaLock("orders-b")}},
		{"shift on a subset locks that subset", several, spec.Step{Name: "s", Use: spec.ActionLambdaShift, Alias: "live", Lambda: &spec.LambdaStep{Functions: []string{"orders-a"}, To: &spec.LambdaTarget{Version: "3"}, Steps: []int{100}}}, []string{lambdaLock("orders-a")}},
		{"check locks nothing", several, spec.Step{Name: "s", Use: spec.ActionLambdaCheck, Lambda: &spec.LambdaStep{Check: &spec.LambdaCheck{Alarms: []string{"a"}}}}, nil},
		{"invoke locks nothing", several, spec.Step{Name: "s", Use: "lambda-invoke", Lambda: &spec.LambdaStep{Functions: []string{"orders-a"}}}, nil},
		{"one function: deploy keeps its lock", &spec.LambdaBlock{Function: "orders-a", Region: "eu-central-1"}, spec.Step{Name: "s", Use: "lambda-deploy", From: "s3://builds/orders.zip"}, []string{lambdaLock("orders-a")}},
		{"one function: alias", &spec.LambdaBlock{Function: "orders-a", Region: "eu-central-1"}, spec.Step{Name: "s", Use: spec.ActionLambdaAlias, Alias: "live", Lambda: &spec.LambdaStep{To: &spec.LambdaTarget{Alias: "staging"}}}, []string{lambdaLock("orders-a")}},
		{"one function: check", &spec.LambdaBlock{Function: "orders-a", Region: "eu-central-1"}, spec.Step{Name: "s", Use: spec.ActionLambdaCheck, Lambda: &spec.LambdaStep{Check: &spec.LambdaCheck{Alarms: []string{"a"}}}}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			job, inv, sel := lambdaStepsFixture(tc.block, tc.step)
			built, problems := Build(job, inv, "dev", sel)
			if len(problems) > 0 {
				t.Fatalf("problems: %v", problems)
			}
			if got := lambdaLocksOf(t, built, "s"); !slices.Equal(got, tc.want) {
				t.Errorf("step locks = %v, want %v", got, tc.want)
			}
			for _, lock := range tc.want {
				if !slices.Contains(built.Resources, lock) {
					t.Errorf("resources %v lack %q", built.Resources, lock)
				}
			}
			if len(tc.want) == 0 && len(built.Resources) != 0 {
				t.Errorf("a step that changes nothing locked %v", built.Resources)
			}
		})
	}
}

// A function: block locks exactly what LockResource always returned.
func TestTheLockOfASingleFunctionBlockIsUnchanged(t *testing.T) {
	block := &spec.LambdaBlock{Function: "orders-handler-dev", Region: "eu-central-1"}
	job, inv, sel := lambdaStepsFixture(block, spec.Step{Name: "s", Use: "lambda-deploy", From: "s3://builds/orders.zip"})
	built, problems := Build(job, inv, "dev", sel)
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	want := "lambda:" + testAccount + ":eu-central-1:orders-handler-dev"
	if block.LockResource(testAccount) != want || !slices.Equal(built.Resources, []string{want}) {
		t.Errorf("lock = %q, resources = %v, want %q", block.LockResource(testAccount), built.Resources, want)
	}
}
