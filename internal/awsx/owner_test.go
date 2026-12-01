package awsx

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// capture returns an HTTP client that records every request's headers and answers 200.
func capture(seen *[]http.Header) aws.HTTPClient {
	return roundTripper(func(r *http.Request) (*http.Response, error) {
		*seen = append(*seen, r.Header.Clone())
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(nil))}, nil
	})
}

// Every request an S3 client makes for an account carries that account as the
// expected bucket owner, whatever the operation: a bucket of another account
// then answers 403 instead of being written with this account's credential.
func TestBoundS3ClientSendsTheExpectedBucketOwnerOnEveryOperation(t *testing.T) {
	const owner = "111111111111"
	var seen []http.Header
	cfg := BindBucketOwner(aws.Config{Region: "eu-west-1", HTTPClient: capture(&seen), Credentials: aws.AnonymousCredentials{}}, owner)
	client := s3.NewFromConfig(cfg, func(o *s3.Options) { o.UsePathStyle = true })
	ctx := context.Background()
	b, k := aws.String("bucket"), aws.String("key")
	body := func() io.Reader { return bytes.NewReader([]byte("x")) }

	calls := map[string]func() error{
		"HeadBucket":    func() error { _, err := client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: b}); return err },
		"ListObjectsV2": func() error { _, err := client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: b}); return err },
		"HeadObject":    func() error { _, err := client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: b, Key: k}); return err },
		"GetObject": func() error {
			out, err := client.GetObject(ctx, &s3.GetObjectInput{Bucket: b, Key: k})
			if out != nil {
				_ = out.Body.Close()
			}
			return err
		},
		"PutObject": func() error {
			_, err := client.PutObject(ctx, &s3.PutObjectInput{Bucket: b, Key: k, Body: body()})
			return err
		},
		"DeleteObjects": func() error {
			_, err := client.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: b, Delete: &s3types.Delete{Objects: []s3types.ObjectIdentifier{{Key: k}}}})
			return err
		},
		"CreateMultipartUpload": func() error {
			_, err := client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: b, Key: k})
			return err
		},
		"UploadPart": func() error {
			_, err := client.UploadPart(ctx, &s3.UploadPartInput{Bucket: b, Key: k, UploadId: aws.String("u"), PartNumber: aws.Int32(1), Body: body()})
			return err
		},
		"CompleteMultipartUpload": func() error {
			_, err := client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: b, Key: k, UploadId: aws.String("u")})
			return err
		},
		"AbortMultipartUpload": func() error {
			_, err := client.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{Bucket: b, Key: k, UploadId: aws.String("u")})
			return err
		},
		"CopyObject": func() error {
			_, err := client.CopyObject(ctx, &s3.CopyObjectInput{Bucket: b, Key: k, CopySource: aws.String("bucket/other")})
			return err
		},
	}
	for name, call := range calls {
		seen = nil
		_ = call() // the empty 200 answers are not always parseable; the request is what matters
		if len(seen) == 0 {
			t.Errorf("%s: no request was made", name)
			continue
		}
		if got := seen[0].Get("X-Amz-Expected-Bucket-Owner"); got != owner {
			t.Errorf("%s: x-amz-expected-bucket-owner = %q, want %q", name, got, owner)
		}
		if name == "CopyObject" {
			if got := seen[0].Get("X-Amz-Source-Expected-Bucket-Owner"); got != owner {
				t.Errorf("CopyObject: x-amz-source-expected-bucket-owner = %q, want %q", got, owner)
			}
		}
	}
}

// A caller's own value cannot widen the binding.
func TestBindingOverridesAnOwnerTheCallSet(t *testing.T) {
	var seen []http.Header
	cfg := BindBucketOwner(aws.Config{Region: "eu-west-1", HTTPClient: capture(&seen), Credentials: aws.AnonymousCredentials{}}, "111111111111")
	_, _ = s3.NewFromConfig(cfg).HeadBucket(context.Background(), &s3.HeadBucketInput{Bucket: aws.String("b"), ExpectedBucketOwner: aws.String("222222222222")})
	if got := seen[0].Get("X-Amz-Expected-Bucket-Owner"); got != "111111111111" {
		t.Fatalf("owner = %q, want the bound account", got)
	}
}

func TestBucketOwnerOfReportsTheBinding(t *testing.T) {
	if got := BucketOwnerOf(aws.Config{}); got != "" {
		t.Fatalf("an unbound configuration reports %q", got)
	}
	if got := BucketOwnerOf(BindBucketOwner(aws.Config{}, "111111111111")); got != "111111111111" {
		t.Fatalf("BucketOwnerOf = %q", got)
	}
}

// Other services are untouched by the binding.
func TestBindingLeavesOtherServicesAlone(t *testing.T) {
	var seen []http.Header
	cfg := BindBucketOwner(aws.Config{Region: "eu-west-1", HTTPClient: capture(&seen), Credentials: aws.AnonymousCredentials{}}, "111111111111")
	_, _ = ecs.NewFromConfig(cfg).ListClusters(context.Background(), &ecs.ListClustersInput{})
	if len(seen) == 0 || seen[0].Get("X-Amz-Expected-Bucket-Owner") != "" {
		t.Fatalf("an ECS request carried the bucket owner header: %v", seen)
	}
}
