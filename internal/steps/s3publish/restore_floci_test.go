//go:build integration && floci

package s3publish

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/rcss-labs/yumdrake/internal/artifacts"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/workspace"
	"github.com/rcss-labs/yumdrake/test/awstest"
)

// A site in another account is published over and then restored: the old
// content and headers (Content-Type, Cache-Control, user metadata, redirect)
// come back, the file the publish added is gone, and an object outside the
// prefix is never touched.
func TestFlociPublishThenRestoreTheSite(t *testing.T) {
	ctx := context.Background()
	w := awstest.New(t)
	site, own := w.Account(awstest.RandomAccountID()), w.Account(awstest.RandomAccountID())
	siteBkt, wsBkt, artBkt := "yd-site-"+awstest.RandomSuffix(), "yd-ws-"+awstest.RandomSuffix(), "yd-art-"+awstest.RandomSuffix()
	site.Bucket(siteBkt, false)
	own.Bucket(wsBkt, false)
	own.Bucket(artBkt, false)
	site.PutObject(siteBkt, "other/keep.txt", []byte("not ours"))

	clientOf := func(a *awstest.Account) *s3.Client {
		return s3.NewFromConfig(a.AWSConfig("us-east-1"), func(o *s3.Options) { o.UsePathStyle = true })
	}
	siteClient := clientOf(site)
	if _, err := siteClient.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(siteBkt), Key: aws.String("live/index.html"), Body: strings.NewReader("<html>old</html>"),
		ContentType: aws.String("text/html; charset=utf-8"), CacheControl: aws.String("max-age=60"), Metadata: map[string]string{"owner": "web"},
		WebsiteRedirectLocation: aws.String("/elsewhere.html"),
	}); err != nil {
		t.Fatal(err)
	}
	// Floci may not keep a website redirect: whatever it reports now is what must come back.
	before, err := siteClient.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(siteBkt), Key: aws.String("live/index.html")})
	if err != nil {
		t.Fatal(err)
	}
	wantRedirect := aws.ToString(before.WebsiteRedirectLocation)
	if wantRedirect == "" {
		t.Log("this Floci does not report x-amz-website-redirect-location; the redirect is covered by the in-memory tests")
	}
	if _, err := siteClient.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(siteBkt), Key: aws.String("live/old.js"), Body: strings.NewReader("old-js"), ContentType: aws.String("text/javascript")}); err != nil {
		t.Fatal(err)
	}

	ws := workspace.New(clientOf(own), wsBkt, "yd/", 5, "web", workspace.Limits{})
	err = ws.WriteFolder(ctx, "dist", func(f *workspace.FolderWriter) error {
		for name, data := range map[string]string{"index.html": "<html>new</html>", "new.css": "body{}"} {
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
		AWS: func(_ context.Context, _, region, _ string) (aws.Config, error) { return site.AWSConfig(region), nil },
		S3: func(cfg aws.Config) workspace.S3 {
			return s3.NewFromConfig(cfg, func(o *s3.Options) { o.UsePathStyle = true })
		},
		BucketRegion: func(context.Context, string) string { return "us-east-1" },
		Workspace:    WorkspaceDeps{Client: clientOf(own), Bucket: wsBkt, Prefix: "yd/"},
		Artifacts:    artifacts.NewS3(clientOf(own), artBkt, ""),
		TempDir:      t.TempDir(),
	}
	to := "s3://" + siteBkt + "/live/"
	publishPlan := manifest.StepPlan{Name: "publish", Use: "s3-publish", From: "dist", To: to, ToAccount: site.ID, Delete: aws.Bool(true), Last: []string{"*.html"}}
	raw, _ := json.Marshal(manifest.Manifest{RunID: 5, Services: []manifest.Service{{Name: "web", Steps: []manifest.StepPlan{publishPlan}}}})
	job, _ := json.Marshal(spec.Job{Steps: []spec.Step{
		{Name: "build", Use: "run-code", Group: "g", Keep: []string{"dist"}},
		{Name: "publish", Use: "s3-publish", Group: "g", From: "dist", Needs: []spec.Need{{Step: "build", Scope: "service"}}},
	}})
	entry, err := ws.Stat(ctx, "dist")
	if err != nil {
		t.Fatal(err)
	}
	built, _ := json.Marshal(map[string]any{"kept_outputs": []map[string]any{{"path": "dist", "kind": "folder", "etag": entry.ETag, "version_id": entry.VersionID, "size": entry.Size}}})
	published := New(deps).Execute(ctx, &runnertest.Env{Attempt: 1, LegResults: map[string][]byte{"build/web": built}}, queue.Claimed{
		Leg:  store.Leg{ID: 1, RunID: 5, Kind: "step", Service: "web", Attempt: 1},
		Run:  store.Run{ID: 5, Manifest: raw, JobSnapshot: job},
		Step: &store.RunStep{Name: "publish", Use: "s3-publish"},
	})
	if published.State != "succeeded" {
		t.Fatalf("publish: %q %q %q", published.State, published.FailureShort, published.FailureDetail)
	}
	var res Result
	if err := json.Unmarshal(published.Result, &res); err != nil || res.Archive == nil {
		t.Fatalf("result = %s (%v)", published.Result, err)
	}

	pin := &manifest.RestorePublish{
		SourceRun: 5, SourceStep: "publish", Bucket: siteBkt, Prefix: "live/",
		ArchiveKey: res.Archive.Key, ArchiveSHA256: res.Archive.SHA256, PlanKey: res.Archive.PlanKey, PlanSHA256: res.Archive.PlanSHA256,
	}
	restorePlan := manifest.StepPlan{Name: "restore-publish-publish", Use: "restore-publish", To: to, ToAccount: site.ID, Restore: pin}
	raw2, _ := json.Marshal(manifest.Manifest{RunID: 6, Services: []manifest.Service{{Name: "web", Steps: []manifest.StepPlan{restorePlan}}}})
	restored := NewRestore(deps).Execute(ctx, &runnertest.Env{Attempt: 1}, queue.Claimed{
		Leg:  store.Leg{ID: 2, RunID: 6, Kind: "step", Service: "web", Attempt: 1},
		Run:  store.Run{ID: 6, Kind: "restore", Manifest: raw2},
		Step: &store.RunStep{Name: "restore-publish-publish", Use: "restore-publish"},
	})
	if restored.State != "succeeded" {
		t.Fatalf("restore: %q %q %q", restored.State, restored.FailureShort, restored.FailureDetail)
	}

	if got, ok := site.Object(siteBkt, "live/index.html"); !ok || string(got) != "<html>old</html>" {
		t.Errorf("index.html = %q (%v)", got, ok)
	}
	if got, ok := site.Object(siteBkt, "live/old.js"); !ok || string(got) != "old-js" {
		t.Errorf("old.js = %q (%v)", got, ok)
	}
	if _, ok := site.Object(siteBkt, "live/new.css"); ok {
		t.Error("the file the publish added was not removed")
	}
	if _, ok := site.Object(siteBkt, "other/keep.txt"); !ok {
		t.Error("an object outside the prefix was removed")
	}
	head, err := siteClient.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(siteBkt), Key: aws.String("live/index.html")})
	if err != nil {
		t.Fatal(err)
	}
	if aws.ToString(head.ContentType) != "text/html; charset=utf-8" || aws.ToString(head.CacheControl) != "max-age=60" ||
		head.Metadata["owner"] != "web" || aws.ToString(head.WebsiteRedirectLocation) != wantRedirect {
		t.Errorf("index.html headers = %q %q %v %q", aws.ToString(head.ContentType), aws.ToString(head.CacheControl), head.Metadata, aws.ToString(head.WebsiteRedirectLocation))
	}
}

