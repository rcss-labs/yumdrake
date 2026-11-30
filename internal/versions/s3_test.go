package versions_test

import (
	"context"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/versions"
)

// memS3 is an S3 with a flat list of "bucket/key" objects that answers the
// listing with a delimiter and the head of one object.
type memS3 struct {
	account string
	keys    []string
	mu      *sync.Mutex
	calls   *[]string
}

func (m memS3) note(call string) {
	m.mu.Lock()
	*m.calls = append(*m.calls, m.account+" "+call)
	m.mu.Unlock()
}

func (m memS3) ListObjectsV2(_ context.Context, in *s3.ListObjectsV2Input, _ ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	bucket, prefix, delimiter := aws.ToString(in.Bucket), aws.ToString(in.Prefix), aws.ToString(in.Delimiter)
	m.note("list " + bucket + "/" + prefix + " delimiter=" + delimiter)
	folders := map[string]bool{}
	out := &s3.ListObjectsV2Output{}
	for _, bucketKey := range m.keys {
		key, ok := strings.CutPrefix(bucketKey, bucket+"/")
		if !ok || !strings.HasPrefix(key, prefix) {
			continue
		}
		rest := key[len(prefix):]
		if delimiter != "" && strings.Contains(rest, delimiter) {
			folders[prefix+rest[:strings.Index(rest, delimiter)+1]] = true
			continue
		}
		out.Contents = append(out.Contents, s3types.Object{Key: aws.String(key)})
	}
	var names []string
	for folder := range folders {
		names = append(names, folder)
	}
	sort.Strings(names)
	for _, folder := range names {
		out.CommonPrefixes = append(out.CommonPrefixes, s3types.CommonPrefix{Prefix: aws.String(folder)})
	}
	return out, nil
}

func (m memS3) HeadObject(_ context.Context, in *s3.HeadObjectInput, _ ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	bucketKey := aws.ToString(in.Bucket) + "/" + aws.ToString(in.Key)
	m.note("head " + bucketKey)
	for _, key := range m.keys {
		if key == bucketKey {
			return &s3.HeadObjectOutput{}, nil
		}
	}
	return nil, &s3types.NotFound{}
}

func TestForJobListsVersionsFromS3WithTheVersionsAccount(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	keys := []string{
		"build-bucket/1.0.0/site.zip", "build-bucket/1.1.0/site.zip", "build-bucket/1.1.0/site.zip.sha",
		"build-bucket/1.2.0/other.zip", // the build of 1.2.0 did not produce site.zip
		"build-bucket/junk/site.zip",   // not a version
		"build-bucket/1.3.0/site.zip",
	}
	site := spec.Service{
		Name:         "site",
		Versions:     spec.VersionRule{Pattern: `^\d+\.\d+\.\d+$`, Sort: "semver", Limit: 2, From: "s3://build-bucket/{version}/{service}.zip", Account: "222222222222"},
		Environments: map[string]spec.ServiceEnv{"dev": {Vars: map[string]string{"bucket": "x"}}},
	}
	inv := spec.Inventory{
		Environments: []spec.Environment{{Name: "dev", Label: "dev", AWSAccount: "111111111111"}},
		Services:     map[string]spec.Service{"site": site},
	}
	job := spec.Job{
		Groups: []spec.Group{{ID: "web", Services: []string{"site"}}},
		Steps:  []spec.Step{{Name: "pull", Use: "s3-action", Do: "get", Group: "web", From: "s3://build-bucket/{version}/site.zip", To: "in"}},
	}
	svc := versions.New(versions.Config{
		Discovery: &fleetDiscovery{},
		NewClient: func(aws.Config) versions.ECR {
			t.Error("ECR must not be listed for a service with versions.from")
			return nil
		},
		NewS3Client: func(cfg aws.Config) versions.S3 {
			return memS3{account: cfg.AppID, keys: keys, mu: &mu, calls: &calls}
		},
		BucketRegion: func(context.Context, string) string { return "eu-west-1" },
	})
	got, err := svc.ForJob(context.Background(), job, inv, "dev")
	if err != nil {
		t.Fatal(err)
	}
	group := got.Groups["web"]
	var tags []string
	for _, v := range group.Services["site"] {
		tags = append(tags, v.Tag)
	}
	if strings.Join(tags, ",") != "1.3.0,1.1.0" {
		t.Errorf("versions = %v, want the two newest whose object exists: 1.3.0,1.1.0 (1.2.0 has no site.zip, junk is no version)", tags)
	}
	if len(group.Unavailable) != 0 {
		t.Errorf("unavailable = %v", group.Unavailable)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, call := range calls {
		if !strings.HasPrefix(call, "222222222222 ") {
			t.Errorf("a call was made with another account's credential than versions.account: %s", call)
		}
	}
	if len(calls) == 0 || !strings.Contains(calls[0], "list build-bucket/ delimiter=/") {
		t.Errorf("the listing must use a delimiter at the prefix before {version}: %v", calls)
	}
}
