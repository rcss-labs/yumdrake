package route53record

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/route53/types"

	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/steps/route53record/route53recordtest"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	envAccount   = "111122223333"
	zoneAccount  = "666677778888"
	zoneID       = "Z0123456789ABCDEFGHIJ"
	recordName   = "app.example.com"
	runNumber    = 77
	tookTheBatch = "Route 53 took the change; whether every DNS server has it yet could not be watched."
)

// clock is a virtual clock: Sleep moves time forward and records the wait.
type clock struct {
	now    time.Time
	sleeps []time.Duration
}

func (c *clock) Now() time.Time { return c.now }
func (c *clock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.sleeps = append(c.sleeps, d)
	c.now = c.now.Add(d)
	return nil
}

func i64(v int64) *int64 { return &v }

// weighted is a weighted A record of the sample set. Its name carries a trailing
// dot and upper case, the way Route 53 may return it.
func weighted(id string, weight int64, address string) types.ResourceRecordSet {
	rrs := types.ResourceRecordSet{
		Name: aws.String("App.Example.com."), Type: types.RRTypeA, SetIdentifier: aws.String(id),
		Weight: aws.Int64(weight), TTL: aws.Int64(60),
		ResourceRecords: []types.ResourceRecord{{Value: aws.String(address)}, {Value: aws.String("10.9.9.9")}},
	}
	if id == "blue" {
		rrs.HealthCheckId = aws.String("hc-1")
	}
	return rrs
}

func pin(rrs types.ResourceRecordSet) manifest.Route53Record {
	rec, _ := fromSDK(rrs)
	return rec
}

func withWeight(rec manifest.Route53Record, weight int64) manifest.Route53Record {
	rec.Weight = i64(weight)
	return rec
}

type fixture struct {
	t     *testing.T
	r53   *route53recordtest.Fake
	env   *runnertest.Env
	clock *clock
	plan  manifest.StepPlan
	// original is the zone as it was first.
	original []types.ResourceRecordSet
	restore  bool
	timeout  time.Duration
	asked    []string
	adjust   func(*Deps)
}

// newFixture is a weighted set blue 100, green 0, canary 0 and a step that shifts blue to 0 and green to 100.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, r53: route53recordtest.New(), env: &runnertest.Env{Attempt: 1}, clock: &clock{now: time.Unix(1_700_000_000, 0)}}
	f.original = []types.ResourceRecordSet{
		weighted("blue", 100, "10.0.0.1"), weighted("green", 0, "10.0.0.2"), weighted("canary", 0, "10.0.0.3"),
		{Name: aws.String("other.example.com."), Type: types.RRTypeA, TTL: aws.Int64(300), ResourceRecords: []types.ResourceRecord{{Value: aws.String("10.5.5.5")}}},
		{Name: aws.String("app.example.com."), Type: types.RRTypeAaaa, TTL: aws.Int64(300), ResourceRecords: []types.ResourceRecord{{Value: aws.String("::1")}}},
	}
	f.r53.Add(zoneID, f.original...)
	blue, green := pin(weighted("blue", 100, "10.0.0.1")), pin(weighted("green", 0, "10.0.0.2"))
	f.plan = manifest.StepPlan{Name: "shift-dns", Use: "route53-record", Route53: &manifest.PlannedRecord{
		Zone: zoneID, ZoneName: "example.com", Account: zoneAccount, Name: recordName, Type: "A", Mode: "weights",
		Changes: []manifest.RecordChange{
			{Before: blue, After: withWeight(blue, 0)},
			{Before: green, After: withWeight(green, 100)},
		},
		SetIdentifiers: []string{"blue", "canary", "green"},
		Others:         []manifest.RecordWeight{{SetIdentifier: "canary", Weight: 0}},
	}}
	return f
}

const (
	aliasOld = "blue-1.eu-central-1.elb.amazonaws.com."
	aliasNew = "green-2.eu-central-1.elb.amazonaws.com"
)

func aliasRecord(target string, evaluate bool) types.ResourceRecordSet {
	return types.ResourceRecordSet{
		Name: aws.String("app.example.com."), Type: types.RRTypeA,
		AliasTarget: &types.AliasTarget{DNSName: aws.String(target), HostedZoneId: aws.String("Z215JYRZR1TBD5"), EvaluateTargetHealth: evaluate},
	}
}

// newAliasFixture is a simple alias record that the step points at another load balancer.
func newAliasFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	f.r53 = route53recordtest.New()
	f.original = []types.ResourceRecordSet{aliasRecord(aliasOld, true)}
	f.r53.Add(zoneID, f.original...)
	before := pin(aliasRecord(aliasOld, true))
	after := before
	after.AliasTarget = &manifest.Route53Alias{DNSName: aliasNew, HostedZoneID: "Z215JYRZR1TBD5", EvaluateTargetHealth: true}
	f.plan.Route53 = &manifest.PlannedRecord{
		Zone: zoneID, Account: zoneAccount, Name: recordName, Type: "A", Mode: "alias",
		Changes: []manifest.RecordChange{{Before: before, After: after}},
	}
	return f
}

