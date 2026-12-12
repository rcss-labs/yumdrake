// Package s3publish is the "s3-publish" step: it makes a destination S3 prefix
// hold exactly the files of a workspace folder, uploading what is new or
// changed (the "last" files, by default the HTML, after everything else, so a
// visitor never gets a page that points at assets not yet there), and then
// removing what the new tree does not have.
//
// Before the first change the objects that will be overwritten or deleted are
// written into one tar.gz in the artifact store together with the keys the
// publish adds (see archive.go), and the plan (what to upload, what to delete)
// is saved there and checkpointed. A later attempt reuses that plan: it never
// works the plan out again from a half-published prefix, uploads the same
// files again (same bytes, same keys) and deletes only keys the plan lists.
// Nothing here ever deletes or overwrites a live object that is not in the
// archive.
//
// The folder is unpacked once to a temporary directory on the runner's disk
// (bounded by the workspace limits and removed on every exit path): uploads
// run in parallel and a file is hashed once, which a stream cannot give
// without holding contents in memory. Neither file contents nor AWS error
// messages are logged; failures carry the AWS error code and request id.
//
// IAM actions called with the destination account's deployment role:
// s3:ListBucket, s3:GetObject (to archive), s3:PutObject, s3:DeleteObject and
// the multipart actions. The workspace and the artifact store are used with
// the runner's own identity.
package s3publish

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/rcss-labs/yumdrake/internal/artifacts"
	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/pin"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/steps/sitediff"
	"github.com/rcss-labs/yumdrake/internal/workspace"
)

// Operation names. Neither is "update-service" or "put-config": a restore of a
// publish is its own action, not the restore of those two.
const (
	opUpload = "publish-objects"
	opPrune  = "prune-objects"

	sessionPrefix   = "yumdrake-runner-run-"
	deleteBatch     = 1000
	defaultTimeout  = 30 * time.Minute
	defaultParallel = 8
	largeUploads    = 2 // files that go up in parts hold a part-sized buffer each
	headCalls       = 16
	maxKeyBytes     = 1024 // S3's limit on the length of a key
)

// WorkspaceDeps is the run workspace as the runner uses it.
type WorkspaceDeps struct {
	// Client is the runner's own identity's S3 client.
	Client workspace.S3
	Bucket string
	Prefix string
	Limits workspace.Limits
	// PartSize is the multipart part size, and the size above which a file goes
	// up in parts; 0 means 16 MiB. Tests lower it.
	PartSize int64
}

// Deps are what the executor needs from the outside.
type Deps struct {
	// AWS returns an SDK configuration with the deployment credentials of an account.
	AWS func(ctx context.Context, accountID, region, session string) (aws.Config, error)
	// S3 builds an S3 client over a configuration; nil means the SDK client,
	// path-style when Options points at an emulator.
	S3      func(cfg aws.Config) workspace.S3
	Options awsx.Options
	// BucketRegion learns a bucket's region; nil means awsx.BucketRegion.
	BucketRegion func(ctx context.Context, bucket string) string
	Workspace    WorkspaceDeps
	// Artifacts keeps the previous state and the plan, as for config copies.
	Artifacts artifacts.FileStore
	// TempDir is where the folder is unpacked; "" means os.TempDir().
	TempDir string
	// Parallel is how many files go up at once; default 8.
	Parallel int
	// DefaultTimeout bounds a leg whose step has no timeout; default 30m.
	DefaultTimeout time.Duration
	// Now is the clock; nil means time.Now. The timeout counts from the first
	// start of the step, which the checkpoint keeps.
	Now func() time.Time
}

// Result is the leg's result. Stage 4's restore reads Archive.
type Result struct {
	Bucket    string `json:"bucket"`
	Prefix    string `json:"prefix"`
	Uploaded  int    `json:"uploaded"`
	Unchanged int    `json:"unchanged"`
	Deleted   int    `json:"deleted"`
	// LeftAlone is set by a restore: the files it did not touch because
	// something else changed them since.
	LeftAlone int `json:"left_alone,omitempty"`
	// Bytes is what was uploaded.
	Bytes   int64       `json:"bytes"`
	Archive *ArchiveRef `json:"archive,omitempty"`
}

