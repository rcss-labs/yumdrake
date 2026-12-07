package spec

import (
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Limits of the run locations of an account.
const (
	MaxRunLocations   = 10
	MaxSubnets        = 16
	MaxSecurityGroups = 5
)

var (
	runLocationFields = []string{"region", "cluster", "subnets", "security_groups", "execution_role", "task_role", "log_group", "capacity_provider", "assign_public_ip"}
	capacityProviders = []string{"FARGATE", "FARGATE_SPOT"}
	regionPattern     = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-\d+$`)
	subnetPattern     = regexp.MustCompile(`^subnet-[0-9a-f]+$`)
	securityGroupID   = regexp.MustCompile(`^sg-[0-9a-f]+$`)
	clusterPattern    = regexp.MustCompile(`^[A-Za-z0-9_-]{1,255}$`)
	logGroupPattern   = regexp.MustCompile(`^[A-Za-z0-9_/.#-]{1,512}$`)
	iamRolePattern    = regexp.MustCompile(`^arn:aws:iam::(\d{12}):role/[\w+=,.@/-]+$`)
)

// runLocations reads the run_locations mapping of the account with the given
// id. Every problem names the account and the location.
func (p *parser) runLocations(n *yaml.Node, account string) map[string]RunLocation {
	fields := p.fields(n, "run_locations")
	if fields == nil {
		return nil
	}
	if len(fields) > MaxRunLocations {
		p.add(n.Line, "account %q has %d run locations, at most %d are allowed", account, len(fields), MaxRunLocations)
	}
	locations := make(map[string]RunLocation, len(fields))
	for _, key := range p.orderedKeys(n) {
		name := key.Value
		if !namePattern.MatchString(name) {
			p.add(key.Line, "account %q: run location %q is invalid: use lower-case letters, digits and hyphens, starting with a letter or digit, at most 63 characters", account, name)
			continue
		}
		locations[name] = p.runLocation(fields[name], account, name)
	}
	return locations
}

func (p *parser) runLocation(n *yaml.Node, account, name string) RunLocation {
	context := "account " + quote(account) + ", run location " + quote(name)
	fields := p.fields(n, context, runLocationFields...)
	var location RunLocation
	if fields == nil {
		return location
	}
	problem := func(line int, format string, args ...any) {
		p.add(line, context+": "+format, args...)
	}
	required := func(key string) *yaml.Node {
		node := fields[key]
		if node == nil {
			problem(n.Line, "missing required field %q", key)
		}
		return node
	}
	text := func(node *yaml.Node, key string) string {
		return p.singleLine(node, context+": "+key)
	}
	if node := required("region"); node != nil {
		location.Region = text(node, "region")
		if location.Region != "" && !regionPattern.MatchString(location.Region) {
			problem(node.Line, "region %q is not an AWS region such as eu-west-1", location.Region)
		}
	}
	if node := required("cluster"); node != nil {
		location.Cluster = text(node, "cluster")
		if location.Cluster != "" && !clusterPattern.MatchString(location.Cluster) {
			problem(node.Line, "cluster %q is not an ECS cluster name: use letters, digits, hyphens and underscores, at most 255 characters (not an ARN)", location.Cluster)
		}
	}
	if node := required("log_group"); node != nil {
		location.LogGroup = text(node, "log_group")
		if location.LogGroup != "" && !logGroupPattern.MatchString(location.LogGroup) {
			problem(node.Line, "log_group %q is not a CloudWatch Logs group name: use letters, digits and _-/.#, at most 512 characters (not an ARN)", location.LogGroup)
		}
	}
	if node := required("subnets"); node != nil {
		location.Subnets = p.idList(node, context, "subnets", subnetPattern, "subnet-", MaxSubnets)
	}
	if node := required("security_groups"); node != nil {
		location.SecurityGroups = p.idList(node, context, "security_groups", securityGroupID, "sg-", MaxSecurityGroups)
	}
	if node := required("execution_role"); node != nil {
		location.ExecutionRole = p.roleArn(node, context, "execution_role", account)
	}
	if node := fields["task_role"]; node != nil {
		location.TaskRole = p.roleArn(node, context, "task_role", account)
	}
	if node := fields["capacity_provider"]; node != nil {
		if value := p.oneOf(node, context+": capacity_provider", capacityProviders); value != "" && value != "FARGATE" {
			location.CapacityProvider = value
		}
	}
	if node := fields["assign_public_ip"]; node != nil {
		if flag := p.boolean(node, context+": assign_public_ip"); flag != nil {
			location.AssignPublicIP = *flag
		}
	}
	return location
}

// idList reads a list of 1 to max resource ids, each matching pattern.
func (p *parser) idList(n *yaml.Node, context, key string, pattern *regexp.Regexp, prefix string, max int) []string {
	items := p.sequence(n, context+": "+key)
	p.limitEntries(n, len(items), context+": "+key, max)
	var ids []string
	for _, item := range items {
		id := p.text(item, context+": "+key+" item")
		if id != "" && !pattern.MatchString(id) {
			p.add(item.Line, "%s: %s item %q is invalid: expected an id starting with %s", context, key, id, prefix)
		}
		ids = append(ids, id)
	}
	return ids
}

// roleArn reads an IAM role ARN that must lie in the account of the location.
func (p *parser) roleArn(n *yaml.Node, context, key, account string) string {
	value := p.singleLine(n, context+": "+key)
	if value == "" {
		return ""
	}
	match := iamRolePattern.FindStringSubmatch(value)
	switch {
	case match == nil:
		p.add(n.Line, "%s: %s %q is not an IAM role ARN such as arn:aws:iam::%s:role/name", context, key, value, account)
	case account != "" && match[1] != account:
		p.add(n.Line, "%s: %s is in account %q, but the location is in account %q", context, key, match[1], account)
	}
	return value
}

func quote(s string) string { return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"` }
