// Package cforigintest is an in-memory CloudFront for the tests of the
// cf-origin step: it keeps whole distribution configurations, hands out copies,
// replaces the whole configuration on an update as CloudFront does, and refuses
// an update whose If-Match is not the current version. A step that drops or
// changes anything it was not asked to shows up as a configuration that differs
// from what the test expects, byte for byte.
package cforigintest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/cloudfront"
	"github.com/aws/aws-sdk-go-v2/service/cloudfront/types"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

// ErrDropped is what a call whose reply was lost returns: the call may have
// been applied.
var ErrDropped = errors.New("connection reset by peer: secret detail of the drop")

// APIError is an AWS-style error with a code and an HTTP status.
type APIError struct {
	Code   string
	Status int
}

func (e *APIError) Error() string                 { return e.Code + ": secret detail" }
func (e *APIError) ErrorCode() string             { return e.Code }
func (e *APIError) ErrorMessage() string          { return "secret detail" }
func (e *APIError) ErrorFault() smithy.ErrorFault { return smithy.FaultUnknown }
func (e *APIError) HTTPStatusCode() int           { return e.Status }

type distribution struct {
	config *types.DistributionConfig
	// version is the number the ETag is made of; every update raises it.
	version int
	// status is "Deployed" or "InProgress"; polls counts the GetDistribution
	// calls since the last update.
	status string
	polls  int
}

// Fake is the in-memory CloudFront. The exported fields steer failures; set
// them before the call they are meant for.
type Fake struct {
	mu    sync.Mutex
	dists map[string]*distribution
	calls []string

	// PollsToDeploy is how many GetDistribution answers say InProgress after an update.
	PollsToDeploy int
	// UpdateErrs are returned, one per UpdateDistribution call, before the update is applied.
	UpdateErrs []error
	// DropReplies makes that many further updates apply and then fail with ErrDropped.
	DropReplies int
	// ReadErr is returned by GetDistributionConfig; StatusErr by GetDistribution.
	ReadErr, StatusErr error
	// BeforeUpdate, when set, runs just before an UpdateDistribution is judged: a test uses it to change the distribution
	// "from outside" between the step's read and its update.
	BeforeUpdate func(f *Fake, id string)
}

// answered wraps a modeled error the way the SDK delivers it: inside the HTTP
// response error that carries the status.
func answered(status int, err error) error {
	return &awshttp.ResponseError{ResponseError: &smithyhttp.ResponseError{
		Response: &smithyhttp.Response{Response: &http.Response{StatusCode: status}}, Err: err,
	}}
}

// Refusal is an HTTP answer with the given status whose text must never reach a log.
func Refusal(status int) error {
	return answered(status, errors.New("secret detail of the refusal"))
}

// New returns an empty fake.
func New() *Fake { return &Fake{dists: map[string]*distribution{}} }

func clone(config *types.DistributionConfig) *types.DistributionConfig {
	raw, err := json.Marshal(config)
	if err != nil {
		panic(fmt.Sprintf("cforigintest: %v", err))
	}
	out := &types.DistributionConfig{}
	if err := json.Unmarshal(raw, out); err != nil {
		panic(fmt.Sprintf("cforigintest: %v", err))
	}
	return out
}

// Bytes is the canonical text of a configuration, to compare two byte for byte.
func Bytes(config *types.DistributionConfig) string {
	raw, err := json.Marshal(config)
	if err != nil {
		panic(fmt.Sprintf("cforigintest: %v", err))
	}
	return string(raw)
}

// Add stores a copy of config as distribution id, Deployed, at version 1.
func (f *Fake) Add(id string, config *types.DistributionConfig) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dists[id] = &distribution{config: clone(config), version: 1, status: "Deployed"}
}

// Config returns a copy of the stored configuration.
func (f *Fake) Config(id string) *types.DistributionConfig {
	f.mu.Lock()
	defer f.mu.Unlock()
	return clone(f.dists[id].config)
}

