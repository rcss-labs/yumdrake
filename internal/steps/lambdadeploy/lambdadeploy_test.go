package lambdadeploy

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	lambdatypes "github.com/aws/aws-sdk-go-v2/service/lambda/types"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/workspace"
)

const (
	account  = "111122223333"
	region   = "eu-west-1"
	function = "orders-handler-prod"
	runID    = 77
	legID    = 901
)

var folderFiles = map[string]string{"index.js": "exports.handler = 1", "lib/util.js": "module.exports = 2"}

// fixture runs the executor against an in-memory Lambda function and S3.
type fixture struct {
	t     *testing.T
	aws   *fakeLambda
	s3    *fakeS3
	env   *runnertest.Env
	clock *fakeClock
	plan  manifest.StepPlan
	// timeout is the step's timeout; maxBytes overrides the package limit.
	timeout  time.Duration
	maxBytes int64
	ctx      context.Context
	path     string // the workspace path the step reads
	version  string // the group's version the plan was made for
	// client, when set, is the Lambda client the leg uses instead of aws.
	client resolve.LambdaAPI
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, aws: newFakeLambda(), s3: newFakeS3(), env: &runnertest.Env{Attempt: 1}, clock: &fakeClock{t: t0}, ctx: context.Background(), path: "dist"}
	f.aws.settleReads = 2
	f.plan = manifest.StepPlan{Name: "deploy-fn", Use: "lambda-deploy", From: "dist", Lambda: &manifest.PlannedLambda{
		Function: function, Region: region, PackageType: "Zip", CodeSHA256: "oldsha=", Alias: "live", AliasVersion: "7", Restorable: true,
	}}
	f.writeFolder(folderFiles)
	return f
}

func (f *fixture) workspace() *workspace.Workspace {
	return workspace.New(f.s3, "ws-bucket", "pfx/", runID, "orders", workspace.Limits{MaxUnpackedBytes: 8 << 20, MaxEntries: 100})
}

