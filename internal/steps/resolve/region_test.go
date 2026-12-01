package resolve_test

import (
	"context"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

func TestAPlanWhoseBucketRegionCannotBeFoundFailsTheCheckInsteadOfGuessing(t *testing.T) {
	h, task := newFrontendHarness(t, []spec.Step{getStep("s3://builds/{version}/site.zip", "")})
	h.deps.BucketRegion = func(context.Context, string) string { return "" }
	out, m := h.run(t, task)
	c, _ := check(m, "site", "source readable pull")
	if out.State != "failed" || c.Status != "failed" || c.Detail != "could not find the region of bucket builds" {
		t.Errorf("state %q, check %+v", out.State, c)
	}
	if calls := h.world.callsBy(account); len(calls) != 0 {
		t.Errorf("S3 was called: %v", calls)
	}
}

// regionalS3 answers like S3 does when a client signs for the wrong region:
// every call for a bucket outside the client's region is a PermanentRedirect.
type regionalS3 struct {
	resolve.S3API
	region  string
	regions map[string]string // bucket -> region
}

func (r regionalS3) GetObject(ctx context.Context, in *s3.GetObjectInput, opts ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	if want := r.regions[aws.ToString(in.Bucket)]; want != "" && want != r.region {
		return nil, &smithy.GenericAPIError{Code: "PermanentRedirect", Message: "use the bucket's own region"}
	}
	return r.S3API.GetObject(ctx, in, opts...)
}

// Config buckets often live in another region than the service (a service in
// eu-central-1 with its env files in eu-west-1), so S3 is read in the
// bucket's own region, not the service's.
func TestConfigFilesAreReadInTheirBucketsRegionNotTheServices(t *testing.T) {
	h := newHarness()
	regions := map[string]string{tomlBucket: "eu-central-1", "config-dest": "us-east-2"}
	h.deps.BucketRegion = func(_ context.Context, bucket string) string { return regions[bucket] }
	h.deps.Clients = func(cfg aws.Config) resolve.Clients {
		return resolve.Clients{ECS: h.aws, ECR: h.aws, S3: regionalS3{S3API: h.aws, region: cfg.Region, regions: regions}, STS: h.aws, Scaling: h.aws}
	}
	_, m := h.run(t, claimed(t, "prod", defaultSelection()))
	for _, name := range []string{"config source web.toml", "destination readable web.toml"} {
		if c, ok := check(m, "web", name); !ok || c.Status != "passed" {
			t.Errorf("check %q = %+v (found %v), want passed", name, c, ok)
		}
	}
}