// newRestoreFixture is the restore of a run that shifted the sample set to green: the zone holds what the
// run left and the restore puts back blue 100.
func newRestoreFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	f.restore = true
	f.r53.Replace(zoneID, weighted("blue", 0, "10.0.0.1"))
	f.r53.Replace(zoneID, weighted("green", 100, "10.0.0.2"))
	blueLeft, greenLeft := withWeight(pin(weighted("blue", 100, "10.0.0.1")), 0), withWeight(pin(weighted("green", 0, "10.0.0.2")), 100)
	f.plan = manifest.StepPlan{Name: "restore-route53-record-shift-dns", Use: "restore-route53-record",
		RestoreRoute53: &manifest.RestoreRoute53Source{SourceRun: 40, SourceStep: "shift-dns"},
		Route53: &manifest.PlannedRecord{
			Zone: zoneID, Account: zoneAccount, Name: recordName, Type: "A", Mode: "weights",
			Changes: []manifest.RecordChange{
				{Before: blueLeft, After: withWeight(blueLeft, 100)},
				{Before: greenLeft, After: withWeight(greenLeft, 0)},
			},
			SetIdentifiers: []string{"blue", "canary", "green"},
			Others:         []manifest.RecordWeight{{SetIdentifier: "canary", Weight: 0}},
		}}
	return f
}

func (f *fixture) deps() Deps {
	d := Deps{
		AWS: func(_ context.Context, account, region, session string) (aws.Config, error) {
			f.asked = append(f.asked, account+" "+region)
			if !strings.HasPrefix(session, "yumdrake-runner-run-") {
				f.t.Errorf("session %q", session)
			}
			return aws.Config{AppID: account, Region: region}, nil
		},
		API:            func(aws.Config) API { return f.r53 },
		Clock:          f.clock,
		PollEvery:      5 * time.Second,
		DefaultTimeout: 10 * time.Minute,
	}
	if f.adjust != nil {
		f.adjust(&d)
	}
	return d
}

func (f *fixture) run(legID int64) queue.Outcome {
	f.t.Helper()
	raw, err := json.Marshal(manifest.Manifest{ID: "m1", RunID: runNumber, AWSAccount: envAccount, Services: []manifest.Service{{Name: "web", Group: "g", Steps: []manifest.StepPlan{f.plan}}}})
	if err != nil {
		f.t.Fatal(err)
	}
	task := queue.Claimed{
		Leg:  store.Leg{ID: legID, RunID: runNumber, Kind: "step", Service: "web", Attempt: f.env.Attempt},
		Run:  store.Run{ID: runNumber, AWSAccount: envAccount, Manifest: raw},
		Step: &store.RunStep{Name: f.plan.Name, Use: f.plan.Use, Timeout: f.timeout},
	}
	if f.restore {
		return NewRestore(f.deps()).Execute(context.Background(), f.env, task)
	}
	return New(f.deps()).Execute(context.Background(), f.env, task)
}

func (f *fixture) want(out queue.Outcome, state string) {
	f.t.Helper()
	if out.State != state {
		f.t.Fatalf("outcome = %q %q (%s), want %q\n%s", out.State, out.FailureShort, out.FailureDetail, state, f.log())
	}
}

func (f *fixture) log() string {
	var b strings.Builder
	for _, l := range f.env.Lines() {
		b.WriteString(l.Level + ": " + l.Text + "\n")
	}
	return b.String()
}

func (f *fixture) noRawText(out queue.Outcome) {
	f.t.Helper()
	if all := out.FailureShort + out.FailureDetail + f.log(); strings.Contains(all, "secret detail") {
		f.t.Errorf("an AWS message leaked:\n%s %s\n%s", out.FailureShort, out.FailureDetail, f.log())
	}
}

func (f *fixture) result(out queue.Outcome) Result {
	f.t.Helper()
	var res Result
	if err := json.Unmarshal(out.Result, &res); err != nil {
		f.t.Fatalf("result %s: %v", out.Result, err)
	}
	return res
}

// zoneIs says the zone holds exactly want (as a set of records, byte for byte).
func (f *fixture) zoneIs(want ...types.ResourceRecordSet) {
	f.t.Helper()
	got := f.r53.Records(zoneID)
	scratch := route53recordtest.New()
	scratch.Add("scratch", want...)
	wanted := scratch.Records("scratch")
	if len(got) != len(wanted) {
		f.t.Fatalf("zone has %d records, want %d", len(got), len(wanted))
	}
	for i := range got {
		if route53recordtest.Bytes(got[i]) != route53recordtest.Bytes(wanted[i]) {
			f.t.Errorf("record %d:\n got %s\nwant %s", i, route53recordtest.Bytes(got[i]), route53recordtest.Bytes(wanted[i]))
		}
	}
}

// shifted is the original zone with blue at 0 and green at 100 and nothing else different.
func (f *fixture) shifted() []types.ResourceRecordSet {
	out := make([]types.ResourceRecordSet, len(f.original))
	copy(out, f.original)
	out[0], out[1] = weighted("blue", 0, "10.0.0.1"), weighted("green", 100, "10.0.0.2")
	return out
}

func (f *fixture) sentActions() []string {
	var out []string
	for _, b := range f.r53.Batches() {
		for _, c := range b.Changes {
			out = append(out, c.Action)
		}
	}
	return out
}

// --- Review focus 1 and the batch -------------------------------------------

