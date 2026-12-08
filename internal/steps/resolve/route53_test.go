package resolve_test

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/route53"
	r53types "github.com/aws/aws-sdk-go-v2/service/route53/types"
	"github.com/aws/smithy-go"

	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	zoneID    = "Z0123456789ABCDEFGHIJ"
	recordFQN = "app.x.com"
)

// fakeZone is a hosted zone of the stub.
type fakeZone struct {
	name    string
	private bool
	sets    []r53types.ResourceRecordSet
}

// stubRoute53 is a Route 53 that lists what it holds and records the calls.
type stubRoute53 struct {
	zones map[string]*fakeZone // by "<account> <zone id>"
	// denied holds actions that answer AccessDenied.
	denied map[string]bool
	calls  []string
	// asked lists "<account> <region>" of every client built.
	asked []string
}

func (s *stubRoute53) count(action string) int {
	n := 0
	for _, call := range s.calls {
		if strings.HasPrefix(call, action+" ") {
			n++
		}
	}
	return n
}

// route53Stub binds the stub to an account; the clients of the resolver are
// built per account.
type route53Stub struct {
	*stubRoute53
	account string
}

func (c route53Stub) GetHostedZone(_ context.Context, in *route53.GetHostedZoneInput, _ ...func(*route53.Options)) (*route53.GetHostedZoneOutput, error) {
	c.calls = append(c.calls, "GetHostedZone "+aws.ToString(in.Id))
	if c.denied["GetHostedZone"] {
		return nil, &smithy.GenericAPIError{Code: "AccessDenied", Message: "secret detail"}
	}
	zone, ok := c.zones[c.account+" "+aws.ToString(in.Id)]
	if !ok {
		return nil, &r53types.NoSuchHostedZone{Message: aws.String("secret detail")}
	}
	return &route53.GetHostedZoneOutput{HostedZone: &r53types.HostedZone{
		Id: in.Id, Name: aws.String(zone.name), CallerReference: aws.String("x"), Config: &r53types.HostedZoneConfig{PrivateZone: zone.private},
	}}, nil
}

func (c route53Stub) ListResourceRecordSets(_ context.Context, in *route53.ListResourceRecordSetsInput, _ ...func(*route53.Options)) (*route53.ListResourceRecordSetsOutput, error) {
	c.calls = append(c.calls, "ListResourceRecordSets "+aws.ToString(in.HostedZoneId))
	if c.denied["ListResourceRecordSets"] {
		return nil, &smithy.GenericAPIError{Code: "AccessDenied", Message: "secret detail"}
	}
	zone, ok := c.zones[c.account+" "+aws.ToString(in.HostedZoneId)]
	if !ok {
		return nil, &r53types.NoSuchHostedZone{Message: aws.String("secret detail")}
	}
	sets := append([]r53types.ResourceRecordSet(nil), zone.sets...)
	sort.SliceStable(sets, func(i, j int) bool {
		a, b := spec.NormalizeRecordName(aws.ToString(sets[i].Name)), spec.NormalizeRecordName(aws.ToString(sets[j].Name))
		if a != b {
			return a < b
		}
		return sets[i].Type < sets[j].Type
	})
	start, startType := spec.NormalizeRecordName(aws.ToString(in.StartRecordName)), in.StartRecordType
	var out []r53types.ResourceRecordSet
	for _, set := range sets {
		name := spec.NormalizeRecordName(aws.ToString(set.Name))
		if name < start || (name == start && startType != "" && set.Type < startType) {
			continue
		}
		out = append(out, set)
	}
	limit := int(aws.ToInt32(in.MaxItems))
	if limit == 0 {
		limit = 300
	}
	truncated := len(out) > limit
	if truncated {
		out = out[:limit]
	}
	return &route53.ListResourceRecordSetsOutput{ResourceRecordSets: out, IsTruncated: truncated, MaxItems: in.MaxItems}, nil
}

func weighted(name, id string, weight int64) r53types.ResourceRecordSet {
	return r53types.ResourceRecordSet{
		Name: aws.String(name), Type: r53types.RRTypeA, SetIdentifier: aws.String(id), Weight: aws.Int64(weight), TTL: aws.Int64(60),
		ResourceRecords: []r53types.ResourceRecord{{Value: aws.String("192.0.2." + id)}}, HealthCheckId: aws.String("hc-" + id),
	}
}

func aliasRecord(name, target string, evaluate bool) r53types.ResourceRecordSet {
	return r53types.ResourceRecordSet{
		Name: aws.String(name), Type: r53types.RRTypeA,
		AliasTarget: &r53types.AliasTarget{DNSName: aws.String(target), HostedZoneId: aws.String("Z215JYRZR1TBD5"), EvaluateTargetHealth: evaluate},
	}
}

type recordHarness struct {
	*frontendHarness
	r53 *stubRoute53
}

