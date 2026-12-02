package resolve

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/autoscaling"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// Check names of ec2-action and asg-action; each is followed by " <step name>".
const (
	checkInstancesFound   = "instances found"
	checkInstanceLimit    = "instance limit"
	checkNotInGroup       = "not in an Auto Scaling group"
	checkInstancesRunning = "instances running"
)

// Limits of one leg of the tagged actions.
const (
	MaxInstancesPerLeg = 50
	MaxGroupsPerLeg    = 20
	// maxFoundResources stops a listing of a selector that matches far more
	// than a leg may act on.
	maxFoundResources = 1000
)

// ErrTooManyResources says a selector matches more than maxFoundResources.
var ErrTooManyResources = errors.New("too many resources match")

// FormatTags writes a selector's tags as Key=Value pairs sorted by key, for
// messages.
func FormatTags(tags map[string]string) string {
	keys := make([]string, 0, len(tags))
	for key := range tags {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	pairs := make([]string, len(keys))
	for i, key := range keys {
		pairs[i] = key + "=" + tags[key]
	}
	return strings.Join(pairs, ", ")
}

// FindInstances lists the instances of the selector's region that carry every
// tag, sorted by id. Terminated and shutting-down instances are left out. The
// plan and the executor both use it, so what is pinned and what is checked are
// found the same way. A selector that matches more than a thousand instances
// gives ErrTooManyResources.
func FindInstances(ctx context.Context, api EC2API, selector spec.TagSelector) ([]manifest.PinnedInstance, error) {
	filters := []ec2types.Filter{{
		Name:   aws.String("instance-state-name"),
		Values: []string{"pending", "running", "stopping", "stopped"},
	}}
	for _, key := range sortedKeys(selector.Tags) {
		filters = append(filters, ec2types.Filter{Name: aws.String("tag:" + key), Values: []string{selector.Tags[key]}})
	}
	var found []manifest.PinnedInstance
	var token *string
	for {
		callCtx, cancel := context.WithTimeout(ctx, CallTimeout)
		page, err := api.DescribeInstances(callCtx, &ec2.DescribeInstancesInput{Filters: filters, NextToken: token})
		cancel()
		if err != nil {
			return nil, err
		}
		for _, reservation := range page.Reservations {
			for _, instance := range reservation.Instances {
				state := ""
				if instance.State != nil {
					state = string(instance.State.Name)
				}
				if state == "terminated" || state == "shutting-down" || !hasTags(instance.Tags, selector.Tags) {
					continue
				}
				name := ""
				for _, tag := range instance.Tags {
					if aws.ToString(tag.Key) == "Name" {
						name = aws.ToString(tag.Value)
					}
				}
				found = append(found, manifest.PinnedInstance{ID: aws.ToString(instance.InstanceId), Name: name, State: state})
			}
		}
		if len(found) > maxFoundResources {
			return nil, ErrTooManyResources
		}
		if page.NextToken == nil || aws.ToString(page.NextToken) == "" {
			break
		}
		token = page.NextToken
	}
	sort.Slice(found, func(i, j int) bool { return found[i].ID < found[j].ID })
	return found, nil
}

// hasTags says whether the instance's tags hold every wanted key and value;
// the service filters already did, this guards against a filter that was
// ignored.
func hasTags(have []ec2types.Tag, want map[string]string) bool {
	for key, value := range want {
		ok := false
		for _, tag := range have {
			if aws.ToString(tag.Key) == key && aws.ToString(tag.Value) == value {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

// planInstances finds the instances of an ec2-action step and pins them in
// the step's plan, with the checks that fail before anything changes.
func (s *serviceRun) planInstances(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	found := checkInstancesFound + " " + step.Name
	selector := s.t.env.EC2
	fail := func(name, detail string) {
		plan.Unreadable = true
		s.add(&s.core, name, "failed", detail)
	}
	clients, err := s.r.clientsForAccount(ctx, s.r.run.AWSAccount, selector.Region)
	if err != nil {
		fail(found, ErrorDetail("sign-in", err))
		return
	}
	if clients.EC2 == nil {
		fail(found, "this runner has no EC2 client")
		return
	}
	var instances []manifest.PinnedInstance
	err = s.call(ctx, "ec2:DescribeInstances", FormatTags(selector.Tags), func(ctx context.Context) (callErr error) {
		instances, callErr = FindInstances(ctx, clients.EC2, *selector)
		return callErr
	})
	limit := checkInstanceLimit + " " + step.Name
	switch {
	case errors.Is(err, ErrTooManyResources):
		fail(limit, fmt.Sprintf("more than %d instances match, at most %d are allowed", maxFoundResources, MaxInstancesPerLeg))
		return
	case err != nil:
		fail(found, ErrorDetail("ec2:DescribeInstances", err))
		return
	case len(instances) == 0:
		fail(found, fmt.Sprintf("no instance in %s has the tags %s", selector.Region, FormatTags(selector.Tags)))
		return
	}
	s.add(&s.core, found, "passed", fmt.Sprintf("%d instances in %s have the tags %s", len(instances), selector.Region, FormatTags(selector.Tags)))
	if len(instances) > MaxInstancesPerLeg {
		fail(limit, fmt.Sprintf("%d instances match, at most %d are allowed", len(instances), MaxInstancesPerLeg))
		return
	}
	s.add(&s.core, limit, "passed", fmt.Sprintf("%d of at most %d", len(instances), MaxInstancesPerLeg))
	plan.Instances = instances

	s.checkNotInGroup(ctx, step, clients, plan)
	if step.Do == "reboot" {
		var stopped []string
		for _, instance := range instances {
			if instance.State != "running" {
				stopped = append(stopped, fmt.Sprintf("%s is %s", instance.ID, instance.State))
			}
		}
		name := checkInstancesRunning + " " + step.Name
		if len(stopped) > 0 {
			s.add(&s.core, name, "failed", strings.Join(stopped, "; "))
		} else {
			s.add(&s.core, name, "passed", "every instance is running")
		}
	}
}

// checkNotInGroup fails when an instance belongs to an Auto Scaling group,
// which would replace it or undo the change.
func (s *serviceRun) checkNotInGroup(ctx context.Context, step spec.Step, clients Clients, plan *manifest.StepPlan) {
	name := checkNotInGroup + " " + step.Name
	if clients.AutoScaling == nil {
		s.add(&s.core, name, "failed", "this runner has no Auto Scaling client to look the instances up")
		return
	}
	var members []string
	for start := 0; start < len(plan.Instances); start += MaxInstancesPerLeg {
		var ids []string
		for _, instance := range plan.Instances[start:min(start+MaxInstancesPerLeg, len(plan.Instances))] {
			ids = append(ids, instance.ID)
		}
		var out *autoscaling.DescribeAutoScalingInstancesOutput
		err := s.call(ctx, "autoscaling:DescribeAutoScalingInstances", fmt.Sprintf("%d instances", len(ids)), func(ctx context.Context) (callErr error) {
			out, callErr = clients.AutoScaling.DescribeAutoScalingInstances(ctx, &autoscaling.DescribeAutoScalingInstancesInput{InstanceIds: ids})
			return callErr
		})
		if err != nil {
			s.add(&s.core, name, "failed", ErrorDetail("autoscaling:DescribeAutoScalingInstances", err))
			return
		}
		for _, member := range out.AutoScalingInstances {
			members = append(members, fmt.Sprintf("%s belongs to Auto Scaling group %s: use asg-action for it",
				aws.ToString(member.InstanceId), aws.ToString(member.AutoScalingGroupName)))
		}
	}
	if len(members) > 0 {
		sort.Strings(members)
		s.add(&s.core, name, "failed", strings.Join(members, "; "))
		return
	}
	s.add(&s.core, name, "passed", "none of the instances is in an Auto Scaling group")
}
