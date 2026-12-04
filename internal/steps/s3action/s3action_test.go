package s3action

import (
	"bytes"
	"context"
	"crypto/md5" //nolint:gosec // S3 ETags are MD5; this is a fixture
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/workspace"
)

const (
	envAccount   = "111122223333"
	srcAccount   = "555566667777"
	dstAccount   = "666677778888"
	runIdentity  = "runner-own" // the account name of the runner's own identity (the workspace)
	runNumber    = 77
	legNumber    = 900
	workspaceBkt = "yd-workspace"
)

// world is a set of S3 accounts, each with its own buckets, and a record of
// every call with the account that made it.
type world struct {
	mu      sync.Mutex
	objects map[string]map[string]memObject // account -> "bucket/key"
	calls   []string
	// fail makes calls whose "<account> <op> <bucket>/<key>" contains the text
	// answer with the error.
	fail    map[string]error
	uploads map[string]*pendingUpload
	// onCall, when set, runs after every recorded call, outside the lock.
	onCall func(call string)
	// types holds the Content-Type each object was written with ("<bucket>/<key>").
	types map[string]string
	// cut makes a GetObject whose "<bucket>/<key>" contains the text deliver
	// only that many bytes and then fail like a body cut short.
	cut map[string]int
	// owners maps a bucket to the account that owns it. A request whose expected
	// bucket owner (the account its client's configuration is bound to) is not
	// that account is refused with 403, as S3 does. A bucket not listed has no owner check.
	owners map[string]string
}

type memObject struct {
	data []byte
	etag string
}

type pendingUpload struct {
	account, key string
	parts        map[int32][]byte
}

func newWorld() *world {
	return &world{objects: map[string]map[string]memObject{}, fail: map[string]error{}, cut: map[string]int{}, types: map[string]string{}, owners: map[string]string{}, uploads: map[string]*pendingUpload{}}
}

func (w *world) recordType(target string, contentType *string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.types[target] = aws.ToString(contentType)
}

func etagOf(data []byte) string {
	sum := md5.Sum(data) //nolint:gosec // see import
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

func (w *world) put(account, bucketKey string, data []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.objects[account] == nil {
		w.objects[account] = map[string]memObject{}
	}
	w.objects[account][bucketKey] = memObject{data: data, etag: etagOf(data)}
}

func (w *world) get(account, bucketKey string) ([]byte, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	obj, ok := w.objects[account][bucketKey]
	return obj.data, ok
}

func (w *world) keys(account, prefix string) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []string
	for key := range w.objects[account] {
		if strings.HasPrefix(key, prefix) {
			out = append(out, key)
		}
	}
	sort.Strings(out)
	return out
}

func (w *world) callsBy(account string) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []string
	for _, call := range w.calls {
		if strings.HasPrefix(call, account+" ") {
			out = append(out, call)
		}
	}
	return out
}

// check records a call and returns the error injected for it, if any.
func (w *world) check(account, op, target string) error {
	call := account + " " + op + " " + target
	w.mu.Lock()
	w.calls = append(w.calls, call)
	var injected error
	for fragment, err := range w.fail {
		if strings.Contains(call, fragment) {
			injected = err
		}
	}
	hook := w.onCall
	w.mu.Unlock()
	if hook != nil {
		hook(call)
	}
	return injected
}

// refusal is an HTTP 4xx answer; errDropped is a reply that never came.
func refusal(status int) error {
	return &awshttp.ResponseError{ResponseError: &smithyhttp.ResponseError{
		Response: &smithyhttp.Response{Response: &http.Response{StatusCode: status}}, Err: errors.New("secret detail of the refusal"),
	}}
}

var errDropped = errors.New("connection reset by peer: secret detail of the drop")

// acct is the S3 client of one account of the world.
type acct struct {
	w       *world
	account string
	// bound is the expected bucket owner the client's configuration carries.
	bound string
}

// ownerRefusal answers 403 when target ("<bucket>/..." or "<bucket> ...") is in a
// bucket owned by an account other than the one this client is bound to.
func (a acct) ownerRefusal(target string) error {
	bucket := target
	if i := strings.IndexAny(target, "/ "); i >= 0 {
		bucket = target[:i]
	}
	if owner, ok := a.w.owners[bucket]; ok && owner != a.bound {
		return &smithyAPIError{code: "Forbidden", status: 403}
	}
	return nil
}

// check records the call, then answers as S3 would for it.
func (a acct) check(op, target string) error {
	if err := a.w.check(a.account, op, target); err != nil {
		return err
	}
	return a.ownerRefusal(target)
}