func TestLegChangesOnlyTheWeightsInOneBatchOfDeleteAndCreate(t *testing.T) {
	f := newFixture(t)
	out := f.run(1)
	f.want(out, "succeeded")
	f.zoneIs(f.shifted()...)
	batches := f.r53.Batches()
	if len(batches) != 1 || !batches[0].Applied {
		t.Fatalf("batches = %+v, want the one that was applied", batches)
	}
	if got := strings.Join(f.sentActions(), " "); got != "DELETE CREATE DELETE CREATE" {
		t.Errorf("actions = %s", got)
	}
	if batches[0].Comment != "yumdrake run #77, step shift-dns" {
		t.Errorf("comment = %q", batches[0].Comment)
	}
	if batches[0].Zone != zoneID {
		t.Errorf("zone = %q", batches[0].Zone)
	}
}

func TestLegSignsInToTheZonesAccountInUsEast1(t *testing.T) {
	f := newFixture(t)
	f.want(f.run(1), "succeeded")
	if len(f.asked) != 1 || f.asked[0] != zoneAccount+" us-east-1" {
		t.Errorf("credentials asked for %v", f.asked)
	}
}

func TestLegRecordsTheChangeRecordOperationWithTheRecordsBeforeAndAfter(t *testing.T) {
	f := newFixture(t)
	f.want(f.run(1), "succeeded")
	ops := f.env.OpsSnapshot()
	if len(ops) != 1 || ops[0].Name != engine.RecordOperations[0] || ops[0].State != "done" {
		t.Fatalf("ops = %+v", ops)
	}
	var intent manifest.RecordChangeIntent
	if err := json.Unmarshal(ops[0].Intent, &intent); err != nil {
		t.Fatal(err)
	}
	want := f.plan.Route53
	if intent.Zone != zoneID || intent.Account != zoneAccount || intent.Name != recordName || intent.Type != "A" || intent.Mode != "weights" {
		t.Errorf("intent = %+v", intent)
	}
	if got, _ := json.Marshal(intent.Changes); string(got) != mustJSON(want.Changes) {
		t.Errorf("intent changes = %s", got)
	}
	var result struct {
		ChangeID string `json:"change_id"`
	}
	if err := json.Unmarshal(ops[0].Result, &result); err != nil || result.ChangeID != "/change/C1" {
		t.Errorf("result = %s (%v)", ops[0].Result, err)
	}
}

