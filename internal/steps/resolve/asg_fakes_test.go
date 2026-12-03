package resolve_test

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/autoscaling"
	astypes "github.com/aws/aws-sdk-go-v2/service/autoscaling/types"
	"github.com/aws/smithy-go"
)

// fakeGroup is one Auto Scaling group of the fake.
type fakeGroup struct {
	name              string
	tags              map[string]string
	min, max, desired int32
	refresh           string // status of the group's latest instance refresh, "" for none
}

func (f *fakeASG) describeGroups(_ context.Context, in *autoscaling.DescribeAutoScalingGroupsInput) (*autoscaling.DescribeAutoScalingGroupsOutput, error) {
	f.record("autoscaling:DescribeAutoScalingGroups")
	var matching []fakeGroup
	for _, group := range f.groups {
		ok := true
		for _, filter := range in.Filters {
			name := aws.ToString(filter.Name)
			if key, isTag := strings.CutPrefix(name, "tag:"); isTag {
				value, has := group.tags[key]
				ok = ok && has && contains(filter.Values, value)
			}
		}
		if ok {
			matching = append(matching, group)
		}
	}
	sort.Slice(matching, func(i, j int) bool { return matching[i].name < matching[j].name })
	start := 0
	if in.NextToken != nil {
		_, _ = fmt.Sscanf(*in.NextToken, "%d", &start)
	}
	end := min(start+2, len(matching))
	out := &autoscaling.DescribeAutoScalingGroupsOutput{}
	for _, group := range matching[start:end] {
		item := astypes.AutoScalingGroup{
			AutoScalingGroupName: aws.String(group.name),
			MinSize:              aws.Int32(group.min), MaxSize: aws.Int32(group.max), DesiredCapacity: aws.Int32(group.desired),
		}
		for k, v := range group.tags {
			item.Tags = append(item.Tags, astypes.TagDescription{Key: aws.String(k), Value: aws.String(v)})
		}
		out.AutoScalingGroups = append(out.AutoScalingGroups, item)
	}
	if end < len(matching) {
		out.NextToken = aws.String(fmt.Sprint(end))
	}
	return out, nil
}

func (f *fakeASG) describeRefreshes(_ context.Context, in *autoscaling.DescribeInstanceRefreshesInput) (*autoscaling.DescribeInstanceRefreshesOutput, error) {
	f.record("autoscaling:DescribeInstanceRefreshes")
	if f.deniedRefreshes {
		return nil, &smithy.GenericAPIError{Code: "AccessDenied", Message: "arn:aws:iam::1:role/secret is not authorized"}
	}
	out := &autoscaling.DescribeInstanceRefreshesOutput{}
	for _, group := range f.groups {
		if group.name == aws.ToString(in.AutoScalingGroupName) && group.refresh != "" {
			out.InstanceRefreshes = append(out.InstanceRefreshes, astypes.InstanceRefresh{
				InstanceRefreshId: aws.String("refresh-1"), AutoScalingGroupName: aws.String(group.name), Status: astypes.InstanceRefreshStatus(group.refresh),
			})
		}
	}
	return out, nil
}