func newRecordHarness(t *testing.T, steps []spec.Step, sets ...r53types.ResourceRecordSet) (*recordHarness, queue.Claimed) {
	t.Helper()
	h, task := newFrontendHarness(t, steps)
	r := &stubRoute53{zones: map[string]*fakeZone{}, denied: map[string]bool{}}
	r.zones[account+" "+zoneID] = &fakeZone{name: "x.com.", sets: sets}
	h.deps.Clients = func(cfg aws.Config) resolve.Clients {
		r.asked = append(r.asked, cfg.AppID+" "+cfg.Region)
		client := accountS3{w: h.world, account: cfg.AppID}
		return resolve.Clients{ECS: h.aws, ECR: h.aws, S3: client, STS: client, Scaling: h.aws, Route53: route53Stub{stubRoute53: r, account: cfg.AppID}}
	}
	return &recordHarness{frontendHarness: h, r53: r}, task
}

func weightsStep(name string, weights map[string]string) spec.Step {
	return spec.Step{Name: name, Use: "route53-record", Group: "site", Zone: zoneID, Record: recordFQN, Weights: weights}
}

func aliasStep(name, target string) spec.Step {
	return spec.Step{Name: name, Use: "route53-record", Group: "site", Zone: zoneID, Record: recordFQN, AliasTarget: &spec.AliasTarget{Name: target, Zone: "Z215JYRZR1TBD5"}}
}

func bluegreen(blue, green int64) []r53types.ResourceRecordSet {
	return []r53types.ResourceRecordSet{weighted(recordFQN, "blue", blue), weighted(recordFQN, "green", green)}
}

func int64Of(v int64) *int64 { return &v }

func weightOfPlan(r manifest.Route53Record) int64 {
	if r.Weight == nil {
		return -1
	}
	return *r.Weight
}

func route53PlanOf(t *testing.T, m manifest.Manifest, index int) manifest.StepPlan {
	t.Helper()
	steps := serviceOf(t, m, "site").Steps
	if index >= len(steps) {
		t.Fatalf("steps = %+v, want at least %d", steps, index+1)
	}
	return steps[index]
}

func failedCheck(t *testing.T, out queue.Outcome, m manifest.Manifest, name string) manifest.Check {
	t.Helper()
	c, ok := check(m, "site", name)
	if out.State != "failed" || !ok || c.Status != "failed" {
		t.Fatalf("state %q, check %q = %+v (%v)", out.State, name, c, ok)
	}
	if !serviceOf(t, m, "site").Steps[0].Unreadable {
		t.Error("a failed plan must be marked unreadable")
	}
	return c
}

func TestARoute53WeightsPlanPinsTheRecordsAsReadAndAsWritten(t *testing.T) {
	h, task := newRecordHarness(t, []spec.Step{weightsStep("shift", map[string]string{"blue": "0", "green": "100"})}, bluegreen(100, 0)...)
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	plan := route53PlanOf(t, m, 0)
	pin := plan.Route53
	if plan.Unreadable || pin == nil {
		t.Fatalf("plan = %+v", plan)
	}
	if pin.Zone != zoneID || pin.ZoneName != "x.com" || pin.Private || pin.Account != account || pin.Name != recordFQN || pin.Type != "A" || pin.Mode != "weights" || pin.Unchanged {
		t.Errorf("pin = %+v", pin)
	}
	if strings.Join(pin.SetIdentifiers, ",") != "blue,green" || len(pin.Others) != 0 || len(pin.Changes) != 2 {
		t.Fatalf("set identifiers %v, others %v, changes %d", pin.SetIdentifiers, pin.Others, len(pin.Changes))
	}
	blue, green := pin.Changes[0], pin.Changes[1]
	if blue.Before.SetIdentifier != "blue" || weightOfPlan(blue.Before) != 100 || weightOfPlan(blue.After) != 0 || green.Before.SetIdentifier != "green" || weightOfPlan(green.Before) != 0 || weightOfPlan(green.After) != 100 {
		t.Errorf("changes = %+v", pin.Changes)
	}
	// The record is whole: only the weight differs between what is read and what is written.
	wantBefore := manifest.Route53Record{SetIdentifier: "blue", Weight: int64Of(100), TTL: int64Of(60), Values: []string{"192.0.2.blue"}, HealthCheckID: "hc-blue"}
	wantAfter := wantBefore
	wantAfter.Weight = int64Of(0)
	if !reflect.DeepEqual(blue.Before, wantBefore) || !reflect.DeepEqual(blue.After, wantAfter) {
		t.Errorf("blue before %+v after %+v", blue.Before, blue.After)
	}
	for _, name := range []string{"hosted zone exists shift", "record exists shift", "record change shift"} {
		if c, ok := check(m, "site", name); !ok || c.Status != "passed" {
			t.Errorf("check %q = %+v (%v)", name, c, ok)
		}
	}
	zone, _ := check(m, "site", "hosted zone exists shift")
	for _, want := range []string{"x.com", zoneID, "public", account} {
		if !strings.Contains(zone.Detail, want) {
			t.Errorf("zone check %q does not show %q", zone.Detail, want)
		}
	}
	if change, _ := check(m, "site", "record change shift"); !strings.Contains(change.Detail, "blue 100 -> 0") || !strings.Contains(change.Detail, "green 0 -> 100") {
		t.Errorf("record change = %q", change.Detail)
	}
	if h.r53.count("GetHostedZone") != 1 || h.r53.count("ListResourceRecordSets") != 1 {
		t.Errorf("calls = %v, want one of each", h.r53.calls)
	}
	if len(h.r53.asked) == 0 || h.r53.asked[len(h.r53.asked)-1] != account+" us-east-1" {
		t.Errorf("clients asked for %v, want the environment's account in us-east-1", h.r53.asked)
	}
}