func mustJSON(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func TestLegGivesRecordPreviousAndCurrentAsOutputs(t *testing.T) {
	f := newFixture(t)
	out := f.run(1)
	f.want(out, "succeeded")
	want := map[string]string{"record": recordName, "previous": "blue=100,canary=0,green=0", "current": "blue=0,canary=0,green=100"}
	for key, value := range want {
		if out.Outputs[key] != value {
			t.Errorf("output %s = %q, want %q", key, out.Outputs[key], value)
		}
	}
}

func TestLegPointsAnAliasRecordAtTheNewTargetAndChangesNothingElse(t *testing.T) {
	f := newAliasFixture(t)
	out := f.run(1)
	f.want(out, "succeeded")
	want := aliasRecord(aliasNew, true)
	f.zoneIs(want)
	if out.Outputs["previous"] != aliasOld || out.Outputs["current"] != aliasNew {
		t.Errorf("outputs = %v", out.Outputs)
	}
	batch := f.r53.Batches()[0]
	if got := route53recordtest.Bytes(batch.Changes[0].Record); got != route53recordtest.Bytes(aliasRecord(aliasOld, true)) {
		t.Errorf("the DELETE is not the record as read: %s", got)
	}
}

func TestLegWaitsUntilRoute53HasAppliedTheChange(t *testing.T) {
	f := newFixture(t)
	f.r53.PollsToInSync = 2
	f.want(f.run(1), "succeeded")
	if f.r53.Count("GetChange /change/C1") != 3 {
		t.Errorf("polls = %d, want 3", f.r53.Count("GetChange"))
	}
	for _, d := range f.clock.sleeps {
		if d != 5*time.Second {
			t.Errorf("slept %s, want PollEvery", d)
		}
	}
	if len(f.clock.sleeps) != 2 {
		t.Errorf("sleeps = %v", f.clock.sleeps)
	}
}

func TestLegTimesOutWaitingAndSaysTheChangeWasMade(t *testing.T) {
	f := newFixture(t)
	f.r53.PollsToInSync = 1000
	f.timeout = time.Minute
	out := f.run(1)
	f.want(out, "failed")
	if out.FailureShort != "timed out waiting for Route 53 to apply the change" {
		t.Errorf("short = %q", out.FailureShort)
	}
	if !strings.Contains(out.FailureDetail, "not undone") {
		t.Errorf("detail = %q", out.FailureDetail)
	}
	f.zoneIs(f.shifted()...)
}

func TestLegGivesUpOnAGetChangeRefusal(t *testing.T) {
	f := newFixture(t)
	f.r53.ChangeErr = route53recordtest.Refusal(403)
	out := f.run(1)
	f.want(out, "failed")
	f.noRawText(out)
	if !strings.Contains(out.FailureDetail, "REQ-1234") {
		t.Errorf("detail = %q", out.FailureDetail)
	}
}

// --- Guard before the batch (step 1) ----------------------------------------

func TestLegFailsWithoutABatchWhenAChangedRecordIsNotAsThePlanSawIt(t *testing.T) {
	f := newFixture(t)
	other := weighted("blue", 100, "10.0.0.1")
	other.TTL = aws.Int64(30)
	f.r53.Replace(zoneID, other)
	out := f.run(1)
	f.want(out, "failed")
	if out.FailureShort != changedShort {
		t.Errorf("short = %q", out.FailureShort)
	}
	for _, want := range []string{"blue", "TTL 30", "TTL 60"} {
		if !strings.Contains(out.FailureDetail, want) {
			t.Errorf("detail %q lacks %q", out.FailureDetail, want)
		}
	}
	if f.r53.Count("Change") != 0 {
		t.Error("a batch was sent")
	}
}

func TestLegFailsWithoutABatchWhenARecordTheStepDoesNotChangeHasAnotherWeight(t *testing.T) {
	f := newFixture(t)
	f.r53.Replace(zoneID, weighted("canary", 10, "10.0.0.3"))
	out := f.run(1)
	f.want(out, "failed")
	if out.FailureShort != changedShort || !strings.Contains(out.FailureDetail, "canary") || f.r53.Count("Change") != 0 {
		t.Errorf("outcome = %q %q, batches %d", out.FailureShort, out.FailureDetail, f.r53.Count("Change"))
	}
}

func TestLegFailsWithoutABatchWhenTheSetIdentifiersAreNotThePlannedOnes(t *testing.T) {
	f := newFixture(t)
	f.r53.Add(zoneID, weighted("purple", 0, "10.0.0.4"))
	out := f.run(1)
	f.want(out, "failed")
	if out.FailureShort != changedShort || !strings.Contains(out.FailureDetail, "purple") || f.r53.Count("Change") != 0 {
		t.Errorf("outcome = %q %q", out.FailureShort, out.FailureDetail)
	}
}

func TestLegFailsWhenARecordOfThePlannedSetHasAnUnsupportedRoutingSetting(t *testing.T) {
	f := newFixture(t)
	odd := weighted("canary", 0, "10.0.0.3")
	odd.Region = types.ResourceRecordSetRegionEuCentral1
	f.r53.Replace(zoneID, odd)
	out := f.run(1)
	f.want(out, "failed")
	if out.FailureShort != changedShort || f.r53.Count("Change") != 0 {
		t.Errorf("outcome = %q %q", out.FailureShort, out.FailureDetail)
	}
}

func TestLegFailsWhenTheRecordIsGone(t *testing.T) {
	f := newFixture(t)
	f.r53 = route53recordtest.New()
	f.r53.Add(zoneID, types.ResourceRecordSet{Name: aws.String("zzz.example.com."), Type: types.RRTypeA, TTL: aws.Int64(1)})
	out := f.run(1)
	f.want(out, "failed")
	if out.FailureShort != changedShort || f.r53.Count("Change") != 0 {
		t.Errorf("outcome = %q %q", out.FailureShort, out.FailureDetail)
	}
}

func TestLegReadsEveryPageOfTheRecordSet(t *testing.T) {
	f := newFixture(t)
	f.r53.PageSize = 1
	f.want(f.run(1), "succeeded")
	f.zoneIs(f.shifted()...)
}

func TestLegComparesTheRecordNameWithoutCaseAndTrailingDot(t *testing.T) {
	f := newFixture(t)
	f.plan.Route53.Name = "APP.example.com."
	f.want(f.run(1), "succeeded")
}

func TestLegWithARecordTheStepDoesNotNameInAnotherTypeLeavesItAlone(t *testing.T) {
	f := newFixture(t)
	f.want(f.run(1), "succeeded")
	for _, rrs := range f.r53.Records(zoneID) {
		if rrs.Type == types.RRTypeAaaa && aws.ToString(rrs.ResourceRecords[0].Value) != "::1" {
			t.Error("the AAAA record changed")
		}
	}
}

func TestLegWhenTheRecordAlreadyIsAsWantedSendsNothingAndStillGivesOutputs(t *testing.T) {
	f := newFixture(t)
	f.r53.Replace(zoneID, weighted("blue", 0, "10.0.0.1"))
	f.r53.Replace(zoneID, weighted("green", 100, "10.0.0.2"))
	blue, green := pin(weighted("blue", 0, "10.0.0.1")), pin(weighted("green", 100, "10.0.0.2"))
	f.plan.Route53.Changes = []manifest.RecordChange{{Before: blue, After: blue}, {Before: green, After: green}}
	f.plan.Route53.Unchanged = true
	out := f.run(1)
	f.want(out, "succeeded")
	if f.r53.Count("Change") != 0 || len(f.env.OpsSnapshot()) != 0 {
		t.Error("a batch was sent for a record that needed nothing")
	}
	if res := f.result(out); res.Changed {
		t.Errorf("result = %+v", res)
	}
	if out.Outputs["previous"] != "blue=0,canary=0,green=100" || out.Outputs["current"] != out.Outputs["previous"] || out.Outputs["record"] != recordName {
		t.Errorf("outputs = %v", out.Outputs)
	}
}

func TestLegWhenTheRecordAlreadyIsAsWantedButChangedSinceThePlanStillFails(t *testing.T) {
	f := newFixture(t)
	f.plan.Route53.Unchanged = true // the plan said nothing to do; the zone is now different
	f.plan.Route53.Changes = nil
	f.r53.Replace(zoneID, weighted("canary", 25, "10.0.0.3"))
	out := f.run(1)
	f.want(out, "failed")
	if out.FailureShort != changedShort {
		t.Errorf("short = %q", out.FailureShort)
	}
}

func TestLegFailsWhenThePlanHasNoPinForTheStep(t *testing.T) {
	f := newFixture(t)
	f.plan.Route53 = nil
	f.want(f.run(1), "failed")
	f = newFixture(t)
	f.plan.Unreadable = true
	f.want(f.run(1), "failed")
	if f.r53.Count("") != 0 {
		t.Error("AWS was called")
	}
}

func TestLegFailsWhenTheRecordsCannotBeReadWithoutQuotingAwsText(t *testing.T) {
	f := newFixture(t)
	f.r53.ListErr = route53recordtest.Refusal(403)
	out := f.run(1)
	f.want(out, "failed")
	f.noRawText(out)
	if f.r53.Count("Change") != 0 {
		t.Error("a batch was sent")
	}
}

// --- Review focus 2: the guard at the batch -----------------------------------

func TestLegNeverOverwritesARecordChangedBetweenTheReadAndTheBatch(t *testing.T) {
	f := newFixture(t)
	foreign := weighted("blue", 100, "10.0.0.1")
	foreign.TTL = aws.Int64(30)
	f.r53.BeforeBatch = func(r *route53recordtest.Fake) { r.Replace(zoneID, foreign); r.BeforeBatch = nil }
	out := f.run(1)
	f.want(out, "failed")
	if out.FailureShort != changedShort {
		t.Errorf("short = %q (%s)", out.FailureShort, out.FailureDetail)
	}
	f.noRawText(out)
	want := f.shifted()[:0:0]
	want = append(want, foreign, weighted("green", 0, "10.0.0.2"), weighted("canary", 0, "10.0.0.3"), f.original[3], f.original[4])
	f.zoneIs(want...)
	if len(f.r53.Batches()) != 1 || f.r53.Batches()[0].Applied {
		t.Errorf("batches = %+v", f.r53.Batches())
	}
}

func TestLegAnInvalidBatchWithTheRecordsAsPlannedFailsWithCodeAndRequestId(t *testing.T) {
	f := newFixture(t)
	f.r53.BatchErrs = []error{&route53recordtest.APIError{Code: "InvalidChangeBatch", Status: 400}}
	out := f.run(1)
	f.want(out, "failed")
	if out.FailureShort != "Route 53 refused the change" {
		t.Errorf("short = %q", out.FailureShort)
	}
	if !strings.Contains(out.FailureDetail, "InvalidChangeBatch") {
		t.Errorf("detail = %q", out.FailureDetail)
	}
	f.noRawText(out)
	if f.r53.Count("Change") != 1 {
		t.Error("the refused batch was sent again")
	}
}

func TestLegAnotherRefusalCarriesTheRequestId(t *testing.T) {
	f := newFixture(t)
	f.r53.BatchErrs = []error{route53recordtest.Refusal(403)}
	out := f.run(1)
	f.want(out, "failed")
	if out.FailureShort != "Route 53 refused the change" || !strings.Contains(out.FailureDetail, "REQ-1234") {
		t.Errorf("outcome = %q %q", out.FailureShort, out.FailureDetail)
	}
	f.noRawText(out)
}

func TestLegAnInvalidBatchRefusedBecauseTheRecordDiffersSaysTheRecordChanged(t *testing.T) {
	f := newFixture(t)
	f.r53.BatchErrs = []error{&route53recordtest.APIError{Code: "InvalidChangeBatch", Status: 400}}
	f.r53.BeforeBatch = func(r *route53recordtest.Fake) {
		r.Replace(zoneID, weighted("green", 40, "10.0.0.2"))
		r.BeforeBatch = nil
	}
	out := f.run(1)
	f.want(out, "failed")
	if out.FailureShort != changedShort {
		t.Errorf("short = %q", out.FailureShort)
	}
}

func TestLegWaitsAndSendsAgainOnPriorRequestNotCompleteAndThrottling(t *testing.T) {
	f := newFixture(t)
	f.r53.BatchErrs = []error{route53recordtest.PriorRequestNotComplete(), route53recordtest.Throttled()}
	out := f.run(1)
	f.want(out, "succeeded")
	f.zoneIs(f.shifted()...)
	if len(f.r53.Batches()) != 3 || len(f.clock.sleeps) != 2 || f.clock.sleeps[0] != 5*time.Second {
		t.Errorf("batches %d, sleeps %v", len(f.r53.Batches()), f.clock.sleeps)
	}
	if len(f.env.OpsSnapshot()) != 1 {
		t.Errorf("ops = %+v", f.env.OpsSnapshot())
	}
}

func TestLegStopsWaitingToSendAtTheTimeoutAndChangedNothing(t *testing.T) {
	f := newFixture(t)
	for i := 0; i < 100; i++ {
		f.r53.BatchErrs = append(f.r53.BatchErrs, route53recordtest.PriorRequestNotComplete())
	}
	f.timeout = 30 * time.Second
	out := f.run(1)
	f.want(out, "failed")
	f.noRawText(out)
	f.zoneIs(f.original...)
	if f.r53.Count("Change") > 7 {
		t.Errorf("batches = %d", f.r53.Count("Change"))
	}
}

// --- Never an UPSERT -----------------------------------------------------------

func TestLegNeverSendsAnUpsertInAnyScenario(t *testing.T) {
	scenarios := map[string]func(*fixture){
		"plain":        func(*fixture) {},
		"lost answer":  func(f *fixture) { f.r53.DropReplies = 1 },
		"lost request": func(f *fixture) { f.r53.DropRequests = 1 },
		"alias":        func(f *fixture) { *f = *newAliasFixture(f.t) },
		"restore":      func(f *fixture) { *f = *newRestoreFixture(f.t) },
	}
	for name, setup := range scenarios {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			setup(f)
			f.want(f.run(1), "succeeded")
			for _, action := range f.sentActions() {
				if action != "DELETE" && action != "CREATE" {
					t.Errorf("action %s sent", action)
				}
			}
		})
	}
	source, err := os.ReadFile("route53record.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(source), "ChangeActionUpsert") || strings.Contains(strings.ToUpper(string(source)), `"UPSERT"`) {
		t.Error("the executor mentions UPSERT")
	}
}

