package resolve_test

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/autoscaling"
	astypes "github.com/aws/aws-sdk-go-v2/service/autoscaling/types"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/smithy-go"

	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

const taggedRegion = "eu-central-1"

// fakeInstance is one EC2 instance of the fake.
type fakeInstance struct {
	id, state string
	tags      map[string]string
	group     string // the Auto Scaling group it belongs to, if any
}

// fakeEC2 answers DescribeInstances with filters and pages of two, and
// DescribeAutoScalingInstances from the instances' group.
type fakeEC2 struct {
	mu        sync.Mutex
	instances []fakeInstance
	calls     []string
	denied    bool
}

func (f *fakeEC2) record(call string) {
	f.mu.Lock()
	f.calls = append(f.calls, call)
	f.mu.Unlock()
}

func (f *fakeEC2) DescribeInstances(_ context.Context, in *ec2.DescribeInstancesInput, _ ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
	f.record("ec2:DescribeInstances")
	if f.denied {
		return nil, &smithy.GenericAPIError{Code: "UnauthorizedOperation", Message: "arn:aws:iam::1:role/secret is not authorized"}
	}
	var matching []fakeInstance
	for _, instance := range f.instances {
		ok := true
		for _, filter := range in.Filters {
			name := aws.ToString(filter.Name)
			switch {
			case strings.HasPrefix(name, "tag:"):
				ok = ok && contains(filter.Values, instance.tags[strings.TrimPrefix(name, "tag:")])
				if _, has := instance.tags[strings.TrimPrefix(name, "tag:")]; !has {
					ok = false
				}
			case name == "instance-state-name":
				ok = ok && contains(filter.Values, instance.state)
			}
		}
		if ok {
			matching = append(matching, instance)
		}
	}
	sort.Slice(matching, func(i, j int) bool { return matching[i].id < matching[j].id })
	start := 0
	if in.NextToken != nil {
		_, _ = fmt.Sscanf(*in.NextToken, "%d", &start)
	}
	end := min(start+2, len(matching))
	out := &ec2.DescribeInstancesOutput{}
	var page []ec2types.Instance
	for _, instance := range matching[start:end] {
		item := ec2types.Instance{InstanceId: aws.String(instance.id), State: &ec2types.InstanceState{Name: ec2types.InstanceStateName(instance.state)}}
		for k, v := range instance.tags {
			item.Tags = append(item.Tags, ec2types.Tag{Key: aws.String(k), Value: aws.String(v)})
		}
		page = append(page, item)
	}
	out.Reservations = []ec2types.Reservation{{Instances: page}}
	if end < len(matching) {
		out.NextToken = aws.String(fmt.Sprint(end))
	}
	return out, nil
}

func (f *fakeEC2) DescribeInstanceStatus(context.Context, *ec2.DescribeInstanceStatusInput, ...func(*ec2.Options)) (*ec2.DescribeInstanceStatusOutput, error) {
	return &ec2.DescribeInstanceStatusOutput{}, nil
}
func (f *fakeEC2) StartInstances(context.Context, *ec2.StartInstancesInput, ...func(*ec2.Options)) (*ec2.StartInstancesOutput, error) {
	f.record("ec2:StartInstances")
	return &ec2.StartInstancesOutput{}, nil
}
func (f *fakeEC2) StopInstances(context.Context, *ec2.StopInstancesInput, ...func(*ec2.Options)) (*ec2.StopInstancesOutput, error) {
	f.record("ec2:StopInstances")
	return &ec2.StopInstancesOutput{}, nil
}
func (f *fakeEC2) RebootInstances(context.Context, *ec2.RebootInstancesInput, ...func(*ec2.Options)) (*ec2.RebootInstancesOutput, error) {
	f.record("ec2:RebootInstances")
	return &ec2.RebootInstancesOutput{}, nil
}

func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

// fakeASG answers the group-membership lookup of instances, and the group calls
// of the asg-action plan.
type fakeASG struct {
	ec2 *fakeEC2
	// deniedRefreshes makes DescribeInstanceRefreshes answer AccessDenied.
	deniedRefreshes bool
	groups          []fakeGroup
	calls           []string
	mu              sync.Mutex
}

func (f *fakeASG) record(call string) {
	f.mu.Lock()
	f.calls = append(f.calls, call)
	f.mu.Unlock()
}

func (f *fakeASG) DescribeAutoScalingInstances(_ context.Context, in *autoscaling.DescribeAutoScalingInstancesInput, _ ...func(*autoscaling.Options)) (*autoscaling.DescribeAutoScalingInstancesOutput, error) {
	f.record("autoscaling:DescribeAutoScalingInstances")
	out := &autoscaling.DescribeAutoScalingInstancesOutput{}
	for _, id := range in.InstanceIds {
		for _, instance := range f.ec2.instances {
			if instance.id == id && instance.group != "" {
				out.AutoScalingInstances = append(out.AutoScalingInstances, astypes.AutoScalingInstanceDetails{
					InstanceId: aws.String(id), AutoScalingGroupName: aws.String(instance.group),
				})
			}
		}
	}
	return out, nil
}

