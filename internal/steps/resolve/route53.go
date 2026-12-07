package resolve

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/route53"
	r53types "github.com/aws/aws-sdk-go-v2/service/route53/types"

	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// Check names of route53-record and restore-route53-record; each is followed by
// " <step name>" (for a restore, the name of the source step).
const (
	checkZoneExists      = "hosted zone exists"
	checkRecordExists    = "record exists"
	checkRecordChange    = "record change"
	checkRecordUnchanged = "record unchanged"
)

// route53Region is where the Route 53 API is signed: the service is global.
const route53Region = "us-east-1"

// maxRecordSetSize is the most records of one name and type a step changes.
const maxRecordSetSize = 100

// recordKey names one record set: the zone's account and id, the normalised
// name and the type.
type recordKey struct{ account, zone, name, kind string }

// zoneInfo is what GetHostedZone says about a zone.
type zoneInfo struct {
	name    string // without the trailing dot
	private bool
}

func (z zoneInfo) visibility() string {
	if z.private {
		return "private"
	}
	return "public"
}

// recordState is a record set as the plan of the steps so far leaves it. Later
// steps of the service on the same record start from it, not from a read.
type recordState struct {
	zone    zoneInfo
	records []manifest.Route53Record
}

// readRecordSet reads the zone and every record set of the zone with exactly the
// name and type, as one logged call each. problem says why there is none; check
// names the check that failed.
func (s *serviceRun) readRecordSet(ctx context.Context, account, zoneID, name, kind string, checkInZone bool) (zone zoneInfo, records []manifest.Route53Record, check, problem string) {
	clients, err := s.r.clientsForAccount(ctx, account, route53Region)
	if err != nil {
		return zone, nil, checkZoneExists, ErrorDetail("sign-in", err)
	}
	if clients.Route53 == nil {
		return zone, nil, checkZoneExists, "the Route 53 client is not available"
	}
	var zoneOut *route53.GetHostedZoneOutput
	err = s.call(ctx, "route53:GetHostedZone", zoneID, func(ctx context.Context) (callErr error) {
		zoneOut, callErr = clients.Route53.GetHostedZone(ctx, &route53.GetHostedZoneInput{Id: aws.String(zoneID)})
		return callErr
	})
	switch {
	case err != nil:
		return zone, nil, checkZoneExists, fmt.Sprintf("hosted zone %s cannot be read in account %s: %s", zoneID, account, ErrorDetail("route53:GetHostedZone", err))
	case zoneOut.HostedZone == nil:
		return zone, nil, checkZoneExists, fmt.Sprintf("hosted zone %s cannot be read in account %s: route53:GetHostedZone answered without a zone", zoneID, account)
	}
	zone = zoneInfo{name: spec.NormalizeRecordName(aws.ToString(zoneOut.HostedZone.Name)), private: zoneOut.HostedZone.Config != nil && zoneOut.HostedZone.Config.PrivateZone}
	if checkInZone && name != zone.name && !strings.HasSuffix(name, "."+zone.name) {
		return zone, nil, checkRecordExists, fmt.Sprintf("record %q is not in zone %s (%s)", name, zone.name, zoneID)
	}

	// One more than the limit, to tell a set that is too big from one that just fits.
	var listOut *route53.ListResourceRecordSetsOutput
	err = s.call(ctx, "route53:ListResourceRecordSets", zoneID, func(ctx context.Context) (callErr error) {
		listOut, callErr = clients.Route53.ListResourceRecordSets(ctx, &route53.ListResourceRecordSetsInput{
			HostedZoneId: aws.String(zoneID), StartRecordName: aws.String(name), StartRecordType: r53types.RRType(kind), MaxItems: aws.Int32(maxRecordSetSize + 1),
		})
		return callErr
	})
	if err != nil {
		return zone, nil, checkRecordExists, ErrorDetail("route53:ListResourceRecordSets", err)
	}
	var managed bool
	for _, set := range listOut.ResourceRecordSets {
		if spec.NormalizeRecordName(aws.ToString(set.Name)) != name || string(set.Type) != kind {
			continue
		}
		managed = managed || aws.ToString(set.TrafficPolicyInstanceId) != ""
		records = append(records, recordOf(set))
	}
	switch {
	case len(records) == 0:
		return zone, nil, checkRecordExists, fmt.Sprintf("zone %s has no %s record %q", zoneID, kind, name)
	case managed:
		return zone, nil, checkRecordExists, fmt.Sprintf("record %q is managed by a traffic policy and cannot be changed here", name)
	case len(records) > maxRecordSetSize:
		return zone, nil, checkRecordExists, fmt.Sprintf("record %q has more than %d records", name, maxRecordSetSize)
	}
	sort.SliceStable(records, func(i, j int) bool { return records[i].SetIdentifier < records[j].SetIdentifier })
	return zone, records, "", ""
}