// --- Cancel ----------------------------------------------------------------------

func TestLegCancelledBeforeTheBatchChangedNothing(t *testing.T) {
	f := newFixture(t)
	f.env.Cancel = true
	out := f.run(1)
	f.want(out, "cancelled")
	if out.FailureShort != "cancelled before anything was changed" || f.r53.Count("Change") != 0 {
		t.Errorf("outcome = %q, batches %d", out.FailureShort, f.r53.Count("Change"))
	}
}

func TestLegCancelledWhileWaitingSaysTheChangeStays(t *testing.T) {
	f := newFixture(t)
	f.r53.PollsToInSync = 5
	f.env.AfterDo = func(e *runnertest.Env) { e.SetCancel(true) }
	out := f.run(1)
	f.want(out, "cancelled")
	if !strings.Contains(out.FailureDetail, "not undone") {
		t.Errorf("detail = %q", out.FailureDetail)
	}
	f.zoneIs(f.shifted()...)
}

// --- Unknown outcomes ----------------------------------------------------------

func TestLegAnUnansweredBatchThatWentThroughSucceedsWithoutWatchingTheChange(t *testing.T) {
	f := newFixture(t)
	f.r53.DropReplies = 1
	out := f.run(1)
	f.want(out, "succeeded")
	f.zoneIs(f.shifted()...)
	if !strings.Contains(f.log(), tookTheBatch) {
		t.Errorf("log lacks the line:\n%s", f.log())
	}
	if f.r53.Count("Change") != 1 || f.r53.Count("GetChange") != 0 {
		t.Errorf("calls = %v", f.r53.Calls())
	}
	if out.Outputs["current"] != "blue=0,canary=0,green=100" {
		t.Errorf("outputs = %v", out.Outputs)
	}
}