func (f *fakeASG) DescribeAutoScalingGroups(ctx context.Context, in *autoscaling.DescribeAutoScalingGroupsInput, _ ...func(*autoscaling.Options)) (*autoscaling.DescribeAutoScalingGroupsOutput, error) {
	return f.describeGroups(ctx, in)
}
func (f *fakeASG) UpdateAutoScalingGroup(context.Context, *autoscaling.UpdateAutoScalingGroupInput, ...func(*autoscaling.Options)) (*autoscaling.UpdateAutoScalingGroupOutput, error) {
	f.record("autoscaling:UpdateAutoScalingGroup")
	return &autoscaling.UpdateAutoScalingGroupOutput{}, nil
}
func (f *fakeASG) CreateOrUpdateTags(context.Context, *autoscaling.CreateOrUpdateTagsInput, ...func(*autoscaling.Options)) (*autoscaling.CreateOrUpdateTagsOutput, error) {
	f.record("autoscaling:CreateOrUpdateTags")
	return &autoscaling.CreateOrUpdateTagsOutput{}, nil
}
func (f *fakeASG) DeleteTags(context.Context, *autoscaling.DeleteTagsInput, ...func(*autoscaling.Options)) (*autoscaling.DeleteTagsOutput, error) {
	f.record("autoscaling:DeleteTags")
	return &autoscaling.DeleteTagsOutput{}, nil
}
func (f *fakeASG) StartInstanceRefresh(context.Context, *autoscaling.StartInstanceRefreshInput, ...func(*autoscaling.Options)) (*autoscaling.StartInstanceRefreshOutput, error) {
	f.record("autoscaling:StartInstanceRefresh")
	return &autoscaling.StartInstanceRefreshOutput{}, nil
}
func (f *fakeASG) DescribeInstanceRefreshes(ctx context.Context, in *autoscaling.DescribeInstanceRefreshesInput, _ ...func(*autoscaling.Options)) (*autoscaling.DescribeInstanceRefreshesOutput, error) {
	return f.describeRefreshes(ctx, in)
}

// taggedHarness runs the resolve leg for a service "jump" in prod-1 that has
// the ec2 and asg blocks, in a region other than the run's, with the steps given.
type taggedHarness struct {
	*harness
	ec2 *fakeEC2
	asg *fakeASG
}

func newTaggedHarness(t *testing.T, steps []spec.Step) (*taggedHarness, queue.Claimed) {
	t.Helper()
	h := newHarness()
	fe := &fakeEC2{}
	fa := &fakeASG{ec2: fe}
	var regions []string
	h.deps.AWS = func(_ context.Context, accountID, region, session string) (aws.Config, error) {
		regions = append(regions, region)
		return aws.Config{Region: region}, nil
	}
	h.deps.Clients = func(cfg aws.Config) resolve.Clients {
		return resolve.Clients{ECS: h.aws, ECR: h.aws, S3: h.aws, STS: h.aws, Scaling: h.aws, EC2: fe, AutoScaling: fa}
	}
	inv := inventory()
	inv.Services["jump"] = spec.Service{Name: "jump", Environments: map[string]spec.ServiceEnv{"prod-1": {
		EC2: &spec.TagSelector{Region: taggedRegion, Tags: map[string]string{"Role": "jumphost"}},
		ASG: &spec.TagSelector{Region: taggedRegion, Tags: map[string]string{"Role": "workers"}},
	}}}
	inv.Services["lonely"] = spec.Service{Name: "lonely", Environments: map[string]spec.ServiceEnv{"prod-1": {}}}
	h.deps.Inventory = func(context.Context, int64) (spec.Inventory, error) { return inv, nil }
	task := claimed(t, "prod", engine.Selection{"box": {Services: map[string]string{"jump": "", "lonely": ""}}})
	task.Run.JobSnapshot = mustJSON(t, spec.Job{
		ID: testJobID, Groups: []spec.Group{{ID: "box", Services: []string{"jump", "lonely"}}}, Steps: steps,
	})
	th := &taggedHarness{harness: h, ec2: fe, asg: fa}
	t.Cleanup(func() {
		for _, got := range regions {
			if got != taggedRegion && got != "" {
				t.Errorf("credential asked for region %q, want only %q", got, taggedRegion)
			}
		}
	})
	return th, task
}

func (f *fakeEC2) add(id, state string, tags map[string]string) {
	f.instances = append(f.instances, fakeInstance{id: id, state: state, tags: tags})
}