// ETag is the current version of the distribution.
func (f *Fake) ETag(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return etag(id, f.dists[id].version)
}

// Target returns the origin the behaviour ("default" or a path pattern) uses.
func (f *Fake) Target(id, behaviour string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return TargetOf(f.dists[id].config, behaviour)
}

// Set changes the target origin of a behaviour as if somebody else did it: the
// version goes up and the distribution is InProgress.
func (f *Fake) Set(id, behaviour, origin string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.set(id, behaviour, origin)
}

func (f *Fake) set(id, behaviour, origin string) {
	d := f.dists[id]
	*TargetField(d.config, behaviour) = aws.String(origin)
	d.version++
	d.status, d.polls = "InProgress", 0
}

// Touch changes something else in the configuration (the comment), as another
// person editing the distribution would: the version goes up.
func (f *Fake) Touch(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d := f.dists[id]
	d.config.Comment = aws.String(aws.ToString(d.config.Comment) + " (edited)")
	d.version++
}

// Calls lists the calls made, "Get <id>", "Update <id> <if-match>" and so on.
func (f *Fake) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// Count counts the calls that start with prefix.
func (f *Fake) Count(prefix string) int {
	n := 0
	for _, call := range f.Calls() {
		if strings.HasPrefix(call, prefix) {
			n++
		}
	}
	return n
}

func etag(id string, version int) string { return fmt.Sprintf("ETAG-%s-%d", id, version) }

// WithOriginGroup adds an origin group with the given id (members blue and
// green) to the configuration, which a behaviour may then target.
func WithOriginGroup(config *types.DistributionConfig, id string) {
	group := types.OriginGroup{
		Id:               aws.String(id),
		FailoverCriteria: &types.OriginGroupFailoverCriteria{StatusCodes: &types.StatusCodes{Quantity: aws.Int32(2), Items: []int32{500, 502}}},
		Members:          &types.OriginGroupMembers{Quantity: aws.Int32(2), Items: []types.OriginGroupMember{{OriginId: aws.String("blue")}, {OriginId: aws.String("green")}}},
	}
	if config.OriginGroups == nil {
		config.OriginGroups = &types.OriginGroups{Quantity: aws.Int32(0)}
	}
	config.OriginGroups.Items = append(config.OriginGroups.Items, group)
	config.OriginGroups.Quantity = aws.Int32(int32(len(config.OriginGroups.Items))) //nolint:gosec // a handful of test groups
}

// TargetField points at the TargetOriginId of the behaviour; nil when the
// configuration has no such behaviour.
func TargetField(config *types.DistributionConfig, behaviour string) **string {
	if behaviour == "default" {
		return &config.DefaultCacheBehavior.TargetOriginId
	}
	if config.CacheBehaviors != nil {
		for i := range config.CacheBehaviors.Items {
			if aws.ToString(config.CacheBehaviors.Items[i].PathPattern) == behaviour {
				return &config.CacheBehaviors.Items[i].TargetOriginId
			}
		}
	}
	return nil
}

// TargetOf is the origin a behaviour uses; "" when there is no such behaviour.
func TargetOf(config *types.DistributionConfig, behaviour string) string {
	if field := TargetField(config, behaviour); field != nil {
		return aws.ToString(*field)
	}
	return ""
}

// WithTarget returns a copy of config in which only the target origin of the
// behaviour differs: what a correct step must have sent.
func WithTarget(config *types.DistributionConfig, behaviour, origin string) *types.DistributionConfig {
	out := clone(config)
	*TargetField(out, behaviour) = aws.String(origin)
	return out
}

// GetDistributionConfig answers with a copy of the stored configuration.
func (f *Fake) GetDistributionConfig(_ context.Context, in *cloudfront.GetDistributionConfigInput, _ ...func(*cloudfront.Options)) (*cloudfront.GetDistributionConfigOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := aws.ToString(in.Id)
	f.calls = append(f.calls, "Get "+id)
	if f.ReadErr != nil {
		return nil, f.ReadErr
	}
	d, ok := f.dists[id]
	if !ok {
		return nil, &types.NoSuchDistribution{Message: aws.String("secret detail")}
	}
	return &cloudfront.GetDistributionConfigOutput{DistributionConfig: clone(d.config), ETag: aws.String(etag(id, d.version))}, nil
}

