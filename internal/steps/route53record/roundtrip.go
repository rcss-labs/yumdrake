package route53record

import (
	"fmt"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/route53/types"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// fromSDK is a record set as Route 53 returned it, in the form the plan pins.
// unsupported names a setting of the record the pin has no place for (another
// routing policy, a traffic policy instance): such a record cannot be deleted
// and created again without losing it, so the step never changes one.
func fromSDK(rrs types.ResourceRecordSet) (rec manifest.Route53Record, unsupported string) {
	rec = manifest.Route53Record{
		SetIdentifier: aws.ToString(rrs.SetIdentifier),
		Weight:        copyInt(rrs.Weight),
		TTL:           copyInt(rrs.TTL),
		HealthCheckID: aws.ToString(rrs.HealthCheckId),
	}
	for _, value := range rrs.ResourceRecords {
		rec.Values = append(rec.Values, aws.ToString(value.Value))
	}
	if rrs.AliasTarget != nil {
		rec.AliasTarget = &manifest.Route53Alias{
			DNSName:              aws.ToString(rrs.AliasTarget.DNSName),
			HostedZoneID:         aws.ToString(rrs.AliasTarget.HostedZoneId),
			EvaluateTargetHealth: rrs.AliasTarget.EvaluateTargetHealth,
		}
	}
	switch {
	case rrs.Region != "":
		unsupported = "a latency routing region"
	case rrs.Failover != "":
		unsupported = "a failover role"
	case rrs.GeoLocation != nil:
		unsupported = "a geolocation"
	case rrs.GeoProximityLocation != nil:
		unsupported = "a geoproximity location"
	case rrs.CidrRoutingConfig != nil:
		unsupported = "a CIDR routing configuration"
	case rrs.AZAffinity != nil:
		unsupported = "an availability zone affinity"
	case rrs.MultiValueAnswer != nil:
		unsupported = "multivalue answer routing"
	case rrs.TrafficPolicyInstanceId != nil:
		unsupported = "a traffic policy instance"
	}
	return rec, unsupported
}

// toSDK is the record set to send for a pinned record of the given name and
// type. Every field of the pin is written and nothing else is added, so a
// DELETE of it matches the record as read and a CREATE of it holds what the
// plan said.
func toSDK(name, recordType string, rec manifest.Route53Record) types.ResourceRecordSet {
	rrs := types.ResourceRecordSet{
		Name:          aws.String(name),
		Type:          types.RRType(recordType),
		Weight:        copyInt(rec.Weight),
		TTL:           copyInt(rec.TTL),
		SetIdentifier: optional(rec.SetIdentifier),
		HealthCheckId: optional(rec.HealthCheckID),
	}
	for _, value := range rec.Values {
		rrs.ResourceRecords = append(rrs.ResourceRecords, types.ResourceRecord{Value: aws.String(value)})
	}
	if rec.AliasTarget != nil {
		rrs.AliasTarget = &types.AliasTarget{
			DNSName:              aws.String(rec.AliasTarget.DNSName),
			HostedZoneId:         aws.String(rec.AliasTarget.HostedZoneID),
			EvaluateTargetHealth: rec.AliasTarget.EvaluateTargetHealth,
		}
	}
	return rrs
}

func optional(text string) *string {
	if text == "" {
		return nil
	}
	return aws.String(text)
}

func copyInt(p *int64) *int64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func sameInt(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// sameRecord says whether two pinned records are the same record. DNS names of
// an alias target compare the way Route 53 compares names (case and a trailing
// dot do not matter); everything else is exact.
func sameRecord(a, b manifest.Route53Record) bool {
	if a.SetIdentifier != b.SetIdentifier || a.HealthCheckID != b.HealthCheckID ||
		!sameInt(a.Weight, b.Weight) || !sameInt(a.TTL, b.TTL) || !slices.Equal(a.Values, b.Values) {
		return false
	}
	if a.AliasTarget == nil || b.AliasTarget == nil {
		return a.AliasTarget == b.AliasTarget
	}
	return spec.NormalizeRecordName(a.AliasTarget.DNSName) == spec.NormalizeRecordName(b.AliasTarget.DNSName) &&
		a.AliasTarget.HostedZoneID == b.AliasTarget.HostedZoneID &&
		a.AliasTarget.EvaluateTargetHealth == b.AliasTarget.EvaluateTargetHealth
}

// describe is a record in a few words for a failure text.
func describe(rec manifest.Route53Record) string {
	var parts []string
	if rec.SetIdentifier != "" {
		parts = append(parts, fmt.Sprintf("%q", rec.SetIdentifier))
	}
	if rec.Weight != nil {
		parts = append(parts, fmt.Sprintf("weight %d", *rec.Weight))
	}
	if rec.TTL != nil {
		parts = append(parts, fmt.Sprintf("TTL %d", *rec.TTL))
	}
	if len(rec.Values) > 0 {
		parts = append(parts, "values "+strings.Join(rec.Values, ", "))
	}
	if rec.AliasTarget != nil {
		parts = append(parts, fmt.Sprintf("alias to %q", rec.AliasTarget.DNSName))
	}
	if rec.HealthCheckID != "" {
		parts = append(parts, "health check "+rec.HealthCheckID)
	}
	if len(parts) == 0 {
		return "no settings"
	}
	return strings.Join(parts, ", ")
}
