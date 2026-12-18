//go:build integration

package store

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// A leg counts against its run's own account and against every account its
// step changes, so a run that only reaches into an account still takes room there.
func TestActiveLegsOfOtherRunsCountsEveryAccountAStepChanges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	unique := time.Now().UnixNano()
	accountA, accountB := fmt.Sprintf("a%d", unique), fmt.Sprintf("b%d", unique)
	environmentA, environmentB := fmt.Sprintf("env-a-%d", unique), fmt.Sprintf("env-b-%d", unique)

	insert := func(environment, account, state string, changed []string, use string) Run {
		run := fx.run("running")
		run.Environment, run.AWSAccount = environment, account
		steps := []RunStep{{Name: "publish", Use: use, GroupID: "g", Needs: []byte(`[]`), ChangedAccounts: changed}}
		zero := int64(0)
		legs := []Leg{{StepID: &zero, Kind: "step", Service: "site", State: state}}
		created, err := InsertRun(ctx, pool, run, steps, legs)
		if err != nil {
			t.Fatalf("InsertRun: %v", err)
		}
		return created
	}
	insert(environmentA, accountA, "running", []string{accountB}, "s3-publish")           // own A, changes B
	insert(environmentB, accountB, "queued", nil, "ecs-deploy")                           // own B
	insert(environmentA, accountA, "succeeded", []string{accountB}, "s3-publish")         // not active
	insert(environmentA, accountA, "running", []string{accountB}, "run-job")              // waits for its child
	insert(environmentB, accountB, "running", nil, "approval")                            // waits for people
	asking := insert(environmentB, accountB, "pending", []string{accountA}, "s3-publish") // the run that asks

	inEnv, byAccount, err := ActiveLegsOfOtherRuns(ctx, pool, asking.ID, environmentB, []string{accountA, accountB})
	if err != nil {
		t.Fatal(err)
	}
	if inEnv != 1 || byAccount[accountA] != 1 || byAccount[accountB] != 2 {
		t.Fatalf("inEnv = %d, byAccount = %v, want 1 in the environment, 1 in A and 2 in B (the own-account leg and the leg that changes B)", inEnv, byAccount)
	}
}

func TestRunStepsKeepTheAccountsTheyChange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	steps := []RunStep{
		{Name: "publish", Use: "s3-publish", GroupID: "g", Needs: []byte(`[]`), ChangedAccounts: []string{"111", "222"}},
		{Name: "verify", Use: "verify", GroupID: "g", Position: 1, Needs: []byte(`[]`)},
	}
	created, err := InsertRun(ctx, pool, fx.run("running"), steps, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := StepsOfRun(ctx, pool, created.ID)
	if err != nil || len(got) != 2 {
		t.Fatalf("StepsOfRun = %v (%v)", got, err)
	}
	if fmt.Sprint(got[0].ChangedAccounts) != "[111 222]" || len(got[1].ChangedAccounts) != 0 {
		t.Fatalf("changed accounts = %v and %v", got[0].ChangedAccounts, got[1].ChangedAccounts)
	}
}
