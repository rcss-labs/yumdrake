package resolve_test

import (
	"context"
	"strconv"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	ekstypes "github.com/aws/aws-sdk-go-v2/service/eks/types"
	"github.com/aws/smithy-go"
)

// fakeEKS answers the reads of the eks-nodegroup and eks-addon plans. A nil
// nodegroup or addon answers ResourceNotFoundException; a name in denied
// (for example "DescribeNodegroup") answers AccessDenied.
type fakeEKS struct {
	clusterStatus  string
	clusterVersion string

	nodegroup *fakeNodegroup
	addon     *fakeAddon
	// offered lists the add-on versions DescribeAddonVersions answers with.
	offered []string
	// offeredPerPage, when set, makes DescribeAddonVersions answer that many versions a page.
	offeredPerPage int

	denied map[string]bool

	mu    sync.Mutex
	calls []string
	// offeredFor is the Kubernetes version DescribeAddonVersions was asked for.
	offeredFor string
}

type fakeNodegroup struct {
	status, version, release string
	min, max, desired        int32
}

type fakeAddon struct{ status, version string }

func (f *fakeEKS) enter(call string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
	if f.denied[call] {
		return &smithy.GenericAPIError{Code: "AccessDenied", Message: "arn:aws:iam::1:role/secret is not authorized"}
	}
	return nil
}

var errNotFound = &smithy.GenericAPIError{Code: "ResourceNotFoundException", Message: "No cluster found"}

func (f *fakeEKS) DescribeCluster(_ context.Context, _ *eks.DescribeClusterInput, _ ...func(*eks.Options)) (*eks.DescribeClusterOutput, error) {
	if err := f.enter("DescribeCluster"); err != nil {
		return nil, err
	}
	return &eks.DescribeClusterOutput{Cluster: &ekstypes.Cluster{
		Status: ekstypes.ClusterStatus(f.clusterStatus), Version: aws.String(f.clusterVersion),
	}}, nil
}

func (f *fakeEKS) DescribeNodegroup(_ context.Context, _ *eks.DescribeNodegroupInput, _ ...func(*eks.Options)) (*eks.DescribeNodegroupOutput, error) {
	if err := f.enter("DescribeNodegroup"); err != nil {
		return nil, err
	}
	if f.nodegroup == nil {
		return nil, errNotFound
	}
	g := f.nodegroup
	return &eks.DescribeNodegroupOutput{Nodegroup: &ekstypes.Nodegroup{
		Status: ekstypes.NodegroupStatus(g.status), Version: aws.String(g.version), ReleaseVersion: aws.String(g.release),
		ScalingConfig: &ekstypes.NodegroupScalingConfig{MinSize: aws.Int32(g.min), MaxSize: aws.Int32(g.max), DesiredSize: aws.Int32(g.desired)},
	}}, nil
}

func (f *fakeEKS) DescribeAddon(_ context.Context, _ *eks.DescribeAddonInput, _ ...func(*eks.Options)) (*eks.DescribeAddonOutput, error) {
	if err := f.enter("DescribeAddon"); err != nil {
		return nil, err
	}
	if f.addon == nil {
		return nil, errNotFound
	}
	return &eks.DescribeAddonOutput{Addon: &ekstypes.Addon{
		Status: ekstypes.AddonStatus(f.addon.status), AddonVersion: aws.String(f.addon.version),
	}}, nil
}

func (f *fakeEKS) DescribeAddonVersions(_ context.Context, in *eks.DescribeAddonVersionsInput, _ ...func(*eks.Options)) (*eks.DescribeAddonVersionsOutput, error) {
	if err := f.enter("DescribeAddonVersions"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.offeredFor = aws.ToString(in.KubernetesVersion)
	f.mu.Unlock()
	start := 0
	if in.NextToken != nil {
		start, _ = strconv.Atoi(*in.NextToken)
	}
	end, next := len(f.offered), (*string)(nil)
	if f.offeredPerPage > 0 && start+f.offeredPerPage < end {
		end = start + f.offeredPerPage
		next = aws.String(strconv.Itoa(end))
	}
	info := ekstypes.AddonInfo{}
	for _, v := range f.offered[start:end] {
		info.AddonVersions = append(info.AddonVersions, ekstypes.AddonVersionInfo{AddonVersion: aws.String(v)})
	}
	return &eks.DescribeAddonVersionsOutput{Addons: []ekstypes.AddonInfo{info}, NextToken: next}, nil
}

// The plan never changes anything: these fail a test that reaches for them.
func (f *fakeEKS) UpdateNodegroupVersion(context.Context, *eks.UpdateNodegroupVersionInput, ...func(*eks.Options)) (*eks.UpdateNodegroupVersionOutput, error) {
	return nil, f.unexpected("UpdateNodegroupVersion")
}

func (f *fakeEKS) UpdateNodegroupConfig(context.Context, *eks.UpdateNodegroupConfigInput, ...func(*eks.Options)) (*eks.UpdateNodegroupConfigOutput, error) {
	return nil, f.unexpected("UpdateNodegroupConfig")
}

func (f *fakeEKS) UpdateAddon(context.Context, *eks.UpdateAddonInput, ...func(*eks.Options)) (*eks.UpdateAddonOutput, error) {
	return nil, f.unexpected("UpdateAddon")
}

func (f *fakeEKS) ListUpdates(context.Context, *eks.ListUpdatesInput, ...func(*eks.Options)) (*eks.ListUpdatesOutput, error) {
	return nil, f.unexpected("ListUpdates")
}

func (f *fakeEKS) DescribeUpdate(context.Context, *eks.DescribeUpdateInput, ...func(*eks.Options)) (*eks.DescribeUpdateOutput, error) {
	return nil, f.unexpected("DescribeUpdate")
}

func (f *fakeEKS) unexpected(call string) error {
	_ = f.enter("UNEXPECTED " + call)
	return &smithy.GenericAPIError{Code: "AccessDenied", Message: "a plan must not change anything"}
}
