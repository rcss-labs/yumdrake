package engine

import (
	"testing"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// viewOfStepsChanging builds a running run in account "own" whose steps change
// the given accounts; each step has one pending leg.
func viewOfStepsChanging(changed ...[]string) View {
	var steps []store.RunStep
	legs := withRevalidated()
	for i, accounts := range changed {
		id := int64(10 + i)
		steps = append(steps, store.RunStep{ID: id, Name: string(rune('a' + i)), Position: i, ChangedAccounts: accounts})
		legs = append(legs, stepLeg(100+int64(i), id, "s", "pending"))
	}
	r := run("running")
	r.AWSAccount, r.Environment = "own", "env"
	return View{Run: r, LocksHeld: true, Steps: steps, Legs: legs}
}

func TestALegThatChangesAnotherAccountCountsAgainstItsLimit(t *testing.T) {
	v := viewOfStepsChanging([]string{"other"}, []string{"other"})
	v.Limits = Limits{PerAccount: 2}
	// the run's own first leg takes the last unit of the other account
	v.RunningInOtherAccounts = map[string]int{"other": 1}
	wantIDs(t, "QueueLegs", Decide(v).QueueLegs, 100)

	// two legs of this run on the other account fill its limit of 2
	v.RunningInOtherAccounts = map[string]int{"other": 0}
	v.Legs = append(v.Legs, stepLeg(200, 10, "t", "running"))
	wantIDs(t, "QueueLegs with an own leg already there", Decide(v).QueueLegs, 100)

	// the own limit of 3 has room, so only the other account's count can hold
	// the second ready leg back: the own running leg counts there too
	v = viewOfStepsChanging([]string{"other"})
	v.Limits = Limits{PerAccount: 3}
	v.RunningInOtherAccounts = map[string]int{"other": 1}
	v.Legs = append(v.Legs, stepLeg(200, 10, "t", "running"), stepLeg(300, 10, "t", "pending"))
	wantIDs(t, "QueueLegs with an own leg running in the other account", Decide(v).QueueLegs, 100)
}

func TestOtherRunsChangingThisAccountCountAgainstItsLimit(t *testing.T) {
	v := viewOfStepsChanging([]string{"other"})
	v.Limits = Limits{PerAccount: 3}
	v.RunningInOtherAccounts = map[string]int{"other": 3}
	d := Decide(v)
	wantIDs(t, "QueueLegs", d.QueueLegs)
	if d.WaitReason == "" {
		t.Fatalf("the run waits for room in the other account and says so, got %+v", d)
	}
}

func TestALegBlockedOnlyByAnotherAccountDoesNotHoldBackLegsThatNeedNothingThere(t *testing.T) {
	v := viewOfStepsChanging([]string{"other"}, nil)
	v.Limits = Limits{PerAccount: 3}
	v.RunningInOtherAccounts = map[string]int{"other": 3}
	d := Decide(v)
	wantIDs(t, "QueueLegs", d.QueueLegs, 101)
	if d.WaitReason != "" {
		t.Fatalf("a leg is queued, so no wait reason is set, got %q", d.WaitReason)
	}
}

func TestTheOwnAccountFullHoldsBackEveryLeg(t *testing.T) {
	v := viewOfStepsChanging([]string{"other"}, nil)
	v.Limits = Limits{PerAccount: 3}
	v.RunningInAccount = 3
	wantIDs(t, "QueueLegs", Decide(v).QueueLegs)
}

func TestACapacityReasonNamesTheAccountThatIsFull(t *testing.T) {
	v := viewOfStepsChanging([]string{"other"})
	v.Limits = Limits{PerAccount: 1}
	v.RunningInOtherAccounts = map[string]int{"other": 1}
	if got, want := Decide(v).WaitReason, "waiting for capacity in AWS account other"; got != want {
		t.Fatalf("WaitReason = %q, want %q", got, want)
	}
	v = viewOfStepsChanging(nil)
	v.Limits = Limits{PerAccount: 1}
	v.RunningInAccount = 1
	if got, want := Decide(v).WaitReason, "waiting for capacity in env"; got != want {
		t.Fatalf("WaitReason = %q, want %q", got, want)
	}
}
