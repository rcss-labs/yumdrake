package spec

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// Limits and shapes of a route53-record step. The parser checks the text as
// written, and CheckExpanded checks it again once the placeholders are filled in.
const (
	maxRecordWeights       = 10
	maxRecordSetIdentifier = 128 // characters
	maxRecordName          = 253 // characters
	maxRecordWeight        = 255
)

// recordTypes are the record types a route53-record step may change.
var recordTypes = []string{"A", "AAAA", "CNAME"}

var (
	hostedZoneIDPattern = regexp.MustCompile(`^Z[A-Z0-9]{4,31}$`)
	dnsLabelPattern     = `[A-Za-z0-9_](?:[A-Za-z0-9_-]{0,61}[A-Za-z0-9_])?`
	dnsNamePattern      = regexp.MustCompile(`^(?:` + dnsLabelPattern + `\.)+` + dnsLabelPattern + `\.?$`)
)

// zoneIDProblem says why a hosted zone id is not one, or "" when it is. field
// names the field the value came from.
func zoneIDProblem(field, value string) string {
	if hostedZoneIDPattern.MatchString(value) {
		return ""
	}
	return fmt.Sprintf("%s %q is invalid: expected a hosted zone id such as Z0123456789ABCDEFGHIJ", field, value)
}

// isDNSName says whether the text is a full DNS name of 1 to 253 characters,
// a trailing dot allowed.
func isDNSName(value string) bool {
	return len(value) >= 1 && len(value) <= maxRecordName && dnsNamePattern.MatchString(value)
}

// recordNameProblem says why a record name is not one, or "" when it is.
func recordNameProblem(value string) string {
	if strings.HasPrefix(value, "*.") {
		return fmt.Sprintf("record %q: wildcard records are not supported", value)
	}
	if !isDNSName(value) {
		return fmt.Sprintf("record %q is invalid: expected a full DNS name such as app.example.com", value)
	}
	return ""
}

// aliasNameProblem says why an alias target name is not a DNS name, or "".
func aliasNameProblem(value string) string {
	if isDNSName(value) {
		return ""
	}
	return fmt.Sprintf("alias_target name %q is invalid: expected a DNS name such as green-123.eu-central-1.elb.amazonaws.com", value)
}

// setIdentifierProblem says why a weights key is not a set identifier, or "".
func setIdentifierProblem(set string) string {
	length := utf8.RuneCountInString(set)
	if length >= 1 && length <= maxRecordSetIdentifier && !strings.ContainsAny(set, "{}") {
		return ""
	}
	return fmt.Sprintf("weights set identifier %q is invalid: expected 1 to %d characters with no placeholder", set, maxRecordSetIdentifier)
}

// route53RecordStep reads the fields of a route53-record step: the zone and
// the record it changes, then either the weights of a weighted set or the
// target of a simple alias record.
func (p *parser) route53RecordStep(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	if node := p.require(fields, n, "zone"); node != nil {
		step.Zone = p.template(node, "zone")
		if step.Zone != "" && !strings.ContainsAny(step.Zone, "{}") {
			if problem := zoneIDProblem("zone", step.Zone); problem != "" {
				p.add(node.Line, "%s", problem)
			}
		}
	}
	if node := fields["zone_account"]; node != nil {
		step.ZoneAccount = p.accountField(node, "zone_account")
	}
	if node := p.require(fields, n, "record"); node != nil {
		step.Record = p.template(node, "record")
		if step.Record != "" && !strings.ContainsAny(step.Record, "{}") {
			if problem := recordNameProblem(step.Record); problem != "" {
				p.add(node.Line, "%s", problem)
			}
		}
	}
	if node := fields["type"]; node != nil {
		step.RecordType = p.text(node, "type")
		if step.RecordType != "" && !contains(recordTypes, step.RecordType) {
			p.add(node.Line, "type %q is invalid: use A, AAAA or CNAME", step.RecordType)
		}
	}

	weightsNode, aliasNode := fields["weights"], fields["alias_target"]
	switch {
	case weightsNode != nil && aliasNode != nil:
		p.add(aliasNode.Line, "weights and alias_target cannot be used together")
	case weightsNode != nil:
		step.Weights = p.recordWeights(weightsNode)
	case aliasNode != nil:
		step.AliasTarget = p.aliasTarget(aliasNode)
	default:
		p.add(n.Line, "a route53-record step needs weights or alias_target")
	}
	if aliasNode != nil && step.RecordType == "CNAME" {
		p.add(aliasNode.Line, "alias_target is only allowed with type A or AAAA")
	}
}

// recordWeights reads weights: a map of set identifier to weight, one to ten
// entries.
func (p *parser) recordWeights(n *yaml.Node) map[string]string {
	if n.Kind != yaml.MappingNode {
		p.add(n.Line, "weights must be a mapping of set identifier to weight, found %s", describe(n))
		return nil
	}
	if len(n.Content) == 0 {
		p.add(n.Line, "weights needs at least one set identifier")
		return nil
	}
	if entries := len(n.Content) / 2; entries > maxRecordWeights {
		p.add(n.Line, "weights has %d entries, at most %d are allowed", entries, maxRecordWeights)
	}
	weights := make(map[string]string, len(n.Content)/2)
	for i := 0; i+1 < len(n.Content); i += 2 {
		key, value := n.Content[i], n.Content[i+1]
		if problem := setIdentifierProblem(key.Value); problem != "" {
			p.add(key.Line, "%s", problem)
			continue
		}
		weights[key.Value] = p.recordWeight(value, key.Value)
	}
	return weights
}

