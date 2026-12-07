package rdsaction

import (
	"strconv"
	"strings"
	"testing"
	"time"

	rdstypes "github.com/aws/aws-sdk-go-v2/service/rds/types"

	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/steps/rdsfake"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

// snapName is the fixed name of the snapshot of a database in the fixture's run.
func snapName(id string) string { return resolve.SnapshotName(runID, id) }

// availableAfter makes the snapshots of the databases available when the leg
// has slept n times, as RDS finishes them while the leg waits.
func (f *fixture) availableAfter(n int, kind string, ids ...string) {
	f.afterSleeps(n, func() {
		for _, id := range ids {
			f.rds.SetSnapshotStatus(kind, snapName(id), "available")
		}
	})
}

// createCalls are the snapshot create calls as "API snapshot-name", in call order.
func (f *fixture) createCalls() []string {
	var out []string
	for _, call := range f.rds.Calls() {
		if call.API == "CreateDBSnapshot" || call.API == "CreateDBClusterSnapshot" {
			out = append(out, call.API+" "+call.ID)
		}
	}
	return out
}

// thisRunsSnapshot is a snapshot of the database as an earlier try of this leg would have left it.
func thisRunsSnapshot(kind, id, status string) rdsfake.SnapshotSpec {
	return rdsfake.SnapshotSpec{Name: snapName(id), Kind: kind, Source: id, Status: status,
		Tags: map[string]string{resolve.TagRun: strconv.Itoa(runID)}}
}

// --- success ------------------------------------------------------------------------

func TestASnapshotOfOneInstanceIsTakenWithTheRunsTagsAndGivenAsTheOutput(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.availableAfter(1, inst, "orders-1")
	out := f.run("snapshot")
	f.want(out, "succeeded")
	if got := strings.Join(f.createCalls(), ","); got != "CreateDBSnapshot "+snapName("orders-1") {
		t.Errorf("create calls = %s", got)
	}
	snap, ok := f.rds.Snapshot(inst, snapName("orders-1"))
	if !ok || snap.Source != "orders-1" {
		t.Fatalf("snapshot = %+v, %v", snap, ok)
	}
	wantTags := map[string]string{
		resolve.TagRun: strconv.Itoa(runID), resolve.TagJob: "", resolve.TagStep: "the-step", resolve.TagService: "orders",
	}
	for key, want := range wantTags {
		if got, present := snap.Tags[key]; !present || got != want {
			t.Errorf("tag %s = %q (present %v), want %q", key, got, present, want)
		}
	}
	if got := out.Outputs["snapshot"]; got != snapName("orders-1") || len(out.Outputs) != 1 {
		t.Errorf("outputs = %v", out.Outputs)
	}
	if string(out.Result) != `{"databases":1}` {
		t.Errorf("result = %s", out.Result)
	}
	f.noRestorableOps()
	if keys := f.env.DoKeys(); len(keys) != 1 || keys[0] != "create-snapshot:5001:instance:orders-1" {
		t.Errorf("Do keys = %v", keys)
	}
}

func TestAClusterIsSnapshottedAsAClusterAndItsMembersNever(t *testing.T) {
	f := newFixture(t)
	f.cluster("orders", "available")
	f.rds.AddInstance(rdsfake.InstanceSpec{ID: "orders-1", Cluster: "orders", Tags: selectorTags})
	f.rds.AddInstance(rdsfake.InstanceSpec{ID: "orders-2", Cluster: "orders", Tags: selectorTags})
	f.availableAfter(1, clus, "orders")
	out := f.run("snapshot")
	f.want(out, "succeeded")
	if got := strings.Join(f.createCalls(), ","); got != "CreateDBClusterSnapshot "+snapName("orders") {
		t.Errorf("create calls = %s", got)
	}
	snap, ok := f.rds.Snapshot(clus, snapName("orders"))
	if !ok || snap.Source != "orders" || snap.Tags[resolve.TagRun] != strconv.Itoa(runID) {
		t.Errorf("cluster snapshot = %+v, %v", snap, ok)
	}
	for _, member := range []string{"orders-1", "orders-2"} {
		if _, ok := f.rds.Snapshot(inst, snapName(member)); ok {
			t.Errorf("member %s was snapshotted by itself", member)
		}
	}
	if out.Outputs["snapshot"] != snapName("orders") {
		t.Errorf("outputs = %v", out.Outputs)
	}
}

func TestSeveralDatabasesAreCalledInIdentifierOrderAndTheOutputKeepsThatOrder(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-c", "available")
	f.cluster("orders-a", "available")
	f.instance("orders-b", "available")
	f.availableAfter(1, inst, "orders-b", "orders-c")
	f.afterSleeps(1, func() {
		f.rds.SetSnapshotStatus(inst, snapName("orders-b"), "available")
		f.rds.SetSnapshotStatus(inst, snapName("orders-c"), "available")
		f.rds.SetSnapshotStatus(clus, snapName("orders-a"), "available")
	})
	out := f.run("snapshot")
	f.want(out, "succeeded")
	want := "CreateDBClusterSnapshot " + snapName("orders-a") + ",CreateDBSnapshot " + snapName("orders-b") + ",CreateDBSnapshot " + snapName("orders-c")
	if got := strings.Join(f.createCalls(), ","); got != want {
		t.Errorf("create calls = %s\nwant %s", got, want)
	}
	if want := snapName("orders-a") + "," + snapName("orders-b") + "," + snapName("orders-c"); out.Outputs["snapshot"] != want {
		t.Errorf("snapshot output = %q, want %q", out.Outputs["snapshot"], want)
	}
	if string(out.Result) != `{"databases":3}` {
		t.Errorf("result = %s", out.Result)
	}
}

// Review focus 6: ten names fit the limit of an output.
func TestTheOutputOfTenDatabasesStaysWithin1024Characters(t *testing.T) {
	f := newFixture(t)
	var ids []string
	for i := 0; i < 10; i++ {
		id := strings.Repeat(string(rune('a'+i)), 63) // the longest identifier RDS allows
		ids = append(ids, id)
		f.instance(id, "available")
	}
	f.availableAfter(1, inst, ids...)
	out := f.run("snapshot")
	f.want(out, "succeeded")
	if n := len(out.Outputs["snapshot"]); n == 0 || n > 1024 {
		t.Errorf("output is %d characters, want 1 to 1024", n)
	}
	if got := strings.Count(out.Outputs["snapshot"], ",") + 1; got != 10 {
		t.Errorf("%d names in the output, want 10", got)
	}
}

// --- never twice ----------------------------------------------------------------------

// Review focus 1: the name is looked up before a create, and this run's snapshot is not made again.
func TestASnapshotThisRunAlreadyMadeIsFoundBeforeCreateAndNotMadeAgain(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.rds.AddSnapshot(thisRunsSnapshot(inst, "orders-1", "creating"))
	f.availableAfter(1, inst, "orders-1")
	out := f.run("snapshot")
	f.want(out, "succeeded")
	if calls := f.createCalls(); len(calls) != 0 {
		t.Errorf("a snapshot was created again: %v", calls)
	}
	if out.Outputs["snapshot"] != snapName("orders-1") {
		t.Errorf("outputs = %v", out.Outputs)
	}
}

func TestEveryCreateIsPrecededByALookupOfTheName(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.availableAfter(1, inst, "orders-1")
	f.want(f.run("snapshot"), "succeeded")
	calls := f.rds.Calls()
	create := -1
	for i, c := range calls {
		if c.API == "CreateDBSnapshot" {
			create = i
			break
		}
	}
	looked := false
	for _, c := range calls[:max(create, 0)] {
		looked = looked || (c.API == "DescribeDBSnapshots" && c.ID == snapName("orders-1"))
	}
	if create < 1 || !looked {
		t.Errorf("no lookup of the name came before the create: %v", calls)
	}
}

func TestAnUnansweredCreateThatAWSMadeIsFoundByNameOnTheNextAttemptAndNotMadeAgain(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.rds.FailNext("CreateDBSnapshot", errDropped)
	out := f.run("snapshot")
	f.want(out, "unknown")
	f.noRawAWSText(out)
	if out.Outputs != nil {
		t.Errorf("an unknown leg gave outputs: %v", out.Outputs)
	}
	// The call had reached AWS although no answer came back.
	f.rds.AddSnapshot(thisRunsSnapshot(inst, "orders-1", "creating"))
	f.availableAfter(1, inst, "orders-1")
	f.env.Attempt = 2
	out = f.run("snapshot")
	f.want(out, "succeeded")
	if calls := f.createCalls(); len(calls) != 1 {
		t.Errorf("create calls = %v, want only the unanswered one", calls)
	}
	if out.Outputs["snapshot"] != snapName("orders-1") {
		t.Errorf("outputs = %v", out.Outputs)
	}
}

func TestAnUnansweredCreateThatAWSNeverGotIsMadeOnceMoreAfterTheLookup(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.rds.FailNext("CreateDBSnapshot", errDropped)
	f.want(f.run("snapshot"), "unknown")
	f.availableAfter(1, inst, "orders-1")
	f.env.Attempt = 2
	f.want(f.run("snapshot"), "succeeded")
	if calls := f.createCalls(); len(calls) != 2 {
		t.Errorf("create calls = %v, want the unanswered one and one more", calls)
	}
	if keys := f.env.DoKeys(); keys[len(keys)-1] != "create-snapshot:5001:instance:orders-1:retry-2" {
		t.Errorf("Do keys = %v", keys)
	}
}

func TestAThrottledCreateIsAskedForAgain(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.rds.FailNext("CreateDBSnapshot", refusal(400, "Throttling"))
	f.availableAfter(2, inst, "orders-1")
	f.want(f.run("snapshot"), "succeeded")
	if _, ok := f.rds.Snapshot(inst, snapName("orders-1")); !ok {
		t.Error("no snapshot was made")
	}
}

const takenShort = "snapshot name %s is taken by a snapshot this run did not make"

func TestANameTakenBySomethingThisRunDidNotMakeFailsAndIsNeverReused(t *testing.T) {
	other := map[string]rdsfake.SnapshotSpec{
		"another run":        {Name: snapName("orders-1"), Kind: inst, Source: "orders-1", Tags: map[string]string{resolve.TagRun: "7"}},
		"no tags":            {Name: snapName("orders-1"), Kind: inst, Source: "orders-1"},
		"another database":   {Name: snapName("orders-1"), Kind: inst, Source: "orders-2", Tags: map[string]string{resolve.TagRun: strconv.Itoa(runID)}},
		"this run's tag off": {Name: snapName("orders-1"), Kind: inst, Source: "orders-1", Tags: map[string]string{resolve.TagRun: strconv.Itoa(runID) + "0"}},
	}
	for name, snap := range other {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.instance("orders-1", "available")
			f.rds.AddSnapshot(snap)
			out := f.run("snapshot")
			f.want(out, "failed")
			if want := strings.Replace(takenShort, "%s", snapName("orders-1"), 1); out.FailureShort != want {
				t.Errorf("FailureShort = %q, want %q", out.FailureShort, want)
			}
			if calls := f.createCalls(); len(calls) != 0 {
				t.Errorf("a create was called for a taken name: %v", calls)
			}
			if out.Outputs != nil {
				t.Errorf("a failed leg gave outputs: %v", out.Outputs)
			}
			if got, _ := f.rds.Snapshot(inst, snapName("orders-1")); got.Source != snap.Source || len(got.Tags) != len(snap.Tags) {
				t.Errorf("the taken snapshot was changed: %+v", got)
			}
		})
	}
}