// writeFolder puts the folder "dist" in the workspace and records what the
// producing step would have pinned.
func (f *fixture) writeFolder(files map[string]string) {
	f.t.Helper()
	err := f.workspace().WriteFolder(context.Background(), "dist", func(w *workspace.FolderWriter) error {
		for _, name := range []string{"index.js", "lib/util.js"} {
			if data, ok := files[name]; ok {
				if err := w.Add(name, int64(len(data)), strings.NewReader(data)); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		f.t.Fatal(err)
	}
	f.pinWorkspace("dist")
}

func (f *fixture) pinWorkspace(path string) {
	f.t.Helper()
	entry, err := f.workspace().Stat(context.Background(), path)
	if err != nil {
		f.t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"kept_outputs": []map[string]any{{"path": path, "kind": string(entry.Kind), "etag": entry.ETag, "size": entry.Size}}})
	if f.env.LegResults == nil {
		f.env.LegResults = map[string][]byte{}
	}
	f.env.LegResults["build/orders"] = raw
}

// useObject makes the step deploy the zip at s3://builds/orders/1.zip.
func (f *fixture) useObject(data string) {
	f.s3.put("builds", "orders/1.zip", []byte(data))
	f.plan.From = "s3://builds/orders/1.zip"
	f.plan.Source = &manifest.PinnedSource{Count: 1, TotalSize: int64(len(data)), Objects: []manifest.PinnedObject{{Key: "orders/1.zip", ETag: etagOf([]byte(data)), Size: int64(len(data))}}}
}

func (f *fixture) useImage() {
	f.plan.From = ""
	f.plan.Lambda.PackageType = "Image"
	f.plan.Lambda.Image = "111122223333.dkr.ecr.eu-west-1.amazonaws.com/orders@sha256:abc"
	f.aws.packageType = lambdatypes.PackageTypeImage
}

func (f *fixture) job() []byte {
	build := spec.Step{Name: "build", Use: "run-code", Group: "g", Keep: []string{f.path}}
	deploy := spec.Step{Name: "deploy-fn", Use: "lambda-deploy", Group: "g", From: f.path, Needs: []spec.Need{{Step: "build", Scope: "service"}}}
	raw, _ := json.Marshal(spec.Job{Steps: []spec.Step{build, deploy}})
	return raw
}

func (f *fixture) run() queue.Outcome {
	f.t.Helper()
	raw, err := json.Marshal(manifest.Manifest{ID: "m1", RunID: runID, AWSAccount: account,
		Services: []manifest.Service{{Name: "orders", Version: f.version, Steps: []manifest.StepPlan{f.plan}}}})
	if err != nil {
		f.t.Fatal(err)
	}
	task := queue.Claimed{
		Leg:  store.Leg{ID: legID, RunID: runID, Kind: "step", Service: "orders", Attempt: f.env.Attempt},
		Run:  store.Run{ID: runID, AWSAccount: account, Manifest: raw, JobSnapshot: f.job()},
		Step: &store.RunStep{Name: "deploy-fn", Use: "lambda-deploy", Timeout: f.timeout},
	}
	d := Deps{
		AWS: func(_ context.Context, acct, r, session string) (aws.Config, error) {
			if acct != account || r != region || !strings.HasPrefix(session, "yumdrake-runner-run-") {
				f.t.Errorf("credentials asked for %s in %s as %s", acct, r, session)
			}
			return aws.Config{}, nil
		},
		Clients: func(aws.Config) Clients {
			if f.client != nil {
				return Clients{Lambda: f.client}
			}
			return Clients{Lambda: f.aws}
		},
		S3:              func(aws.Config) workspace.S3 { return f.s3 },
		Workspace:       WorkspaceDeps{Client: f.s3, Bucket: "ws-bucket", Prefix: "pfx/", Limits: workspace.Limits{MaxUnpackedBytes: 8 << 20, MaxEntries: 100}},
		MaxPackageBytes: f.maxBytes,
		PollEvery:       3 * time.Second, DefaultTimeout: 10 * time.Minute, Clock: f.clock,
	}
	return New(d).Execute(f.ctx, f.env, task)
}

func (f *fixture) want(out queue.Outcome, state string) {
	f.t.Helper()
	if out.State != state {
		f.t.Fatalf("outcome = %q %q (%s), want %q\nlog:\n%s", out.State, out.FailureShort, out.FailureDetail, state, f.log())
	}
}

func (f *fixture) log() string {
	var b strings.Builder
	for _, l := range f.env.Lines() {
		b.WriteString(l.Level + ": " + l.Text + "\n")
	}
	return b.String()
}

func (f *fixture) noRawAWSText(out queue.Outcome) {
	f.t.Helper()
	if all := out.FailureShort + out.FailureDetail + f.log(); strings.Contains(all, "secret detail") {
		f.t.Errorf("an AWS error message leaked:\n%s %s\n%s", out.FailureShort, out.FailureDetail, f.log())
	}
}

func (f *fixture) result(out queue.Outcome) Result {
	f.t.Helper()
	var res Result
	if err := json.Unmarshal(out.Result, &res); err != nil {
		f.t.Fatalf("result %q: %v", out.Result, err)
	}
	return res
}

func (f *fixture) opNames() []string {
	var names []string
	for _, op := range f.env.OpsSnapshot() {
		names = append(names, op.Name+":"+op.State)
	}
	return names
}

func (f *fixture) published() []fakeVersion {
	var found []fakeVersion
	for _, v := range f.aws.versions {
		if strings.HasPrefix(v.description, "yumdrake run") {
			found = append(found, v)
		}
	}
	return found
}

// zipHash is the hash of the zip the fixture's folder packs to.
func zipHash(t *testing.T, files map[string]string) string {
	t.Helper()
	var tgz [][2]string
	for _, name := range []string{"index.js", "lib/util.js"} {
		if data, ok := files[name]; ok {
			tgz = append(tgz, [2]string{name, data})
		}
	}
	data, err := zipOfTarball(t, tarball(t, tgz))
	if err != nil {
		t.Fatal(err)
	}
	return codeSHA256(data)
}

func TestAWorkspaceFolderIsZippedUpdatedPublishedAndTheAliasMoved(t *testing.T) {
	f := newFixture(t)
	out := f.run()
	f.want(out, "succeeded")
	if len(f.aws.updates) != 1 || f.aws.updates[0].ZipFile == nil || codeSHA256(f.aws.updates[0].ZipFile) != zipHash(t, folderFiles) {
		t.Fatalf("updates = %+v", f.aws.updates)
	}
	if got := f.published(); len(got) != 1 || got[0].description != "yumdrake run 77 leg 901, no version" {
		t.Fatalf("published = %+v", got)
	}
	version := f.published()[0].number
	if f.aws.aliases["live"] != version {
		t.Errorf("alias live = %s, want %s", f.aws.aliases["live"], version)
	}
	res := f.result(out)
	if res.Version != version || res.PreviousVersion != "7" || res.Alias != "live" || res.Function != function || res.CodeSHA256 != zipHash(t, folderFiles) || res.Unchanged {
		t.Errorf("result = %+v", res)
	}
	if got := strings.Join(f.opNames(), " "); got != "update-code:done publish-version:done update-alias:done" {
		t.Errorf("ops = %s", got)
	}
}

// A job started after a step that moved the alias holds a plan whose alias
// version is the one that step left: the deploy goes on, and its operation (what
// a restore of it reads) says it moved the alias away from that version.
func TestAPlanRebasedOnTheTreesAliasVersionDeploysAndRecordsItAsThePreviousVersion(t *testing.T) {
	f := newFixture(t)
	f.aws.aliases["live"] = "9"
	f.plan.Lambda.AliasVersion = "9"
	out := f.run()
	f.want(out, "succeeded")
	if res := f.result(out); res.PreviousVersion != "9" {
		t.Errorf("result = %+v", res)
	}
	for _, op := range f.env.OpsSnapshot() {
		if op.Name != OpUpdateAlias {
			continue
		}
		var intent map[string]string
		if err := json.Unmarshal(op.Intent, &intent); err != nil || intent["from"] != "9" || intent["to"] == "" {
			t.Errorf("intent = %v (%v)", intent, err)
		}
	}
	other := newFixture(t)
	other.aws.aliases["live"] = "9" // moved by someone, the plan saw 7
	other.want(other.run(), "failed")
}

func TestAPackageInS3IsSentByReference(t *testing.T) {
	f := newFixture(t)
	f.useObject("zip bytes")
	f.s3.versions["builds/orders/1.zip"] = "v-9"
	f.plan.Source.Objects[0].VersionID = "v-9"
	out := f.run()
	f.want(out, "succeeded")
	update := f.aws.updates[0]
	if update.ZipFile != nil || aws.ToString(update.S3Bucket) != "builds" || aws.ToString(update.S3Key) != "orders/1.zip" || aws.ToString(update.S3ObjectVersion) != "v-9" {
		t.Errorf("update = %+v", update)
	}
}

func TestAnS3ObjectThatChangedSinceThePlanIsNotUploaded(t *testing.T) {
	f := newFixture(t)
	f.useObject("zip bytes")
	f.s3.put("builds", "orders/1.zip", []byte("another zip"))
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "changed since planning") || len(f.aws.updates) != 0 {
		t.Errorf("%q, updates %d", out.FailureShort, len(f.aws.updates))
	}
}

func TestAnImageIsSentByItsDigest(t *testing.T) {
	f := newFixture(t)
	f.useImage()
	out := f.run()
	f.want(out, "succeeded")
	if len(f.aws.updates) != 1 || aws.ToString(f.aws.updates[0].ImageUri) != f.plan.Lambda.Image {
		t.Errorf("updates = %+v", f.aws.updates)
	}
}

func TestAWorkspaceZipFileIsSentAsItIs(t *testing.T) {
	f := newFixture(t)
	if _, err := f.workspace().WriteFile(context.Background(), "pkg.zip", strings.NewReader("PK-already-a-zip")); err != nil {
		t.Fatal(err)
	}
	f.path = "pkg.zip"
	f.pinWorkspace("pkg.zip")
	f.plan.From = "pkg.zip"
	f.want(f.run(), "succeeded")
	if len(f.aws.updates) != 1 || string(f.aws.updates[0].ZipFile) != "PK-already-a-zip" {
		t.Errorf("updates = %+v", f.aws.updates)
	}
}

// Review focus 1 (size): a package above the limit is refused with the advice.
func TestAPackageAboveTheLimitIsRefusedBeforeAnyCall(t *testing.T) {
	f := newFixture(t)
	f.maxBytes = 2 << 20
	big := make([]byte, 3<<20) // incompressible, so the zip is as large
	if _, err := rand.Read(big); err != nil {
		t.Fatal(err)
	}
	f.writeFolder(map[string]string{"index.js": string(big)})
	out := f.run()
	f.want(out, "failed")
	if !strings.HasPrefix(out.FailureShort, "the package is 4 MB; a package sent directly may be at most 2 MB. Put it in S3 and use an s3:// from") {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
	if len(f.aws.calls) != 0 {
		t.Errorf("AWS was called: %v", f.aws.calls)
	}
}

func TestTheSizeMessageNamesMegabytes(t *testing.T) {
	if got := tooLarge(51<<20+1, MaxPackageBytes); got != "the package is 52 MB; a package sent directly may be at most 50 MB. Put it in S3 and use an s3:// from" {
		t.Errorf("message = %q", got)
	}
}

func TestSameCodeAgainSkipsTheUpdateButStillPublishesAndMovesTheAlias(t *testing.T) {
	f := newFixture(t)
	f.aws.codeSHA = zipHash(t, folderFiles)
	out := f.run()
	f.want(out, "succeeded")
	if f.aws.called("lambda:UpdateFunctionCode") != 0 {
		t.Error("the update was made for the code the function already holds")
	}
	if len(f.published()) != 1 || !f.result(out).Unchanged {
		t.Errorf("published %+v, result %+v\n%s", f.published(), f.result(out), f.log())
	}
	short := shortHash(zipHash(t, folderFiles))
	want := "Package hash " + short + " equals the function's current CodeSha256 " + short + ": same code, upload skipped."
	if !strings.Contains(f.log(), want) {
		t.Errorf("log lacks %q:\n%s", want, f.log())
	}
	if strings.Contains(f.log(), "was not updated") || strings.Contains(f.log(), "is updated") {
		t.Errorf("log claims an update:\n%s", f.log())
	}
}

func TestWithoutAnAliasUnchangedCodeIsReportedAsAlreadyUpToDate(t *testing.T) {
	f := newFixture(t)
	f.plan.Lambda.Alias, f.plan.Lambda.AliasVersion, f.plan.Lambda.Restorable = "", "", false
	f.aws.codeSHA = zipHash(t, folderFiles)
	out := f.run()
	f.want(out, "succeeded")
	want := "The code of " + f.plan.Lambda.Function + " was already up to date (same hash); version "
	if !strings.Contains(f.log(), want) || !strings.Contains(f.log(), " is the current published version. The step has no alias") {
		t.Errorf("log lacks %q:\n%s", want, f.log())
	}
	if strings.Contains(f.log(), "is updated") {
		t.Errorf("log claims an update:\n%s", f.log())
	}
}

func TestChangedCodeLogsWhyTheCodeIsUpdated(t *testing.T) {
	f := newFixture(t)
	f.plan.Lambda.Alias, f.plan.Lambda.AliasVersion, f.plan.Lambda.Restorable = "", "", false
	out := f.run()
	f.want(out, "succeeded")
	want := "Package hash " + shortHash(zipHash(t, folderFiles)) + " differs from the function's current CodeSha256 oldsha=: updating the code."
	if !strings.Contains(f.log(), want) {
		t.Errorf("log lacks %q:\n%s", want, f.log())
	}
	if want := "The code of " + f.plan.Lambda.Function + " is updated and version "; !strings.Contains(f.log(), want) {
		t.Errorf("log lacks %q:\n%s", want, f.log())
	}
}

func TestWithoutAnAliasTheCodeIsUpdatedAndAVersionIsPublishedButNoAliasMoves(t *testing.T) {
	f := newFixture(t)
	f.plan.Lambda.Alias, f.plan.Lambda.AliasVersion, f.plan.Lambda.Restorable = "", "", false
	out := f.run()
	f.want(out, "succeeded")
	if f.aws.called("lambda:UpdateAlias") != 0 || f.aws.called("lambda:PublishVersion") != 1 || len(f.aws.updates) != 1 || len(f.published()) != 1 {
		t.Errorf("calls = %v", f.aws.calls)
	}
	if res := f.result(out); res.Version != f.published()[0].number || res.Alias != "" {
		t.Errorf("result = %+v", res)
	}
	if got := strings.Join(f.opNames(), " "); got != "update-code:done publish-version:done" {
		t.Errorf("ops = %s", got)
	}
}

// Review focus 4, at run time: the function was changed to the other kind after the plan.
func TestAPackageTypeThatNoLongerMatchesChangesNothing(t *testing.T) {
	f := newFixture(t)
	f.aws.packageType = lambdatypes.PackageTypeImage
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "is now deployed from a image") && !strings.Contains(out.FailureShort, "nothing was changed") {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
	if f.aws.called("lambda:UpdateFunctionCode") != 0 {
		t.Error("the code was updated")
	}
}

func TestAnAliasMovedSincePlanningIsLeftAloneAndNothingIsChanged(t *testing.T) {
	f := newFixture(t)
	f.aws.aliases["live"] = "8"
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, `alias "live" points at version 8, not at version 7 as planned`) || len(f.aws.updates) != 0 || f.aws.aliases["live"] != "8" {
		t.Errorf("%q, updates %d, alias %s", out.FailureShort, len(f.aws.updates), f.aws.aliases["live"])
	}
}

// Review focus 3 (the same guard at run time): the alias moves only from the planned version.
func TestTheAliasIsNotOverwrittenWhenItMovesDuringTheDeployment(t *testing.T) {
	f := newFixture(t)
	// move the alias as soon as the version is published, before the leg moves it
	f.env.AfterDo = func(e *runnertest.Env) {
		for _, op := range e.OpsSnapshot() {
			if op.Name == OpPublishVersion && op.State == "done" {
				f.aws.mu.Lock()
				f.aws.aliases["live"] = "99"
				f.aws.mu.Unlock()
			}
		}
	}
	out := f.run()
	f.want(out, "failed")
	if f.aws.aliases["live"] != "99" || f.aws.called("lambda:UpdateAlias") != 0 {
		t.Errorf("alias = %s, UpdateAlias calls %d", f.aws.aliases["live"], f.aws.called("lambda:UpdateAlias"))
	}
}

// --- unknown outcomes (review focus 2) ---------------------------------------------

func TestAnUnansweredUpdateThatWasAppliedIsNotRepeatedAndTheLegContinues(t *testing.T) {
	f := newFixture(t)
	f.aws.after["lambda:UpdateFunctionCode"] = []error{errDropped}
	first := f.run()
	f.want(first, "unknown")
	f.noRawAWSText(first)
	if got := f.opNames(); len(got) != 1 || got[0] != "update-code:intended" {
		t.Fatalf("ops = %v", got)
	}
	f.env.Attempt = 2
	second := f.run()
	f.want(second, "succeeded")
	if len(f.aws.updates) != 1 {
		t.Errorf("the package was uploaded %d times", len(f.aws.updates))
	}
	if len(f.published()) != 1 || f.aws.aliases["live"] != f.published()[0].number {
		t.Errorf("published %+v, alias %s", f.published(), f.aws.aliases["live"])
	}
}

func TestAnUnansweredUpdateThatWasNotAppliedIsSentAgainWithTheSamePackage(t *testing.T) {
	f := newFixture(t)
	f.aws.before["lambda:UpdateFunctionCode"] = []error{errDropped}
	f.want(f.run(), "unknown")
	f.env.Attempt = 2
	f.want(f.run(), "succeeded")
	if len(f.aws.updates) != 1 || codeSHA256(f.aws.updates[0].ZipFile) != zipHash(t, folderFiles) {
		t.Errorf("updates = %d", len(f.aws.updates))
	}
}

func TestAPackageThatDiffersFromTheOneAnEarlierAttemptBeganWithIsNeverUploaded(t *testing.T) {
	f := newFixture(t)
	f.aws.before["lambda:UpdateFunctionCode"] = []error{errDropped}
	f.want(f.run(), "unknown")
	f.writeFolder(map[string]string{"index.js": "something else entirely"}) // the folder changed between attempts
	f.env.Attempt = 2
	out := f.run()
	if out.State == "succeeded" || !strings.Contains(out.FailureShort, "not the one an earlier attempt of this leg began with") {
		t.Fatalf("outcome = %q %q", out.State, out.FailureShort)
	}
	if len(f.aws.updates) != 0 {
		t.Errorf("a different package was uploaded: %d updates", len(f.aws.updates))
	}
}

func TestAnUnansweredPublishIsFoundByItsDescriptionAndNotMadeTwice(t *testing.T) {
	f := newFixture(t)
	f.aws.after["lambda:PublishVersion"] = []error{errDropped}
	f.want(f.run(), "unknown")
	f.env.Attempt = 2
	out := f.run()
	f.want(out, "succeeded")
	if f.aws.called("lambda:PublishVersion") != 1 || len(f.published()) != 1 {
		t.Errorf("PublishVersion called %d times, %d versions published", f.aws.called("lambda:PublishVersion"), len(f.published()))
	}
	if f.aws.aliases["live"] != f.published()[0].number || f.result(out).Version != f.published()[0].number {
		t.Errorf("alias %s, result %+v", f.aws.aliases["live"], f.result(out))
	}
}

func TestAnUnansweredPublishThatDidNotHappenIsMadeOnce(t *testing.T) {
	f := newFixture(t)
	f.aws.before["lambda:PublishVersion"] = []error{errDropped}
	f.want(f.run(), "unknown")
	f.env.Attempt = 2
	f.want(f.run(), "succeeded")
	if len(f.published()) != 1 {
		t.Errorf("%d versions published", len(f.published()))
	}
}

func TestAnUnansweredAliasMoveIsReadBackAndNotRepeated(t *testing.T) {
	f := newFixture(t)
	f.aws.after["lambda:UpdateAlias"] = []error{errDropped}
	f.want(f.run(), "unknown")
	f.env.Attempt = 2
	f.want(f.run(), "succeeded")
	if f.aws.called("lambda:UpdateAlias") != 1 || f.aws.aliases["live"] != f.published()[0].number {
		t.Errorf("UpdateAlias %d times, alias %s", f.aws.called("lambda:UpdateAlias"), f.aws.aliases["live"])
	}
}

func TestARunnerThatStopsMidWaitIsTakenOverWithoutANewUpload(t *testing.T) {
	f := newFixture(t)
	f.aws.settleReads = 4
	ctx, cancel := context.WithCancel(context.Background())
	f.ctx = ctx
	f.aws.onRead = func(l *fakeLambda) {
		if l.reads >= 1 {
			cancel() // the runner is stopped while waiting for the update
		}
	}
	f.want(f.run(), "unknown")
	f.aws.onRead = nil
	f.ctx = context.Background()
	f.env.Attempt = 2
	f.want(f.run(), "succeeded")
	if len(f.aws.updates) != 1 || len(f.published()) != 1 {
		t.Errorf("updates %d, published %d", len(f.aws.updates), len(f.published()))
	}
}

// --- waiting: every state has an exit ------------------------------------------------

func TestAnUpdateThatFailsEndsTheLegWithItsReasonCode(t *testing.T) {
	f := newFixture(t)
	f.aws.updateFails = true
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "the update of function") || !strings.Contains(out.FailureShort, "InvalidImage") {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
	f.noRawAWSText(out)
	if f.aws.called("lambda:PublishVersion") != 0 {
		t.Error("a version was published after a failed update")
	}
}

func TestAFunctionInTheFailedStateEndsTheLeg(t *testing.T) {
	f := newFixture(t)
	f.aws.state = lambdatypes.StateFailed
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "Failed state") || len(f.aws.updates) != 0 {
		t.Errorf("%q, updates %d", out.FailureShort, len(f.aws.updates))
	}
}