// recordWeight reads one weight: a whole number from 0 to 255, or text with
// placeholders that must fill in to one (checked once they are filled in).
func (p *parser) recordWeight(n *yaml.Node, set string) string {
	if n.Kind == yaml.ScalarNode && n.ShortTag() == "!!int" {
		number, err := strconv.Atoi(n.Value)
		if err != nil || number < 0 || number > maxRecordWeight {
			p.add(n.Line, "weights %q: %s is not between 0 and %d", set, n.Value, maxRecordWeight)
			return ""
		}
		return strconv.Itoa(number)
	}
	if n.Kind != yaml.ScalarNode || n.ShortTag() != "!!str" || !strings.Contains(n.Value, "{") {
		p.add(n.Line, `weights %q must be a whole number or a placeholder such as "{green_weight}", found %s`, set, describe(n))
		return ""
	}
	return p.template(n, fmt.Sprintf("weights %q", set))
}

// aliasTarget reads alias_target: the target's name and hosted zone id, and
// whether its health is evaluated (left out keeps what the record has).
func (p *parser) aliasTarget(n *yaml.Node) *AliasTarget {
	fields := p.fields(n, "alias_target", aliasTargetFields...)
	if fields == nil {
		return nil
	}
	target := &AliasTarget{}
	if node := p.require(fields, n, "name"); node != nil {
		target.Name = p.template(node, "alias_target name")
		if target.Name != "" && !strings.ContainsAny(target.Name, "{}") {
			if problem := aliasNameProblem(target.Name); problem != "" {
				p.add(node.Line, "%s", problem)
			}
		}
	}
	if node := p.require(fields, n, "zone"); node != nil {
		target.Zone = p.template(node, "alias_target zone")
		if target.Zone != "" && !strings.ContainsAny(target.Zone, "{}") {
			if problem := zoneIDProblem("alias_target zone", target.Zone); problem != "" {
				p.add(node.Line, "%s", problem)
			}
		}
	}
	target.EvaluateTargetHealth = p.boolean(fields["evaluate_target_health"], "evaluate_target_health")
	return target
}

// checkRecordSteps refuses two route53-record steps of one job that change the
// same record (zone, zone_account, name and type) when neither needs the other,
// directly or through other steps: their changes would race.
func (p *parser) checkRecordSteps(job Job) {
	var steps []Step
	for _, step := range job.AllSteps() {
		if step.Use == "route53-record" {
			steps = append(steps, step)
		}
	}
	for i, first := range steps {
		for _, second := range steps[i+1:] {
			if recordTargetKey(first) == recordTargetKey(second) && !job.StepsOrdered(first.Name, second.Name) {
				p.add(second.Line, "steps %q and %q change the same record: one must need the other", first.Name, second.Name)
			}
		}
	}
}

// recordTargetKey identifies the record a route53-record step changes, as the
// file writes it.
func recordTargetKey(step Step) string {
	return strings.Join([]string{step.Zone, step.ZoneAccount, NormalizeRecordName(step.Record), step.EffectiveRecordType()}, "\x00")
}

// expandRoute53Record fills the placeholders of a route53-record step's fields
// in place. The weights map and the alias target are copies made by Expand.
func (s *Step) expandRoute53Record(cache *templateCache, values map[string]string) []string {
	var problems []string
	fill := func(field string, value *string) {
		filled, err := cache.substituteKeepingOutputs(*value, values)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", field, err))
			return
		}
		*value = filled
	}
	fill("zone", &s.Zone)
	fill("zone_account", &s.ZoneAccount)
	fill("record", &s.Record)
	for _, set := range sortedStringKeys(s.Weights) {
		value := s.Weights[set]
		fill("weights "+set, &value)
		s.Weights[set] = value
	}
	if s.AliasTarget != nil {
		fill("alias_target name", &s.AliasTarget.Name)
		fill("alias_target zone", &s.AliasTarget.Zone)
	}
	return problems
}

// checkRoute53Expanded checks the shapes of a route53-record step whose
// placeholders are filled in: the same rules as the parser, with the value.
func (s Step) checkRoute53Expanded() []string {
	const suffix = " once the placeholders are filled in"
	var problems []string
	add := func(problem string) {
		if problem != "" {
			problems = append(problems, problem+suffix)
		}
	}
	add(zoneIDProblem("zone", s.Zone))
	if s.ZoneAccount != "" && !awsAccountPattern.MatchString(s.ZoneAccount) {
		problems = append(problems, fmt.Sprintf("zone_account %q is not an AWS account id (exactly 12 digits)%s", s.ZoneAccount, suffix))
	}
	add(recordNameProblem(s.Record))
	for _, set := range sortedStringKeys(s.Weights) {
		text := s.Weights[set]
		number, err := strconv.Atoi(text)
		switch {
		case err != nil:
			problems = append(problems, fmt.Sprintf("weights %q: %s is not a whole number between 0 and %d%s", set, text, maxRecordWeight, suffix))
		case number < 0 || number > maxRecordWeight:
			problems = append(problems, fmt.Sprintf("weights %q: %s is not between 0 and %d%s", set, text, maxRecordWeight, suffix))
		}
	}
	if s.AliasTarget != nil {
		if s.AliasTarget.Name != "" {
			add(aliasNameProblem(s.AliasTarget.Name))
		}
		add(zoneIDProblem("alias_target zone", s.AliasTarget.Zone))
	}
	return problems
}