func (a acct) GetObject(_ context.Context, in *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	target := aws.ToString(in.Bucket) + "/" + aws.ToString(in.Key)
	if err := a.check("GetObject", target); err != nil {
		return nil, err
	}
	data, ok := a.w.get(a.account, target)
	if !ok {
		return nil, &s3types.NoSuchKey{}
	}
	if match := aws.ToString(in.IfMatch); match != "" && match != etagOf(data) {
		return nil, &smithyAPIError{code: "PreconditionFailed", status: 412}
	}
	body := io.NopCloser(bytes.NewReader(data))
	a.w.mu.Lock()
	for fragment, n := range a.w.cut {
		if strings.Contains(target, fragment) && n < len(data) {
			body = io.NopCloser(io.MultiReader(bytes.NewReader(data[:n]), cutError{}))
		}
	}
	a.w.mu.Unlock()
	return &s3.GetObjectOutput{Body: body, ContentLength: aws.Int64(int64(len(data))), ETag: aws.String(etagOf(data))}, nil
}

// cutError is what Go's HTTP client returns when a body ends early.
type cutError struct{}

func (cutError) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func (a acct) PutObject(_ context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	target := aws.ToString(in.Bucket) + "/" + aws.ToString(in.Key)
	if err := a.check("PutObject", target); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(in.Body)
	if err != nil {
		return nil, err
	}
	a.w.put(a.account, target, data)
	a.w.recordType(target, in.ContentType)
	return &s3.PutObjectOutput{ETag: aws.String(`"etag-` + string(data) + `"`)}, nil
}

func (a acct) HeadObject(_ context.Context, in *s3.HeadObjectInput, _ ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	target := aws.ToString(in.Bucket) + "/" + aws.ToString(in.Key)
	if err := a.check("HeadObject", target); err != nil {
		return nil, err
	}
	data, ok := a.w.get(a.account, target)
	if !ok {
		return nil, &s3types.NotFound{}
	}
	return &s3.HeadObjectOutput{ContentLength: aws.Int64(int64(len(data))), ETag: aws.String(etagOf(data))}, nil
}

func (a acct) ListObjectsV2(_ context.Context, in *s3.ListObjectsV2Input, _ ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	bucket, prefix := aws.ToString(in.Bucket), aws.ToString(in.Prefix)
	if err := a.check("ListObjectsV2", bucket+"/"+prefix); err != nil {
		return nil, err
	}
	out := &s3.ListObjectsV2Output{}
	for _, bucketKey := range a.w.keys(a.account, bucket+"/"+prefix) {
		data, _ := a.w.get(a.account, bucketKey)
		out.Contents = append(out.Contents, s3types.Object{
			Key: aws.String(strings.TrimPrefix(bucketKey, bucket+"/")), ETag: aws.String(etagOf(data)), Size: aws.Int64(int64(len(data))),
		})
	}
	return out, nil
}