// recordOf is the record set as Route 53 returned it.
func recordOf(set r53types.ResourceRecordSet) manifest.Route53Record {
	record := manifest.Route53Record{SetIdentifier: aws.ToString(set.SetIdentifier), Weight: set.Weight, TTL: set.TTL, HealthCheckID: aws.ToString(set.HealthCheckId)}
	for _, value := range set.ResourceRecords {
		record.Values = append(record.Values, aws.ToString(value.Value))
	}
	if set.AliasTarget != nil {
		record.AliasTarget = &manifest.Route53Alias{
			DNSName: aws.ToString(set.AliasTarget.DNSName), HostedZoneID: aws.ToString(set.AliasTarget.HostedZoneId), EvaluateTargetHealth: set.AliasTarget.EvaluateTargetHealth,
		}
	}
	return record
}

func copyRecord(record manifest.Route53Record) manifest.Route53Record {
	copied := record
	copied.Values = append([]string(nil), record.Values...)
	if record.Weight != nil {
		weight := *record.Weight
		copied.Weight = &weight
	}
	if record.AliasTarget != nil {
		alias := *record.AliasTarget
		copied.AliasTarget = &alias
	}
	return copied
}

func copyRecords(records []manifest.Route53Record) []manifest.Route53Record {
	copied := make([]manifest.Route53Record, len(records))
	for i, record := range records {
		copied[i] = copyRecord(record)
	}
	return copied
}

func sameInt64(a, b *int64) bool { return (a == nil && b == nil) || (a != nil && b != nil && *a == *b) }

func sameAlias(a, b *manifest.Route53Alias) bool {
	if a == nil || b == nil {
		return a == b
	}
	return spec.NormalizeRecordName(a.DNSName) == spec.NormalizeRecordName(b.DNSName) && a.HostedZoneID == b.HostedZoneID && a.EvaluateTargetHealth == b.EvaluateTargetHealth
}

func sameValues(a, b []string) bool {
	a, b = append([]string(nil), a...), append([]string(nil), b...)
	sort.Strings(a)
	sort.Strings(b)
	return strings.Join(a, "\n") == strings.Join(b, "\n") && len(a) == len(b)
}

// differences says what differs between a record as it is now and as it was
// left, for the refusal of a restore; empty when they are the same.
func differences(now, left manifest.Route53Record) string {
	var parts []string
	if !sameInt64(now.Weight, left.Weight) {
		parts = append(parts, fmt.Sprintf("weight %s, not %s", int64Text(now.Weight), int64Text(left.Weight)))
	}
	if !sameInt64(now.TTL, left.TTL) {
		parts = append(parts, fmt.Sprintf("TTL %s, not %s", int64Text(now.TTL), int64Text(left.TTL)))
	}
	if !sameValues(now.Values, left.Values) {
		parts = append(parts, fmt.Sprintf("values %s, not %s", strings.Join(now.Values, " "), strings.Join(left.Values, " ")))
	}
	if !sameAlias(now.AliasTarget, left.AliasTarget) {
		parts = append(parts, fmt.Sprintf("alias target %s, not %s", aliasText(now.AliasTarget), aliasText(left.AliasTarget)))
	}
	if now.HealthCheckID != left.HealthCheckID {
		parts = append(parts, fmt.Sprintf("health check %q, not %q", now.HealthCheckID, left.HealthCheckID))
	}
	return strings.Join(parts, ", ")
}

func int64Text(v *int64) string {
	if v == nil {
		return "none"
	}
	return strconv.FormatInt(*v, 10)
}

func aliasText(alias *manifest.Route53Alias) string {
	if alias == nil {
		return "none"
	}
	return fmt.Sprintf("%q (zone %s, evaluate target health %t)", alias.DNSName, alias.HostedZoneID, alias.EvaluateTargetHealth)
}

// weightText lists records as "blue 50, green 50".
func weightText(records []manifest.Route53Record) string {
	parts := make([]string, len(records))
	for i, record := range records {
		parts[i] = fmt.Sprintf("%s %s", record.SetIdentifier, int64Text(record.Weight))
	}
	return strings.Join(parts, ", ")
}

func setIdentifiersOf(records []manifest.Route53Record) []string {
	ids := make([]string, len(records))
	for i, record := range records {
		ids[i] = record.SetIdentifier
	}
	sort.Strings(ids)
	return ids
}