func TestAnInactiveFunctionIsUpdated(t *testing.T) {
	f := newFixture(t)
	f.aws.state = lambdatypes.StateInactive
	f.want(f.run(), "succeeded")
}

func TestAFunctionStillPendingIsWaitedFor(t *testing.T) {
	f := newFixture(t)
	f.aws.state = lambdatypes.StatePending
	reads := 0
	f.aws.onRead = func(l *fakeLambda) {
		reads++
		if reads == 3 {
			l.state = lambdatypes.StateActive
		}
	}
	f.want(f.run(), "succeeded")
}

func TestAnUpdateThatNeverSettlesFailsAtTheTimeout(t *testing.T) {
	f := newFixture(t)
	f.aws.settleReads = -1 // never
	f.timeout = 30 * time.Second
	out := f.run()
	f.want(out, "failed") // the update was answered; the leg gave up waiting, nothing is left unreconciled
	if !strings.Contains(out.FailureShort, "still updating after 30s") {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
}

// The timeout counts from the first start, not from a takeover.
func TestTheTimeoutIsMeasuredFromTheFirstStartAfterATakeover(t *testing.T) {
	f := newFixture(t)
	f.aws.settleReads = -1
	f.timeout = time.Minute
	f.aws.after["lambda:UpdateFunctionCode"] = []error{errDropped}
	f.want(f.run(), "unknown")
	_ = f.clock.Sleep(context.Background(), 5*time.Minute) // the runner was down for five minutes
	f.env.Attempt = 2
	start := f.clock.Now()
	out := f.run()
	if out.State == "succeeded" || !strings.Contains(out.FailureShort, "still updating after 1m0s") {
		t.Fatalf("outcome = %q %q", out.State, out.FailureShort)
	}
	if spent := f.clock.Now().Sub(start); spent > 10*time.Second {
		t.Errorf("the second attempt waited %s as if it began anew", spent)
	}
}

func TestAFunctionNotListedRightAfterTheCallIsReadAgainBeforeItIsBelieved(t *testing.T) {
	f := newFixture(t)
	f.aws.notFoundReads = 3
	f.want(f.run(), "succeeded")
	if len(f.aws.updates) != 1 {
		t.Errorf("updates = %d", len(f.aws.updates))
	}
}

func TestAFunctionThatStaysMissingFailsAfterTheGracePeriodWhenNothingWasChanged(t *testing.T) {
	f := newFixture(t)
	f.aws.notFoundReads = 1000
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "was not found") || len(f.aws.updates) != 0 {
		t.Errorf("%q", out.FailureShort)
	}
}