func TestATakenClusterSnapshotNameFailsLikeAnInstanceOne(t *testing.T) {
	f := newFixture(t)
	f.cluster("orders", "available")
	f.rds.AddSnapshot(rdsfake.SnapshotSpec{Name: snapName("orders"), Kind: clus, Source: "orders"})
	out := f.run("snapshot")
	f.want(out, "failed")
	if out.FailureShort != strings.Replace(takenShort, "%s", snapName("orders"), 1) {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
	if calls := f.createCalls(); len(calls) != 0 {
		t.Errorf("create calls = %v", calls)
	}
}

// A snapshot that appears between the lookup and the create makes the create say AlreadyExists;
// that is settled by looking at the name again. The first lookup is made to miss it.
func TestAlreadyExistsOnCreateIsSettledByLookingAtTheSnapshot(t *testing.T) {
	notFound := func() error { return &rdstypes.DBSnapshotNotFoundFault{} }
	t.Run("it is this run's", func(t *testing.T) {
		f := newFixture(t)
		f.instance("orders-1", "available")
		f.rds.AddSnapshot(thisRunsSnapshot(inst, "orders-1", "creating"))
		f.rds.FailNext("DescribeDBSnapshots", notFound())
		f.availableAfter(1, inst, "orders-1")
		out := f.run("snapshot")
		f.want(out, "succeeded")
		if calls := f.createCalls(); len(calls) != 1 {
			t.Errorf("create calls = %v", calls)
		}
		if out.Outputs["snapshot"] != snapName("orders-1") {
			t.Errorf("outputs = %v", out.Outputs)
		}
	})
	t.Run("it is not", func(t *testing.T) {
		f := newFixture(t)
		f.instance("orders-1", "available")
		f.rds.AddSnapshot(rdsfake.SnapshotSpec{Name: snapName("orders-1"), Kind: inst, Source: "orders-1", Tags: map[string]string{resolve.TagRun: "7"}})
		f.rds.FailNext("DescribeDBSnapshots", notFound())
		out := f.run("snapshot")
		f.want(out, "failed")
		if want := strings.Replace(takenShort, "%s", snapName("orders-1"), 1); out.FailureShort != want {
			t.Errorf("FailureShort = %q, want %q", out.FailureShort, want)
		}
		if out.Outputs != nil {
			t.Errorf("outputs = %v", out.Outputs)
		}
		if got, _ := f.rds.Snapshot(inst, snapName("orders-1")); got.Tags[resolve.TagRun] != "7" {
			t.Errorf("the other run's snapshot was changed: %+v", got)
		}
	})
	t.Run("cluster, this run's", func(t *testing.T) {
		f := newFixture(t)
		f.cluster("orders", "available")
		f.rds.AddSnapshot(thisRunsSnapshot(clus, "orders", "creating"))
		f.rds.FailNext("DescribeDBClusterSnapshots", &rdstypes.DBClusterSnapshotNotFoundFault{})
		f.availableAfter(1, clus, "orders")
		f.want(f.run("snapshot"), "succeeded")
	})
}

// --- waiting ---------------------------------------------------------------------------

func TestAFailedSnapshotFailsTheLegWithoutOutputs(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.afterSleeps(1, func() { f.rds.SetSnapshotStatus(inst, snapName("orders-1"), "failed") })
	out := f.run("snapshot")
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, snapName("orders-1")) || !strings.Contains(out.FailureShort, "failed") {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
	if out.Outputs != nil {
		t.Errorf("a failed leg gave outputs: %v", out.Outputs)
	}
}

func TestASnapshotThatDisappearsFailsTheLeg(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.afterSleeps(1, func() { f.rds.RemoveSnapshot(inst, snapName("orders-1")) })
	out := f.run("snapshot")
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, snapName("orders-1")) || !strings.Contains(out.FailureShort, "disappeared") {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
	if out.Outputs != nil {
		t.Errorf("outputs = %v", out.Outputs)
	}
}

func TestOneOfSeveralSnapshotsFailingFailsTheLegAndGivesNoOutputs(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.instance("orders-2", "available")
	f.afterSleeps(1, func() {
		f.rds.SetSnapshotStatus(inst, snapName("orders-1"), "available")
		f.rds.SetSnapshotStatus(inst, snapName("orders-2"), "failed")
	})
	out := f.run("snapshot")
	f.want(out, "failed")
	if out.Outputs != nil {
		t.Errorf("outputs = %v", out.Outputs)
	}
}

func TestASnapshotStillCreatingAtTheTimeoutFailsAndSaysItGoesOnInAWS(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.timeout = 10 * time.Minute
	out := f.run("snapshot")
	f.want(out, "failed")
	if want := "snapshot " + snapName("orders-1") + " is still creating after 10m0s"; out.FailureShort != want {
		t.Errorf("FailureShort = %q, want %q", out.FailureShort, want)
	}
	if !strings.Contains(f.log(), "goes on in AWS") {
		t.Errorf("the log does not say the snapshot goes on in AWS:\n%s", f.log())
	}
	if out.Outputs != nil {
		t.Errorf("outputs = %v", out.Outputs)
	}
	if elapsed := f.clock.Now().Sub(t0); elapsed < 10*time.Minute || elapsed > 11*time.Minute {
		t.Errorf("gave up after %s", elapsed)
	}
}

func TestTheDefaultTimeoutOfASnapshotIsAnHour(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	out := f.run("snapshot")
	f.want(out, "failed")
	if want := "snapshot " + snapName("orders-1") + " is still creating after 1h0m0s"; out.FailureShort != want {
		t.Errorf("FailureShort = %q, want %q", out.FailureShort, want)
	}
}

// Review focus 3: the timeout counts from the leg's start, also after a takeover.
func TestTheTimeoutCountsFromTheLegsStartAcrossATakeover(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.rds.AddSnapshot(thisRunsSnapshot(inst, "orders-1", "creating"))
	started := t0.Add(-59 * time.Minute)
	f.startedAt = &started
	f.env.Attempt = 2
	f.want(f.run("snapshot"), "failed")
	if elapsed := f.clock.Now().Sub(t0); elapsed > 2*time.Minute {
		t.Errorf("waited %s more, the hour began 59 minutes ago", elapsed)
	}
}

func TestACancelBeforeAnyCallEndsCancelledAndCallsNothing(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.env.Cancel = true
	out := f.run("snapshot")
	f.want(out, "cancelled")
	if calls := f.createCalls(); len(calls) != 0 {
		t.Errorf("create calls = %v", calls)
	}
	if out.Outputs != nil {
		t.Errorf("outputs = %v", out.Outputs)
	}
}

func TestACancelAfterTheFirstCallFinishesTheWait(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.env.AfterDo = func(e *runnertest.Env) { e.SetCancel(true) }
	f.availableAfter(2, inst, "orders-1")
	out := f.run("snapshot")
	f.want(out, "succeeded")
	if out.Outputs["snapshot"] != snapName("orders-1") {
		t.Errorf("outputs = %v", out.Outputs)
	}
	if !strings.Contains(f.log(), "cancel was requested") {
		t.Errorf("the cancel was not noted:\n%s", f.log())
	}
}

// --- failing part way ------------------------------------------------------------------

// Review focus 4: the short reason counts what was done.
func TestARefusedCreatePartWayFailsAndCountsTheSnapshotsAlreadyTaken(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.instance("orders-2", "available")
	f.instance("orders-3", "available")
	armed := false
	f.env.AfterDo = func(*runnertest.Env) {
		if len(f.createCalls()) == 1 && !armed {
			armed = true
			f.rds.FailNext("CreateDBSnapshot", refusal(400, "InvalidDBInstanceState"))
		}
	}
	out := f.run("snapshot")
	f.want(out, "failed")
	want := "InvalidDBInstanceState on rds:CreateDBSnapshot for orders-2; 1 of 3 databases were already snapshotted by this step"
	if out.FailureShort != want {
		t.Errorf("FailureShort = %q, want %q", out.FailureShort, want)
	}
	if got := strings.Join(f.createCalls(), ","); strings.Contains(got, snapName("orders-3")) {
		t.Errorf("a create was called after the refusal: %s", got)
	}
	f.noRawAWSText(out)
	if out.Outputs != nil {
		t.Errorf("outputs = %v", out.Outputs)
	}
}

func TestARefusalWhileAnOperationIsIntendedEndsUnknown(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.instance("orders-2", "available")
	f.presetOp("create-snapshot", "create-snapshot:5001:instance:orders-2", "intended", t0)
	f.rds.AddSnapshot(thisRunsSnapshot(inst, "orders-2", "creating"))
	f.rds.FailNext("CreateDBSnapshot", refusal(400, "InvalidDBInstanceState"))
	f.env.Attempt = 2
	out := f.run("snapshot")
	f.want(out, "unknown")
	if out.Outputs != nil {
		t.Errorf("outputs = %v", out.Outputs)
	}
}

func TestATakenNameWhileAnOperationIsIntendedEndsUnknown(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.instance("orders-2", "available")
	f.presetOp("create-snapshot", "create-snapshot:5001:instance:orders-2", "intended", t0)
	f.rds.AddSnapshot(thisRunsSnapshot(inst, "orders-2", "creating"))
	f.rds.AddSnapshot(rdsfake.SnapshotSpec{Name: snapName("orders-1"), Kind: inst, Source: "orders-1"})
	f.env.Attempt = 2
	f.want(f.run("snapshot"), "unknown")
}

func TestOutputsAreOnlyGivenByTheSucceededTry(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.rds.FailNext("CreateDBSnapshot", errDropped)
	if out := f.run("snapshot"); out.Outputs != nil {
		t.Fatalf("the unknown try gave outputs: %v", out.Outputs)
	}
	f.env.Attempt = 2
	f.availableAfter(1, inst, "orders-1")
	out := f.run("snapshot")
	f.want(out, "succeeded")
	if out.Outputs["snapshot"] != snapName("orders-1") {
		t.Errorf("outputs = %v", out.Outputs)
	}
}

// Reads failing for two minutes in a row leave the outcome unknown: the snapshot may be fine.
func TestSnapshotReadsFailingForTwoMinutesEndUnknown(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	armed := false
	f.env.AfterDo = func(*runnertest.Env) {
		if armed {
			return
		}
		armed = true
		for i := 0; i < 60; i++ {
			f.rds.FailNext("DescribeDBSnapshots", refusal(500, "InternalFailure"))
		}
	}
	out := f.run("snapshot")
	f.want(out, "unknown")
	f.noRawAWSText(out)
	if out.Outputs != nil {
		t.Errorf("outputs = %v", out.Outputs)
	}
}

func TestAFailedLookupBeforeAnyCallFailsWithoutCallingCreate(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	f.rds.FailNext("DescribeDBSnapshots", refusal(403, "AccessDenied"))
	out := f.run("snapshot")
	f.want(out, "failed")
	if want := "could not read the snapshot " + snapName("orders-1") + ": AccessDenied"; out.FailureShort != want {
		t.Errorf("FailureShort = %q, want %q", out.FailureShort, want)
	}
	if !strings.Contains(out.FailureDetail, "rds:DescribeDBSnapshots") {
		t.Errorf("FailureDetail = %q", out.FailureDetail)
	}
	if calls := f.createCalls(); len(calls) != 0 {
		t.Errorf("create calls = %v", calls)
	}
}

// --- a busy database is waited for, calling nothing ------------------------------------

// Spec "Run time": a database in a passing state gets no call until it is available.
func TestABusyDatabaseGetsNoSnapshotCallUntilItIsAvailable(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "backing-up")
	f.afterSleeps(3, func() {
		if calls := f.createCalls(); len(calls) != 0 {
			t.Errorf("a create was called while the database was busy: %v", calls)
		}
		f.rds.SetState(inst, "orders-1", "available")
	})
	f.afterSleeps(4, func() { f.rds.SetSnapshotStatus(inst, snapName("orders-1"), "available") })
	out := f.run("snapshot")
	f.want(out, "succeeded")
	if calls := f.createCalls(); len(calls) != 1 {
		t.Errorf("create calls = %v", calls)
	}
	if !strings.Contains(f.log(), "orders-1 is backing-up; waiting for it, nothing is called meanwhile.") {
		t.Errorf("the wait was not logged:\n%s", f.log())
	}
}