func (a acct) DeleteObjects(_ context.Context, in *s3.DeleteObjectsInput, _ ...func(*s3.Options)) (*s3.DeleteObjectsOutput, error) {
	bucket := aws.ToString(in.Bucket)
	if err := a.check("DeleteObjects", fmt.Sprintf("%s (%d keys)", bucket, len(in.Delete.Objects))); err != nil {
		return nil, err
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	for _, id := range in.Delete.Objects {
		delete(a.w.objects[a.account], bucket+"/"+aws.ToString(id.Key))
	}
	return &s3.DeleteObjectsOutput{}, nil
}

func (a acct) CreateMultipartUpload(_ context.Context, in *s3.CreateMultipartUploadInput, _ ...func(*s3.Options)) (*s3.CreateMultipartUploadOutput, error) {
	target := aws.ToString(in.Bucket) + "/" + aws.ToString(in.Key)
	if err := a.check("CreateMultipartUpload", target); err != nil {
		return nil, err
	}
	a.w.recordType(target, in.ContentType)
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	id := fmt.Sprintf("up-%d", len(a.w.uploads)+1)
	a.w.uploads[id] = &pendingUpload{account: a.account, key: target, parts: map[int32][]byte{}}
	return &s3.CreateMultipartUploadOutput{UploadId: aws.String(id)}, nil
}

func (a acct) UploadPart(_ context.Context, in *s3.UploadPartInput, _ ...func(*s3.Options)) (*s3.UploadPartOutput, error) {
	data, err := io.ReadAll(in.Body)
	if err != nil {
		return nil, err
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	a.w.uploads[aws.ToString(in.UploadId)].parts[aws.ToInt32(in.PartNumber)] = data
	return &s3.UploadPartOutput{ETag: aws.String("part")}, nil
}

func (a acct) CompleteMultipartUpload(_ context.Context, in *s3.CompleteMultipartUploadInput, _ ...func(*s3.Options)) (*s3.CompleteMultipartUploadOutput, error) {
	a.w.mu.Lock()
	up := a.w.uploads[aws.ToString(in.UploadId)]
	var all []byte
	for _, part := range in.MultipartUpload.Parts {
		all = append(all, up.parts[aws.ToInt32(part.PartNumber)]...)
	}
	delete(a.w.uploads, aws.ToString(in.UploadId))
	a.w.mu.Unlock()
	a.w.put(up.account, up.key, all)
	a.w.mu.Lock()
	a.w.calls = append(a.w.calls, up.account+" CompleteMultipartUpload "+up.key)
	a.w.mu.Unlock()
	return &s3.CompleteMultipartUploadOutput{}, nil
}

func (a acct) AbortMultipartUpload(_ context.Context, in *s3.AbortMultipartUploadInput, _ ...func(*s3.Options)) (*s3.AbortMultipartUploadOutput, error) {
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	delete(a.w.uploads, aws.ToString(in.UploadId))
	return &s3.AbortMultipartUploadOutput{}, nil
}

// smithyAPIError is an API error with a code and an HTTP status.
type smithyAPIError struct {
	code   string
	status int
}

func (e *smithyAPIError) Error() string        { return e.code + ": secret detail" }
func (e *smithyAPIError) ErrorCode() string    { return e.code }
func (e *smithyAPIError) ErrorMessage() string { return "secret detail" }
func (e *smithyAPIError) ErrorFault() int      { return 0 }
func (e *smithyAPIError) HTTPStatusCode() int  { return e.status }

// ---- the fixture ----

type fixture struct {
	t     *testing.T
	world *world
	env   *runnertest.Env
	plan  manifest.StepPlan
	step  spec.Step
	// sessions are the (account, region) pairs credentials were asked for.
	asked []string
	limit workspace.Limits
	// noRegion makes the bucket region lookup find nothing.
	noRegion bool
	// pinResult, when set, is what the producing step of a put recorded, instead of what the workspace holds.
	pinResult []byte
	// try is which try of a retried step the leg is on; 0 is the first.
	try int
}

func newFixture(t *testing.T, plan manifest.StepPlan) *fixture {
	t.Helper()
	plan.Name, plan.Use = "the-step", "s3-action"
	return &fixture{t: t, world: newWorld(), env: &runnertest.Env{Attempt: 1}, plan: plan, step: spec.Step{Name: "the-step", Use: "s3-action", Do: plan.Do}}
}

func (f *fixture) workspace() *workspace.Workspace {
	return workspace.New(acct{f.world, runIdentity, ""}, workspaceBkt, "pre/", runNumber, "web", f.limit, workspace.WithPartSize(1024))
}

func (f *fixture) run() queue.Outcome {
	f.t.Helper()
	raw, err := json.Marshal(manifest.Manifest{ID: "m1", RunID: runNumber, AWSAccount: envAccount, Services: []manifest.Service{{Name: "web", Group: "g", Steps: []manifest.StepPlan{f.plan}}}})
	if err != nil {
		f.t.Fatal(err)
	}
	steps := []spec.Step{f.step}
	if f.plan.Do == "put" {
		// A put reads what an earlier step of its group kept: build keeps the path and recorded what it held.
		reader := f.step
		reader.From, reader.Group = f.plan.From, "g"
		reader.Needs = []spec.Need{{Step: "build", Scope: "service"}}
		steps = []spec.Step{{Name: "build", Use: "run-code", Group: "g", Keep: []string{f.plan.From}}, reader}
		if f.env.LegResults == nil {
			f.env.LegResults = map[string][]byte{}
		}
		if f.pinResult != nil {
			f.env.LegResults["build/web"] = f.pinResult
		} else if entry, err := f.workspace().Stat(context.Background(), f.plan.From); err == nil {
			kept := []map[string]any{{"path": f.plan.From, "kind": string(entry.Kind), "etag": entry.ETag, "size": entry.Size}}
			f.env.LegResults["build/web"], _ = json.Marshal(map[string]any{"kept_outputs": kept})
		}
	}
	snapshot, _ := json.Marshal(spec.Job{ID: "job", Steps: steps})
	task := queue.Claimed{
		Leg:  store.Leg{ID: legNumber, RunID: runNumber, Kind: "step", Service: "web", Attempt: f.env.Attempt, Try: f.try},
		Run:  store.Run{ID: runNumber, AWSAccount: envAccount, Manifest: raw, JobSnapshot: snapshot},
		Step: &store.RunStep{Name: "the-step", Use: "s3-action"},
	}
	d := Deps{
		AWS: func(_ context.Context, account, region, session string) (aws.Config, error) {
			f.asked = append(f.asked, account)
			if !strings.HasPrefix(session, "yumdrake-runner-run-") {
				f.t.Errorf("session %q", session)
			}
			return awsx.BindBucketOwner(aws.Config{AppID: account, Region: region}, account), nil
		},
		S3: func(cfg aws.Config) workspace.S3 { return acct{f.world, cfg.AppID, awsx.BucketOwnerOf(cfg)} },
		BucketRegion: func(context.Context, string) string {
			if f.noRegion {
				return ""
			}
			return "eu-west-1"
		},
		Workspace: WorkspaceDeps{Client: acct{f.world, runIdentity, ""}, Bucket: workspaceBkt, Prefix: "pre/", Limits: f.limit, PartSize: 1024},
	}
	return New(d).Execute(context.Background(), f.env, task)
}

func (f *fixture) want(out queue.Outcome, state string) {
	f.t.Helper()
	if out.State != state {
		f.t.Fatalf("outcome = %q %q (%s), want %q\n%s", out.State, out.FailureShort, out.FailureDetail, state, f.log())
	}
}

func (f *fixture) log() string {
	var b strings.Builder
	for _, l := range f.env.Lines() {
		b.WriteString(l.Level + ": " + l.Text + "\n")
	}
	return b.String()
}

func (f *fixture) noRawText(out queue.Outcome) {
	f.t.Helper()
	if all := out.FailureShort + out.FailureDetail + f.log(); strings.Contains(all, "secret detail") {
		f.t.Errorf("an AWS message leaked:\n%s %s\n%s", out.FailureShort, out.FailureDetail, f.log())
	}
}

func pinOne(key string, data []byte) *manifest.PinnedSource {
	return &manifest.PinnedSource{Count: 1, TotalSize: int64(len(data)), Objects: []manifest.PinnedObject{{Key: key, ETag: etagOf(data), Size: int64(len(data))}}}
}

// ---- get ----

func getPlan() manifest.StepPlan {
	return manifest.StepPlan{Do: "get", From: "s3://builds/1.2.3/site.zip", FromAccount: srcAccount, To: "in/site.zip"}
}

func TestGetCopiesOneObjectIntoTheWorkspaceWithTheSourceAccount(t *testing.T) {
	data := []byte("zip-bytes")
	plan := getPlan()
	plan.Source = pinOne("1.2.3/site.zip", data)
	f := newFixture(t, plan)
	f.world.put(srcAccount, "builds/1.2.3/site.zip", data)
	out := f.run()
	f.want(out, "succeeded")
	r, err := f.workspace().ReadFile(context.Background(), "in/site.zip")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(r)
	if string(got) != "zip-bytes" {
		t.Errorf("workspace holds %q", got)
	}
	if len(f.asked) != 1 || f.asked[0] != srcAccount {
		t.Errorf("credentials asked for %v, want only the source account", f.asked)
	}
	for _, call := range f.world.callsBy(envAccount) {
		t.Errorf("the environment's account made a call: %s", call)
	}
}

func TestARetriedGetCopiesTheObjectAgainAfterAFailedTry(t *testing.T) {
	data := []byte("zip-bytes")
	plan := getPlan()
	plan.Source = pinOne("1.2.3/site.zip", data)
	f := newFixture(t, plan)
	f.world.put(srcAccount, "builds/1.2.3/site.zip", []byte("still being uploaded"))
	f.want(f.run(), "failed")
	f.world.put(srcAccount, "builds/1.2.3/site.zip", data)
	f.env, f.try = &runnertest.Env{Attempt: 1}, 2
	f.want(f.run(), "succeeded")
	r, err := f.workspace().ReadFile(context.Background(), "in/site.zip")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := io.ReadAll(r); string(got) != "zip-bytes" {
		t.Errorf("workspace holds %q", got)
	}
}

func TestGetOfAnObjectThatChangedSincePlanningFails(t *testing.T) {
	plan := getPlan()
	plan.Source = pinOne("1.2.3/site.zip", []byte("planned"))
	f := newFixture(t, plan)
	f.world.put(srcAccount, "builds/1.2.3/site.zip", []byte("replaced afterwards"))
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "changed since planning") {
		t.Errorf("failure = %q", out.FailureShort)
	}
	if _, err := f.workspace().Stat(context.Background(), "in/site.zip"); err == nil {
		t.Error("a changed object must not reach the workspace")
	}
	f.noRawText(out)
}

func TestGetOfAPrefixStoresOneFolderEntryAndChecksTheListing(t *testing.T) {
	plan := getPlan()
	plan.From, plan.To = "s3://builds/1.2.3/", "in"
	f := newFixture(t, plan)
	f.world.put(srcAccount, "builds/1.2.3/index.html", []byte("<html>"))
	f.world.put(srcAccount, "builds/1.2.3/assets/app.js", []byte("js"))
	f.world.put(srcAccount, "builds/1.2.3/assets/", nil) // a folder marker
	f.world.put(srcAccount, "builds/1.2.4/other", []byte("zz"))
	listed, _ := resolve.ListPrefix(context.Background(), acct{f.world, srcAccount, ""}, "builds", "1.2.3/")
	f.plan.Source = resolve.PinPrefix(listed)
	out := f.run()
	f.want(out, "succeeded")

	files := map[string]string{}
	err := f.workspace().ReadFolder(context.Background(), "in", func(name string, size int64, r io.Reader) error {
		data, _ := io.ReadAll(r)
		files[name] = string(data)
		return nil
	})
	if err != nil || len(files) != 2 || files["index.html"] != "<html>" || files["assets/app.js"] != "js" {
		t.Errorf("folder = %v, %v", files, err)
	}
	stored := f.world.keys(runIdentity, workspaceBkt+"/")
	if len(stored) != 1 || !strings.HasSuffix(stored[0], "/dirs/in.tgz") {
		t.Errorf("workspace objects = %v, want one tar.gz", stored)
	}
}

func TestGetOfAPrefixThatGainedAnObjectFails(t *testing.T) {
	plan := getPlan()
	plan.From, plan.To = "s3://builds/1.2.3/", "in"
	f := newFixture(t, plan)
	f.world.put(srcAccount, "builds/1.2.3/a", []byte("a"))
	listed, _ := resolve.ListPrefix(context.Background(), acct{f.world, srcAccount, ""}, "builds", "1.2.3/")
	f.plan.Source = resolve.PinPrefix(listed)
	f.world.put(srcAccount, "builds/1.2.3/b", []byte("b")) // appeared after planning
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "changed since planning") {
		t.Errorf("failure = %q", out.FailureShort)
	}
}