// UpdateDistribution replaces the whole configuration with what was sent, if
// IfMatch is the current version.
func (f *Fake) UpdateDistribution(_ context.Context, in *cloudfront.UpdateDistributionInput, _ ...func(*cloudfront.Options)) (*cloudfront.UpdateDistributionOutput, error) {
	id := aws.ToString(in.Id)
	f.mu.Lock()
	f.calls = append(f.calls, "Update "+id+" "+aws.ToString(in.IfMatch))
	hook := f.BeforeUpdate
	f.mu.Unlock()
	if hook != nil {
		hook(f, id) // outside the lock, so that it may call Set and Touch
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.UpdateErrs) > 0 {
		err := f.UpdateErrs[0]
		f.UpdateErrs = f.UpdateErrs[1:]
		return nil, err
	}
	d, ok := f.dists[id]
	if !ok {
		return nil, &types.NoSuchDistribution{Message: aws.String("secret detail")}
	}
	if aws.ToString(in.IfMatch) != etag(id, d.version) {
		return nil, answered(http.StatusPreconditionFailed, &types.PreconditionFailed{Message: aws.String("secret detail")})
	}
	if in.DistributionConfig == nil {
		return nil, &APIError{Code: "MissingBody", Status: http.StatusBadRequest}
	}
	d.config = clone(in.DistributionConfig)
	d.version++
	d.status, d.polls = "InProgress", 0
	if f.DropReplies > 0 {
		f.DropReplies--
		return nil, ErrDropped
	}
	return &cloudfront.UpdateDistributionOutput{
		Distribution: &types.Distribution{Id: in.Id, Status: aws.String(d.status)},
		ETag:         aws.String(etag(id, d.version)),
	}, nil
}

// GetDistribution answers with the status; an update leaves it InProgress for
// PollsToDeploy answers.
func (f *Fake) GetDistribution(_ context.Context, in *cloudfront.GetDistributionInput, _ ...func(*cloudfront.Options)) (*cloudfront.GetDistributionOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := aws.ToString(in.Id)
	f.calls = append(f.calls, "Status "+id)
	if f.StatusErr != nil {
		return nil, f.StatusErr
	}
	d, ok := f.dists[id]
	if !ok {
		return nil, &types.NoSuchDistribution{Message: aws.String("secret detail")}
	}
	if d.status == "InProgress" {
		d.polls++
		if d.polls > f.PollsToDeploy {
			d.status = "Deployed"
		}
	}
	return &cloudfront.GetDistributionOutput{Distribution: &types.Distribution{Id: in.Id, Status: aws.String(d.status), DomainName: aws.String("d111.cloudfront.net")}, ETag: aws.String(etag(id, d.version))}, nil
}