// recordOutcome is what a step does to the record set it was given.
type recordOutcome struct {
	changes   []manifest.RecordChange
	left      []manifest.Route53Record // the records as the step leaves them
	unchanged bool
	detail    string // what the check says
}

// weightsOutcome works out what a weights step does to the records of a
// weighted set: only the named records whose weight differs change; every
// weight of the set must stay answerable. problem is "" when it is fine.
func weightsOutcome(name string, current []manifest.Route53Record, weights map[string]string) (outcome recordOutcome, problem string) {
	for _, record := range current {
		if record.Weight == nil {
			return outcome, fmt.Sprintf("record %q is not a weighted record", name)
		}
	}
	ids := setIdentifiersOf(current)
	exists := make(map[string]bool, len(ids))
	for _, id := range ids {
		exists[id] = true
	}
	named := make([]string, 0, len(weights))
	for id := range weights {
		named = append(named, id)
	}
	sort.Strings(named)
	wanted := make(map[string]int64, len(weights))
	for _, id := range named {
		weight, err := strconv.ParseInt(weights[id], 10, 64)
		if err != nil {
			return outcome, fmt.Sprintf("weights %q: %q is not an integer", id, weights[id])
		}
		if !exists[id] {
			return outcome, fmt.Sprintf("record %q has no set identifier %q; it has %s", name, id, Quoted(ids))
		}
		wanted[id] = weight
	}
	outcome.left = copyRecords(current)
	allZero := true
	var lines []string
	for i, record := range current {
		weight, isNamed := wanted[record.SetIdentifier]
		switch {
		case isNamed && weight != *record.Weight:
			after := copyRecord(record)
			after.Weight = &weight
			outcome.changes = append(outcome.changes, manifest.RecordChange{Before: copyRecord(record), After: after})
			outcome.left[i] = copyRecord(after)
			lines = append(lines, fmt.Sprintf("%s %d -> %d", record.SetIdentifier, *record.Weight, weight))
		case isNamed:
			lines = append(lines, fmt.Sprintf("%s %d", record.SetIdentifier, weight))
		default:
			lines = append(lines, fmt.Sprintf("%s %d unchanged", record.SetIdentifier, *record.Weight))
		}
		if *outcome.left[i].Weight != 0 {
			allZero = false
		}
	}
	if allZero {
		return outcome, fmt.Sprintf("every weight of record %q would be 0: Route 53 then answers with all of them equally", name)
	}
	outcome.unchanged = len(outcome.changes) == 0
	if outcome.unchanged {
		outcome.detail = "the record already has these weights"
	} else {
		outcome.detail = fmt.Sprintf("record %q: %s", name, strings.Join(lines, ", "))
	}
	return outcome, ""
}

// aliasOutcome works out what an alias step does to a simple alias record.
func aliasOutcome(name string, current []manifest.Route53Record, target *spec.AliasTarget) (outcome recordOutcome, problem string) {
	if len(current) != 1 || current[0].SetIdentifier != "" || current[0].Weight != nil || current[0].AliasTarget == nil {
		return outcome, fmt.Sprintf("record %q is not a simple alias record", name)
	}
	before := current[0]
	now := *before.AliasTarget
	next := manifest.Route53Alias{DNSName: target.Name, HostedZoneID: target.Zone, EvaluateTargetHealth: now.EvaluateTargetHealth}
	if target.EvaluateTargetHealth != nil {
		next.EvaluateTargetHealth = *target.EvaluateTargetHealth
	}
	if spec.NormalizeRecordName(next.DNSName) == spec.NormalizeRecordName(now.DNSName) {
		next.DNSName = now.DNSName
	}
	outcome.left = copyRecords(current)
	if next == now {
		outcome.unchanged = true
		outcome.detail = fmt.Sprintf("the record already points at %q", now.DNSName)
		// Carried unchanged so the console and CLI can say where the record points.
		outcome.changes = []manifest.RecordChange{{Before: copyRecord(before), After: copyRecord(before)}}
		return outcome, ""
	}
	after := copyRecord(before)
	after.AliasTarget = &next
	outcome.changes = []manifest.RecordChange{{Before: copyRecord(before), After: after}}
	outcome.left = []manifest.Route53Record{copyRecord(after)}
	outcome.detail = fmt.Sprintf("record %q points at %q now and will point at %q", name, now.DNSName, next.DNSName)
	return outcome, ""
}