// ArchiveRef says where the previous state of the prefix is kept.
type ArchiveRef struct {
	Key     string `json:"key"`
	SHA256  string `json:"sha256"`
	Bytes   int64  `json:"bytes"`
	Objects int    `json:"objects"`
	Added   int    `json:"added"`
	// PlanKey and PlanSHA256 name the saved plan (the files uploaded and deleted).
	PlanKey    string `json:"plan_key"`
	PlanSHA256 string `json:"plan_sha256"`
}

type executor struct{ d Deps }

// New returns the "s3-publish" executor.
func New(d Deps) runner.Executor {
	return &executor{d: d.withDefaults()}
}

// withDefaults fills in what a caller left out.
func (d Deps) withDefaults() Deps {
	if d.S3 == nil {
		options := d.Options
		d.S3 = func(cfg aws.Config) workspace.S3 {
			return s3.NewFromConfig(cfg, func(o *s3.Options) { o.UsePathStyle = options.UsePathStyleS3() })
		}
	}
	if d.BucketRegion == nil {
		options := d.Options
		d.BucketRegion = func(ctx context.Context, bucket string) string { return awsx.BucketRegion(ctx, options, bucket) }
	}
	if d.DefaultTimeout <= 0 {
		d.DefaultTimeout = defaultTimeout
	}
	if d.Parallel <= 0 {
		d.Parallel = defaultParallel
	}
	if d.Workspace.PartSize <= 0 {
		d.Workspace.PartSize = 16 << 20
	}
	return d
}

// leg is one execution of the step for one service.
type leg struct {
	x    *executor
	ctx  context.Context
	env  runner.Env
	task queue.Claimed
	plan manifest.StepPlan
	dest spec.S3Location
	api  workspace.S3
	ws   *workspace.Workspace
	// started is when the step first started (kept in the checkpoint).
	started time.Time
	// at is the identity of the folder the producing step confirmed; it is read at that.
	at   workspace.At
	step string
	// changed is set once anything at the destination may have changed: an
	// earlier attempt's change, or an upload or delete that went through here.
	changed atomic.Bool
	// pending counts uploads and deletes that were sent and not yet answered
	// or answered other than with a definite refusal: each of them may have
	// reached S3, even when its reply was lost to a cancel.
	pending atomic.Int64
	// cancelNoted keeps the "finishing anyway" line to one.
	cancelNoted bool
	// restoring is set for a restore-publish step.
	restoring bool
}

// maybeChanged reports whether anything at the destination may have changed.
func (l *leg) maybeChanged() bool { return l.changed.Load() || l.pending.Load() > 0 }

// sending is called right before a request that can change an object goes
// out; the returned func says how it ended. Only a definite refusal (an HTTP
// 4xx answer) shows that nothing happened.
func (l *leg) sending() func(err error) {
	l.pending.Add(1)
	return func(err error) {
		if err != nil && isRefusal(err) {
			l.pending.Add(-1)
			return
		}
		if err == nil {
			l.pending.Add(-1)
			l.changed.Store(true)
		}
	}
}

func end(state, short, detail string) queue.Outcome {
	return queue.Outcome{State: state, FailureShort: short, FailureDetail: detail}
}

// fail ends the leg: failed when nothing at the destination can have changed,
// unknown when it may have (a failed leg releases the run's locks).
func (l *leg) fail(short, detail string) queue.Outcome {
	if l.maybeChanged() {
		l.env.Log("error", "It is not known how far the publish went: "+short+".")
		return end("unknown", short, detail)
	}
	return end("failed", short, detail)
}

// Execute runs the step for one service.
func (x *executor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	l := newLeg(x.d, env, task)
	ctx, cancel, out := l.begin(ctx)
	if out != nil {
		return *out
	}
	defer cancel()
	w := x.d.Workspace
	l.ws = workspace.New(w.Client, w.Bucket, w.Prefix, task.Run.ID, task.Leg.Service, w.Limits, workspace.WithPartSize(w.PartSize))
	entry, at, err := pin.Verify(ctx, env, l.ws, task.Run, l.step, task.Leg.Service, l.plan.From)
	if err != nil {
		return l.workspaceFailed("reading "+l.plan.From, err)
	}
	l.at = at
	if entry.Kind != workspace.Folder {
		return l.fail(l.plan.From+" is a file, not a folder", "s3-publish publishes a folder of the workspace")
	}
	if out := l.connect(ctx); out != nil {
		return *out
	}
	dir, out := l.tempDir()
	if out != nil {
		return *out
	}
	defer func() { _ = os.RemoveAll(dir) }()
	return l.publish(dir)
}