// Somebody changes only the Cache-Control of a file after the publish, in
// place (same bytes, same ETag): the restore leaves that file alone and puts
// the others back.
func TestFlociRestoreLeavesAFileWhoseCacheControlChanged(t *testing.T) {
	ctx := context.Background()
	w := awstest.New(t)
	site, own := w.Account(awstest.RandomAccountID()), w.Account(awstest.RandomAccountID())
	siteBkt, wsBkt, artBkt := "yd-site-"+awstest.RandomSuffix(), "yd-ws-"+awstest.RandomSuffix(), "yd-art-"+awstest.RandomSuffix()
	site.Bucket(siteBkt, false)
	own.Bucket(wsBkt, false)
	own.Bucket(artBkt, false)
	clientOf := func(a *awstest.Account) *s3.Client {
		return s3.NewFromConfig(a.AWSConfig("us-east-1"), func(o *s3.Options) { o.UsePathStyle = true })
	}
	siteClient := clientOf(site)
	for _, name := range []string{"a.html", "b.css"} {
		if _, err := siteClient.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(siteBkt), Key: aws.String("live/" + name), Body: strings.NewReader("old " + name), CacheControl: aws.String("max-age=1")}); err != nil {
			t.Fatal(err)
		}
	}

	ws := workspace.New(clientOf(own), wsBkt, "yd/", 5, "web", workspace.Limits{})
	err := ws.WriteFolder(ctx, "dist", func(f *workspace.FolderWriter) error {
		for _, name := range []string{"a.html", "b.css"} {
			data := "new " + name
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
		AWS: func(_ context.Context, _, region, _ string) (aws.Config, error) { return site.AWSConfig(region), nil },
		S3: func(cfg aws.Config) workspace.S3 {
			return s3.NewFromConfig(cfg, func(o *s3.Options) { o.UsePathStyle = true })
		},
		BucketRegion: func(context.Context, string) string { return "us-east-1" },
		Workspace:    WorkspaceDeps{Client: clientOf(own), Bucket: wsBkt, Prefix: "yd/"},
		Artifacts:    artifacts.NewS3(clientOf(own), artBkt, ""),
		TempDir:      t.TempDir(),
	}
	to := "s3://" + siteBkt + "/live/"
	publishPlan := manifest.StepPlan{Name: "publish", Use: "s3-publish", From: "dist", To: to, ToAccount: site.ID, Delete: aws.Bool(true),
		CacheControl: []manifest.CacheHeader{{Match: "**/*", Value: "no-cache"}}}
	raw, _ := json.Marshal(manifest.Manifest{RunID: 5, Services: []manifest.Service{{Name: "web", Steps: []manifest.StepPlan{publishPlan}}}})
	job, _ := json.Marshal(spec.Job{Steps: []spec.Step{
		{Name: "build", Use: "run-code", Group: "g", Keep: []string{"dist"}},
		{Name: "publish", Use: "s3-publish", Group: "g", From: "dist", Needs: []spec.Need{{Step: "build", Scope: "service"}}},
	}})
	entry, err := ws.Stat(ctx, "dist")
	if err != nil {
		t.Fatal(err)
	}
	built, _ := json.Marshal(map[string]any{"kept_outputs": []map[string]any{{"path": "dist", "kind": "folder", "etag": entry.ETag, "version_id": entry.VersionID, "size": entry.Size}}})
	published := New(deps).Execute(ctx, &runnertest.Env{Attempt: 1, LegResults: map[string][]byte{"build/web": built}}, queue.Claimed{
		Leg:  store.Leg{ID: 1, RunID: 5, Kind: "step", Service: "web", Attempt: 1},
		Run:  store.Run{ID: 5, Manifest: raw, JobSnapshot: job},
		Step: &store.RunStep{Name: "publish", Use: "s3-publish"},
	})
	if published.State != "succeeded" {
		t.Fatalf("publish: %q %q %q", published.State, published.FailureShort, published.FailureDetail)
	}
	var res Result
	if err := json.Unmarshal(published.Result, &res); err != nil || res.Archive == nil {
		t.Fatalf("result = %s (%v)", published.Result, err)
	}

	// Change only a.html's Cache-Control, in place.
	if _, err := siteClient.CopyObject(ctx, &s3.CopyObjectInput{
		Bucket: aws.String(siteBkt), Key: aws.String("live/a.html"), CopySource: aws.String(siteBkt + "/live/a.html"),
		MetadataDirective: s3types.MetadataDirectiveReplace, CacheControl: aws.String("max-age=999"),
		ContentType: aws.String("text/html; charset=utf-8"),
	}); err != nil {
		t.Fatal(err)
	}

	pin := &manifest.RestorePublish{
		SourceRun: 5, SourceStep: "publish", Bucket: siteBkt, Prefix: "live/",
		ArchiveKey: res.Archive.Key, ArchiveSHA256: res.Archive.SHA256, PlanKey: res.Archive.PlanKey, PlanSHA256: res.Archive.PlanSHA256,
	}
	restorePlan := manifest.StepPlan{Name: "restore-publish-publish", Use: "restore-publish", To: to, ToAccount: site.ID, Restore: pin}
	raw2, _ := json.Marshal(manifest.Manifest{RunID: 6, Services: []manifest.Service{{Name: "web", Steps: []manifest.StepPlan{restorePlan}}}})
	restored := NewRestore(deps).Execute(ctx, &runnertest.Env{Attempt: 1}, queue.Claimed{
		Leg:  store.Leg{ID: 2, RunID: 6, Kind: "step", Service: "web", Attempt: 1},
		Run:  store.Run{ID: 6, Kind: "restore", Manifest: raw2},
		Step: &store.RunStep{Name: "restore-publish-publish", Use: "restore-publish"},
	})
	if restored.State != "succeeded" {
		t.Fatalf("restore: %q %q %q", restored.State, restored.FailureShort, restored.FailureDetail)
	}

	if got, _ := site.Object(siteBkt, "live/a.html"); string(got) != "new a.html" {
		t.Errorf("a.html = %q, want it left alone", got)
	}
	head, err := siteClient.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(siteBkt), Key: aws.String("live/a.html")})
	if err != nil {
		t.Fatal(err)
	}
	if aws.ToString(head.CacheControl) != "max-age=999" {
		t.Errorf("a.html Cache-Control = %q, want the changed one kept", aws.ToString(head.CacheControl))
	}
	if got, _ := site.Object(siteBkt, "live/b.css"); string(got) != "old b.css" {
		t.Errorf("b.css = %q, want it put back", got)
	}
}
