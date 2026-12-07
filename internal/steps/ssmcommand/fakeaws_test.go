package ssmcommand

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

const (
	account = "111111111111"
	region  = "eu-central-1"
)

var t0 = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

// apiError is an HTTP answer with a status and an AWS error code. Its message
// is a marker no outcome or log line may ever show.
func apiError(status int, code string) error {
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

// --- EC2: only the listing by tags ------------------------------------------------------

type fakeEC2 struct {
	resolve.EC2API
	instances map[string]string // id to Name tag
}

func (f *fakeEC2) DescribeInstances(context.Context, *ec2.DescribeInstancesInput, ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
	var items []ec2types.Instance
	for id, name := range f.instances {
		items = append(items, ec2types.Instance{
			InstanceId: aws.String(id),
			State:      &ec2types.InstanceState{Name: ec2types.InstanceStateNameRunning},
			Tags:       []ec2types.Tag{{Key: aws.String("Role"), Value: aws.String("jumphost")}, {Key: aws.String("Name"), Value: aws.String(name)}},
		})
	}
	return &ec2.DescribeInstancesOutput{Reservations: []ec2types.Reservation{{Instances: items}}}, nil
}

// --- SSM -------------------------------------------------------------------------------

// behaviour is what an instance does with a command.
type behaviour struct {
	exit         int32
	stdout       string
	stderr       string
	takes        int  // reads until it ends; 0 means one
	hang         bool // never ends on its own
	ignoreCancel bool // keeps running after a cancel
	later        bool // starts only after the others ended without a failure
	cancelReads  int  // reads a cancelled invocation stays Cancelling
}

type fakeInvocation struct {
	id     string
	status ssmtypes.CommandInvocationStatus
	left   int
	exit   int32
	b      behaviour
}

type fakeCommand struct {
	id        string
	input     *ssm.SendCommandInput
	comment   string
	requested time.Time
	cancelled bool
	invs      []*fakeInvocation
	waiting   []string // ids that start later
}

// fakeSSM is an in-memory Systems Manager. Commands advance one step on each
// ListCommands call.
type fakeSSM struct {
	mu    sync.Mutex
	clock *fakeClock

	ping       map[string]string // id to PingStatus; an id missing is not managed
	names      map[string]string
	behaviours map[string]behaviour

	commands []*fakeCommand
	calls    []string
	nextID   int

	failNext     map[string][]error
	failAlways   map[string]error
	applyThenErr map[string]error // SendCommand creates the command, then returns the error
	onCall       func(api string)
	// listPageSize makes ListCommands answer in pages of that size (0: one page).
	listPageSize int
	// earlyFinal makes a command report its final status as soon as one
	// invocation failed, while others still run.
	earlyFinal bool
}

func newFakeSSM(clock *fakeClock) *fakeSSM {
	return &fakeSSM{clock: clock, ping: map[string]string{}, names: map[string]string{}, behaviours: map[string]behaviour{},
		failNext: map[string][]error{}, failAlways: map[string]error{}, applyThenErr: map[string]error{}}
}

// add makes an instance managed and online with the default behaviour.
func (f *fakeSSM) add(id, name string) {
	f.ping[id], f.names[id] = "Online", name
}

func (f *fakeSSM) begin(api string) error {
	f.calls = append(f.calls, api)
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

func (f *fakeSSM) called(api string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == api {
			n++
		}
	}
	return n
}

func (f *fakeSSM) create(in *ssm.SendCommandInput) *fakeCommand {
	f.nextID++
	cmd := &fakeCommand{id: fmt.Sprintf("cmd-%d", f.nextID), input: in, comment: aws.ToString(in.Comment), requested: f.clock.Now()}
	for _, id := range in.InstanceIds {
		b := f.behaviours[id]
		if b.later {
			cmd.waiting = append(cmd.waiting, id)
			cmd.invs = append(cmd.invs, &fakeInvocation{id: id, status: ssmtypes.CommandInvocationStatusPending, exit: -1, b: b})
			continue
		}
		cmd.invs = append(cmd.invs, f.start(id, b))
	}
	f.commands = append(f.commands, cmd)
	return cmd
}

func (f *fakeSSM) start(id string, b behaviour) *fakeInvocation {
	return &fakeInvocation{id: id, status: ssmtypes.CommandInvocationStatusInProgress, left: max(b.takes, 1), exit: -1, b: b}
}

// preload adds a command somebody else (an earlier attempt) sent.
func (f *fakeSSM) preload(comment string, requested time.Time, ids ...string) *fakeCommand {
	f.mu.Lock()
	defer f.mu.Unlock()
	cmd := f.create(&ssm.SendCommandInput{InstanceIds: ids, Comment: aws.String(comment), DocumentName: aws.String("AWS-RunShellScript")})
	cmd.requested = requested
	return cmd
}

func (f *fakeSSM) find(id string) *fakeCommand {
	for _, cmd := range f.commands {
		if cmd.id == id {
			return cmd
		}
	}
	return nil
}

// advance moves a command one read forward.
func (f *fakeSSM) advance(cmd *fakeCommand) {
	for _, inv := range cmd.invs {
		if inv.status == ssmtypes.CommandInvocationStatusCancelling {
			if inv.left--; inv.left <= 0 {
				inv.status = ssmtypes.CommandInvocationStatusCancelled
			}
			continue
		}
		if inv.status != ssmtypes.CommandInvocationStatusInProgress {
			continue
		}
		if cmd.cancelled && !inv.b.ignoreCancel {
			if inv.b.cancelReads > 0 {
				inv.status, inv.left = ssmtypes.CommandInvocationStatusCancelling, inv.b.cancelReads
			} else {
				inv.status = ssmtypes.CommandInvocationStatusCancelled
			}
			continue
		}
		if inv.b.hang {
			continue
		}
		if inv.left--; inv.left > 0 {
			continue
		}
		inv.exit = inv.b.exit
		inv.status = ssmtypes.CommandInvocationStatusSuccess
		if inv.exit != 0 {
			inv.status = ssmtypes.CommandInvocationStatusFailed
		}
	}
	if running, failed := f.tally(cmd); running == 0 && failed == 0 && !cmd.cancelled {
		for _, inv := range cmd.invs {
			if inv.status == ssmtypes.CommandInvocationStatusPending {
				*inv = *f.start(inv.id, inv.b)
			}
		}
		cmd.waiting = nil
	}
}

func (f *fakeSSM) tally(cmd *fakeCommand) (running, failed int) {
	for _, inv := range cmd.invs {
		switch inv.status {
		case ssmtypes.CommandInvocationStatusInProgress, ssmtypes.CommandInvocationStatusCancelling:
			running++
		case ssmtypes.CommandInvocationStatusFailed, ssmtypes.CommandInvocationStatusCancelled:
			failed++
		}
	}
	return running, failed
}

func (f *fakeSSM) statusOf(cmd *fakeCommand) ssmtypes.CommandStatus {
	running, failed := f.tally(cmd)
	switch {
	case running > 0 && failed > 0 && f.earlyFinal && !cmd.cancelled:
		return ssmtypes.CommandStatusFailed
	case running > 0 && cmd.cancelled:
		return ssmtypes.CommandStatusCancelling
	case running > 0 || (len(cmd.waiting) > 0 && failed == 0):
		return ssmtypes.CommandStatusInProgress
	case cmd.cancelled:
		return ssmtypes.CommandStatusCancelled
	case failed > 0:
		return ssmtypes.CommandStatusFailed
	}
	return ssmtypes.CommandStatusSuccess
}

func (f *fakeSSM) DescribeInstanceInformation(_ context.Context, in *ssm.DescribeInstanceInformationInput, _ ...func(*ssm.Options)) (*ssm.DescribeInstanceInformationOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("ssm:DescribeInstanceInformation"); err != nil {
		return nil, err
	}
	var wanted []string
	for _, filter := range in.Filters {
		if aws.ToString(filter.Key) == "InstanceIds" {
			wanted = filter.Values
		}
	}
	out := &ssm.DescribeInstanceInformationOutput{}
	for id, ping := range f.ping {
		if len(wanted) > 0 && !contains(wanted, id) {
			continue
		}
		out.InstanceInformationList = append(out.InstanceInformationList, ssmtypes.InstanceInformation{
			InstanceId: aws.String(id), PingStatus: ssmtypes.PingStatus(ping), PlatformType: ssmtypes.PlatformTypeLinux,
		})
	}
	return out, nil
}

func (f *fakeSSM) SendCommand(_ context.Context, in *ssm.SendCommandInput, _ ...func(*ssm.Options)) (*ssm.SendCommandOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("ssm:SendCommand"); err != nil {
		return nil, err
	}
	cmd := f.create(in)
	if err := f.applyThenErr["ssm:SendCommand"]; err != nil {
		delete(f.applyThenErr, "ssm:SendCommand")
		return nil, err
	}
	return &ssm.SendCommandOutput{Command: &ssmtypes.Command{CommandId: aws.String(cmd.id), Comment: in.Comment}}, nil
}

func (f *fakeSSM) ListCommands(_ context.Context, in *ssm.ListCommandsInput, _ ...func(*ssm.Options)) (*ssm.ListCommandsOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("ssm:ListCommands"); err != nil {
		return nil, err
	}
	var items []ssmtypes.Command
	for _, cmd := range f.commands {
		if in.CommandId != nil && aws.ToString(in.CommandId) != cmd.id {
			continue
		}
		if in.CommandId != nil {
			f.advance(cmd)
		}
		requested := cmd.requested
		items = append(items, ssmtypes.Command{
			CommandId: aws.String(cmd.id), Comment: aws.String(cmd.comment), DocumentName: aws.String("AWS-RunShellScript"),
			Status: f.statusOf(cmd), RequestedDateTime: &requested, InstanceIds: cmd.input.InstanceIds,
		})
	}
	if f.listPageSize == 0 || in.CommandId != nil {
		return &ssm.ListCommandsOutput{Commands: items}, nil
	}
	start := 0
	if in.NextToken != nil {
		start, _ = strconv.Atoi(aws.ToString(in.NextToken))
	}
	end := min(start+f.listPageSize, len(items))
	out := &ssm.ListCommandsOutput{Commands: items[start:end]}
	if end < len(items) {
		out.NextToken = aws.String(fmt.Sprint(end))
	}
	return out, nil
}

func (f *fakeSSM) ListCommandInvocations(_ context.Context, in *ssm.ListCommandInvocationsInput, _ ...func(*ssm.Options)) (*ssm.ListCommandInvocationsOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("ssm:ListCommandInvocations"); err != nil {
		return nil, err
	}
	cmd := f.find(aws.ToString(in.CommandId))
	out := &ssm.ListCommandInvocationsOutput{}
	if cmd == nil {
		return out, nil
	}
	for _, inv := range cmd.invs {
		out.CommandInvocations = append(out.CommandInvocations, ssmtypes.CommandInvocation{
			CommandId: aws.String(cmd.id), InstanceId: aws.String(inv.id), InstanceName: aws.String(f.names[inv.id]), Status: inv.status,
		})
	}
	return out, nil
}

func (f *fakeSSM) GetCommandInvocation(_ context.Context, in *ssm.GetCommandInvocationInput, _ ...func(*ssm.Options)) (*ssm.GetCommandInvocationOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("ssm:GetCommandInvocation"); err != nil {
		return nil, err
	}
	cmd := f.find(aws.ToString(in.CommandId))
	if cmd != nil {
		for _, inv := range cmd.invs {
			if inv.id == aws.ToString(in.InstanceId) {
				return &ssm.GetCommandInvocationOutput{
					CommandId: in.CommandId, InstanceId: in.InstanceId, Status: ssmtypes.CommandInvocationStatus(inv.status),
					ResponseCode:          inv.exit,
					StandardOutputContent: aws.String(inv.b.stdout), StandardErrorContent: aws.String(inv.b.stderr),
				}, nil
			}
		}
	}
	return nil, apiError(400, "InvocationDoesNotExist")
}

func (f *fakeSSM) CancelCommand(_ context.Context, in *ssm.CancelCommandInput, _ ...func(*ssm.Options)) (*ssm.CancelCommandOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("ssm:CancelCommand"); err != nil {
		return nil, err
	}
	if cmd := f.find(aws.ToString(in.CommandId)); cmd != nil {
		cmd.cancelled = true
	}
	return &ssm.CancelCommandOutput{}, nil
}

// sent returns the inputs of the SendCommand calls that created commands.
func (f *fakeSSM) sent() []*ssm.SendCommandInput {
	f.mu.Lock()
	defer f.mu.Unlock()
	var inputs []*ssm.SendCommandInput
	for _, cmd := range f.commands {
		inputs = append(inputs, cmd.input)
	}
	return inputs
}

func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

func sortedIDs(ids []string) []string {
	out := append([]string(nil), ids...)
	sort.Strings(out)
	return out
}

var _ = strings.TrimSpace