func TestARoute53PlanOfAPrivateZoneInAnotherAccountSaysSo(t *testing.T) {
	step := weightsStep("shift", map[string]string{"blue": "0", "green": "100"})
	step.ZoneAccount = siteAccount
	h, task := newRecordHarness(t, []spec.Step{step})
	h.r53.zones[siteAccount+" "+zoneID] = &fakeZone{name: "x.com.", private: true, sets: bluegreen(100, 0)}
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	pin := route53PlanOf(t, m, 0).Route53
	if pin == nil || pin.Account != siteAccount || !pin.Private {
		t.Errorf("pin = %+v", pin)
	}
	if got := h.r53.asked[len(h.r53.asked)-1]; got != siteAccount+" us-east-1" {
		t.Errorf("clients asked for %q, want the zone's account", got)
	}
	if c, _ := check(m, "site", "hosted zone exists shift"); !strings.Contains(c.Detail, "private") || !strings.Contains(c.Detail, siteAccount) {
		t.Errorf("zone check = %q", c.Detail)
	}
}

func TestARoute53PlanOfSomeSetIdentifiersChangesOnlyTheNamedOnesThatDifferAndShowsTheOthers(t *testing.T) {
	sets := append(bluegreen(100, 0), weighted(recordFQN, "red", 5))
	// green is named with the weight it has (no change) and blue is moved; red is not named.
	h, task := newRecordHarness(t, []spec.Step{weightsStep("shift", map[string]string{"blue": "50", "green": "0"})}, sets...)
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	pin := route53PlanOf(t, m, 0).Route53
	if pin == nil || len(pin.Changes) != 1 || pin.Changes[0].Before.SetIdentifier != "blue" || weightOfPlan(pin.Changes[0].After) != 50 {
		t.Fatalf("pin = %+v", pin)
	}
	if strings.Join(pin.SetIdentifiers, ",") != "blue,green,red" {
		t.Errorf("set identifiers = %v", pin.SetIdentifiers)
	}
	if got := fmt.Sprint(pin.Others); got != "[{green 0} {red 5}]" {
		t.Errorf("others = %s, want the records that are not changed, with their weight", got)
	}
	if c, _ := check(m, "site", "record change shift"); !strings.Contains(c.Detail, "red 5 unchanged") {
		t.Errorf("record change = %q, want the unnamed record marked unchanged", c.Detail)
	}
}

func TestARoute53PlanSaysWhenTheRecordAlreadyHasTheWeights(t *testing.T) {
	h, task := newRecordHarness(t, []spec.Step{weightsStep("shift", map[string]string{"blue": "100", "green": "0"})}, bluegreen(100, 0)...)
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	pin := route53PlanOf(t, m, 0).Route53
	if pin == nil || !pin.Unchanged || len(pin.Changes) != 0 {
		t.Errorf("pin = %+v", pin)
	}
	if c, _ := check(m, "site", "record change shift"); c.Status != "passed" || c.Detail != "the record already has these weights" {
		t.Errorf("record change = %+v", c)
	}
}

