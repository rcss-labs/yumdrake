//go:build integration && floci

package workspace_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/rcss-labs/yumdrake/internal/workspace"
	"github.com/rcss-labs/yumdrake/test/awstest"
)

const flociRegion = "us-east-1"

func flociWorkspace(t *testing.T, options ...workspace.Option) (*workspace.Workspace, *s3.Client, string) {
	t.Helper()
	w := awstest.New(t)
	acct := w.Account(awstest.RandomAccountID())
	bucket := "yd-workspace-" + awstest.RandomSuffix()
	acct.Bucket(bucket, false)
	client := s3.NewFromConfig(acct.AWSConfig(flociRegion), func(o *s3.Options) { o.UsePathStyle = true })
	return workspace.New(client, bucket, "yd/", 7, "site", workspace.Limits{}, options...), client, bucket
}

func TestFlociFilesFoldersAndMultipartRoundTrip(t *testing.T) {
	ctx := context.Background()
	ws, client, bucket := flociWorkspace(t, workspace.WithPartSize(5<<20))

	big := bytes.Repeat([]byte("0123456789abcdef"), 6<<16) // 6 MiB: two multipart parts
	if n, err := ws.WriteFile(ctx, "in/big.bin", bytes.NewReader(big)); err != nil || n != int64(len(big)) {
		t.Fatalf("write = %d, %v", n, err)
	}
	r, err := ws.ReadFile(ctx, "in/big.bin")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(r)
	_ = r.Close()
	if !bytes.Equal(got, big) {
		t.Errorf("the multipart object read back differs (%d bytes, want %d)", len(got), len(big))
	}

	err = ws.WriteFolder(ctx, "site/dist", func(f *workspace.FolderWriter) error {
		if err := f.Add("index.html", 6, strings.NewReader("<html>")); err != nil {
			return err
		}
		return f.Add("assets/app.js", 2, strings.NewReader("js"))
	})
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	if err := ws.ReadFolder(ctx, "site/dist", func(name string, _ int64, r io.Reader) error {
		data, _ := io.ReadAll(r)
		files[name] = string(data)
		return nil
	}); err != nil || files["index.html"] != "<html>" || files["assets/app.js"] != "js" {
		t.Errorf("folder = %v, %v", files, err)
	}
	entries, err := ws.List(ctx)
	if err != nil || len(entries) != 2 {
		t.Errorf("entries = %+v, %v", entries, err)
	}

	deleted, err := workspace.DeleteRun(ctx, client, bucket, "yd/", 7)
	if err != nil || deleted != 2 {
		t.Errorf("DeleteRun = %d, %v", deleted, err)
	}
	if _, err := ws.Stat(ctx, "in/big.bin"); err == nil {
		t.Error("an entry survived the cleanup")
	}
}

// What stage 2 relies on: can the emulator presign a GET and a PUT that a plain
// HTTP client can use? The result is recorded, not asserted, in the report.
func TestFlociPresignedGetAndPutWork(t *testing.T) {
	ctx := context.Background()
	_, client, bucket := flociWorkspace(t)
	presigner := s3.NewPresignClient(client)
	put, err := presigner.PresignPutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String("p/obj")}, s3.WithPresignExpires(time.Minute))
	if err != nil {
		t.Fatalf("presign put: %v", err)
	}
	request, _ := http.NewRequestWithContext(ctx, http.MethodPut, put.URL, strings.NewReader("hello"))
	response, err := http.DefaultClient.Do(request)
	if err != nil || response.StatusCode/100 != 2 {
		t.Fatalf("presigned PUT: %v %v", err, response)
	}
	_ = response.Body.Close()

	get, err := presigner.PresignGetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String("p/obj")}, s3.WithPresignExpires(time.Minute))
	if err != nil {
		t.Fatalf("presign get: %v", err)
	}
	response, err = http.Get(get.URL) //nolint:gosec,noctx // a URL presigned for the local emulator
	if err != nil {
		t.Fatalf("presigned GET: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || string(body) != "hello" {
		t.Errorf("presigned GET answered %d %q", response.StatusCode, body)
	}
}
