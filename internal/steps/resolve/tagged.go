package resolve

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/autoscaling"
	astypes "github.com/aws/aws-sdk-go-v2/service/autoscaling/types"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resumestate"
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

// sizeOf reads a filled-in group size ("" is not given). CheckExpanded has
// already refused anything that is not a whole number from 0 to 10000.
func sizeOf(text string) *int32 {
	if text == "" {
		return nil
	}
	number, err := strconv.ParseInt(text, 10, 32)
	if err != nil {
		return nil
	}
	size := int32(number) //nolint:gosec // parsed with a 32-bit limit
	return &size
}

// Check names of asg-action.
const (
	checkGroupsFound  = "groups found"
	checkGroupLimit   = "group limit"
	checkSizesValid   = "sizes valid"
	checkCountFits    = "count fits"
	checkNoRefreshNow = "no refresh in progress"
)

// refreshUnderWay lists the statuses of an instance refresh that has not ended.
var refreshUnderWay = map[string]bool{
	"Pending": true, "InProgress": true, "Cancelling": true, "RollbackInProgress": true, "Baking": true,
}

// CallError names the AWS action whose call failed, for a function that makes
// several. Its text is the wrapped error's.
type CallError struct {
	API string
	Err error
}

func (e *CallError) Error() string { return e.Err.Error() }
func (e *CallError) Unwrap() error { return e.Err }

// APIOf returns the action a CallError names, or fallback.
func APIOf(err error, fallback string) string {
	var call *CallError
	if errors.As(err, &call) {
		return call.API
	}
	return fallback
}

// UnreadableRecordError says a group's yumdrake:resume tag is not a record this
// version can read. The group's name is the only thing it carries.
type UnreadableRecordError struct{ Group string }

func (e *UnreadableRecordError) Error() string {
	return fmt.Sprintf("group %q has a %s tag that cannot be read", e.Group, resumestate.ResumeTagKey)
}

// FindGroups lists the Auto Scaling groups of the selector's region that carry
// every tag, sorted by name, with their current sizes, the sizes recorded in
// their yumdrake:resume tag and whether an instance refresh is under way. A tag
// that cannot be read is an error naming the group, never a guess. A selector
// that matches more than a thousand groups gives ErrTooManyResources. The plan
// and the executor both use it.
func FindGroups(ctx context.Context, api AutoScalingAPI, selector spec.TagSelector) ([]manifest.PinnedGroup, error) {
	var filters []astypes.Filter
	for _, key := range sortedKeys(selector.Tags) {
		filters = append(filters, astypes.Filter{Name: aws.String("tag:" + key), Values: []string{selector.Tags[key]}})
	}
	var found []manifest.PinnedGroup
	var token *string
	for {
		callCtx, cancel := context.WithTimeout(ctx, CallTimeout)
		page, err := api.DescribeAutoScalingGroups(callCtx, &autoscaling.DescribeAutoScalingGroupsInput{Filters: filters, NextToken: token})
		cancel()
		if err != nil {
			return nil, &CallError{API: "autoscaling:DescribeAutoScalingGroups", Err: err}
		}
		for _, group := range page.AutoScalingGroups {
			if !groupHasTags(group.Tags, selector.Tags) {
				continue
			}
			pinned := manifest.PinnedGroup{
				Name: aws.ToString(group.AutoScalingGroupName),
				Min:  aws.ToInt32(group.MinSize), Max: aws.ToInt32(group.MaxSize), Desired: aws.ToInt32(group.DesiredCapacity),
			}
			for _, tag := range group.Tags {
				if aws.ToString(tag.Key) != resumestate.ResumeTagKey {
					continue
				}
				record, err := resumestate.DecodeGroupRecord(aws.ToString(tag.Value))
				if err != nil {
					return nil, &UnreadableRecordError{Group: pinned.Name}
				}
				pinned.Recorded = &manifest.GroupSizes{Min: &record.Min, Max: &record.Max, Desired: &record.Desired}
			}
			found = append(found, pinned)
		}
		if len(found) > maxFoundResources {
			return nil, ErrTooManyResources
		}
		if page.NextToken == nil || aws.ToString(page.NextToken) == "" {
			break
		}
		token = page.NextToken
	}
	sort.Slice(found, func(i, j int) bool { return found[i].Name < found[j].Name })
	for i := range found {
		callCtx, cancel := context.WithTimeout(ctx, CallTimeout)
		refreshes, err := api.DescribeInstanceRefreshes(callCtx, &autoscaling.DescribeInstanceRefreshesInput{AutoScalingGroupName: aws.String(found[i].Name)})
		cancel()
		if err != nil {
			return nil, &CallError{API: "autoscaling:DescribeInstanceRefreshes", Err: err}
		}
		for _, refresh := range refreshes.InstanceRefreshes {
			if refreshUnderWay[string(refresh.Status)] {
				found[i].Refreshing = true
			}
		}
	}
	return found, nil
}