func TestARoute53PlanFailsWithTheCheckAndMessageOfEachProblem(t *testing.T) {
	failover := weighted(recordFQN, "blue", 0)
	failover.Weight = nil
	failover.Failover = r53types.ResourceRecordSetFailoverPrimary
	simple := r53types.ResourceRecordSet{Name: aws.String(recordFQN), Type: r53types.RRTypeA, TTL: aws.Int64(60), ResourceRecords: []r53types.ResourceRecord{{Value: aws.String("192.0.2.1")}}}
	managed := bluegreen(100, 0)
	managed[0].TrafficPolicyInstanceId = aws.String("tp-1")
	var hundredOne []r53types.ResourceRecordSet
	for i := 0; i < 101; i++ {
		hundredOne = append(hundredOne, weighted(recordFQN, fmt.Sprintf("id%03d", i), 1))
	}
	cases := []struct {
		name  string
		step  spec.Step
		sets  []r53types.ResourceRecordSet
		check string
		want  string
	}{
		{"record not in zone", func() spec.Step {
			s := weightsStep("shift", map[string]string{"blue": "1"})
			s.Record = "app.other.org"
			return s
		}(), bluegreen(1, 1),
			"record exists shift", `record "app.other.org" is not in zone x.com (` + zoneID + `)`},
		{"no A record", weightsStep("shift", map[string]string{"blue": "1"}), nil,
			"record exists shift", `zone ` + zoneID + ` has no A record "app.x.com"`},
		{"no AAAA record", func() spec.Step {
			s := weightsStep("shift", map[string]string{"blue": "1"})
			s.RecordType = "AAAA"
			return s
		}(), bluegreen(1, 1),
			"record exists shift", `zone ` + zoneID + ` has no AAAA record "app.x.com"`},
		{"simple record", weightsStep("shift", map[string]string{"blue": "1"}), []r53types.ResourceRecordSet{simple},
			"record change shift", `record "app.x.com" is not a weighted record`},
		{"another routing policy", weightsStep("shift", map[string]string{"blue": "1"}), []r53types.ResourceRecordSet{failover},
			"record change shift", `record "app.x.com" is not a weighted record`},
		{"unknown set identifier", weightsStep("shift", map[string]string{"grn": "1"}), bluegreen(100, 0),
			"record change shift", `record "app.x.com" has no set identifier "grn"; it has "blue", "green"`},
		{"too many records", weightsStep("shift", map[string]string{"id000": "5"}), hundredOne,
			"record exists shift", `record "app.x.com" has more than 100 records`},
		{"every weight zero", weightsStep("shift", map[string]string{"blue": "0", "green": "0"}), bluegreen(100, 0),
			"record change shift", `every weight of record "app.x.com" would be 0: Route 53 then answers with all of them equally`},
		{"traffic policy", weightsStep("shift", map[string]string{"blue": "1"}), managed,
			"record exists shift", `record "app.x.com" is managed by a traffic policy and cannot be changed here`},
		{"alias on a weighted set", aliasStep("shift", "green.elb.amazonaws.com"), bluegreen(100, 0),
			"record change shift", `record "app.x.com" is not a simple alias record`},
		{"alias on a value record", aliasStep("shift", "green.elb.amazonaws.com"), []r53types.ResourceRecordSet{simple},
			"record change shift", `record "app.x.com" is not a simple alias record`},
		{"alias on a traffic policy record", aliasStep("shift", "green.elb.amazonaws.com"), func() []r53types.ResourceRecordSet {
			a := aliasRecord(recordFQN, "blue.elb.amazonaws.com.", true)
			a.TrafficPolicyInstanceId = aws.String("tp-1")
			return []r53types.ResourceRecordSet{a}
		}(), "record exists shift", `record "app.x.com" is managed by a traffic policy and cannot be changed here`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, task := newRecordHarness(t, []spec.Step{tc.step}, tc.sets...)
			out, m := h.run(t, task)
			c := failedCheck(t, out, m, tc.check)
			if c.Detail != tc.want {
				t.Errorf("detail = %q\nwant     %q", c.Detail, tc.want)
			}
			if pin := route53PlanOf(t, m, 0).Route53; pin == nil || pin.Account != account || pin.Zone != zoneID || pin.Mode == "" {
				t.Errorf("a failed plan still says what it was about: %+v", pin)
			}
		})
	}
}

func TestARoute53PlanFailsWhenTheZoneCannotBeReadAndNamesThePermission(t *testing.T) {
	step := weightsStep("shift", map[string]string{"blue": "1"})
	h, task := newRecordHarness(t, []spec.Step{step}, bluegreen(1, 1)...)
	delete(h.r53.zones, account+" "+zoneID)
	out, m := h.run(t, task)
	c := failedCheck(t, out, m, "hosted zone exists shift")
	if !strings.HasPrefix(c.Detail, "hosted zone "+zoneID+" cannot be read in account "+account) || !strings.Contains(c.Detail, "route53:GetHostedZone") || strings.Contains(c.Detail, "secret detail") {
		t.Errorf("detail = %q", c.Detail)
	}

	for action, name := range map[string]string{"GetHostedZone": "hosted zone exists shift", "ListResourceRecordSets": "record exists shift"} {
		h, task := newRecordHarness(t, []spec.Step{step}, bluegreen(1, 1)...)
		h.r53.denied[action] = true
		out, m := h.run(t, task)
		c := failedCheck(t, out, m, name)
		if !strings.Contains(c.Detail, "route53:"+action) || !strings.Contains(c.Detail, "AccessDenied") || strings.Contains(c.Detail, "secret detail") {
			t.Errorf("%s: detail = %q, want the missing action named", action, c.Detail)
		}
	}
}

func TestARoute53PlanComparesNamesByCaseTrailingDotAndEscapes(t *testing.T) {
	step := weightsStep("shift", map[string]string{"blue": "0", "green": "100"})
	step.Record = "APP.X.com."
	sets := bluegreen(100, 0)
	for i := range sets {
		sets[i].Name = aws.String(`\141pp.x.COM.`) // \141 is "a"
	}
	h, task := newRecordHarness(t, []spec.Step{step}, sets...)
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	if pin := route53PlanOf(t, m, 0).Route53; pin == nil || len(pin.Changes) != 2 {
		t.Errorf("pin = %+v", pin)
	}
}