// SampleConfig is a distribution configuration with a good many fields set
// (two origins, the default behaviour and two more, certificates, logging,
// errors, restrictions), so that a step that rebuilds the configuration instead
// of changing the one field drops something visible. The behaviours are
// "default", "/app/*" and "/api/*"; the origins "blue" and "green".
func SampleConfig() *types.DistributionConfig {
	methods := &types.AllowedMethods{Quantity: aws.Int32(3), Items: []types.Method{types.MethodGet, types.MethodHead, types.MethodOptions}, CachedMethods: &types.CachedMethods{Quantity: aws.Int32(2), Items: []types.Method{types.MethodGet, types.MethodHead}}}
	origin := func(id, domain string) types.Origin {
		return types.Origin{
			Id: aws.String(id), DomainName: aws.String(domain), OriginPath: aws.String("/" + id),
			ConnectionAttempts: aws.Int32(3), ConnectionTimeout: aws.Int32(10),
			CustomHeaders: &types.CustomHeaders{Quantity: aws.Int32(1), Items: []types.OriginCustomHeader{{HeaderName: aws.String("X-Origin"), HeaderValue: aws.String(id)}}},
			CustomOriginConfig: &types.CustomOriginConfig{
				HTTPPort: aws.Int32(80), HTTPSPort: aws.Int32(443), OriginProtocolPolicy: types.OriginProtocolPolicyHttpsOnly,
				OriginReadTimeout: aws.Int32(30), OriginKeepaliveTimeout: aws.Int32(5),
				OriginSslProtocols: &types.OriginSslProtocols{Quantity: aws.Int32(1), Items: []types.SslProtocol{types.SslProtocolTLSv12}},
			},
		}
	}
	return &types.DistributionConfig{
		CallerReference: aws.String("caller-1"), Comment: aws.String("the site"), Enabled: aws.Bool(true),
		DefaultRootObject: aws.String("index.html"), HttpVersion: types.HttpVersionHttp2and3, IsIPV6Enabled: aws.Bool(true),
		PriceClass: types.PriceClassPriceClass100, Staging: aws.Bool(false),
		Aliases: &types.Aliases{Quantity: aws.Int32(2), Items: []string{"www.example.com", "example.com"}},
		Origins: &types.Origins{Quantity: aws.Int32(2), Items: []types.Origin{origin("blue", "blue.example.net"), origin("green", "green.example.net")}},
		DefaultCacheBehavior: &types.DefaultCacheBehavior{
			TargetOriginId: aws.String("blue"), ViewerProtocolPolicy: types.ViewerProtocolPolicyRedirectToHttps, Compress: aws.Bool(true),
			AllowedMethods: methods, CachePolicyId: aws.String("policy-0"),
			LambdaFunctionAssociations: &types.LambdaFunctionAssociations{Quantity: aws.Int32(1), Items: []types.LambdaFunctionAssociation{{EventType: types.EventTypeViewerRequest, LambdaFunctionARN: aws.String("arn:aws:lambda:us-east-1:111111111111:function:edge:3"), IncludeBody: aws.Bool(false)}}},
		},
		CacheBehaviors: &types.CacheBehaviors{Quantity: aws.Int32(2), Items: []types.CacheBehavior{
			{PathPattern: aws.String("/app/*"), TargetOriginId: aws.String("blue"), ViewerProtocolPolicy: types.ViewerProtocolPolicyHttpsOnly, Compress: aws.Bool(false), AllowedMethods: methods, CachePolicyId: aws.String("policy-0")},
			{PathPattern: aws.String("/api/*"), TargetOriginId: aws.String("blue"), ViewerProtocolPolicy: types.ViewerProtocolPolicyAllowAll, CachePolicyId: aws.String("policy-1"), OriginRequestPolicyId: aws.String("policy-2")},
		}},
		CustomErrorResponses: &types.CustomErrorResponses{Quantity: aws.Int32(1), Items: []types.CustomErrorResponse{{ErrorCode: aws.Int32(404), ResponseCode: aws.String("200"), ResponsePagePath: aws.String("/index.html"), ErrorCachingMinTTL: aws.Int64(10)}}},
		Logging:              &types.LoggingConfig{Enabled: aws.Bool(true), IncludeCookies: aws.Bool(false), Bucket: aws.String("logs.s3.amazonaws.com"), Prefix: aws.String("cf/")},
		Restrictions:         &types.Restrictions{GeoRestriction: &types.GeoRestriction{RestrictionType: types.GeoRestrictionTypeBlacklist, Quantity: aws.Int32(1), Items: []string{"XX"}}},
		ViewerCertificate:    &types.ViewerCertificate{ACMCertificateArn: aws.String("arn:aws:acm:us-east-1:111111111111:certificate/abc"), SSLSupportMethod: types.SSLSupportMethodSniOnly, MinimumProtocolVersion: types.MinimumProtocolVersionTLSv122021},
		OriginGroups:         &types.OriginGroups{Quantity: aws.Int32(0)},
	}
}