func TestGetRefusedByTheBucketFails(t *testing.T) {
	plan := getPlan()
	plan.Source = pinOne("1.2.3/site.zip", []byte("x"))
	f := newFixture(t, plan)
	f.world.put(srcAccount, "builds/1.2.3/site.zip", []byte("x"))
	f.world.fail[" GetObject builds/"] = refusal(403)
	out := f.run()
	f.want(out, "failed")
	f.noRawText(out)
}

func TestAKeyThatCannotBeAWorkspaceNameFailsTheGet(t *testing.T) {
	plan := getPlan()
	plan.From, plan.To = "s3://builds/x/", "in"
	f := newFixture(t, plan)
	f.world.put(srcAccount, "builds/x/../../escape", []byte("e"))
	listed, _ := resolve.ListPrefix(context.Background(), acct{f.world, srcAccount, ""}, "builds", "x/")
	f.plan.Source = resolve.PinPrefix(listed)
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "cannot be kept in the workspace") || !strings.Contains(out.FailureShort, "unsafe archive entry") {
		t.Errorf("failure = %q", out.FailureShort)
	}
}

// ---- put ----

func putPlan(to string) manifest.StepPlan {
	return manifest.StepPlan{Do: "put", From: "out/site.zip", To: to, ToAccount: dstAccount}
}