func ec2Step(do string) spec.Step {
	return spec.Step{Name: "box", Use: "ec2-action", Do: do, Group: "box"}
}

func jumpTags(extra ...string) map[string]string {
	tags := map[string]string{"Role": "jumphost"}
	for i := 0; i+1 < len(extra); i += 2 {
		tags[extra[i]] = extra[i+1]
	}
	return tags
}

func TestEC2ActionPlanListsTheMatchingInstancesAndSkipsServicesWithoutTheBlock(t *testing.T) {
	h, task := newTaggedHarness(t, []spec.Step{ec2Step("stop")})
	h.ec2.add("i-3", "stopped", jumpTags("Name", "jump-3"))
	h.ec2.add("i-1", "running", jumpTags("Name", "jump-1"))
	h.ec2.add("i-2", "running", jumpTags())
	h.ec2.add("i-9", "running", map[string]string{"Role": "other"})
	h.ec2.add("i-8", "terminated", jumpTags())
	h.ec2.add("i-7", "shutting-down", jumpTags())
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	jump := serviceOf(t, m, "jump")
	if len(jump.Steps) != 1 {
		t.Fatalf("steps = %+v", jump.Steps)
	}
	plan := jump.Steps[0]
	want := []manifest.PinnedInstance{{ID: "i-1", Name: "jump-1", State: "running"}, {ID: "i-2", State: "running"}, {ID: "i-3", Name: "jump-3", State: "stopped"}}
	if plan.Use != "ec2-action" || plan.Do != "stop" || plan.Region != taggedRegion || plan.Tags["Role"] != "jumphost" || fmt.Sprint(plan.Instances) != fmt.Sprint(want) {
		t.Errorf("plan = %+v", plan)
	}
	if c, ok := check(m, "jump", "instances found box"); !ok || c.Status != "passed" {
		t.Errorf("instances found = %+v, %v", c, ok)
	}
	if lonely := serviceOf(t, m, "lonely"); len(lonely.Steps) != 0 {
		t.Errorf("a service without the block got a plan: %+v", lonely.Steps)
	}
	if _, ok := check(m, "lonely", "instances found box"); ok {
		t.Error("a service without the block got a check")
	}
}

func TestEC2ActionChecks(t *testing.T) {
	cases := []struct {
		name      string
		do        string
		setup     func(h *taggedHarness)
		checkName string
		status    string
		detail    string
	}{
		{"no instance", "stop", func(h *taggedHarness) {}, "instances found box", "failed", "no instance in eu-central-1 has the tags"},
		{"51 instances", "stop", func(h *taggedHarness) {
			for i := 0; i < 51; i++ {
				h.ec2.add(fmt.Sprintf("i-%03d", i), "running", jumpTags())
			}
		}, "instance limit box", "failed", "51 instances match, at most 50 are allowed"},
		{"50 instances", "stop", func(h *taggedHarness) {
			for i := 0; i < 50; i++ {
				h.ec2.add(fmt.Sprintf("i-%03d", i), "running", jumpTags())
			}
		}, "instance limit box", "passed", ""},
		{"in a group", "stop", func(h *taggedHarness) {
			h.ec2.instances = append(h.ec2.instances, fakeInstance{id: "i-1", state: "running", tags: jumpTags(), group: "workers-asg"})
		}, "not in an Auto Scaling group box", "failed", "i-1 belongs to Auto Scaling group workers-asg: use asg-action for it"},
		{"reboot of a stopped one", "reboot", func(h *taggedHarness) { h.ec2.add("i-1", "stopped", jumpTags()) },
			"instances running box", "failed", "i-1 is stopped"},
		{"reboot of running ones", "reboot", func(h *taggedHarness) { h.ec2.add("i-1", "running", jumpTags()) },
			"instances running box", "passed", ""},
		{"denied", "stop", func(h *taggedHarness) { h.ec2.denied = true }, "instances found box", "failed", "ec2:DescribeInstances failed: UnauthorizedOperation"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, task := newTaggedHarness(t, []spec.Step{ec2Step(tc.do)})
			tc.setup(h)
			_, m := h.run(t, task)
			c, ok := check(m, "jump", tc.checkName)
			if !ok {
				t.Fatalf("no check %q in %+v", tc.checkName, m.Checks)
			}
			if c.Status != tc.status || !strings.Contains(c.Detail, tc.detail) {
				t.Errorf("check = %+v, want %s containing %q", c, tc.status, tc.detail)
			}
			if strings.Contains(c.Detail, "secret") || strings.Contains(h.env.text(), "role/secret") {
				t.Errorf("the AWS message leaked: %q / %s", c.Detail, h.env.text())
			}
		})
	}
}
