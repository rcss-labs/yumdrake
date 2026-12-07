package resolve_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
	"github.com/aws/smithy-go"

	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

// fakeSSM answers DescribeInstanceInformation for the instances it lists, and
// the filter of the call is recorded so a test can see which ids were asked for.
type fakeSSM struct {
	mu        sync.Mutex
	listed    []ssmtypes.InstanceInformation
	denied    bool
	requested []string
}

func (f *fakeSSM) add(id, platform, ping string) {
	f.listed = append(f.listed, ssmtypes.InstanceInformation{
		InstanceId:   aws.String(id),
		PlatformType: ssmtypes.PlatformType(platform),
		PingStatus:   ssmtypes.PingStatus(ping),
	})
}

func (f *fakeSSM) DescribeInstanceInformation(_ context.Context, in *ssm.DescribeInstanceInformationInput, _ ...func(*ssm.Options)) (*ssm.DescribeInstanceInformationOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.denied {
		return nil, &smithy.GenericAPIError{Code: "AccessDeniedException", Message: "arn:aws:iam::1:role/secret is not authorized"}
	}
	var wanted []string
	for _, filter := range in.Filters {
		if aws.ToString(filter.Key) == "InstanceIds" {
			wanted = append(wanted, filter.Values...)
		}
	}
	f.requested = wanted
	out := &ssm.DescribeInstanceInformationOutput{}
	for _, info := range f.listed {
		if contains(wanted, aws.ToString(info.InstanceId)) {
			out.InstanceInformationList = append(out.InstanceInformationList, info)
		}
	}
	return out, nil
}

func (f *fakeSSM) SendCommand(context.Context, *ssm.SendCommandInput, ...func(*ssm.Options)) (*ssm.SendCommandOutput, error) {
	return nil, fmt.Errorf("the plan never sends a command")
}
func (f *fakeSSM) ListCommands(context.Context, *ssm.ListCommandsInput, ...func(*ssm.Options)) (*ssm.ListCommandsOutput, error) {
	return nil, fmt.Errorf("the plan never lists commands")
}
func (f *fakeSSM) ListCommandInvocations(context.Context, *ssm.ListCommandInvocationsInput, ...func(*ssm.Options)) (*ssm.ListCommandInvocationsOutput, error) {
	return nil, fmt.Errorf("the plan never lists invocations")
}
func (f *fakeSSM) GetCommandInvocation(context.Context, *ssm.GetCommandInvocationInput, ...func(*ssm.Options)) (*ssm.GetCommandInvocationOutput, error) {
	return nil, fmt.Errorf("the plan never reads invocations")
}
func (f *fakeSSM) CancelCommand(context.Context, *ssm.CancelCommandInput, ...func(*ssm.Options)) (*ssm.CancelCommandOutput, error) {
	return nil, fmt.Errorf("the plan never cancels a command")
}

// ssmHarness runs the resolve leg for a service "jump" with an ec2 block only,
// so no Auto Scaling client exists to be asked.
type ssmHarness struct {
	*harness
	ec2 *fakeEC2
	ssm *fakeSSM
}

func newSSMHarness(t *testing.T, step spec.Step) (*ssmHarness, queue.Claimed) {
	t.Helper()
	h := newHarness()
	fe := &fakeEC2{}
	fs := &fakeSSM{}
	h.deps.AWS = func(_ context.Context, _, region, _ string) (aws.Config, error) {
		return aws.Config{Region: region}, nil
	}
	h.deps.Clients = func(aws.Config) resolve.Clients {
		return resolve.Clients{ECS: h.aws, ECR: h.aws, S3: h.aws, STS: h.aws, EC2: fe, SSM: fs}
	}
	inv := inventory()
	inv.Services["jump"] = spec.Service{Name: "jump", Environments: map[string]spec.ServiceEnv{"prod-1": {
		EC2: &spec.TagSelector{Region: taggedRegion, Tags: map[string]string{"Role": "jumphost"}},
	}}}
	h.deps.Inventory = func(context.Context, int64) (spec.Inventory, error) { return inv, nil }
	task := claimed(t, "prod", engine.Selection{"box": {Services: map[string]string{"jump": ""}}})
	task.Run.JobSnapshot = mustJSON(t, spec.Job{
		ID: testJobID, Groups: []spec.Group{{ID: "box", Services: []string{"jump"}}}, Steps: []spec.Step{step},
	})
	return &ssmHarness{harness: h, ec2: fe, ssm: fs}, task
}

func commandStep() spec.Step {
	return spec.Step{Name: "box", Use: "ssm-command", Shell: "uptime", Group: "box"}
}