func TestPutWritesAFileWithTheDestinationAccount(t *testing.T) {
	f := newFixture(t, putPlan("s3://site-bucket/releases/site.zip"))
	if _, err := f.workspace().WriteFile(context.Background(), "out/site.zip", strings.NewReader("payload")); err != nil {
		t.Fatal(err)
	}
	f.want(f.run(), "succeeded")
	if got, ok := f.world.get(dstAccount, "site-bucket/releases/site.zip"); !ok || string(got) != "payload" {
		t.Errorf("destination holds %q (found %v)", got, ok)
	}
	for _, call := range f.world.callsBy(envAccount) {
		t.Errorf("the environment's account made a call: %s", call)
	}
	for _, call := range f.world.callsBy(srcAccount) {
		t.Errorf("the source account made a call: %s", call)
	}
}

// The operation records the objects a put stored, as S3 answered, so a job the
// run starts later can hold its own plan to them.
func TestPutRecordsTheObjectsItStoredInItsOperation(t *testing.T) {
	plan := putPlan("s3://site-bucket/live/")
	plan.From = "out"
	f := newFixture(t, plan)
	err := f.workspace().WriteFolder(context.Background(), "out", func(w *workspace.FolderWriter) error {
		if err := w.Add("index.html", 3, strings.NewReader("<h>")); err != nil {
			return err
		}
		return w.Add("a/b.js", 2, strings.NewReader("js"))
	})
	if err != nil {
		t.Fatal(err)
	}
	f.want(f.run(), "succeeded")
	ops := f.env.OpsSnapshot()
	if len(ops) != 1 || ops[0].State != "done" {
		t.Fatalf("ops = %+v", ops)
	}
	var recorded Result
	if err := json.Unmarshal(ops[0].Result, &recorded); err != nil || !recorded.WrittenComplete || len(recorded.Written) != 2 {
		t.Fatalf("operation result = %s (%v)", ops[0].Result, err)
	}
	got := map[string]manifest.WrittenObject{}
	for _, object := range recorded.Written {
		got[object.Key] = object
	}
	if o := got["live/index.html"]; o.Bucket != "site-bucket" || o.ETag != `"etag-<h>"` || o.Size != 3 {
		t.Errorf("index.html = %+v", o)
	}
	if o := got["live/a/b.js"]; o.ETag != `"etag-js"` || o.Size != 2 {
		t.Errorf("a/b.js = %+v", o)
	}
}