func TestLegAnUnansweredBatchThatDidNotGoThroughIsSentOnceMore(t *testing.T) {
	f := newFixture(t)
	f.r53.DropRequests = 1
	f.want(f.run(1), "succeeded")
	f.zoneIs(f.shifted()...)
	if f.r53.Count("Change") != 2 {
		t.Errorf("batches = %d, want 2", f.r53.Count("Change"))
	}
	if keys := f.env.DoKeys(); len(keys) != 2 || !strings.HasSuffix(keys[1], ":resend") {
		t.Errorf("keys = %v", keys)
	}
}

func TestLegTwoLostRequestsEndUnknownWithoutAThirdBatch(t *testing.T) {
	f := newFixture(t)
	f.r53.DropRequests = 5
	out := f.run(1)
	f.want(out, "unknown")
	if out.FailureShort != "could not confirm the change of the record" || f.r53.Count("Change") != 2 {
		t.Errorf("outcome = %q, batches %d", out.FailureShort, f.r53.Count("Change"))
	}
	f.noRawText(out)
}

func TestLegAnUnansweredBatchWithTheRecordChangedByOthersMeanwhileIsUnknownAndNotSentAgain(t *testing.T) {
	f := newFixture(t)
	f.r53.DropRequests = 1
	f.r53.BeforeBatch = func(r *route53recordtest.Fake) {
		r.Replace(zoneID, weighted("green", 40, "10.0.0.2"))
		r.BeforeBatch = nil
	}
	out := f.run(1)
	f.want(out, "unknown")
	if out.FailureShort != "could not confirm the change of the record" || f.r53.Count("Change") != 1 {
		t.Errorf("outcome = %q, batches %d", out.FailureShort, f.r53.Count("Change"))
	}
}

func TestLegUnknownWhenTheRecordsCannotBeReadAfterALostAnswer(t *testing.T) {
	f := newFixture(t)
	f.r53.DropReplies = 1
	f.env.AfterDo = func(*runnertest.Env) { f.r53.ListErr = route53recordtest.Refusal(500) }
	out := f.run(1)
	f.want(out, "unknown")
	f.noRawText(out)
}

func intendedBatch(f *fixture, key string) store.Op {
	intent := manifest.RecordChangeIntent{Zone: zoneID, Account: zoneAccount, Name: recordName, Type: "A", Mode: "weights", Changes: f.plan.Route53.Changes}
	return store.Op{Name: engine.RecordOperations[0], Key: key, Intent: []byte(mustJSON(intent)), State: "intended"}
}