// listLinux makes every given instance listed by Systems Manager as Linux and Online.
func listLinux(f *fakeSSM, ids ...string) {
	for _, id := range ids {
		f.add(id, "Linux", "Online")
	}
}

func TestPlanSSMCommandPinsInstances(t *testing.T) {
	step := commandStep()
	step.Env = map[string]string{"GREETING": "hi"}
	h, task := newSSMHarness(t, step)
	h.ec2.add("i-1", "running", jumpTags("Name", "jump-1"))
	h.ec2.add("i-2", "stopped", jumpTags())
	h.ec2.add("i-3", "running", jumpTags("Name", "jump-3"))
	listLinux(h.ssm, "i-1", "i-2", "i-3")
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	plan := serviceOf(t, m, "jump").Steps[0]
	want := []manifest.PinnedInstance{
		{ID: "i-1", Name: "jump-1", State: "running", Platform: "Linux", PingStatus: "Online"},
		{ID: "i-2", State: "stopped", Platform: "Linux", PingStatus: "Online"},
		{ID: "i-3", Name: "jump-3", State: "running", Platform: "Linux", PingStatus: "Online"},
	}
	if plan.Use != "ssm-command" || plan.Region != taggedRegion || plan.Tags["Role"] != "jumphost" || fmt.Sprint(plan.Instances) != fmt.Sprint(want) {
		t.Errorf("plan = %+v", plan)
	}
	if plan.Shell != "uptime" || plan.Env["GREETING"] != "hi" {
		t.Errorf("Shell = %q, Env = %v", plan.Shell, plan.Env)
	}
	if plan.MaxConcurrency != spec.SSMDefaultConcurrency || plan.CommandTimeout != spec.SSMDefaultTimeout {
		t.Errorf("MaxConcurrency = %d, CommandTimeout = %s; want the defaults", plan.MaxConcurrency, plan.CommandTimeout)
	}
	if fmt.Sprint(h.ssm.requested) != "[i-1 i-2 i-3]" {
		t.Errorf("DescribeInstanceInformation asked for %v, want exactly the pinned ids", h.ssm.requested)
	}
	for _, name := range []string{"instances found box", "instance limit box", "managed by Systems Manager box", "Linux box", "longest time box"} {
		if c, ok := check(m, "jump", name); !ok || c.Status != "passed" {
			t.Errorf("%s = %+v, %v; want passed", name, c, ok)
		}
	}
}

func TestPlanSSMCommandNotManaged(t *testing.T) {
	h, task := newSSMHarness(t, commandStep())
	h.ec2.add("i-1", "running", jumpTags())
	h.ec2.add("i-2", "running", jumpTags())
	listLinux(h.ssm, "i-1")
	_, m := h.run(t, task)
	c, ok := check(m, "jump", "managed by Systems Manager box")
	want := "i-2 is not managed by Systems Manager: it needs the SSM agent and an instance profile that allows it"
	if !ok || c.Status != "failed" || c.Detail != want {
		t.Errorf("check = %+v, %v; want failed with %q", c, ok, want)
	}
}

func TestPlanSSMCommandWindows(t *testing.T) {
	h, task := newSSMHarness(t, commandStep())
	h.ec2.add("i-1", "running", jumpTags())
	h.ec2.add("i-2", "running", jumpTags())
	listLinux(h.ssm, "i-1")
	h.ssm.add("i-2", "Windows", "Online")
	_, m := h.run(t, task)
	c, ok := check(m, "jump", "Linux box")
	want := "i-2 is a Windows instance; ssm-command runs shell commands on Linux only"
	if !ok || c.Status != "failed" || c.Detail != want {
		t.Errorf("check = %+v, %v; want failed with %q", c, ok, want)
	}
}

func TestPlanSSMCommandMacOS(t *testing.T) {
	h, task := newSSMHarness(t, commandStep())
	h.ec2.add("i-2", "running", jumpTags())
	h.ssm.add("i-2", "MacOS", "Online")
	_, m := h.run(t, task)
	c, ok := check(m, "jump", "Linux box")
	want := "i-2 is a MacOS instance; ssm-command runs shell commands on Linux only"
	if !ok || c.Status != "failed" || c.Detail != want {
		t.Errorf("check = %+v, %v; want failed with %q", c, ok, want)
	}
}

func TestPlanSSMCommandOfflineNote(t *testing.T) {
	h, task := newSSMHarness(t, commandStep())
	h.ec2.add("i-1", "running", jumpTags())
	h.ec2.add("i-2", "running", jumpTags())
	h.ec2.add("i-3", "running", jumpTags())
	h.ssm.add("i-1", "Linux", "Online")
	h.ssm.add("i-2", "Linux", "ConnectionLost")
	h.ssm.add("i-3", "Linux", "Inactive")
	_, m := h.run(t, task)
	c, ok := check(m, "jump", "managed by Systems Manager box")
	want := "2 of 3 instances are not online now; the leg waits up to 2m for them when it starts"
	if !ok || c.Status != "passed" || !strings.Contains(c.Detail, want) {
		t.Errorf("check = %+v, %v; want passed with a note containing %q", c, ok, want)
	}
}