func TestPutOfAFileToAPrefixKeepsItsName(t *testing.T) {
	f := newFixture(t, putPlan("s3://site-bucket/releases/"))
	_, _ = f.workspace().WriteFile(context.Background(), "out/site.zip", strings.NewReader("payload"))
	f.want(f.run(), "succeeded")
	if _, ok := f.world.get(dstAccount, "site-bucket/releases/site.zip"); !ok {
		t.Errorf("objects: %v", f.world.keys(dstAccount, ""))
	}
}

func TestPutOfAFolderNeedsADestinationEndingInASlashAndWritesEveryFile(t *testing.T) {
	plan := putPlan("s3://site-bucket/live/")
	plan.From = "out"
	f := newFixture(t, plan)
	err := f.workspace().WriteFolder(context.Background(), "out", func(w *workspace.FolderWriter) error {
		if err := w.Add("index.html", 3, strings.NewReader("<h>")); err != nil {
			return err
		}
		return w.Add("a/b.js", 2, strings.NewReader("js"))
	})
	if err != nil {
		t.Fatal(err)
	}
	f.want(f.run(), "succeeded")
	if got := f.world.keys(dstAccount, "site-bucket/"); strings.Join(got, ",") != "site-bucket/live/a/b.js,site-bucket/live/index.html" {
		t.Errorf("destination objects = %v", got)
	}

	bad := newFixture(t, putPlan("s3://site-bucket/live"))
	bad.plan.From = "out"
	_ = bad.workspace().WriteFolder(context.Background(), "out", func(w *workspace.FolderWriter) error { return w.Add("x", 1, strings.NewReader("x")) })
	out := bad.run()
	bad.want(out, "failed")
	if !strings.Contains(out.FailureShort, "ending in /") {
		t.Errorf("failure = %q", out.FailureShort)
	}
}

func TestPutOfAPathThatVanishedAfterTheProducerFinishedFails(t *testing.T) {
	f := newFixture(t, putPlan("s3://site-bucket/x"))
	f.pinResult = []byte(`{"kept_outputs":[{"path":"out/site.zip","kind":"file","etag":"\"abc\"","size":3}]}`)
	out := f.run()
	f.want(out, "failed")
	if out.FailureShort != "the workspace entry out/site.zip changed after the step that made it finished" {
		t.Errorf("failure = %q", out.FailureShort)
	}
}

func TestPutOfAFileSwappedAfterTheProducerFinishedIsRefusedBeforeAnyChange(t *testing.T) {
	f := newFixture(t, putPlan("s3://site-bucket/x"))
	ctx := context.Background()
	_, _ = f.workspace().WriteFile(ctx, "out/site.zip", strings.NewReader("payload"))
	entry, err := f.workspace().Stat(ctx, "out/site.zip")
	if err != nil {
		t.Fatal(err)
	}
	f.pinResult, _ = json.Marshal(map[string]any{"kept_outputs": []map[string]any{{"path": "out/site.zip", "kind": "file", "etag": entry.ETag, "size": entry.Size}}})
	_, _ = f.workspace().WriteFile(ctx, "out/site.zip", strings.NewReader("evil!!!")) // same size, other bytes
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "changed after the step that made it finished") {
		t.Errorf("failure = %q", out.FailureShort)
	}
	if keys := f.world.keys(dstAccount, ""); len(keys) != 0 {
		t.Errorf("something was written: %v", keys)
	}
}

func TestPutOfAnUnpinnedPathFromAnOlderRunAsksToRunAgain(t *testing.T) {
	f := newFixture(t, putPlan("s3://site-bucket/x"))
	_, _ = f.workspace().WriteFile(context.Background(), "out/site.zip", strings.NewReader("payload"))
	f.pinResult = []byte(`{"kept":["out/site.zip"]}`)
	out := f.run()
	f.want(out, "failed")
	if out.FailureShort != "cannot verify out/site.zip: run the job again" {
		t.Errorf("failure = %q", out.FailureShort)
	}
}

func TestGetRecordsWhatItWroteToTheWorkspace(t *testing.T) {
	plan := getPlan()
	plan.Source = pinOne("1.2.3/site.zip", []byte("payload"))
	f := newFixture(t, plan)
	f.world.put(srcAccount, "builds/1.2.3/site.zip", []byte("payload"))
	out := f.run()
	f.want(out, "succeeded")
	var res struct {
		Kept []struct {
			Path, Kind, ETag string
			Size             int64
		} `json:"kept_outputs"`
	}
	if err := json.Unmarshal(out.Result, &res); err != nil || len(res.Kept) != 1 {
		t.Fatalf("result = %s (%v)", out.Result, err)
	}
	entry, _ := f.workspace().Stat(context.Background(), plan.To)
	if got := res.Kept[0]; got.Path != plan.To || got.Kind != "file" || got.ETag != entry.ETag || got.Size != 7 {
		t.Errorf("kept_outputs = %+v, workspace holds %+v", got, entry)
	}
}