func TestLegARestartFindsTheBatchAppliedAndSucceedsWithTheNote(t *testing.T) {
	f := newFixture(t)
	f.env.PresetOps = []store.Op{intendedBatch(f, "change-record:1")}
	f.env.Attempt = 2
	f.r53.Replace(zoneID, weighted("blue", 0, "10.0.0.1"))
	f.r53.Replace(zoneID, weighted("green", 100, "10.0.0.2"))
	f.want(f.run(1), "succeeded")
	if f.r53.Count("Change") != 0 || !strings.Contains(f.log(), tookTheBatch) {
		t.Errorf("calls %v\n%s", f.r53.Calls(), f.log())
	}
}

func TestLegARestartFindsTheBatchNotAppliedAndSendsItOnce(t *testing.T) {
	f := newFixture(t)
	f.env.PresetOps = []store.Op{intendedBatch(f, "change-record:1")}
	f.env.Attempt = 2
	f.want(f.run(1), "succeeded")
	f.zoneIs(f.shifted()...)
	if f.r53.Count("Change") != 1 {
		t.Errorf("batches = %d", f.r53.Count("Change"))
	}
}

func TestLegARestartAfterTheOneResendIsUnknownWhenStillNotApplied(t *testing.T) {
	f := newFixture(t)
	f.env.PresetOps = []store.Op{intendedBatch(f, "change-record:1"), intendedBatch(f, "change-record:1:resend")}
	f.env.Attempt = 3
	f.want(f.run(1), "unknown")
	if f.r53.Count("Change") != 0 {
		t.Error("a third batch was sent")
	}
}

func TestLegARestartAfterARecordedBatchOnlyWaits(t *testing.T) {
	f := newFixture(t)
	f.want(f.run(1), "succeeded")
	f.env.Attempt = 2
	before := f.r53.Count("Change")
	f.r53.PollsToInSync = 2
	out := f.run(1)
	f.want(out, "succeeded")
	if f.r53.Count("Change") != before || f.r53.Count("List") != 1 {
		t.Errorf("calls = %v", f.r53.Calls())
	}
	if f.r53.Count("GetChange") < 2 {
		t.Errorf("polls = %d", f.r53.Count("GetChange"))
	}
	if out.Outputs["current"] != "blue=0,canary=0,green=100" || out.Outputs["previous"] != "blue=100,canary=0,green=0" {
		t.Errorf("outputs = %v", out.Outputs)
	}
}

func TestLegARestartAfterARefusedBatchDoesNotRepeatIt(t *testing.T) {
	f := newFixture(t)
	failed := intendedBatch(f, "change-record:1")
	failed.State = "failed"
	f.env.PresetOps = []store.Op{failed}
	f.env.Attempt = 2
	f.want(f.run(1), "failed")
	if f.r53.Count("Change") != 0 {
		t.Error("a failed batch was sent again")
	}
}

// --- Restore ----------------------------------------------------------------------

func TestRestoreLegPutsTheRecordsBackInTheSameGuardedBatchAndRecordsChangeRecord(t *testing.T) {
	f := newRestoreFixture(t)
	f.want(f.run(1), "succeeded")
	back := make([]types.ResourceRecordSet, len(f.original))
	copy(back, f.original)
	f.zoneIs(back...)
	if got := strings.Join(f.sentActions(), " "); got != "DELETE CREATE DELETE CREATE" {
		t.Errorf("actions = %s", got)
	}
	if ops := f.env.OpsSnapshot(); len(ops) != 1 || ops[0].Name != engine.RecordOperations[0] {
		t.Errorf("ops = %+v", ops)
	}
	if f.r53.Batches()[0].Comment != "yumdrake run #77, step restore-route53-record-shift-dns" {
		t.Errorf("comment = %q", f.r53.Batches()[0].Comment)
	}
}

func TestRestoreLegLeavesARecordChangedSinceTheRunAndSaysSo(t *testing.T) {
	f := newRestoreFixture(t)
	f.r53.Replace(zoneID, weighted("green", 60, "10.0.0.2"))
	out := f.run(1)
	f.want(out, "failed")
	if f.r53.Count("Change") != 0 || !strings.Contains(out.FailureDetail, "run #40") {
		t.Errorf("outcome = %q %q", out.FailureShort, out.FailureDetail)
	}
}

func TestRestoreLegOfARecordAlreadyBackChangesNothing(t *testing.T) {
	f := newRestoreFixture(t)
	f.r53.Replace(zoneID, weighted("blue", 100, "10.0.0.1"))
	f.r53.Replace(zoneID, weighted("green", 0, "10.0.0.2"))
	out := f.run(1)
	f.want(out, "succeeded")
	if f.r53.Count("Change") != 0 {
		t.Error("a batch was sent")
	}
	if out.Outputs["current"] != "blue=100,canary=0,green=0" {
		t.Errorf("outputs = %v", out.Outputs)
	}
}

func TestRestoreOfARestoreWorksBecauseTheRestoreRecordsTheChange(t *testing.T) {
	f := newRestoreFixture(t)
	f.want(f.run(1), "succeeded")
	var intent manifest.RecordChangeIntent
	if err := json.Unmarshal(f.env.OpsSnapshot()[0].Intent, &intent); err != nil {
		t.Fatal(err)
	}
	if len(intent.Changes) != 2 || *intent.Changes[0].After.Weight != 100 || *intent.Changes[0].Before.Weight != 0 {
		t.Errorf("intent = %+v", intent)
	}
}

