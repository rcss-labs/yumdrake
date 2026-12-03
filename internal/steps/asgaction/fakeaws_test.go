package asgaction

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/autoscaling"
	astypes "github.com/aws/aws-sdk-go-v2/service/autoscaling/types"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/rcss-labs/yumdrake/internal/steps/resumestate"
)

const (
	account = "111111111111"
	region  = "eu-central-1"
)

var t0 = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

// refusal is an HTTP answer with a status: 4xx is a definite refusal.
func refusal(status int, code string) error {
	return &awshttp.ResponseError{RequestID: "req-" + code, ResponseError: &smithyhttp.ResponseError{
		Response: &smithyhttp.Response{Response: &http.Response{StatusCode: status}},
		Err:      &smithy.GenericAPIError{Code: code, Message: "secret detail"},
	}}
}

var errDropped = errors.New("connection reset by peer")

// fakeClock is virtual time: Sleep moves it forward.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
	return nil
}

// fakeRefresh is one instance refresh of a group.
type fakeRefresh struct {
	id        string
	status    string
	startedAt time.Time
	countdown int
}

// fakeGroup is one Auto Scaling group: its instances follow desired, one read
// at a time, once settleIn reads have passed.
type fakeGroup struct {
	name              string
	tags              map[string]string
	min, max, desired int32
	instances         int32 // InService instances
	countdown         int   // reads until instances follow desired
	refreshes         []*fakeRefresh
}

// fakeASG is an in-memory set of groups behind AutoScalingAPI.
type fakeASG struct {
	mu     sync.Mutex
	clock  *fakeClock
	groups []*fakeGroup
	calls  []string
	// settleIn is how many reads a change takes to settle; stuck never settles.
	settleIn int
	stuck    bool
	// refreshEnd is the status a refresh ends in after settleIn reads.
	refreshEnd string
	refreshSeq int

	failNext     map[string][]error
	failAlways   map[string]error
	applyThenErr map[string]error
	onCall       func(api string)
}

func newFakeASG(clock *fakeClock) *fakeASG {
	return &fakeASG{clock: clock, refreshEnd: "Successful", failNext: map[string][]error{}, failAlways: map[string]error{}, applyThenErr: map[string]error{}}
}

func (f *fakeASG) add(name string, min, max, desired int32) *fakeGroup {
	group := &fakeGroup{name: name, tags: map[string]string{"Role": "workers"}, min: min, max: max, desired: desired, instances: desired}
	f.groups = append(f.groups, group)
	return group
}

func (f *fakeASG) find(name string) *fakeGroup {
	for _, group := range f.groups {
		if group.name == name {
			return group
		}
	}
	return nil
}

func (f *fakeASG) begin(api string, detail ...string) error {
	f.calls = append(f.calls, strings.TrimSpace(api+" "+strings.Join(detail, " ")))
	if f.onCall != nil {
		f.mu.Unlock()
		f.onCall(api)
		f.mu.Lock()
	}
	if err := f.failAlways[api]; err != nil {
		return err
	}
	if queue := f.failNext[api]; len(queue) > 0 {
		f.failNext[api] = queue[1:]
		return queue[0]
	}
	return nil
}