func TestABusyClusterIsWaitedForToo(t *testing.T) {
	f := newFixture(t)
	f.cluster("orders", "modifying")
	f.afterSleeps(1, func() { f.rds.SetState(clus, "orders", "available") })
	f.afterSleeps(2, func() { f.rds.SetSnapshotStatus(clus, snapName("orders"), "available") })
	f.want(f.run("snapshot"), "succeeded")
}

func TestADatabaseBusyPastTheTimeoutGetsNoCallAndTheLegSaysSo(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "maintenance")
	f.timeout = 10 * time.Minute
	out := f.run("snapshot")
	f.want(out, "failed")
	if want := "orders-1 is still maintenance after 10m0s; nothing was called for it"; out.FailureShort != want {
		t.Errorf("FailureShort = %q, want %q", out.FailureShort, want)
	}
	if calls := f.createCalls(); len(calls) != 0 {
		t.Errorf("create calls = %v", calls)
	}
	if out.Outputs != nil {
		t.Errorf("outputs = %v", out.Outputs)
	}
}

func TestADatabaseThatTurnsUnusableWhileWaitedForFailsTheLeg(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "modifying")
	f.afterSleeps(1, func() { f.rds.SetState(inst, "orders-1", "storage-full") })
	out := f.run("snapshot")
	f.want(out, "failed")
	if out.FailureShort != "orders-1 is storage-full" {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
	if calls := f.createCalls(); len(calls) != 0 {
		t.Errorf("create calls = %v", calls)
	}
}

// No new create once the deadline has passed, whatever the database's state.
func TestNoSnapshotIsCreatedOnceTheTimeoutHasPassed(t *testing.T) {
	f := newFixture(t)
	f.instance("orders-1", "available")
	started := t0.Add(-2 * time.Hour)
	f.startedAt = &started
	out := f.run("snapshot")
	f.want(out, "failed")
	if calls := f.createCalls(); len(calls) != 0 {
		t.Errorf("create calls = %v", calls)
	}
	if !strings.Contains(out.FailureShort, "orders-1 is still available after 1h0m0s") {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
}