func TestARoute53AliasPlanPinsTheRecordWithOnlyTheTargetChanged(t *testing.T) {
	h, task := newRecordHarness(t, []spec.Step{aliasStep("point", "green.elb.amazonaws.com")}, aliasRecord(recordFQN, "blue.elb.amazonaws.com.", true))
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	pin := route53PlanOf(t, m, 0).Route53
	if pin == nil || pin.Mode != "alias" || pin.Unchanged || len(pin.Changes) != 1 || len(pin.SetIdentifiers) != 0 || len(pin.Others) != 0 {
		t.Fatalf("pin = %+v", pin)
	}
	change := pin.Changes[0]
	if change.Before.AliasTarget == nil || change.Before.AliasTarget.DNSName != "blue.elb.amazonaws.com." || !change.Before.AliasTarget.EvaluateTargetHealth {
		t.Errorf("before = %+v", change.Before.AliasTarget)
	}
	want := manifest.Route53Alias{DNSName: "green.elb.amazonaws.com", HostedZoneID: "Z215JYRZR1TBD5", EvaluateTargetHealth: true}
	if change.After.AliasTarget == nil || *change.After.AliasTarget != want {
		t.Errorf("after = %+v, want %+v (evaluate_target_health left out keeps the record's)", change.After.AliasTarget, want)
	}
	if c, _ := check(m, "site", "record change point"); !strings.Contains(c.Detail, `"blue.elb.amazonaws.com."`) || !strings.Contains(c.Detail, `"green.elb.amazonaws.com"`) {
		t.Errorf("record change = %q, want the target now and the new one", c.Detail)
	}
}

func TestARoute53AliasPlanTakesEvaluateTargetHealthWhenGiven(t *testing.T) {
	step := aliasStep("point", "green.elb.amazonaws.com")
	no := false
	step.AliasTarget.EvaluateTargetHealth = &no
	h, task := newRecordHarness(t, []spec.Step{step}, aliasRecord(recordFQN, "blue.elb.amazonaws.com.", true))
	_, m := h.run(t, task)
	if pin := route53PlanOf(t, m, 0).Route53; pin == nil || len(pin.Changes) != 1 || pin.Changes[0].After.AliasTarget.EvaluateTargetHealth {
		t.Errorf("pin = %+v", pin)
	}
}

func TestARoute53AliasPlanSaysWhenTheRecordAlreadyPointsAtTheTarget(t *testing.T) {
	// Case and the trailing dot do not make it another target.
	h, task := newRecordHarness(t, []spec.Step{aliasStep("point", "Green.ELB.amazonaws.com")}, aliasRecord(recordFQN, "green.elb.amazonaws.com.", false))
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	pin := route53PlanOf(t, m, 0).Route53
	// The record is carried (Before and After identical) so the console can say where it points.
	if pin == nil || !pin.Unchanged || len(pin.Changes) != 1 || !reflect.DeepEqual(pin.Changes[0].Before, pin.Changes[0].After) || pin.Changes[0].Before.AliasTarget == nil {
		t.Errorf("pin = %+v", pin)
	}
	if c, _ := check(m, "site", "record change point"); c.Detail != `the record already points at "green.elb.amazonaws.com."` {
		t.Errorf("record change = %q", c.Detail)
	}
}

func TestARoute53PlanOfChainedStepsStartsEachFromWhatTheEarlierOneLeavesWithoutReadingAgain(t *testing.T) {
	steps := []spec.Step{
		weightsStep("ten", map[string]string{"blue": "90", "green": "10"}),
		weightsStep("half", map[string]string{"blue": "50", "green": "50"}),
		weightsStep("all", map[string]string{"blue": "0", "green": "100"}),
	}
	h, task := newRecordHarness(t, steps, bluegreen(100, 0)...)
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	for i, want := range [][4]int64{{100, 90, 0, 10}, {90, 50, 10, 50}, {50, 0, 50, 100}} {
		pin := route53PlanOf(t, m, i).Route53
		if pin == nil || len(pin.Changes) != 2 {
			t.Fatalf("step %d: pin = %+v", i, pin)
		}
		got := [4]int64{weightOfPlan(pin.Changes[0].Before), weightOfPlan(pin.Changes[0].After), weightOfPlan(pin.Changes[1].Before), weightOfPlan(pin.Changes[1].After)}
		if got != want {
			t.Errorf("step %d: blue %d -> %d, green %d -> %d; want %v", i, got[0], got[1], got[2], got[3], want)
		}
		if pin.Changes[0].Before.HealthCheckID != "hc-blue" || len(pin.Changes[0].Before.Values) != 1 {
			t.Errorf("step %d: the derived record is not whole: %+v", i, pin.Changes[0].Before)
		}
	}
	if h.r53.count("GetHostedZone") != 1 || h.r53.count("ListResourceRecordSets") != 1 {
		t.Errorf("calls = %v: the later steps are worked out from the plan, not read", h.r53.calls)
	}
	for _, name := range []string{"hosted zone exists half", "record exists half", "record change half", "record change all"} {
		if c, ok := check(m, "site", name); !ok || c.Status != "passed" {
			t.Errorf("check %q = %+v (%v)", name, c, ok)
		}
	}
}

func TestARoute53PlanOfAChainedStepSeesWhatTheEarlierOneLeavesNotTheRecord(t *testing.T) {
	// The record holds 100/0; the earlier step moves it to 0/100, so the later one
	// naming 0/100 changes nothing, and one naming all zero is refused.
	steps := []spec.Step{
		weightsStep("first", map[string]string{"blue": "0", "green": "100"}),
		weightsStep("again", map[string]string{"blue": "0", "green": "100"}),
	}
	h, task := newRecordHarness(t, steps, bluegreen(100, 0)...)
	_, m := h.run(t, task)
	if pin := route53PlanOf(t, m, 1).Route53; pin == nil || !pin.Unchanged || len(pin.Changes) != 0 {
		t.Errorf("pin = %+v", pin)
	}
	steps[1].Weights = map[string]string{"green": "0"}
	h, task = newRecordHarness(t, steps, bluegreen(100, 0)...)
	out, m := h.run(t, task)
	c, _ := check(m, "site", "record change again")
	if out.State != "failed" || c.Status != "failed" || !strings.Contains(c.Detail, "every weight of record") {
		t.Errorf("state %q, check %+v", out.State, c)
	}
}