// --- Review findings: the guard looks at every record, and at every field ----------

// After a lost request the records of the step still hold the pinned values, but
// a record the step does not change has another weight: the batch is not sent again.
func TestLegAfterALostRequestARecordTheStepDoesNotChangeStopsTheResend(t *testing.T) {
	f := newFixture(t)
	f.r53.DropRequests = 1
	f.r53.BeforeBatch = func(r *route53recordtest.Fake) {
		r.Replace(zoneID, weighted("canary", 25, "10.0.0.3"))
		r.BeforeBatch = nil
	}
	out := f.run(1)
	f.want(out, "unknown")
	if out.FailureShort != "could not confirm the change of the record" || f.r53.Count("Change") != 1 {
		t.Errorf("outcome = %q, batches %d", out.FailureShort, f.r53.Count("Change"))
	}
}

func TestLegFailsWithoutABatchWhenTheValuesOfAChangedRecordDiffer(t *testing.T) {
	f := newFixture(t)
	other := weighted("blue", 100, "10.0.0.1")
	other.ResourceRecords = []types.ResourceRecord{{Value: aws.String("10.7.7.7")}, {Value: aws.String("10.9.9.9")}}
	f.r53.Replace(zoneID, other)
	out := f.run(1)
	f.want(out, "failed")
	if out.FailureShort != changedShort || f.r53.Count("Change") != 0 {
		t.Errorf("outcome = %q, batches %d", out.FailureShort, f.r53.Count("Change"))
	}
}

func TestLegAfterALostRequestChangedValuesAreNotTakenForThePinnedRecord(t *testing.T) {
	f := newFixture(t)
	f.r53.DropRequests = 1
	other := weighted("blue", 100, "10.0.0.1")
	other.ResourceRecords = []types.ResourceRecord{{Value: aws.String("10.7.7.7")}, {Value: aws.String("10.9.9.9")}}
	f.r53.BeforeBatch = func(r *route53recordtest.Fake) { r.Replace(zoneID, other); r.BeforeBatch = nil }
	f.want(f.run(1), "unknown")
	if f.r53.Count("Change") != 1 {
		t.Errorf("batches = %d, want 1", f.r53.Count("Change"))
	}
}

func TestLegFailsWithoutABatchWhenEvaluateTargetHealthOfTheAliasDiffers(t *testing.T) {
	f := newAliasFixture(t)
	f.r53.Replace(zoneID, aliasRecord(aliasOld, false))
	out := f.run(1)
	f.want(out, "failed")
	if out.FailureShort != changedShort || f.r53.Count("Change") != 0 {
		t.Errorf("outcome = %q, batches %d", out.FailureShort, f.r53.Count("Change"))
	}
}

// Route 53 may return the alias target in another case or without the final dot:
// the same name, so the record is as planned.
func TestLegTakesAnAliasNameDifferingOnlyInCaseAndTrailingDotAsTheSame(t *testing.T) {
	f := newAliasFixture(t)
	f.r53.Replace(zoneID, aliasRecord("BLUE-1.eu-central-1.ELB.amazonaws.com", true))
	out := f.run(1)
	f.want(out, "succeeded")
	if f.r53.Count("Change") != 1 {
		t.Errorf("batches = %d", f.r53.Count("Change"))
	}
}

// The listing runs on past the record's name and type into records of the same
// type under later names (and of later types under the same name): none of
// them belongs to the set, whatever their set identifier.
func TestLegIgnoresRecordsOfTheNextNameAndTypeTheListingRunsInto(t *testing.T) {
	for _, pageSize := range []int{0, 1} {
		f := newFixture(t)
		f.r53.PageSize = pageSize
		f.r53.Replace(zoneID, types.ResourceRecordSet{ // same type, a later name, a set identifier of the set
			Name: aws.String("zzz.example.com."), Type: types.RRTypeA, SetIdentifier: aws.String("blue"), Weight: aws.Int64(7), TTL: aws.Int64(60),
			ResourceRecords: []types.ResourceRecord{{Value: aws.String("10.4.4.4")}},
		})
		f.r53.Add(zoneID, types.ResourceRecordSet{ // same name, a later type, a set identifier of the set
			Name: aws.String("app.example.com."), Type: types.RRTypeAaaa, SetIdentifier: aws.String("purple"), Weight: aws.Int64(1), TTL: aws.Int64(60),
			ResourceRecords: []types.ResourceRecord{{Value: aws.String("::2")}},
		})
		f.want(f.run(1), "succeeded")
	}
}

// With nothing of another type in between, the listing goes straight from the set
// into the next name of the same type, whose set identifier is one of the set's.
func TestLegStopsAtTheNextNameOfTheSameTypeWhenNoOtherTypeSeparatesThem(t *testing.T) {
	f := newFixture(t)
	f.r53 = route53recordtest.New()
	f.r53.Add(zoneID, weighted("blue", 100, "10.0.0.1"), weighted("green", 0, "10.0.0.2"), weighted("canary", 0, "10.0.0.3"),
		types.ResourceRecordSet{Name: aws.String("zzz.example.com."), Type: types.RRTypeA, SetIdentifier: aws.String("blue"), Weight: aws.Int64(7), TTL: aws.Int64(60),
			ResourceRecords: []types.ResourceRecord{{Value: aws.String("10.4.4.4")}}})
	f.want(f.run(1), "succeeded")
}