// groupHasTags says whether the group's tags hold every wanted key and value.
func groupHasTags(have []astypes.TagDescription, want map[string]string) bool {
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

// planGroups finds the groups of an asg-action step and pins them in the step's
// plan, with the checks that fail before anything changes.
func (s *serviceRun) planGroups(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	found := checkGroupsFound + " " + step.Name
	selector := s.t.env.ASG
	fail := func(name, detail string) {
		plan.Unreadable = true
		s.add(&s.core, name, "failed", detail)
	}
	clients, err := s.r.clientsForAccount(ctx, s.r.run.AWSAccount, selector.Region)
	if err != nil {
		fail(found, ErrorDetail("sign-in", err))
		return
	}
	if clients.AutoScaling == nil {
		fail(found, "this runner has no Auto Scaling client")
		return
	}
	var groups []manifest.PinnedGroup
	err = s.call(ctx, "autoscaling:DescribeAutoScalingGroups", FormatTags(selector.Tags), func(ctx context.Context) (callErr error) {
		groups, callErr = FindGroups(ctx, clients.AutoScaling, *selector)
		return callErr
	})
	limit := checkGroupLimit + " " + step.Name
	switch {
	case errors.Is(err, ErrTooManyResources):
		fail(limit, fmt.Sprintf("more than %d groups match, at most %d are allowed", maxFoundResources, MaxGroupsPerLeg))
		return
	case errors.As(err, new(*UnreadableRecordError)):
		fail(found, err.Error())
		return
	case err != nil:
		fail(found, ErrorDetail(APIOf(err, "autoscaling:DescribeAutoScalingGroups"), err))
		return
	case len(groups) == 0:
		fail(found, fmt.Sprintf("no Auto Scaling group in %s has the tags %s", selector.Region, FormatTags(selector.Tags)))
		return
	}
	s.add(&s.core, found, "passed", fmt.Sprintf("%d groups in %s have the tags %s", len(groups), selector.Region, FormatTags(selector.Tags)))
	if len(groups) > MaxGroupsPerLeg {
		fail(limit, fmt.Sprintf("%d groups match, at most %d are allowed", len(groups), MaxGroupsPerLeg))
		return
	}
	s.add(&s.core, limit, "passed", fmt.Sprintf("%d of at most %d", len(groups), MaxGroupsPerLeg))
	plan.Groups = groups

	switch step.Do {
	case "set":
		s.checkSizes(step, plan)
	case "start":
		s.checkCount(step, plan)
	case "refresh":
		name := checkNoRefreshNow + " " + step.Name
		var busy []string
		for _, group := range groups {
			if group.Refreshing {
				busy = append(busy, fmt.Sprintf("group %q already has an instance refresh in progress", group.Name))
			}
		}
		if len(busy) > 0 {
			s.add(&s.core, name, "failed", strings.Join(busy, "; "))
		} else {
			s.add(&s.core, name, "passed", "no group is being refreshed")
		}
	}
}

// checkSizes applies the given min, max and desired of an asg-action set to
// each group's current sizes: the result must keep min <= desired <= max.
func (s *serviceRun) checkSizes(step spec.Step, plan *manifest.StepPlan) {
	name := checkSizesValid + " " + step.Name
	var problems []string
	for _, group := range plan.Groups {
		lo, hi, want := group.Min, group.Max, group.Desired
		if plan.Set.Min != nil {
			lo = *plan.Set.Min
		}
		if plan.Set.Max != nil {
			hi = *plan.Set.Max
		}
		if plan.Set.Desired != nil {
			want = *plan.Set.Desired
		}
		switch {
		case lo > want:
			problems = append(problems, fmt.Sprintf("group %q: min %d is above desired %d", group.Name, lo, want))
		case want > hi:
			problems = append(problems, fmt.Sprintf("group %q: desired %d is above max %d", group.Name, want, hi))
		}
	}
	if len(problems) > 0 {
		s.add(&s.core, name, "failed", strings.Join(problems, "; "))
		return
	}
	s.add(&s.core, name, "passed", "min <= desired <= max holds in every group once the sizes are applied")
}

// checkCount fails an asg-action start that has nothing to go on: a group that
// is empty, has nothing recorded and cannot take the step's count.
func (s *serviceRun) checkCount(step spec.Step, plan *manifest.StepPlan) {
	name := checkCountFits + " " + step.Name
	var problems []string
	for _, group := range plan.Groups {
		if group.Recorded != nil || group.Desired > 0 {
			continue // restored from the record, or running and left alone
		}
		switch {
		case step.Count == 0:
			problems = append(problems, fmt.Sprintf("nothing recorded the sizes of group %q, and the step has no count", group.Name))
		case int32(step.Count) > group.Max: //nolint:gosec // count is at most 10000
			problems = append(problems, fmt.Sprintf("count %d is above max %d of group %q", step.Count, group.Max, group.Name))
		case int32(step.Count) < group.Min: //nolint:gosec // count is at most 10000
			problems = append(problems, fmt.Sprintf("count %d is below min %d of group %q", step.Count, group.Min, group.Name))
		}
	}
	if len(problems) > 0 {
		s.add(&s.core, name, "failed", strings.Join(problems, "; "))
		return
	}
	s.add(&s.core, name, "passed", "every group can be started")
}