func TestARoute53PlanOfAChainedStepStartsFromTheReadRecordWhenTheEarlierOneIsSkipped(t *testing.T) {
	skipped := weightsStep("ten", map[string]string{"blue": "90", "green": "10"})
	skipped.When = `{label} == "dev"`
	steps := []spec.Step{skipped, weightsStep("half", map[string]string{"blue": "50", "green": "50"})}
	h, task := newRecordHarness(t, steps, bluegreen(100, 0)...)
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	if got := serviceOf(t, m, "site").Steps; len(got) != 1 || got[0].Name != "half" {
		t.Fatalf("steps = %+v", got)
	}
	pin := route53PlanOf(t, m, 0).Route53
	if pin == nil || weightOfPlan(pin.Changes[0].Before) != 100 || weightOfPlan(pin.Changes[1].Before) != 0 {
		t.Errorf("pin = %+v, want what was read", pin)
	}
}

func TestARoute53PlanKeepsRecordsOfOtherTypesAndNamesApart(t *testing.T) {
	// A step on app.x.com AAAA is not chained to the one on app.x.com A.
	aaaa := weightsStep("v6", map[string]string{"blue": "0", "green": "100"})
	aaaa.RecordType = "AAAA"
	sets := bluegreen(100, 0)
	for _, set := range bluegreen(100, 0) {
		set.Type = r53types.RRTypeAaaa
		sets = append(sets, set)
	}
	h, task := newRecordHarness(t, []spec.Step{weightsStep("v4", map[string]string{"blue": "0", "green": "100"}), aaaa}, sets...)
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	if pin := route53PlanOf(t, m, 1).Route53; pin == nil || pin.Type != "AAAA" || weightOfPlan(pin.Changes[0].Before) != 100 {
		t.Errorf("pin = %+v", pin)
	}
	if h.r53.count("ListResourceRecordSets") != 2 {
		t.Errorf("calls = %v, want a read for each record", h.r53.calls)
	}
}

// --- restore ----------------------------------------------------------------

func recordSource(step string, mode string, changes ...manifest.RecordChange) engine.RecordSource {
	return engine.RecordSource{Step: step, Use: "route53-record", Change: manifest.RecordChangeIntent{
		Zone: zoneID, Account: account, Name: recordFQN, Type: "A", Mode: mode, Changes: changes,
	}}
}

func recordOf(id string, weight int64) manifest.Route53Record {
	return manifest.Route53Record{SetIdentifier: id, Weight: int64Of(weight), TTL: int64Of(60), Values: []string{"192.0.2." + id}, HealthCheckID: "hc-" + id}
}

func weightChange(id string, from, to int64) manifest.RecordChange {
	return manifest.RecordChange{Before: recordOf(id, from), After: recordOf(id, to)}
}

// recordRestoreHarness adds a finished source run #12 that moved blue 100 -> 0
// and green 0 -> 100, and a restore task for it. The record holds 0/100 now.
func recordRestoreHarness(t *testing.T, sources ...engine.RecordSource) (*recordHarness, queue.Claimed) {
	t.Helper()
	h, task := newRecordHarness(t, []spec.Step{weightsStep("shift", map[string]string{"blue": "0", "green": "100"})}, bluegreen(0, 100)...)
	if len(sources) == 0 {
		sources = []engine.RecordSource{recordSource("shift", "weights", weightChange("blue", 100, 0), weightChange("green", 0, 100))}
	}
	source := manifest.Manifest{RunID: 12, Environment: "prod-1", Label: "prod", AWSAccount: account,
		Services: []manifest.Service{{Name: "site", Group: "site", Steps: []manifest.StepPlan{{Name: "shift", Use: "route53-record"}}}}}
	source.ID = manifest.Identity(source)
	h.deps.SourceRun = func(context.Context, int64) (store.Run, error) {
		return store.Run{ID: 12, Kind: "deploy", Manifest: mustJSON(t, source)}, nil
	}
	h.deps.RestoreScopes = func(context.Context, int64) (engine.RestoreScopes, error) {
		return engine.RestoreScopes{"site": &engine.RestoreScope{Records: sources}}, nil
	}
	restore := claimed(t, "prod", engine.Selection{"restore": {Services: map[string]string{"site": ""}}})
	parent := int64(12)
	restore.Run.Kind, restore.Run.ParentRunID = "restore", &parent
	restore.Run.JobSnapshot = task.Run.JobSnapshot
	return h, restore
}