func newLeg(d Deps, env runner.Env, task queue.Claimed) *leg {
	l := &leg{x: &executor{d: d}, env: env, task: task}
	if task.Step != nil {
		l.step = task.Step.Name
	}
	return l
}

// begin is what a publish and a restore start the same way: it finds the
// step's plan and destination, learns from the operations whether an earlier
// attempt changed anything, keeps the time the step first started and checks
// for a cancel. The returned context carries the step's timeout.
func (l *leg) begin(ctx context.Context) (context.Context, context.CancelFunc, *queue.Outcome) {
	x, env, task := l.x, l.env, l.task
	stop := func(o queue.Outcome) (context.Context, context.CancelFunc, *queue.Outcome) {
		return ctx, func() {}, &o
	}
	var m manifest.Manifest
	if json.Unmarshal(task.Run.Manifest, &m) != nil {
		env.Log("error", "The run's manifest could not be read.")
		return stop(end("failed", "the run's manifest could not be read", ""))
	}
	found := false
	for _, service := range m.Services {
		if service.Name != task.Leg.Service {
			continue
		}
		for _, plan := range service.Steps {
			if plan.Name == l.step {
				l.plan, found = plan, true
			}
		}
	}
	if !found {
		env.Log("error", "The run's plan has nothing for this step and service.")
		return stop(end("failed", "the run's plan has no plan for this step and service", ""))
	}
	if l.plan.Unreadable {
		env.Log("error", "The plan could not read what this step works on.")
		return stop(end("failed", "the plan could not read what this step works on", "see the plan's failed checks"))
	}
	dest, err := spec.ParseS3Location(l.plan.To)
	if err != nil || !strings.HasSuffix(dest.Key, "/") || dest.Key == "/" {
		return stop(end("failed", "the plan's destination is not usable", "a publish needs a key prefix ending in /"))
	}
	l.dest = dest

	timeout := x.d.DefaultTimeout
	if task.Step != nil && task.Step.Timeout > 0 {
		timeout = task.Step.Timeout
	}
	ops, err := env.Ops(ctx)
	if err != nil {
		env.Log("error", "The leg's earlier operations could not be read.")
		return stop(end("unknown", "could not read the leg's earlier operations", resolve.ErrorDetail("reading operations", err)))
	}
	for _, op := range ops {
		if op.Name == opUpload || op.Name == opPrune {
			l.changed.Store(true)
		}
	}
	// The timeout counts from the first start of the step, which the checkpoint
	// keeps: a takeover does not get a fresh one.
	var first checkpoint
	resumed, err := env.Resume(&first)
	if err != nil {
		env.Log("error", "The checkpoint of an earlier attempt cannot be read.")
		return stop(l.fail("the checkpoint of an earlier attempt cannot be read", resolve.ErrorDetail("reading the checkpoint", err)))
	}
	now := time.Now
	if x.d.Now != nil {
		now = x.d.Now
	}
	l.started = first.Started
	if l.started.IsZero() {
		l.started = now()
		if !resumed {
			if err := env.Checkpoint(ctx, checkpoint{Started: l.started}); err != nil {
				env.Log("error", "Progress could not be saved.")
				return stop(l.fail("could not save progress", resolve.ErrorDetail("saving progress", err)))
			}
		}
	}
	remaining := l.started.Add(timeout).Sub(now())
	if remaining <= 0 {
		env.Log("error", "The step's timeout has passed since it first started.")
		return stop(l.fail("the step's timeout of "+timeout.String()+" has passed since it first started", ""))
	}
	ctx, cancel := context.WithTimeout(ctx, remaining)
	l.ctx = ctx
	if !l.changed.Load() && env.CancelRequested(ctx) {
		env.Log("warn", "Cancelled before anything was changed.")
		cancel()
		return stop(end("cancelled", "cancelled before anything was changed", ""))
	}
	return ctx, cancel, nil
}

