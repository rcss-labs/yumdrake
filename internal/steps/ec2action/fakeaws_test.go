package ec2action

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
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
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

// fakeInstance is one instance. A change puts it in a transitional state that
// settles into target after settleIn reads.
type fakeInstance struct {
	id        string
	state     string
	tags      map[string]string
	checksOK  bool
	target    string
	countdown int
}

// fakeEC2 is an in-memory set of instances behind EC2API.
type fakeEC2 struct {
	mu        sync.Mutex
	clock     *fakeClock
	instances []*fakeInstance
	calls     []string
	// settleIn is how many reads a change takes to settle; stuck never settles.
	settleIn int
	stuck    bool
	// failNext and failAlways are errors by API name; applyThenErr applies the
	// change and then returns the error, as a dropped reply does.
	failNext     map[string][]error
	failAlways   map[string]error
	applyThenErr map[string]error
	onCall       func(api string)
}

func newFakeEC2(clock *fakeClock) *fakeEC2 {
	return &fakeEC2{clock: clock, failNext: map[string][]error{}, failAlways: map[string]error{}, applyThenErr: map[string]error{}}
}

func (f *fakeEC2) add(id, state string) *fakeInstance {
	instance := &fakeInstance{id: id, state: state, tags: map[string]string{"Role": "jumphost"}, checksOK: state == "running"}
	f.instances = append(f.instances, instance)
	return instance
}

func (f *fakeEC2) find(id string) *fakeInstance {
	for _, instance := range f.instances {
		if instance.id == id {
			return instance
		}
	}
	return nil
}

func (f *fakeEC2) stateOf(id string) string { return f.find(id).state }

func (f *fakeEC2) begin(api string, detail ...string) error {
	f.calls = append(f.calls, strings.TrimSpace(api+" "+strings.Join(detail, ",")))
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

func (f *fakeEC2) called(prefix string) int {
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

// tick settles instances whose countdown ran out.
func (f *fakeEC2) tick() {
	for _, instance := range f.instances {
		if instance.target == "" || f.stuck {
			continue
		}
		instance.countdown--
		if instance.countdown <= 0 {
			instance.state, instance.target = instance.target, ""
			instance.checksOK = instance.state == "running"
		}
	}
}

func (f *fakeEC2) change(ids []string, transient, target string, checksDuring bool) {
	for _, id := range ids {
		instance := f.find(id)
		instance.state, instance.target, instance.countdown = transient, target, f.settleIn
		instance.checksOK = checksDuring
		if f.settleIn == 0 && !f.stuck {
			instance.state, instance.target = target, ""
			instance.checksOK = target == "running"
		}
	}
}

func (f *fakeEC2) DescribeInstances(_ context.Context, in *ec2.DescribeInstancesInput, _ ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("ec2:DescribeInstances"); err != nil {
		return nil, err
	}
	f.tick()
	var page []ec2types.Instance
	for _, instance := range f.instances {
		if len(in.InstanceIds) > 0 && !contains(in.InstanceIds, instance.id) {
			continue
		}
		ok := true
		for _, filter := range in.Filters {
			name := aws.ToString(filter.Name)
			if key, isTag := strings.CutPrefix(name, "tag:"); isTag {
				value, has := instance.tags[key]
				ok = ok && has && contains(filter.Values, value)
			}
			if name == "instance-state-name" {
				ok = ok && contains(filter.Values, instance.state)
			}
		}
		if !ok {
			continue
		}
		item := ec2types.Instance{InstanceId: aws.String(instance.id), State: &ec2types.InstanceState{Name: ec2types.InstanceStateName(instance.state)}}
		for key, value := range instance.tags {
			item.Tags = append(item.Tags, ec2types.Tag{Key: aws.String(key), Value: aws.String(value)})
		}
		page = append(page, item)
	}
	sort.Slice(page, func(i, j int) bool { return aws.ToString(page[i].InstanceId) < aws.ToString(page[j].InstanceId) })
	return &ec2.DescribeInstancesOutput{Reservations: []ec2types.Reservation{{Instances: page}}}, nil
}

func (f *fakeEC2) DescribeInstanceStatus(_ context.Context, in *ec2.DescribeInstanceStatusInput, _ ...func(*ec2.Options)) (*ec2.DescribeInstanceStatusOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("ec2:DescribeInstanceStatus"); err != nil {
		return nil, err
	}
	out := &ec2.DescribeInstanceStatusOutput{}
	for _, id := range in.InstanceIds {
		instance := f.find(id)
		if instance == nil {
			continue
		}
		status := ec2types.SummaryStatusInitializing
		if instance.checksOK {
			status = ec2types.SummaryStatusOk
		}
		out.InstanceStatuses = append(out.InstanceStatuses, ec2types.InstanceStatus{
			InstanceId:     aws.String(id),
			InstanceState:  &ec2types.InstanceState{Name: ec2types.InstanceStateName(instance.state)},
			InstanceStatus: &ec2types.InstanceStatusSummary{Status: status},
			SystemStatus:   &ec2types.InstanceStatusSummary{Status: status},
		})
	}
	return out, nil
}

func (f *fakeEC2) StartInstances(_ context.Context, in *ec2.StartInstancesInput, _ ...func(*ec2.Options)) (*ec2.StartInstancesOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("ec2:StartInstances", in.InstanceIds...); err != nil {
		return nil, err
	}
	f.change(in.InstanceIds, "pending", "running", false)
	return &ec2.StartInstancesOutput{}, f.applyThenErr["ec2:StartInstances"]
}

func (f *fakeEC2) StopInstances(_ context.Context, in *ec2.StopInstancesInput, _ ...func(*ec2.Options)) (*ec2.StopInstancesOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("ec2:StopInstances", in.InstanceIds...); err != nil {
		return nil, err
	}
	f.change(in.InstanceIds, "stopping", "stopped", false)
	return &ec2.StopInstancesOutput{}, f.applyThenErr["ec2:StopInstances"]
}

func (f *fakeEC2) RebootInstances(_ context.Context, in *ec2.RebootInstancesInput, _ ...func(*ec2.Options)) (*ec2.RebootInstancesOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("ec2:RebootInstances", in.InstanceIds...); err != nil {
		return nil, err
	}
	for _, id := range in.InstanceIds {
		f.find(id).checksOK = true // the checks lag behind a reboot and still read ok
	}
	return &ec2.RebootInstancesOutput{}, f.applyThenErr["ec2:RebootInstances"]
}

func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

var _ = fmt.Sprint