func TestARestoreOfARecordPinsWhatTheRunLeftAndWhatIsPutBack(t *testing.T) {
	h, task := recordRestoreHarness(t)
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	site := serviceOf(t, m, "site")
	if len(site.Steps) != 1 || site.Steps[0].Name != "restore-route53-record-shift" || site.Steps[0].Use != "restore-route53-record" || site.Steps[0].Unreadable {
		t.Fatalf("steps = %+v", site.Steps)
	}
	plan := site.Steps[0]
	if got := plan.RestoreRoute53; got == nil || *got != (manifest.RestoreRoute53Source{SourceRun: 12, SourceStep: "shift"}) {
		t.Errorf("restore source = %+v", got)
	}
	pin := plan.Route53
	if pin == nil || pin.Zone != zoneID || pin.ZoneName != "x.com" || pin.Account != account || pin.Name != recordFQN || pin.Type != "A" || pin.Mode != "weights" || len(pin.Changes) != 2 {
		t.Fatalf("pin = %+v", pin)
	}
	blue, green := pin.Changes[0], pin.Changes[1]
	if blue.Before.SetIdentifier != "blue" || weightOfPlan(blue.Before) != 0 || weightOfPlan(blue.After) != 100 || weightOfPlan(green.Before) != 100 || weightOfPlan(green.After) != 0 {
		t.Errorf("changes = %+v", pin.Changes)
	}
	if strings.Join(pin.SetIdentifiers, ",") != "blue,green" {
		t.Errorf("set identifiers = %v", pin.SetIdentifiers)
	}
	if c, ok := check(m, "site", "record unchanged shift"); !ok || c.Status != "passed" {
		t.Errorf("check = %+v (%v)", c, ok)
	}
	if h.r53.count("GetHostedZone") != 1 || h.r53.count("ListResourceRecordSets") != 1 {
		t.Errorf("calls = %v, want one of each", h.r53.calls)
	}
}

func TestARestoreOfChainedStepsIsOneStepFromTheFirstBeforeToTheLastAfter(t *testing.T) {
	h, task := recordRestoreHarness(t,
		recordSource("ten", "weights", weightChange("blue", 100, 90), weightChange("green", 0, 10)),
		recordSource("half", "weights", weightChange("blue", 90, 50), weightChange("green", 10, 50)),
		recordSource("all", "weights", weightChange("blue", 50, 0), weightChange("green", 50, 100)),
	)
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	site := serviceOf(t, m, "site")
	if len(site.Steps) != 1 || site.Steps[0].Name != "restore-route53-record-ten" {
		t.Fatalf("steps = %+v", site.Steps)
	}
	pin := site.Steps[0].Route53
	if weightOfPlan(pin.Changes[0].Before) != 0 || weightOfPlan(pin.Changes[0].After) != 100 || weightOfPlan(pin.Changes[1].Before) != 100 || weightOfPlan(pin.Changes[1].After) != 0 {
		t.Errorf("changes = %+v", pin.Changes)
	}
}

func TestARestoreShowsTheRecordsTheRunDidNotChangeAsOthers(t *testing.T) {
	h, task := recordRestoreHarness(t)
	h.r53.zones[account+" "+zoneID].sets = append(bluegreen(0, 100), weighted(recordFQN, "red", 7))
	_, m := h.run(t, task)
	pin := route53PlanOf(t, m, 0).Route53
	if pin == nil || strings.Join(pin.SetIdentifiers, ",") != "blue,green,red" || fmt.Sprint(pin.Others) != "[{red 7}]" {
		t.Errorf("pin = %+v", pin)
	}
}

func TestARestorePlanFailsWhenARecordWasChangedSinceTheRun(t *testing.T) {
	ttl := weighted(recordFQN, "green", 100)
	ttl.TTL = aws.Int64(30)
	cases := []struct {
		name string
		sets []r53types.ResourceRecordSet
		want string
	}{
		{"weights", bluegreen(50, 50), `the weights of record "app.x.com" are blue 50, green 50 now, not blue 0, green 100 that run #12 set: it was changed since, so it is left as it is`},
		{"another difference", []r53types.ResourceRecordSet{weighted(recordFQN, "blue", 0), ttl},
			`record "app.x.com" (green) is not as run #12 left it: TTL 30, not 60; it was changed since, so it is left as it is`},
		{"a set identifier that is gone", []r53types.ResourceRecordSet{weighted(recordFQN, "blue", 0)},
			`record "app.x.com" (green) is not as run #12 left it: it no longer exists; it was changed since, so it is left as it is`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, task := recordRestoreHarness(t)
			h.r53.zones[account+" "+zoneID].sets = tc.sets
			out, m := h.run(t, task)
			c, ok := check(m, "site", "record unchanged shift")
			if out.State != "failed" || !ok || c.Status != "failed" || c.Detail != tc.want {
				t.Fatalf("state %q, check %+v (%v)\nwant %q", out.State, c, ok, tc.want)
			}
			if !route53PlanOf(t, m, 0).Unreadable {
				t.Error("a failed plan must be marked unreadable")
			}
		})
	}
}