func TestPutRefusedIsFailedAndNeverRepeated(t *testing.T) {
	f := newFixture(t, putPlan("s3://site-bucket/x"))
	_, _ = f.workspace().WriteFile(context.Background(), "out/site.zip", strings.NewReader("p"))
	f.world.fail[dstAccount+" PutObject"] = refusal(403)
	out := f.run()
	f.want(out, "failed")
	f.noRawText(out)
	if ops := f.env.OpsSnapshot(); len(ops) != 1 || ops[0].State != "failed" || ops[0].Name != "put-objects" {
		t.Errorf("ops = %+v", ops)
	}
}

func TestPutWhoseReplyDroppedIsUnknown(t *testing.T) {
	f := newFixture(t, putPlan("s3://site-bucket/x"))
	_, _ = f.workspace().WriteFile(context.Background(), "out/site.zip", strings.NewReader("p"))
	f.world.fail[dstAccount+" PutObject"] = errDropped
	out := f.run()
	f.want(out, "unknown")
	f.noRawText(out)
}

func TestPutAfterAnInterruptedAttemptIsDoneAgainUnderARetryKey(t *testing.T) {
	f := newFixture(t, putPlan("s3://site-bucket/x"))
	_, _ = f.workspace().WriteFile(context.Background(), "out/site.zip", strings.NewReader("final"))
	f.world.put(dstAccount, "site-bucket/x", []byte("half-written by the first attempt"))
	f.env.Attempt = 2
	f.env.PresetOps = []store.Op{{ID: 1, Seq: 1, Name: "put-objects", Key: "put-objects:900", State: "intended"}}
	f.want(f.run(), "succeeded")
	if got, _ := f.world.get(dstAccount, "site-bucket/x"); string(got) != "final" {
		t.Errorf("destination holds %q after the retry", got)
	}
	if keys := f.env.DoKeys(); len(keys) != 2 || keys[1] != "put-objects:900:retry-2" {
		t.Errorf("do keys = %v", keys)
	}
}

func TestLargePutGoesUpAsMultipart(t *testing.T) {
	f := newFixture(t, putPlan("s3://site-bucket/big"))
	big := bytes.Repeat([]byte("0123456789"), 400) // 4000 bytes, 1024-byte parts
	_, _ = f.workspace().WriteFile(context.Background(), "out/site.zip", bytes.NewReader(big))
	f.want(f.run(), "succeeded")
	if got, _ := f.world.get(dstAccount, "site-bucket/big"); !bytes.Equal(got, big) {
		t.Error("the multipart copy differs")
	}
	multipart := 0
	for _, call := range f.world.callsBy(dstAccount) {
		if strings.Contains(call, "CompleteMultipartUpload") {
			multipart++
		}
	}
	if multipart != 1 {
		t.Errorf("multipart uploads = %d", multipart)
	}
}

// ---- delete ----

// deletePlan is the plan of a delete that saw exactly the given keys (bucket keys).
func deletePlan(target string, max int, keys ...string) manifest.StepPlan {
	objects := make([]manifest.PinnedObject, len(keys))
	for i, key := range keys {
		objects[i] = manifest.PinnedObject{Key: key, Size: 1}
	}
	return manifest.StepPlan{Do: "delete", Target: target, Account: dstAccount, MaxObjects: max, Matched: resolve.PinMatched(objects)}
}

func TestDeleteOfAPrefixRemovesOnlyThatPrefixWithTheAccountsCredential(t *testing.T) {
	f := newFixture(t, deletePlan("s3://site-bucket/old/", 10, "old/a", "old/b/c"))
	f.world.put(dstAccount, "site-bucket/old/a", []byte("1"))
	f.world.put(dstAccount, "site-bucket/old/b/c", []byte("2"))
	f.world.put(dstAccount, "site-bucket/older/keep", []byte("3"))
	f.world.put(dstAccount, "site-bucket/index.html", []byte("4"))
	f.world.put(envAccount, "site-bucket/old/a", []byte("not ours"))
	f.want(f.run(), "succeeded")
	if got := f.world.keys(dstAccount, "site-bucket/"); strings.Join(got, ",") != "site-bucket/index.html,site-bucket/older/keep" {
		t.Errorf("left %v", got)
	}
	if got := f.world.keys(envAccount, ""); len(got) != 1 {
		t.Errorf("the environment's account lost objects: %v", got)
	}
}

