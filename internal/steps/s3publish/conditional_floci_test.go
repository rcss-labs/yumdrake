//go:build floci

package s3publish

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/workspace"
	"github.com/rcss-labs/yumdrake/test/awstest"
)

// TestFlociHonoursConditionalWrites records what the local emulator does with
// the conditions a publish sends: If-None-Match on a new key, If-Match on an
// overwrite and the ETag of a delete. The publish sends them in real mode; this
// test says whether they can be sent to Floci as well.
func TestFlociHonoursConditionalWrites(t *testing.T) {
	ctx := context.Background()
	w := awstest.New(t)
	site := w.Account(awstest.RandomAccountID())
	bucket := "yd-cond-" + awstest.RandomSuffix()
	site.Bucket(bucket, false)
	client := s3.NewFromConfig(site.AWSConfig("us-east-1"), func(o *s3.Options) { o.UsePathStyle = true })
	put := func(key, body string, in func(*s3.PutObjectInput)) error {
		input := &s3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String(key), Body: strings.NewReader(body)}
		if in != nil {
			in(input)
		}
		_, err := client.PutObject(ctx, input)
		return err
	}

	if err := put("new", "1", func(in *s3.PutObjectInput) { in.IfNoneMatch = aws.String("*") }); err != nil {
		t.Fatalf("If-None-Match on a new key: %v", err)
	}
	if err := put("new", "2", func(in *s3.PutObjectInput) { in.IfNoneMatch = aws.String("*") }); err == nil {
		t.Error("If-None-Match: * on an existing key was accepted")
	}
	head, err := client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(bucket), Key: aws.String("new")})
	if err != nil {
		t.Fatal(err)
	}
	if err := put("new", "3", func(in *s3.PutObjectInput) { in.IfMatch = aws.String(`"deadbeef"`) }); err == nil {
		t.Error("If-Match with another ETag was accepted")
	}
	if err := put("new", "4", func(in *s3.PutObjectInput) { in.IfMatch = head.ETag }); err != nil {
		t.Errorf("If-Match with the right ETag: %v", err)
	}
	// The same conditions on the CompleteMultipartUpload of a large object.
	big := strings.Repeat("x", 11<<20)
	if _, err := workspace.UploadWithHeaders(ctx, client, bucket, "big", workspace.Headers{IfNoneMatch: "*"}, strings.NewReader(big), 5<<20); err != nil {
		t.Fatalf("multipart If-None-Match on a new key: %v", err)
	}
	if _, err := workspace.UploadWithHeaders(ctx, client, bucket, "big", workspace.Headers{IfNoneMatch: "*"}, strings.NewReader(big), 5<<20); err == nil {
		t.Error("multipart If-None-Match: * on an existing key was accepted")
	}
	if _, err := workspace.UploadWithHeaders(ctx, client, bucket, "big", workspace.Headers{IfMatch: `"deadbeef"`}, strings.NewReader(big), 5<<20); err == nil {
		t.Error("multipart If-Match with another ETag was accepted")
	}
	bigHead, err := client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(bucket), Key: aws.String("big")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.UploadWithHeaders(ctx, client, bucket, "big", workspace.Headers{IfMatch: aws.ToString(bigHead.ETag)}, strings.NewReader(big+"y"), 5<<20); err != nil {
		t.Errorf("multipart If-Match with the right ETag: %v", err)
	}
	out, err := client.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: aws.String(bucket), Delete: &s3types.Delete{
		Objects: []s3types.ObjectIdentifier{{Key: aws.String("new"), ETag: head.ETag}}, Quiet: aws.Bool(true)}})
	if err != nil {
		t.Fatalf("conditional delete: %v", err)
	}
	t.Logf("DeleteObjects with a stale ETag: %d per-key errors", len(out.Errors))
	if len(out.Errors) == 0 {
		if _, ok := site.Object(bucket, "new"); !ok {
			t.Log("the emulator ignores the ETag of a delete and deleted the object anyway")
		}
	}
	_ = bytes.MinRead
}

// TestFlociAnswerForAConditionalDeleteOfAKeyThatIsAlreadyGone records what the
// emulator says when a DeleteObjects names an ETag for a key an earlier attempt
// already deleted. Real S3 does not document this, so the publish treats a key
// that is no longer there as done whatever the answer is; this test only
// records the emulator's answer and checks that deleteAll copes with it.
func TestFlociAnswerForAConditionalDeleteOfAKeyThatIsAlreadyGone(t *testing.T) {
	ctx := context.Background()
	w := awstest.New(t)
	site := w.Account(awstest.RandomAccountID())
	bucket := "yd-gone-" + awstest.RandomSuffix()
	site.Bucket(bucket, false)
	client := s3.NewFromConfig(site.AWSConfig("us-east-1"), func(o *s3.Options) { o.UsePathStyle = true })
	if _, err := client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String("live/old.js"), Body: strings.NewReader("x")}); err != nil {
		t.Fatal(err)
	}
	head, err := client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(bucket), Key: aws.String("live/old.js")})
	if err != nil {
		t.Fatal(err)
	}
	del := func() *s3.DeleteObjectsOutput {
		out, err := client.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: aws.String(bucket), Delete: &s3types.Delete{
			Objects: []s3types.ObjectIdentifier{{Key: aws.String("live/old.js"), ETag: head.ETag}}, Quiet: aws.Bool(true)}})
		if err != nil {
			t.Fatalf("DeleteObjects: %v", err)
		}
		return out
	}
	if out := del(); len(out.Errors) != 0 {
		t.Fatalf("the first conditional delete: %+v", out.Errors)
	}
	second := del()
	for _, e := range second.Errors {
		t.Logf("the emulator answers a conditional delete of an already deleted key with a per-key error: code %q", aws.ToString(e.Code))
	}
	if len(second.Errors) == 0 {
		t.Log("the emulator answers a conditional delete of an already deleted key with success")
	}

	l := &leg{x: &executor{d: Deps{}}, api: client, dest: spec.S3Location{Bucket: bucket, Key: "live/"}}
	if err := l.deleteAll(ctx, []string{"live/old.js"}, map[string]string{"live/old.js": aws.ToString(head.ETag)}); err != nil {
		t.Errorf("deleteAll of a key that is already gone = %v, want done", err)
	}
}
