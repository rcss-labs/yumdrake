package eksaction

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	ekstypes "github.com/aws/aws-sdk-go-v2/service/eks/types"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

const (
	account = "111111111111"
	region  = "eu-central-1"
	cluster = "prod-1"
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

// fakeUpdate is one update; each read of it shows the next status, the last one sticks.
type fakeUpdate struct {
	id       string
	typ      ekstypes.UpdateType
	statuses []ekstypes.UpdateStatus
	codes    []ekstypes.ErrorCode
	created  time.Time
	reads    int
}

// fakeEKS is one node group and one add-on behind resolve.EKSAPI.
type fakeEKS struct {
	mu    sync.Mutex
	clock *fakeClock

	ngStatus                  ekstypes.NodegroupStatus
	ngVersion, ngRelease      string
	ngMin, ngMax, ngDesired   int32
	addonStatus               ekstypes.AddonStatus
	addonVersion              string
	addonSettle, addonCounter int // reads of the add-on that still show UPDATING after an update

	updates []*fakeUpdate
	// script is what a new update shows, read by read; failCodes are its error codes.
	script    []ekstypes.UpdateStatus
	failCodes []ekstypes.ErrorCode

	calls       []string
	versionIn   *eks.UpdateNodegroupVersionInput
	configIn    *eks.UpdateNodegroupConfigInput
	addonIn     *eks.UpdateAddonInput
	failNext    map[string][]error
	failAlways  map[string]error
	applyThenEr map[string]error
	onCall      func(api string)
	// tokens are the ClientRequestTokens of the change calls, in order.
	tokens []string
	// pageSize, when set, makes ListUpdates answer that many ids a page.
	pageSize int
}

func newFakeEKS(clock *fakeClock) *fakeEKS {
	return &fakeEKS{
		clock: clock, ngStatus: ekstypes.NodegroupStatusActive, ngVersion: "1.29", ngRelease: "1.29.8-20241001", ngMin: 1, ngMax: 4, ngDesired: 2,
		addonStatus: ekstypes.AddonStatusActive, addonVersion: "v1.17.1-eksbuild.1",
		script:   []ekstypes.UpdateStatus{ekstypes.UpdateStatusInProgress, ekstypes.UpdateStatusSuccessful},
		failNext: map[string][]error{}, failAlways: map[string]error{}, applyThenEr: map[string]error{},
	}
}

func (f *fakeEKS) begin(api string, detail ...string) error {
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
func (f *fakeEKS) called(prefix string) int {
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

func (f *fakeEKS) newUpdate(typ ekstypes.UpdateType) *ekstypes.Update {
	update := &fakeUpdate{id: fmt.Sprintf("update-%d", len(f.updates)+1), typ: typ, statuses: f.script, codes: f.failCodes, created: f.clock.Now()}
	f.updates = append(f.updates, update)
	return &ekstypes.Update{Id: aws.String(update.id)}
}

func (f *fakeEKS) DescribeCluster(context.Context, *eks.DescribeClusterInput, ...func(*eks.Options)) (*eks.DescribeClusterOutput, error) {
	return &eks.DescribeClusterOutput{}, nil
}

func (f *fakeEKS) DescribeNodegroup(_ context.Context, in *eks.DescribeNodegroupInput, _ ...func(*eks.Options)) (*eks.DescribeNodegroupOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("eks:DescribeNodegroup", aws.ToString(in.ClusterName), aws.ToString(in.NodegroupName)); err != nil {
		return nil, err
	}
	return &eks.DescribeNodegroupOutput{Nodegroup: &ekstypes.Nodegroup{
		NodegroupName: in.NodegroupName, Status: f.ngStatus, Version: aws.String(f.ngVersion), ReleaseVersion: aws.String(f.ngRelease),
		ScalingConfig: &ekstypes.NodegroupScalingConfig{MinSize: aws.Int32(f.ngMin), MaxSize: aws.Int32(f.ngMax), DesiredSize: aws.Int32(f.ngDesired)},
	}}, nil
}

func (f *fakeEKS) UpdateNodegroupVersion(_ context.Context, in *eks.UpdateNodegroupVersionInput, _ ...func(*eks.Options)) (*eks.UpdateNodegroupVersionOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokens = append(f.tokens, aws.ToString(in.ClientRequestToken))
	if err := f.begin("eks:UpdateNodegroupVersion", aws.ToString(in.NodegroupName)); err != nil {
		return nil, err
	}
	f.versionIn = in
	if in.Version != nil {
		f.ngVersion = *in.Version
	}
	if in.ReleaseVersion != nil {
		f.ngRelease = *in.ReleaseVersion
	}
	return &eks.UpdateNodegroupVersionOutput{Update: f.newUpdate(ekstypes.UpdateTypeVersionUpdate)}, f.applyThenEr["eks:UpdateNodegroupVersion"]
}

func (f *fakeEKS) UpdateNodegroupConfig(_ context.Context, in *eks.UpdateNodegroupConfigInput, _ ...func(*eks.Options)) (*eks.UpdateNodegroupConfigOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokens = append(f.tokens, aws.ToString(in.ClientRequestToken))
	if err := f.begin("eks:UpdateNodegroupConfig", aws.ToString(in.NodegroupName)); err != nil {
		return nil, err
	}
	f.configIn = in
	if c := in.ScalingConfig; c != nil {
		f.ngMin, f.ngMax, f.ngDesired = or(c.MinSize, f.ngMin), or(c.MaxSize, f.ngMax), or(c.DesiredSize, f.ngDesired)
	}
	return &eks.UpdateNodegroupConfigOutput{Update: f.newUpdate(ekstypes.UpdateTypeConfigUpdate)}, f.applyThenEr["eks:UpdateNodegroupConfig"]
}

func or(v *int32, fallback int32) int32 {
	if v != nil {
		return *v
	}
	return fallback
}

func (f *fakeEKS) DescribeAddon(_ context.Context, in *eks.DescribeAddonInput, _ ...func(*eks.Options)) (*eks.DescribeAddonOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("eks:DescribeAddon", aws.ToString(in.ClusterName), aws.ToString(in.AddonName)); err != nil {
		return nil, err
	}
	if f.addonStatus == ekstypes.AddonStatusUpdating {
		if f.addonCounter > 0 {
			f.addonCounter--
		} else {
			f.addonStatus = ekstypes.AddonStatusActive
		}
	}
	return &eks.DescribeAddonOutput{Addon: &ekstypes.Addon{AddonName: in.AddonName, Status: f.addonStatus, AddonVersion: aws.String(f.addonVersion)}}, nil
}

func (f *fakeEKS) DescribeAddonVersions(context.Context, *eks.DescribeAddonVersionsInput, ...func(*eks.Options)) (*eks.DescribeAddonVersionsOutput, error) {
	return &eks.DescribeAddonVersionsOutput{}, nil
}

func (f *fakeEKS) UpdateAddon(_ context.Context, in *eks.UpdateAddonInput, _ ...func(*eks.Options)) (*eks.UpdateAddonOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokens = append(f.tokens, aws.ToString(in.ClientRequestToken))
	if err := f.begin("eks:UpdateAddon", aws.ToString(in.AddonName)); err != nil {
		return nil, err
	}
	f.addonIn = in
	f.addonVersion = aws.ToString(in.AddonVersion)
	f.addonStatus, f.addonCounter = ekstypes.AddonStatusUpdating, f.addonSettle
	return &eks.UpdateAddonOutput{Update: f.newUpdate(ekstypes.UpdateTypeAddonUpdate)}, f.applyThenEr["eks:UpdateAddon"]
}

func (f *fakeEKS) ListUpdates(_ context.Context, in *eks.ListUpdatesInput, _ ...func(*eks.Options)) (*eks.ListUpdatesOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("eks:ListUpdates", aws.ToString(in.Name), aws.ToString(in.NodegroupName), aws.ToString(in.AddonName)); err != nil {
		return nil, err
	}
	out := &eks.ListUpdatesOutput{}
	start := 0
	if in.NextToken != nil {
		start, _ = strconv.Atoi(*in.NextToken)
	}
	for i := start; i < len(f.updates); i++ {
		if f.pageSize > 0 && len(out.UpdateIds) == f.pageSize {
			out.NextToken = aws.String(strconv.Itoa(i))
			break
		}
		out.UpdateIds = append(out.UpdateIds, f.updates[i].id)
	}
	return out, nil
}

func (f *fakeEKS) DescribeUpdate(_ context.Context, in *eks.DescribeUpdateInput, _ ...func(*eks.Options)) (*eks.DescribeUpdateOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("eks:DescribeUpdate", aws.ToString(in.UpdateId)); err != nil {
		return nil, err
	}
	for _, update := range f.updates {
		if update.id != aws.ToString(in.UpdateId) {
			continue
		}
		status := update.statuses[min(update.reads, len(update.statuses)-1)]
		update.reads++
		created := update.created
		result := &ekstypes.Update{Id: aws.String(update.id), Type: update.typ, Status: status, CreatedAt: &created}
		for _, code := range update.codes {
			result.Errors = append(result.Errors, ekstypes.ErrorDetail{ErrorCode: code, ErrorMessage: aws.String("secret detail")})
		}
		return &eks.DescribeUpdateOutput{Update: result}, nil
	}
	return nil, refusal(404, "ResourceNotFoundException")
}