// connect finds the region of the destination bucket and signs in to the
// destination account.
func (l *leg) connect(ctx context.Context) *queue.Outcome {
	region := l.x.d.BucketRegion(ctx, l.dest.Bucket)
	if region == "" {
		l.env.Log("error", "Could not find the region of bucket "+l.dest.Bucket+".")
		out := l.fail("could not find the region of bucket "+l.dest.Bucket, "")
		return &out
	}
	cfg, err := l.x.d.AWS(ctx, l.plan.ToAccount, region, sessionPrefix+strconv.FormatInt(l.task.Run.ID, 10))
	if err != nil {
		l.env.Log("error", "Could not get credentials for account "+l.plan.ToAccount+".")
		out := l.fail("could not get credentials for account "+l.plan.ToAccount, resolve.ErrorDetail("sign-in", err))
		return &out
	}
	l.api = l.x.d.S3(cfg)
	return nil
}

func (l *leg) tempDir() (string, *queue.Outcome) {
	dir, err := os.MkdirTemp(l.x.d.TempDir, "yumdrake-publish-")
	if err != nil {
		l.env.Log("error", "The runner could not make a temporary directory.")
		out := l.fail("the runner could not make a temporary directory", resolve.ErrorDetail("making a directory", err))
		return "", &out
	}
	return dir, nil
}

func (l *leg) workspaceFailed(what string, err error) queue.Outcome {
	var missing *workspace.ErrNotWritten
	var changed *workspace.ErrChanged
	var unverified *pin.ErrCannotVerify
	switch {
	case errors.As(err, &missing), errors.As(err, &changed), errors.As(err, &unverified):
		return l.fail(err.Error(), "")
	case errors.Is(err, workspace.ErrUnsafeEntry), errors.Is(err, workspace.ErrTooLarge), errors.Is(err, workspace.ErrTooManyEntries), errors.Is(err, workspace.ErrCorruptArchive):
		return l.fail(what+" failed: "+err.Error(), "")
	}
	l.env.Log("error", "The workspace could not be used ("+resolve.ErrorCode(err)+").")
	return l.fail(what+" failed", resolve.ErrorDetail("the workspace", err))
}

// checkpoint is what the leg saves before its first change.
type checkpoint struct {
	Archive   ArchiveRef `json:"archive"`
	Uploads   int        `json:"uploads"`
	Unchanged int        `json:"unchanged"`
	Deletes   int        `json:"deletes"`
	Bytes     int64      `json:"bytes"`
	// Started is when the step first started; its timeout counts from then.
	Started time.Time `json:"started,omitempty"`
}