// planRecord reads the zone and the record set a route53-record step changes
// and pins the records it changes, whole as read and whole as they will be
// written. A later step of the service on the same record starts from what the
// earlier one leaves, worked out from its plan; an earlier step that is not
// planned (its when is false) leaves nothing, so the later one starts from
// what is read. It changes nothing.
func (s *serviceRun) planRecord(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	pin := plan.Route53
	if pin == nil {
		pin = &manifest.PlannedRecord{}
		plan.Route53 = pin
	}
	name := spec.NormalizeRecordName(step.Record)
	account, kind := pin.Account, step.EffectiveRecordType()
	zoneCheck, recordCheck, changeCheck := checkZoneExists+" "+step.Name, checkRecordExists+" "+step.Name, checkRecordChange+" "+step.Name
	fail := func(check, problem string) {
		plan.Unreadable = true
		s.add(&s.core, check, "failed", problem)
	}

	key := recordKey{account, step.Zone, name, kind}
	state, chained := s.records[key]
	var zone zoneInfo
	var current []manifest.Route53Record
	if chained {
		zone, current = state.zone, state.records
	} else {
		var check, problem string
		zone, current, check, problem = s.readRecordSet(ctx, account, step.Zone, name, kind, true)
		if problem != "" {
			fail(check+" "+step.Name, problem)
			return
		}
	}
	pin.ZoneName, pin.Private = zone.name, zone.private
	s.add(&s.core, zoneCheck, "passed", fmt.Sprintf("zone %s (%s, %s) exists in account %s", zone.name, step.Zone, zone.visibility(), account))
	if chained {
		s.add(&s.core, recordCheck, "passed", fmt.Sprintf("%d %s record(s) %q, as the steps before leave them", len(current), kind, name))
	} else {
		s.add(&s.core, recordCheck, "passed", fmt.Sprintf("zone %s has %d %s record(s) %q", step.Zone, len(current), kind, name))
	}

	var outcome recordOutcome
	var problem string
	if step.RecordMode() == spec.RecordModeAlias {
		outcome, problem = aliasOutcome(name, current, step.AliasTarget)
	} else {
		outcome, problem = weightsOutcome(name, current, step.Weights)
	}
	if problem != "" {
		fail(changeCheck, problem)
		return
	}
	pin.Changes, pin.Unchanged = outcome.changes, outcome.unchanged
	if pin.Mode == spec.RecordModeWeights {
		pin.SetIdentifiers = setIdentifiersOf(current)
		pin.Others = othersOf(current, outcome.changes)
	}
	s.add(&s.core, changeCheck, "passed", outcome.detail)
	if s.records == nil {
		s.records = map[recordKey]*recordState{}
	}
	s.records[key] = &recordState{zone: zone, records: outcome.left}
}

// othersOf lists, with their weight, the records of a weighted set the step does not change.
func othersOf(current []manifest.Route53Record, changes []manifest.RecordChange) []manifest.RecordWeight {
	changed := map[string]bool{}
	for _, change := range changes {
		changed[change.Before.SetIdentifier] = true
	}
	var others []manifest.RecordWeight
	for _, record := range current {
		if !changed[record.SetIdentifier] && record.Weight != nil {
			others = append(others, manifest.RecordWeight{SetIdentifier: record.SetIdentifier, Weight: *record.Weight})
		}
	}
	return others
}