// called counts the calls that start with prefix.
func (f *fakeASG) called(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// tick moves every group one read towards its settled state.
func (f *fakeASG) tick() {
	if f.stuck {
		return
	}
	for _, group := range f.groups {
		if group.countdown > 0 {
			group.countdown--
		} else {
			group.instances = group.desired
		}
	}
}

// tickRefreshes moves the running refreshes one read towards their end.
func (f *fakeASG) tickRefreshes() {
	if f.stuck {
		return
	}
	for _, group := range f.groups {
		for _, refresh := range group.refreshes {
			if refresh.status == "InProgress" {
				refresh.countdown--
				if refresh.countdown <= 0 {
					refresh.status = f.refreshEnd
				}
			}
		}
	}
}

func (g *fakeGroup) tag(key string) (string, bool) {
	value, ok := g.tags[key]
	return value, ok
}

func (f *fakeASG) DescribeAutoScalingGroups(_ context.Context, in *autoscaling.DescribeAutoScalingGroupsInput, _ ...func(*autoscaling.Options)) (*autoscaling.DescribeAutoScalingGroupsOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("autoscaling:DescribeAutoScalingGroups"); err != nil {
		return nil, err
	}
	f.tick()
	var matching []*fakeGroup
	for _, group := range f.groups {
		if len(in.AutoScalingGroupNames) > 0 && !contains(in.AutoScalingGroupNames, group.name) {
			continue
		}
		ok := true
		for _, filter := range in.Filters {
			if key, isTag := strings.CutPrefix(aws.ToString(filter.Name), "tag:"); isTag {
				value, has := group.tag(key)
				ok = ok && has && contains(filter.Values, value)
			}
		}
		if ok {
			matching = append(matching, group)
		}
	}
	sort.Slice(matching, func(i, j int) bool { return matching[i].name < matching[j].name })
	out := &autoscaling.DescribeAutoScalingGroupsOutput{}
	for _, group := range matching {
		item := astypes.AutoScalingGroup{
			AutoScalingGroupName: aws.String(group.name),
			MinSize:              aws.Int32(group.min), MaxSize: aws.Int32(group.max), DesiredCapacity: aws.Int32(group.desired),
		}
		for i := int32(0); i < group.instances; i++ {
			item.Instances = append(item.Instances, astypes.Instance{InstanceId: aws.String(fmt.Sprintf("i-%s-%d", group.name, i)), LifecycleState: astypes.LifecycleStateInService})
		}
		for key, value := range group.tags {
			item.Tags = append(item.Tags, astypes.TagDescription{Key: aws.String(key), Value: aws.String(value)})
		}
		out.AutoScalingGroups = append(out.AutoScalingGroups, item)
	}
	return out, nil
}

func (f *fakeASG) UpdateAutoScalingGroup(_ context.Context, in *autoscaling.UpdateAutoScalingGroupInput, _ ...func(*autoscaling.Options)) (*autoscaling.UpdateAutoScalingGroupOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	detail := []string{aws.ToString(in.AutoScalingGroupName)}
	if in.MinSize != nil {
		detail = append(detail, fmt.Sprintf("min=%d", *in.MinSize))
	}
	if in.MaxSize != nil {
		detail = append(detail, fmt.Sprintf("max=%d", *in.MaxSize))
	}
	if in.DesiredCapacity != nil {
		detail = append(detail, fmt.Sprintf("desired=%d", *in.DesiredCapacity))
	}
	if err := f.begin("autoscaling:UpdateAutoScalingGroup", detail...); err != nil {
		return nil, err
	}
	group := f.find(aws.ToString(in.AutoScalingGroupName))
	if in.MinSize != nil {
		group.min = *in.MinSize
	}
	if in.MaxSize != nil {
		group.max = *in.MaxSize
	}
	if in.DesiredCapacity != nil {
		group.desired = *in.DesiredCapacity
	}
	group.desired = min(max(group.desired, group.min), group.max)
	group.countdown = f.settleIn
	return &autoscaling.UpdateAutoScalingGroupOutput{}, f.applyThenErr["autoscaling:UpdateAutoScalingGroup"]
}

func (f *fakeASG) CreateOrUpdateTags(_ context.Context, in *autoscaling.CreateOrUpdateTagsInput, _ ...func(*autoscaling.Options)) (*autoscaling.CreateOrUpdateTagsOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, tag := range in.Tags {
		detail := fmt.Sprintf("%s %s=%s propagate=%v", aws.ToString(tag.ResourceId), aws.ToString(tag.Key), aws.ToString(tag.Value), aws.ToBool(tag.PropagateAtLaunch))
		if err := f.begin("autoscaling:CreateOrUpdateTags", detail); err != nil {
			return nil, err
		}
		f.find(aws.ToString(tag.ResourceId)).tags[aws.ToString(tag.Key)] = aws.ToString(tag.Value)
	}
	return &autoscaling.CreateOrUpdateTagsOutput{}, f.applyThenErr["autoscaling:CreateOrUpdateTags"]
}

func (f *fakeASG) DeleteTags(_ context.Context, in *autoscaling.DeleteTagsInput, _ ...func(*autoscaling.Options)) (*autoscaling.DeleteTagsOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, tag := range in.Tags {
		if err := f.begin("autoscaling:DeleteTags", aws.ToString(tag.ResourceId), aws.ToString(tag.Key)); err != nil {
			return nil, err
		}
		delete(f.find(aws.ToString(tag.ResourceId)).tags, aws.ToString(tag.Key))
	}
	return &autoscaling.DeleteTagsOutput{}, f.applyThenErr["autoscaling:DeleteTags"]
}

func (f *fakeASG) StartInstanceRefresh(_ context.Context, in *autoscaling.StartInstanceRefreshInput, _ ...func(*autoscaling.Options)) (*autoscaling.StartInstanceRefreshOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("autoscaling:StartInstanceRefresh", aws.ToString(in.AutoScalingGroupName)); err != nil {
		return nil, err
	}
	group := f.find(aws.ToString(in.AutoScalingGroupName))
	f.refreshSeq++
	refresh := &fakeRefresh{id: fmt.Sprintf("refresh-%d", f.refreshSeq), status: "InProgress", startedAt: f.clock.Now(), countdown: f.settleIn + 1}
	group.refreshes = append(group.refreshes, refresh)
	return &autoscaling.StartInstanceRefreshOutput{InstanceRefreshId: aws.String(refresh.id)}, f.applyThenErr["autoscaling:StartInstanceRefresh"]
}

func (f *fakeASG) DescribeInstanceRefreshes(_ context.Context, in *autoscaling.DescribeInstanceRefreshesInput, _ ...func(*autoscaling.Options)) (*autoscaling.DescribeInstanceRefreshesOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("autoscaling:DescribeInstanceRefreshes", aws.ToString(in.AutoScalingGroupName)); err != nil {
		return nil, err
	}
	f.tickRefreshes()
	out := &autoscaling.DescribeInstanceRefreshesOutput{}
	group := f.find(aws.ToString(in.AutoScalingGroupName))
	if group == nil {
		return out, nil
	}
	for i := len(group.refreshes) - 1; i >= 0; i-- { // newest first
		refresh := group.refreshes[i]
		if len(in.InstanceRefreshIds) > 0 && !contains(in.InstanceRefreshIds, refresh.id) {
			continue
		}
		started := refresh.startedAt
		out.InstanceRefreshes = append(out.InstanceRefreshes, astypes.InstanceRefresh{
			InstanceRefreshId: aws.String(refresh.id), AutoScalingGroupName: aws.String(group.name),
			Status: astypes.InstanceRefreshStatus(refresh.status), StartTime: &started,
		})
	}
	return out, nil
}

func (f *fakeASG) DescribeAutoScalingInstances(context.Context, *autoscaling.DescribeAutoScalingInstancesInput, ...func(*autoscaling.Options)) (*autoscaling.DescribeAutoScalingInstancesOutput, error) {
	return &autoscaling.DescribeAutoScalingInstancesOutput{}, nil
}

func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

// recordTag is the yumdrake:resume tag value of a record.
func recordTag(min, max, desired int32, run int64) string {
	value, _ := resumestate.EncodeGroupRecord(resumestate.GroupRecord{Min: min, Max: max, Desired: desired, RunID: run})
	return value
}
