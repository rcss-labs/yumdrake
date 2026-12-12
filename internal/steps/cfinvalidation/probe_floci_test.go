//go:build integration && floci

package cfinvalidation

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudfront"
	cftypes "github.com/aws/aws-sdk-go-v2/service/cloudfront/types"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/test/awstest"
)

// createDistribution makes a minimal distribution with an S3 origin.
func createDistribution(t *testing.T, client *cloudfront.Client, ref string) string {
	t.Helper()
	out, err := client.CreateDistribution(context.Background(), &cloudfront.CreateDistributionInput{DistributionConfig: &cftypes.DistributionConfig{
		CallerReference: aws.String(ref), Comment: aws.String("yumdrake test"), Enabled: aws.Bool(true),
		Origins: &cftypes.Origins{Quantity: aws.Int32(1), Items: []cftypes.Origin{{
			Id: aws.String("s3"), DomainName: aws.String("example-bucket.s3.amazonaws.com"),
			S3OriginConfig: &cftypes.S3OriginConfig{OriginAccessIdentity: aws.String("")},
		}}},
		DefaultCacheBehavior: &cftypes.DefaultCacheBehavior{
			TargetOriginId: aws.String("s3"), ViewerProtocolPolicy: cftypes.ViewerProtocolPolicyAllowAll,
			ForwardedValues: &cftypes.ForwardedValues{QueryString: aws.Bool(false), Cookies: &cftypes.CookiePreference{Forward: cftypes.ItemSelectionNone}}, //nolint:staticcheck // CloudFront still requires the legacy cache fields when no cache policy is set
			MinTTL:          aws.Int64(0),                                                                                                                   //nolint:staticcheck // CloudFront still requires the legacy cache fields when no cache policy is set
		},
	}})
	if err != nil {
		t.Fatalf("CreateDistribution: %v", err)
	}
	return aws.ToString(out.Distribution.Id)
}

// TestFlociInvalidationRunsAgainstTheEmulator drives the real step against
// Floci's CloudFront, and says so loudly when the emulator lacks it.
func TestFlociInvalidationRunsAgainstTheEmulator(t *testing.T) {
	w := awstest.New(t)
	acct := w.Account(awstest.RandomAccountID())
	cfg := acct.AWSConfig("us-east-1")
	client := cloudfront.NewFromConfig(cfg, func(o *cloudfront.Options) { o.BaseEndpoint = aws.String(w.Endpoint) })
	id := createDistribution(t, client, "probe-"+awstest.RandomSuffix())
	t.Logf("distribution %s created", id)

	arn := "arn:aws:cloudfront::" + acct.ID + ":distribution/" + id
	plan := manifest.StepPlan{Name: "invalidate", Use: "cf-invalidation", Distribution: arn, Paths: []string{"/*"}}
	raw, _ := json.Marshal(manifest.Manifest{RunID: 5, Services: []manifest.Service{{Name: "web", Steps: []manifest.StepPlan{plan}}}})
	task := queue.Claimed{
		Leg:  store.Leg{ID: 1, RunID: 5, Kind: "step", Service: "web", Attempt: 1},
		Run:  store.Run{ID: 5, Manifest: raw},
		Step: &store.RunStep{Name: "invalidate", Use: "cf-invalidation"},
	}
	deps := Deps{
		AWS:       func(_ context.Context, _, region, _ string) (aws.Config, error) { return acct.AWSConfig(region), nil },
		Options:   awsx.Options{EndpointURL: w.Endpoint},
		PollEvery: 500 * time.Millisecond, DefaultTimeout: 2 * time.Minute,
	}
	env := &runnertest.Env{Attempt: 1}
	out := New(deps).Execute(context.Background(), env, task)
	if out.State != "succeeded" {
		var log []string
		for _, l := range env.Lines() {
			log = append(log, l.Level+": "+l.Text)
		}
		t.Fatalf("invalidation: %q %q %q\n%s", out.State, out.FailureShort, out.FailureDetail, strings.Join(log, "\n"))
	}
	// A second leg asking for the same thing also succeeds. Real CloudFront answers
	// it with the same invalidation (same caller reference, same paths); Floci
	// makes a new one, so the sharing is covered by the in-memory tests only.
	var first Result
	_ = json.Unmarshal(out.Result, &first)
	task.Leg.ID = 2
	out2 := New(deps).Execute(context.Background(), &runnertest.Env{Attempt: 1}, task)
	if out2.State != "succeeded" {
		t.Errorf("second leg: %q %q", out2.State, out2.FailureShort)
	}
	var second Result
	_ = json.Unmarshal(out2.Result, &second)
	t.Logf("first invalidation %s, second %s (Floci does not share a caller reference: %v)", first.InvalidationID, second.InvalidationID, first.InvalidationID != second.InvalidationID)

	got, err := client.GetDistribution(context.Background(), &cloudfront.GetDistributionInput{Id: aws.String(id)})
	if err != nil || aws.ToString(got.Distribution.Id) != id {
		t.Errorf("GetDistribution: %v", err)
	}
}