// restoreRecord plans the restore of one record set of the run being restored:
// every record the run changed must still be exactly as the run left it, and is
// then put back as it was before the run's first change. Otherwise the plan
// fails naming both and nothing is touched. It is read again when the step runs.
func (s *serviceRun) restoreRecord(ctx context.Context, src engine.RecordRestore) {
	run := s.t.restore.run
	name := spec.NormalizeRecordName(src.Name)
	unchanged := checkRecordUnchanged + " " + src.FirstStep
	pin := &manifest.PlannedRecord{Zone: src.Zone, Account: src.Account, Name: src.Name, Type: src.Type, Mode: src.Mode}
	plan := manifest.StepPlan{
		Name: engine.RestoreRoute53RecordStepName(src.FirstStep), Use: engine.RestoreRoute53RecordUse, Unreadable: true,
		Route53: pin, RestoreRoute53: &manifest.RestoreRoute53Source{SourceRun: run, SourceStep: src.FirstStep},
	}
	defer func() { s.svc.Steps = append(s.svc.Steps, plan) }()

	zone, current, check, problem := s.readRecordSet(ctx, src.Account, src.Zone, name, src.Type, false)
	pin.ZoneName, pin.Private = zone.name, zone.private
	if problem != "" {
		if check == checkZoneExists {
			s.add(&s.core, checkZoneExists+" "+src.FirstStep, "failed", problem)
		} else {
			s.add(&s.core, unchanged, "failed", problem)
		}
		return
	}
	byIdentifier := map[string]manifest.Route53Record{}
	for _, record := range current {
		byIdentifier[record.SetIdentifier] = record
	}
	changes := append([]manifest.RecordChange(nil), src.Changes...)
	sort.SliceStable(changes, func(i, j int) bool { return changes[i].Before.SetIdentifier < changes[j].Before.SetIdentifier })

	// What the records hold now, in the order of the changes, to say beside what the run set.
	var nowRecords, leftRecords []manifest.Route53Record
	for _, change := range changes {
		now, found := byIdentifier[change.Before.SetIdentifier]
		if !found {
			s.add(&s.core, unchanged, "failed", fmt.Sprintf("record %q (%s) is not as run #%d left it: it no longer exists; it was changed since, so it is left as it is", name, change.Before.SetIdentifier, run))
			return
		}
		nowRecords = append(nowRecords, now)
		leftRecords = append(leftRecords, change.Before)
	}
	var weightsDiffer bool
	for i := range nowRecords {
		if !sameInt64(nowRecords[i].Weight, leftRecords[i].Weight) {
			weightsDiffer = true
		}
	}
	for i := range nowRecords {
		difference := differences(nowRecords[i], leftRecords[i])
		if difference == "" {
			continue
		}
		var message string
		switch {
		case src.Mode == spec.RecordModeWeights && weightsDiffer:
			message = fmt.Sprintf("the weights of record %q are %s now, not %s that run #%d set: it was changed since, so it is left as it is", name, weightText(nowRecords), weightText(leftRecords), run)
		case src.Mode == spec.RecordModeAlias && !sameAlias(nowRecords[i].AliasTarget, leftRecords[i].AliasTarget) && nowRecords[i].AliasTarget != nil && leftRecords[i].AliasTarget != nil:
			message = fmt.Sprintf("record %q points at %q now, not at %q that run #%d set: it was changed since, so it is left as it is", name, nowRecords[i].AliasTarget.DNSName, leftRecords[i].AliasTarget.DNSName, run)
		default:
			message = fmt.Sprintf("record %q (%s) is not as run #%d left it: %s; it was changed since, so it is left as it is", name, leftRecords[i].SetIdentifier, run, difference)
		}
		s.add(&s.core, unchanged, "failed", message)
		return
	}
	s.add(&s.core, unchanged, "passed", fmt.Sprintf("record %q is still as run #%d left it", name, run))

	for i, change := range changes {
		// The record as read now is what the step deletes; it is the one the run left.
		pin.Changes = append(pin.Changes, manifest.RecordChange{Before: copyRecord(nowRecords[i]), After: copyRecord(change.After)})
	}
	if src.Mode == spec.RecordModeWeights {
		pin.SetIdentifiers = setIdentifiersOf(current)
		pin.Others = othersOf(current, pin.Changes)
	}
	plan.Unreadable = false
}

// recordStepsInNeedsOrder puts the route53-record steps in the order they run:
// a step comes after every route53-record step it needs, directly or through
// other steps, so that each one is planned from what the steps before it leave.
// They keep the places the route53-record steps had in the list; every other
// step stays where it is.
func (s *serviceRun) recordStepsInNeedsOrder(steps []spec.Step) []spec.Step {
	needs := map[string][]string{}
	for _, step := range s.t.steps {
		for _, need := range step.Needs {
			needs[step.Name] = append(needs[step.Name], need.Step)
		}
	}
	// needsStep says whether a needs b, through any chain of steps.
	needsStep := func(a, b string) bool {
		seen := map[string]bool{}
		queue := append([]string(nil), needs[a]...)
		for len(queue) > 0 {
			name := queue[0]
			queue = queue[1:]
			if name == b {
				return true
			}
			if !seen[name] {
				seen[name] = true
				queue = append(queue, needs[name]...)
			}
		}
		return false
	}
	var records []spec.Step
	for _, step := range steps {
		if step.Use == "route53-record" {
			records = append(records, step)
		}
	}
	var ordered []spec.Step
	for len(records) > 0 {
		pick := 0
		for i, candidate := range records {
			blocked := false
			for j, other := range records {
				if i != j && needsStep(candidate.Name, other.Name) {
					blocked = true
					break
				}
			}
			if !blocked {
				pick = i
				break
			}
		}
		ordered = append(ordered, records[pick])
		records = append(records[:pick], records[pick+1:]...)
	}
	result := make([]spec.Step, len(steps))
	next := 0
	for i, step := range steps {
		if step.Use == "route53-record" {
			result[i] = ordered[next]
			next++
		} else {
			result[i] = step
		}
	}
	return result
}