func TestDeleteOfOneKeyKeepsLongerKeys(t *testing.T) {
	f := newFixture(t, deletePlan("s3://site-bucket/index.html", 10, "index.html"))
	f.world.put(dstAccount, "site-bucket/index.html", []byte("1"))
	f.world.put(dstAccount, "site-bucket/index.html.map", []byte("2"))
	f.want(f.run(), "succeeded")
	if got := f.world.keys(dstAccount, "site-bucket/"); strings.Join(got, ",") != "site-bucket/index.html.map" {
		t.Errorf("left %v", got)
	}
}

func TestDeleteRefusesMoreThanMaxObjectsBeforeDeletingAnything(t *testing.T) {
	f := newFixture(t, deletePlan("s3://site-bucket/old/", 2, "old/a", "old/b"))
	for _, k := range []string{"a", "b", "c"} {
		f.world.put(dstAccount, "site-bucket/old/"+k, []byte(k))
	}
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "max_objects") || len(f.world.keys(dstAccount, "site-bucket/old/")) != 3 {
		t.Errorf("failure %q, objects %v", out.FailureShort, f.world.keys(dstAccount, ""))
	}
	for _, call := range f.world.callsBy(dstAccount) {
		if strings.Contains(call, "DeleteObjects") {
			t.Errorf("deleted although too many matched: %s", call)
		}
	}
}

func TestDeleteRefusesMoreObjectsThanThePlanShowed(t *testing.T) {
	f := newFixture(t, deletePlan("s3://site-bucket/old/", 10, "old/a"))
	f.world.put(dstAccount, "site-bucket/old/a", []byte("a"))
	f.world.put(dstAccount, "site-bucket/old/b", []byte("b"))
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "changed since planning") || len(f.world.keys(dstAccount, "site-bucket/old/")) != 2 {
		t.Errorf("failure %q", out.FailureShort)
	}
}

func TestDeleteAfterAnInterruptedAttemptFinishesWhatIsLeft(t *testing.T) {
	f := newFixture(t, deletePlan("s3://site-bucket/old/", 10, "old/a", "old/b", "old/c"))
	f.world.put(dstAccount, "site-bucket/old/c", []byte("c")) // a and b went in the first attempt
	f.env.Attempt = 2
	f.env.PresetOps = []store.Op{{ID: 1, Seq: 1, Name: "delete-objects", Key: "delete-objects:900", State: "intended"}}
	f.want(f.run(), "succeeded")
	if got := f.world.keys(dstAccount, "site-bucket/old/"); len(got) != 0 {
		t.Errorf("left %v", got)
	}

	// Nothing left: the earlier attempt finished, so nothing is deleted again.
	g := newFixture(t, deletePlan("s3://site-bucket/old/", 10, "old/a", "old/b", "old/c"))
	g.env.Attempt = 2
	g.env.PresetOps = []store.Op{{ID: 1, Seq: 1, Name: "delete-objects", Key: "delete-objects:900", State: "intended"}}
	g.want(g.run(), "succeeded")
	for _, call := range g.world.callsBy(dstAccount) {
		if strings.Contains(call, "DeleteObjects") {
			t.Errorf("deleted again: %s", call)
		}
	}
}

func TestDeleteRefusedIsFailedAndDroppedReplyIsUnknown(t *testing.T) {
	f := newFixture(t, deletePlan("s3://site-bucket/old/", 10, "old/a"))
	f.world.put(dstAccount, "site-bucket/old/a", []byte("a"))
	f.world.fail[dstAccount+" DeleteObjects"] = refusal(403)
	out := f.run()
	f.want(out, "failed")
	f.noRawText(out)

	g := newFixture(t, deletePlan("s3://site-bucket/old/", 10, "old/a"))
	g.world.put(dstAccount, "site-bucket/old/a", []byte("a"))
	g.world.fail[dstAccount+" DeleteObjects"] = errDropped
	out = g.run()
	g.want(out, "unknown")
	g.noRawText(out)
}

func TestAStepWithoutAPlanFailsClearly(t *testing.T) {
	f := newFixture(t, manifest.StepPlan{Do: "get"})
	f.plan.Name = "another-step"
	raw, _ := json.Marshal(manifest.Manifest{ID: "m1", RunID: runNumber, Services: []manifest.Service{{Name: "web"}}})
	task := queue.Claimed{
		Leg: store.Leg{ID: legNumber, RunID: runNumber, Kind: "step", Service: "web"},
		Run: store.Run{ID: runNumber, Manifest: raw}, Step: &store.RunStep{Name: "the-step", Use: "s3-action"},
	}
	out := New(Deps{}).Execute(context.Background(), f.env, task)
	if out.State != "failed" || !strings.Contains(out.FailureShort, "no plan") {
		t.Errorf("outcome = %+v", out)
	}
}

func (a acct) HeadBucket(_ context.Context, in *s3.HeadBucketInput, _ ...func(*s3.Options)) (*s3.HeadBucketOutput, error) {
	if err := a.check("HeadBucket", aws.ToString(in.Bucket)); err != nil {
		return nil, err
	}
	return &s3.HeadBucketOutput{}, nil
}