func TestPlanSSMCommandLongestTime(t *testing.T) {
	t.Run("passes and shows the time", func(t *testing.T) {
		step := commandStep()
		step.MaxConcurrency = 2
		step.Timeout = 5 * time.Minute
		h, task := newSSMHarness(t, step)
		for _, id := range []string{"i-1", "i-2", "i-3"} {
			h.ec2.add(id, "running", jumpTags())
		}
		listLinux(h.ssm, "i-1", "i-2", "i-3")
		_, m := h.run(t, task)
		c, ok := check(m, "jump", "longest time box")
		want := "the step could take up to 12m (3 instances, 2 at a time, timeout 5m)"
		if !ok || c.Status != "passed" || !strings.Contains(c.Detail, want) {
			t.Errorf("check = %+v, %v; want passed with %q", c, ok, want)
		}
	})
	t.Run("fails above six hours", func(t *testing.T) {
		step := commandStep()
		step.Timeout = time.Hour
		h, task := newSSMHarness(t, step)
		var ids []string
		for i := 1; i <= 6; i++ {
			id := fmt.Sprintf("i-%d", i)
			ids = append(ids, id)
			h.ec2.add(id, "running", jumpTags())
		}
		listLinux(h.ssm, ids...)
		_, m := h.run(t, task)
		c, ok := check(m, "jump", "longest time box")
		want := "the step could take up to 6h6m (6 instances, 1 at a time, timeout 1h), more than the 6h allowed: raise max_concurrency or lower timeout"
		if !ok || c.Status != "failed" || c.Detail != want {
			t.Errorf("check = %+v, %v; want failed with %q", c, ok, want)
		}
	})
}

func TestPlanSSMCommandScriptSize(t *testing.T) {
	cases := []struct {
		name   string
		shell  string
		env    map[string]string
		status string
		detail string
	}{
		{"exactly the limit", strings.Repeat("x", 61440), nil, "passed", "the command with its env is 61440 bytes"},
		{"one byte over", strings.Repeat("x", 61441), nil, "failed", "the command with its env is 61441 bytes once filled in, at most 61440 are allowed"},
		{"unfilled output placeholder", "uptime", map[string]string{"TAG": "{steps.build.tag}"}, "passed", "checked again when the leg starts"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			step := commandStep()
			step.Shell = tc.shell
			step.Env = tc.env
			h, task := newSSMHarness(t, step)
			h.ec2.add("i-1", "running", jumpTags())
			listLinux(h.ssm, "i-1")
			_, m := h.run(t, task)
			c, ok := check(m, "jump", "command size box")
			if !ok || c.Status != tc.status || !strings.Contains(c.Detail, tc.detail) {
				t.Errorf("check = %+v, %v; want %s containing %q", c, ok, tc.status, tc.detail)
			}
		})
	}
}

func TestPlanSSMCommandDenied(t *testing.T) {
	h, task := newSSMHarness(t, commandStep())
	h.ec2.add("i-1", "running", jumpTags())
	h.ssm.denied = true
	_, m := h.run(t, task)
	c, ok := check(m, "jump", "managed by Systems Manager box")
	if !ok || c.Status != "failed" || c.Detail != "ssm:DescribeInstanceInformation failed: AccessDeniedException" {
		t.Errorf("check = %+v, %v; want failed naming the action", c, ok)
	}
	if strings.Contains(c.Detail, "secret") || strings.Contains(h.env.text(), "role/secret") {
		t.Errorf("the AWS message leaked: %q / %s", c.Detail, h.env.text())
	}
}

func TestPlanSSMCommandNoGroupCheck(t *testing.T) {
	h, task := newSSMHarness(t, commandStep())
	h.ec2.instances = append(h.ec2.instances, fakeInstance{id: "i-1", state: "running", tags: jumpTags(), group: "workers-asg"})
	listLinux(h.ssm, "i-1")
	_, m := h.run(t, task)
	for _, c := range m.Checks {
		if strings.HasPrefix(c.Name, "not in an Auto Scaling group") {
			t.Errorf("an ssm-command step got the Auto Scaling check: %+v", c)
		}
	}
	if c, ok := check(m, "jump", "instances found box"); !ok || c.Status != "passed" {
		t.Errorf("instances found = %+v, %v", c, ok)
	}
}