func (l *leg) publish(dir string) queue.Outcome {
	files, total, err := l.unpack(dir)
	if err != nil {
		return l.workspaceFailed("reading "+l.plan.From, err)
	}
	l.env.Log("info", fmt.Sprintf("Read %s (%d bytes) from the workspace folder %s.", sitediff.Plural(len(files), "file", "files"), total, l.plan.From))

	var cp checkpoint
	resumed, err := l.env.Resume(&cp)
	if err != nil {
		l.env.Log("error", "The checkpoint of an earlier attempt cannot be read.")
		return l.fail("the checkpoint of an earlier attempt cannot be read", resolve.ErrorDetail("reading the checkpoint", err))
	}
	var saved *savedPlan
	if resumed && cp.Archive.PlanKey != "" {
		if saved, err = l.loadPlan(cp, files); err != nil {
			l.env.Log("error", "The plan saved by an earlier attempt cannot be used.")
			return l.fail("the plan saved by an earlier attempt cannot be used", err.Error())
		}
		if l.plan.ReplaceAll {
			l.env.Log("info", fmt.Sprintf("Continuing the plan an earlier attempt saved (replace_all): %d to upload, %d to remove.", cp.Uploads, cp.Deletes))
		} else {
			l.env.Log("info", fmt.Sprintf("Continuing the plan an earlier attempt saved: %d to upload, %d unchanged, %d to remove.", cp.Uploads, cp.Unchanged, cp.Deletes))
		}
	} else {
		if l.changed.Load() {
			l.env.Log("error", "An earlier attempt changed the site but its plan was not saved.")
			return l.fail("an earlier attempt changed the site but its plan was not saved", "")
		}
		var out *queue.Outcome
		if saved, cp, out = l.derive(dir, files); out != nil {
			return *out
		}
	}

	if !l.changed.Load() && l.env.CancelRequested(l.ctx) {
		l.env.Log("warn", "Cancelled before anything was changed.")
		return end("cancelled", "cancelled before anything was changed", "")
	}
	l.noteCancel()
	if out := l.change(opUpload, map[string]any{"uploads": cp.Uploads, "archive": cp.Archive.Key, "to": l.plan.To}, func(ctx context.Context, retry bool) error {
		return l.uploadAll(ctx, files, saved, retry)
	}); out != nil {
		return *out
	}
	l.noteCancel()
	if len(saved.Deletes) > 0 {
		if out := l.change(opPrune, map[string]any{"deletes": len(saved.Deletes), "to": l.plan.To}, func(ctx context.Context, _ bool) error {
			return l.deleteAll(ctx, saved.Deletes, saved.DeleteETags)
		}); out != nil {
			return *out
		}
	}
	res := Result{Bucket: l.dest.Bucket, Prefix: l.dest.Key, Uploaded: cp.Uploads, Unchanged: cp.Unchanged, Deleted: cp.Deletes, Bytes: cp.Bytes, Archive: &cp.Archive}
	if l.plan.ReplaceAll {
		l.env.Log("ok", fmt.Sprintf("Published %s to s3://%s/%s (replace_all): %d uploaded (%d bytes), %d removed.",
			l.plan.From, l.dest.Bucket, l.dest.Key, res.Uploaded, res.Bytes, res.Deleted))
	} else {
		l.env.Log("ok", fmt.Sprintf("Published %s to s3://%s/%s: %d uploaded (%d bytes), %d unchanged, %d removed.",
			l.plan.From, l.dest.Bucket, l.dest.Key, res.Uploaded, res.Bytes, res.Unchanged, res.Deleted))
	}
	raw, _ := json.Marshal(res) // plain numbers and strings cannot fail to encode
	return queue.Outcome{State: "succeeded", Result: raw, Outputs: map[string]string{"location": "s3://" + res.Bucket + "/" + res.Prefix}}
}

// noteCancel says once that a cancel does not stop a publish that has begun.
func (l *leg) noteCancel() {
	if l.changed.Load() && !l.cancelNoted && l.env.CancelRequested(l.ctx) {
		l.cancelNoted = true
		l.env.Log("warn", "Cancel requested, but the publish has begun and is finishing: a half-published site is worse than a finished one.")
	}
}

// ---- changes through Env.Do ----