func TestAFunctionThatDisappearsAfterTheUpdateEndsTheLegUnknown(t *testing.T) {
	f := newFixture(t)
	f.aws.onRead = func(l *fakeLambda) {
		if len(l.updates) > 0 {
			l.notFoundReads = 1000
		}
	}
	out := f.run()
	f.want(out, "failed") // the update call was answered, so no change is left unreconciled
	if !strings.Contains(out.FailureShort, "was not found") {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
}

// --- throttles and refusals -------------------------------------------------------------

func TestAThrottledUpdateIsAskedAgainUnderANewKey(t *testing.T) {
	f := newFixture(t)
	f.aws.before["lambda:UpdateFunctionCode"] = []error{refusal(429, "TooManyRequestsException")}
	f.want(f.run(), "succeeded")
	if len(f.aws.updates) != 1 {
		t.Errorf("updates = %d", len(f.aws.updates))
	}
	keys := f.env.DoKeys()
	if keys[0] == keys[1] {
		t.Errorf("keys = %v", keys)
	}
}

func TestAnUpdateThatCollidesWithOneUnderWayIsAskedAgain(t *testing.T) {
	f := newFixture(t)
	f.aws.before["lambda:UpdateFunctionCode"] = []error{refusal(409, "ResourceConflictException")}
	f.want(f.run(), "succeeded")
}

func TestARefusedUpdateFailsNamingThePermissionAndNotCopyingAWSText(t *testing.T) {
	f := newFixture(t)
	f.aws.before["lambda:UpdateFunctionCode"] = []error{refusal(403, "AccessDeniedException")}
	out := f.run()
	f.want(out, "failed")
	f.noRawAWSText(out)
	if !strings.Contains(out.FailureShort, "AccessDeniedException on lambda:UpdateFunctionCode") || !strings.Contains(out.FailureDetail, "the deployment role needs lambda:UpdateFunctionCode") {
		t.Errorf("%q / %q", out.FailureShort, out.FailureDetail)
	}
}

func TestCancelledBeforeAnythingIsChanged(t *testing.T) {
	f := newFixture(t)
	f.env.Cancel = true
	f.want(f.run(), "cancelled")
	if len(f.aws.calls) != 0 {
		t.Errorf("calls = %v", f.aws.calls)
	}
}

func TestAPlanThatIsUnreadableIsNotRun(t *testing.T) {
	f := newFixture(t)
	f.plan.Unreadable = true
	f.want(f.run(), "failed")
	if len(f.aws.calls) != 0 {
		t.Errorf("calls = %v", f.aws.calls)
	}
}
