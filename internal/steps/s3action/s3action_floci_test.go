//go:build integration && floci

package s3action

import (
	"context"
	"encoding/json"
	"io"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/workspace"
	"github.com/rcss-labs/yumdrake/test/awstest"
)

// Two accounts of the emulator: the build account holds the build, the site
// account the bucket the site goes to. get reads with the first account's
// credential and put and delete write with the second's, as in production.
func TestFlociGetFromOneAccountPutAndDeleteInAnother(t *testing.T) {
	w := awstest.New(t)
	build, site, own := w.Account(awstest.RandomAccountID()), w.Account(awstest.RandomAccountID()), w.Account(awstest.RandomAccountID())
	buildBucket, siteBucket, wsBucket := "yd-build-"+awstest.RandomSuffix(), "yd-site-"+awstest.RandomSuffix(), "yd-ws-"+awstest.RandomSuffix()
	build.Bucket(buildBucket, false)
	site.Bucket(siteBucket, false)
	own.Bucket(wsBucket, false)
	build.PutObject(buildBucket, "1.2.3/site.zip", []byte("zip-bytes"))
	site.PutObject(siteBucket, "old/a", []byte("a"))
	site.PutObject(siteBucket, "old/b", []byte("b"))

	accounts := map[string]*awstest.Account{build.ID: build, site.ID: site}
	clientOf := func(a *awstest.Account) *s3.Client {
		return s3.NewFromConfig(a.AWSConfig("us-east-1"), func(o *s3.Options) { o.UsePathStyle = true })
	}
	deps := Deps{
		AWS: func(_ context.Context, account, region, _ string) (aws.Config, error) {
			return accounts[account].AWSConfig(region), nil
		},
		S3: func(cfg aws.Config) workspace.S3 {
			return s3.NewFromConfig(cfg, func(o *s3.Options) { o.UsePathStyle = true })
		},
		BucketRegion: func(context.Context, string) string { return "us-east-1" },
		Workspace:    WorkspaceDeps{Client: clientOf(own), Bucket: wsBucket, Prefix: "yd/"},
	}
	// The job: "the-step" gets into the workspace, "put" copies it out and needs it.
	job, _ := json.Marshal(spec.Job{Steps: []spec.Step{
		{Name: "the-step", Use: "s3-action", Do: "get", Group: "g", To: "in/site.zip"},
		{Name: "put", Use: "s3-action", Do: "put", Group: "g", From: "in/site.zip", Needs: []spec.Need{{Step: "the-step", Scope: "service"}}},
	}})
	env := &runnertest.Env{Attempt: 1, LegResults: map[string][]byte{}}
	run := func(plan manifest.StepPlan) queue.Outcome {
		plan.Name, plan.Use = "the-step", "s3-action"
		if plan.Do == "put" {
			plan.Name = "put"
		}
		raw, _ := json.Marshal(manifest.Manifest{RunID: 5, Services: []manifest.Service{{Name: "web", Steps: []manifest.StepPlan{plan}}}})
		task := queue.Claimed{
			Leg:  store.Leg{ID: 1, RunID: 5, Kind: "step", Service: "web", Attempt: 1},
			Run:  store.Run{ID: 5, Manifest: raw, JobSnapshot: job},
			Step: &store.RunStep{Name: plan.Name, Use: "s3-action"},
		}
		out := New(deps).Execute(context.Background(), env, task)
		if plan.Do == "get" {
			env.LegResults["the-step/web"] = out.Result
		}
		return out
	}

	source := clientOf(build)
	listed, err := resolve.ListPrefix(context.Background(), source, buildBucket, "1.2.3/")
	if err != nil || len(listed) != 1 {
		t.Fatalf("list = %v, %v", listed, err)
	}
	if out := run(manifest.StepPlan{Do: "get", From: "s3://" + buildBucket + "/1.2.3/site.zip", FromAccount: build.ID, To: "in/site.zip", Source: &manifest.PinnedSource{Count: 1, TotalSize: listed[0].Size, Objects: listed}}); out.State != "succeeded" {
		t.Fatalf("get: %q %q %q", out.State, out.FailureShort, out.FailureDetail)
	}
	ws := workspace.New(clientOf(own), wsBucket, "yd/", 5, "web", workspace.Limits{})
	r, err := ws.ReadFile(context.Background(), "in/site.zip")
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := io.ReadAll(r); string(data) != "zip-bytes" {
		t.Errorf("workspace holds %q", data)
	}

	if out := run(manifest.StepPlan{Do: "put", From: "in/site.zip", To: "s3://" + siteBucket + "/releases/", ToAccount: site.ID}); out.State != "succeeded" {
		t.Fatalf("put: %q %q %q", out.State, out.FailureShort, out.FailureDetail)
	}
	if got, ok := site.Object(siteBucket, "releases/site.zip"); !ok || string(got) != "zip-bytes" {
		t.Errorf("put wrote %q (found %v)", got, ok)
	}

	if out := run(manifest.StepPlan{Do: "delete", Target: "s3://" + siteBucket + "/old/", Account: site.ID, MaxObjects: 10, Matched: resolve.PinMatched([]manifest.PinnedObject{{Key: "old/a", Size: 1}, {Key: "old/b", Size: 1}})}); out.State != "succeeded" {
		t.Fatalf("delete: %q %q %q", out.State, out.FailureShort, out.FailureDetail)
	}
	if _, ok := site.Object(siteBucket, "old/a"); ok {
		t.Error("old/a survived the delete")
	}
	if _, ok := site.Object(siteBucket, "releases/site.zip"); !ok {
		t.Error("the delete removed more than its prefix")
	}
}