// change makes one change through Env.Do. A 4xx answer before anything went
// out is a definite refusal (failed); anything that may have applied ends the
// leg unknown. After an interrupted attempt the change is simply made again
// under a retry key: uploads and deletes are idempotent, and a retry skips
// the files that are already there.
func (l *leg) change(name string, intent any, call func(ctx context.Context, retry bool) error) *queue.Outcome {
	key := name + ":" + strconv.FormatInt(l.task.Leg.ID, 10)
	var fnErr error
	fnRan, refused := false, false
	run := func(key string, retry bool) error {
		fnRan, refused, fnErr = false, false, nil
		_, err := l.env.Do(l.ctx, name, key, intent, func() (any, error) {
			fnRan = true
			err := call(l.ctx, retry)
			if err == nil {
				return map[string]bool{"ok": true}, nil
			}
			fnErr = err
			var local *localError
			switch {
			case errors.Is(err, runner.ErrMaybeApplied):
				return nil, err
			case l.ctx.Err() != nil:
				return nil, fmt.Errorf("%w: %w", runner.ErrMaybeApplied, err)
			case errors.As(err, &local) && !l.maybeChanged(), isRefusal(err) && !l.maybeChanged():
				refused = true
				return nil, err
			case isRefusal(err), errors.As(err, &local):
				return nil, fmt.Errorf("%w: %w", runner.ErrMaybeApplied, err)
			}
			return nil, fmt.Errorf("%w: no answer: %w", runner.ErrMaybeApplied, err)
		})
		return err
	}

	err := run(key, false)
	if errors.Is(err, runner.ErrAmbiguous) {
		l.changed.Store(true)
		l.env.Log("warn", "An earlier attempt may have done part of this change; doing it again, which is safe.")
		err = run(fmt.Sprintf("%s:retry-%d", key, l.task.Leg.Attempt), true)
	}
	switch {
	case err == nil:
		return nil
	case errors.Is(err, runner.ErrPreviouslyFailed):
		l.env.Log("error", "An earlier attempt's change was refused and is not repeated.")
		out := end("failed", "an earlier attempt's change was refused", "")
		return &out
	case refused && errors.As(fnErr, new(*conflictError)):
		var conflict *conflictError
		_ = errors.As(fnErr, &conflict)
		l.env.Log("error", "The live object changed after it was archived; nothing was changed.")
		out := end("failed", conflict.Error(), "")
		return &out
	case refused:
		var local *localError
		if errors.As(fnErr, &local) {
			l.env.Log("error", "The runner could not read its copy of the folder.")
			out := end("failed", "the runner could not read the unpacked files", resolve.ErrorDetail("reading files", local.err))
			return &out
		}
		code := resolve.ErrorCode(fnErr)
		l.env.Log("error", "S3 refused the change ("+code+"); nothing was changed.")
		out := end("failed", code+" from S3: the change was refused", resolve.ErrorDetail("s3", fnErr))
		return &out
	case !fnRan:
		l.env.Log("error", "The change could not be recorded.")
		out := end("unknown", "could not record the change", resolve.ErrorDetail("recording the change", err))
		return &out
	}
	var conflict *conflictError
	if errors.As(fnErr, &conflict) {
		l.env.Log("error", "A live object changed after it was archived and was not touched; the publish stopped part-way.")
		out := end("unknown", conflict.Error(), "the publish stopped part-way; the objects it did change are in the archive")
		return &out
	}
	l.env.Log("error", "It is not known whether the change went through.")
	out := end("unknown", "could not confirm the change", resolve.ErrorDetail("s3", fnErr))
	return &out
}

// conflictError says the live object is not the one that was archived: some
// writer outside this publish changed it, and the write that was conditional on
// the archived state was refused.
type conflictError struct {
	key string
	err error
	// restoring words the message for a restore step.
	restoring bool
}

func (e *conflictError) Error() string {
	if e.restoring {
		return "the site changed while it was being restored: " + e.key
	}
	return "the site changed while it was being published: " + e.key
}
func (e *conflictError) Unwrap() error { return e.err }

// isPreconditionFailed reports whether err is S3 refusing a condition.
func isPreconditionFailed(err error) bool {
	if statusOf(err) == http.StatusPreconditionFailed {
		return true
	}
	var coded interface{ ErrorCode() string }
	return errors.As(err, &coded) && (coded.ErrorCode() == "PreconditionFailed" || coded.ErrorCode() == "ConditionalRequestConflict")
}

// localError is a failure of the runner's own disk, not of S3.
type localError struct{ err error }

func (e *localError) Error() string { return e.err.Error() }
func (e *localError) Unwrap() error { return e.err }

// isRefusal reports whether err is an HTTP 4xx answer.
func isRefusal(err error) bool {
	status := statusOf(err)
	return status >= 400 && status < 500 && status != http.StatusRequestTimeout
}

func statusOf(err error) int {
	var response *awshttp.ResponseError
	if errors.As(err, &response) {
		return response.HTTPStatusCode()
	}
	var coded interface{ HTTPStatusCode() int }
	if errors.As(err, &coded) {
		return coded.HTTPStatusCode()
	}
	return 0
}

// parallelUploads runs fn over items with at most n at once, and stops handing
// out items after the first error. It returns the first error, after every
// started call has ended.
func parallelUploads[T any](ctx context.Context, n int, items []T, fn func(ctx context.Context, item T) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	var once sync.Once
	var first error
	queue := make(chan T)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for item := range queue {
				if err := fn(ctx, item); err != nil {
					once.Do(func() { first = err; cancel() })
				}
			}
		}()
	}
feed:
	for _, item := range items {
		select {
		case queue <- item:
		case <-ctx.Done():
			break feed
		}
	}
	close(queue)
	wg.Wait()
	return first
}
