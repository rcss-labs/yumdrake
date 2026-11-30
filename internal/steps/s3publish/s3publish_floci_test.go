//go:build integration && floci

package s3publish

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/rcss-labs/yumdrake/internal/artifacts"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/workspace"
	"github.com/rcss-labs/yumdrake/test/awstest"
)

// The runner's own account holds the workspace and the artifacts; the site
// account holds the bucket the site is published to. The publish reads the
// workspace with the first and writes with the second, as in production.
func TestFlociPublishToAnotherAccountsBucket(t *testing.T) {
	ctx := context.Background()
	w := awstest.New(t)
	site, own := w.Account(awstest.RandomAccountID()), w.Account(awstest.RandomAccountID())
	siteBkt, wsBkt, artBkt := "yd-site-"+awstest.RandomSuffix(), "yd-ws-"+awstest.RandomSuffix(), "yd-art-"+awstest.RandomSuffix()
	site.Bucket(siteBkt, false)
	own.Bucket(wsBkt, false)
	own.Bucket(artBkt, false)
	site.PutObject(siteBkt, "live/index.html", []byte("<html>old</html>"))
	site.PutObject(siteBkt, "live/stale.js", []byte("stale"))
	site.PutObject(siteBkt, "other/keep.txt", []byte("not ours"))

	clientOf := func(a *awstest.Account) *s3.Client {
		return s3.NewFromConfig(a.AWSConfig("us-east-1"), func(o *s3.Options) { o.UsePathStyle = true })
	}
	// app.js is live with the bytes and the Content-Type the publish will give it: it stays untouched.
	if _, err := clientOf(site).PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(siteBkt), Key: aws.String("live/app.js"), Body: strings.NewReader("same"), ContentType: aws.String("text/javascript; charset=utf-8")}); err != nil {
		t.Fatal(err)
	}
	ws := workspace.New(clientOf(own), wsBkt, "yd/", 5, "web", workspace.Limits{})
	err := ws.WriteFolder(ctx, "dist", func(f *workspace.FolderWriter) error {
		for name, data := range map[string]string{"index.html": "<html>new</html>", "app.js": "same", "assets/new+file é.css": "body{}", "data.json": "{}"} {
			if err := f.Add(name, int64(len(data)), strings.NewReader(data)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	deps := Deps{
		AWS: func(_ context.Context, account, region, _ string) (aws.Config, error) {
			if account != site.ID {
				t.Errorf("credentials asked for %s, want the site account", account)
			}
			return site.AWSConfig(region), nil
		},
		S3: func(cfg aws.Config) workspace.S3 {
			return s3.NewFromConfig(cfg, func(o *s3.Options) { o.UsePathStyle = true })
		},
		BucketRegion: func(context.Context, string) string { return "us-east-1" },
		Workspace:    WorkspaceDeps{Client: clientOf(own), Bucket: wsBkt, Prefix: "yd/"},
		Artifacts:    artifacts.NewS3(clientOf(own), artBkt, ""),
		TempDir:      t.TempDir(),
	}
	plan := manifest.StepPlan{
		Name: "publish", Use: "s3-publish", From: "dist", To: "s3://" + siteBkt + "/live/", ToAccount: site.ID, Delete: aws.Bool(true), Last: []string{"*.html"},
		CacheControl: []manifest.CacheHeader{{Match: "*.css", Value: "max-age=31536000, immutable"}},
	}
	raw, _ := json.Marshal(manifest.Manifest{RunID: 5, Services: []manifest.Service{{Name: "web", Steps: []manifest.StepPlan{plan}}}})
	job, _ := json.Marshal(spec.Job{Steps: []spec.Step{
		{Name: "build", Use: "run-code", Group: "g", Keep: []string{"dist"}},
		{Name: "publish", Use: "s3-publish", Group: "g", From: "dist", Needs: []spec.Need{{Step: "build", Scope: "service"}}},
	}})
	entry, err := ws.Stat(ctx, "dist")
	if err != nil {
		t.Fatal(err)
	}
	built, _ := json.Marshal(map[string]any{"kept_outputs": []map[string]any{{"path": "dist", "kind": "folder", "etag": entry.ETag, "version_id": entry.VersionID, "size": entry.Size}}})
	task := queue.Claimed{
		Leg:  store.Leg{ID: 1, RunID: 5, Kind: "step", Service: "web", Attempt: 1},
		Run:  store.Run{ID: 5, Manifest: raw, JobSnapshot: job},
		Step: &store.RunStep{Name: "publish", Use: "s3-publish"},
	}
	out := New(deps).Execute(ctx, &runnertest.Env{Attempt: 1, LegResults: map[string][]byte{"build/web": built}}, task)
	if out.State != "succeeded" {
		t.Fatalf("publish: %q %q %q", out.State, out.FailureShort, out.FailureDetail)
	}
	var res Result
	if err := json.Unmarshal(out.Result, &res); err != nil || res.Uploaded != 3 || res.Unchanged != 1 || res.Deleted != 1 || res.Archive == nil {
		t.Errorf("result = %s (%v)", out.Result, err)
	}

	if got, ok := site.Object(siteBkt, "live/index.html"); !ok || string(got) != "<html>new</html>" {
		t.Errorf("index.html = %q (%v)", got, ok)
	}
	if _, ok := site.Object(siteBkt, "live/stale.js"); ok {
		t.Error("the stale file was not removed")
	}
	if _, ok := site.Object(siteBkt, "other/keep.txt"); !ok {
		t.Error("an object outside the prefix was removed")
	}
	client := clientOf(site)
	head := func(key string) *s3.HeadObjectOutput {
		o, err := client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(siteBkt), Key: aws.String(key)})
		if err != nil {
			t.Fatalf("head %s: %v", key, err)
		}
		return o
	}
	if got := aws.ToString(head("live/index.html").ContentType); got != "text/html; charset=utf-8" {
		t.Errorf("index.html content type = %q", got)
	}
	css := head("live/assets/new+file é.css")
	if aws.ToString(css.ContentType) != "text/css; charset=utf-8" || aws.ToString(css.CacheControl) != "max-age=31536000, immutable" {
		t.Errorf("css headers = %q / %q", aws.ToString(css.ContentType), aws.ToString(css.CacheControl))
	}
	if got := aws.ToString(head("live/data.json").ContentType); got != "application/json" {
		t.Errorf("data.json content type = %q", got)
	}

	// The archive can be read back and holds the previous index.html and stale.js.
	dest := t.TempDir() + "/previous.tgz"
	if err := deps.Artifacts.GetFile(ctx, res.Archive.Key, res.Archive.SHA256, dest); err != nil {
		t.Fatalf("GetFile: %v", err)
	}
}