func TestARestorePlanFailsWhenAnAliasWasPointedElsewhereSinceTheRun(t *testing.T) {
	alias := func(target string) manifest.Route53Record {
		return manifest.Route53Record{AliasTarget: &manifest.Route53Alias{DNSName: target, HostedZoneID: "Z215JYRZR1TBD5", EvaluateTargetHealth: true}}
	}
	run := func(now string) (queue.Outcome, manifest.Manifest) {
		h, task := recordRestoreHarness(t, recordSource("point", "alias", manifest.RecordChange{Before: alias("blue.elb.amazonaws.com"), After: alias("green.elb.amazonaws.com")}))
		h.r53.zones[account+" "+zoneID].sets = []r53types.ResourceRecordSet{aliasRecord(recordFQN, now, true)}
		return h.run(t, task)
	}
	// The target as Route 53 returns it (lower case, trailing dot) is the one the run set.
	out, m := run("Green.elb.amazonaws.com.")
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	pin := route53PlanOf(t, m, 0).Route53
	if pin == nil || pin.Mode != "alias" || len(pin.Changes) != 1 || pin.Changes[0].After.AliasTarget.DNSName != "blue.elb.amazonaws.com" {
		t.Errorf("pin = %+v", pin)
	}
	out, m = run("yellow.elb.amazonaws.com.")
	c, _ := check(m, "site", "record unchanged point")
	want := `record "app.x.com" points at "yellow.elb.amazonaws.com." now, not at "green.elb.amazonaws.com" that run #12 set: it was changed since, so it is left as it is`
	if out.State != "failed" || c.Status != "failed" || c.Detail != want {
		t.Errorf("state %q, check %+v\nwant %q", out.State, c, want)
	}
}

func TestARestorePlanFailsWhenTheZoneOrTheRecordCannotBeRead(t *testing.T) {
	h, task := recordRestoreHarness(t)
	h.r53.denied["ListResourceRecordSets"] = true
	out, m := h.run(t, task)
	if c, ok := check(m, "site", "record unchanged shift"); out.State != "failed" || !ok || c.Status != "failed" || !strings.Contains(c.Detail, "route53:ListResourceRecordSets") {
		t.Errorf("state %q, check %+v (%v)", out.State, c, ok)
	}
	h, task = recordRestoreHarness(t)
	delete(h.r53.zones, account+" "+zoneID)
	out, m = h.run(t, task)
	if c, ok := check(m, "site", "hosted zone exists shift"); out.State != "failed" || !ok || c.Status != "failed" || !strings.Contains(c.Detail, "hosted zone "+zoneID+" cannot be read in account "+account) {
		t.Errorf("state %q, check %+v (%v)", out.State, c, ok)
	}
}

func TestARoute53PlanOfChainedStepsFollowsNeedsNotTheOrderOfTheFile(t *testing.T) {
	// "all" needs "half", which needs "ten"; the file lists them the other way round.
	ten := weightsStep("ten", map[string]string{"blue": "90", "green": "10"})
	half := weightsStep("half", map[string]string{"blue": "50", "green": "50"})
	half.Needs = []spec.Need{{Step: "ten"}}
	all := weightsStep("all", map[string]string{"blue": "0", "green": "100"})
	all.Needs = []spec.Need{{Step: "half"}}
	h, task := newRecordHarness(t, []spec.Step{all, half, ten}, bluegreen(100, 0)...)
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	pins := map[string]*manifest.PlannedRecord{}
	for _, step := range serviceOf(t, m, "site").Steps {
		pins[step.Name] = step.Route53
	}
	for name, want := range map[string][2]int64{"ten": {100, 90}, "half": {90, 50}, "all": {50, 0}} {
		pin := pins[name]
		if pin == nil || len(pin.Changes) != 2 || weightOfPlan(pin.Changes[0].Before) != want[0] || weightOfPlan(pin.Changes[0].After) != want[1] {
			t.Errorf("%s: pin = %+v, want blue %d -> %d", name, pin, want[0], want[1])
		}
	}
	if h.r53.count("ListResourceRecordSets") != 1 {
		t.Errorf("calls = %v, want one read", h.r53.calls)
	}
}

func TestARoute53PlanOfChainedStepsFollowsNeedsThroughAStepThatIsNoRecord(t *testing.T) {
	// shift-50 needs only the check, which needs shift-10; listed in reverse.
	ten := weightsStep("shift-10", map[string]string{"blue": "90", "green": "10"})
	pause := spec.Step{Name: "check", Use: "verify", Group: "site", URL: "https://{service}.example.com", Needs: []spec.Need{{Step: "shift-10"}}}
	half := weightsStep("shift-50", map[string]string{"blue": "50", "green": "50"})
	half.Needs = []spec.Need{{Step: "check"}}
	h, task := newRecordHarness(t, []spec.Step{half, pause, ten}, bluegreen(100, 0)...)
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	pins := map[string]*manifest.PlannedRecord{}
	for _, step := range serviceOf(t, m, "site").Steps {
		pins[step.Name] = step.Route53
	}
	for name, want := range map[string][2]int64{"shift-10": {100, 90}, "shift-50": {90, 50}} {
		pin := pins[name]
		if pin == nil || len(pin.Changes) != 2 || weightOfPlan(pin.Changes[0].Before) != want[0] || weightOfPlan(pin.Changes[0].After) != want[1] {
			t.Errorf("%s: pin = %+v, want blue %d -> %d", name, pin, want[0], want[1])
		}
	}
	if h.r53.count("ListResourceRecordSets") != 1 {
		t.Errorf("calls = %v, want one read", h.r53.calls)
	}
}
