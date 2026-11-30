package versions_test

import (
	"context"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/versions"
)

func TestVersionsFromS3AreUnavailableWhenTheBucketRegionCannotBeFound(t *testing.T) {
	site := spec.Service{
		Name:         "site",
		Versions:     spec.VersionRule{Pattern: `^\d+\.\d+\.\d+$`, Sort: "semver", Limit: 2, From: "s3://build-bucket/{version}/{service}.zip"},
		Environments: map[string]spec.ServiceEnv{"dev": {}},
	}
	inv := spec.Inventory{Environments: []spec.Environment{{Name: "dev", Label: "dev", AWSAccount: "111111111111"}}, Services: map[string]spec.Service{"site": site}}
	job := spec.Job{Groups: []spec.Group{{ID: "web", Services: []string{"site"}}}, Steps: []spec.Step{{Name: "pull", Use: "s3-action", Do: "get", Group: "web", From: "s3://build-bucket/{version}/site.zip", To: "in"}}}
	svc := versions.New(versions.Config{
		Discovery:    &fleetDiscovery{},
		NewClient:    func(aws.Config) versions.ECR { return nil },
		NewS3Client:  func(aws.Config) versions.S3 { t.Error("S3 must not be listed without a region"); return nil },
		BucketRegion: func(context.Context, string) string { return "" },
	})
	got, err := svc.ForJob(context.Background(), job, inv, "dev")
	if err != nil {
		t.Fatal(err)
	}
	if reason := got.Groups["web"].Unavailable["site"]; reason != "could not find the region of bucket build-bucket" {
		t.Errorf("unavailable = %v", got.Groups["web"].Unavailable)
	}
}
