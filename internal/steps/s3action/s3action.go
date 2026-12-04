// Package s3action is the "s3-action" step: get copies S3 objects into the
// run's workspace, put copies workspace files to S3 and delete removes objects.
// Each side is read or written with the deployment credential of the account
// the plan named for it, never the environment's by default or by accident.
//
// get reads what the plan pinned and fails ("changed since planning") when an
// object is not the one the approver saw. put and delete change a bucket, so
// they go through Env.Do under their own operation names: a 4xx answer is a
// definite refusal (failed), a dropped reply leaves the change maybe applied
// (unknown), and after an interrupted attempt put is simply done again (same
// bytes to the same keys) while delete looks at what is left. Failure text
// carries the AWS error code and request id only.
//
// IAM actions called with the source or destination account's deployment role:
// s3:GetObject, s3:ListBucket, s3:PutObject, s3:DeleteObject and the multipart
// actions; the workspace is used with the runner's own identity.
package s3action

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/mimetype"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/pin"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/workspace"
)

// Operation names. Neither is "update-service" or "put-config", so a run that
// only used s3-action is not offered a Restore.
const (
	opPut    = "put-objects"
	opDelete = "delete-objects"

	sessionPrefix  = "yumdrake-runner-run-"
	deleteBatch    = 1000
	defaultTimeout = 30 * time.Minute
)

// WorkspaceDeps is the run workspace as the runner uses it.
type WorkspaceDeps struct {
	// Client is the runner's own identity's S3 client.
	Client workspace.S3
	Bucket string
	Prefix string
	Limits workspace.Limits
	// PartSize is the multipart part size; 0 means the default. Tests lower it.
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
	// DefaultTimeout bounds a leg whose step has no timeout; default 30m.
	DefaultTimeout time.Duration
}

// Result is the leg's result.
type Result struct {
	Objects int   `json:"objects"`
	Bytes   int64 `json:"bytes"`
	// KeptOutputs is, for a get, the workspace entry it wrote as it is stored:
	// the step that reads it later reads only that object (see package pin).
	KeptOutputs []pin.Output `json:"kept_outputs,omitempty"`
	// Written is, for a put, each object it stored as S3 answered (ETag, version
	// id, size), and WrittenComplete says the list is all of them: it is left out,
	// and the flag with it, when more than manifest.MaxPinnedObjects were put. A
	// job the run starts later rebases what it pinned of these objects on it (see
	// the engine's tree state), so it reads what this step wrote and not the object
	// the plan saw.
	Written         []manifest.WrittenObject `json:"written,omitempty"`
	WrittenComplete bool                     `json:"written_complete,omitempty"`
}

type executor struct{ d Deps }

// New returns the "s3-action" executor.
func New(d Deps) runner.Executor {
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
	return &executor{d: d}
}

// leg is one execution of the step for one service.
type leg struct {
	x    *executor
	ctx  context.Context
	env  runner.Env
	task queue.Claimed
	plan manifest.StepPlan
	// retrying is set once an interrupted change is done again under a retry key.
	retrying bool
	// at is the identity of the workspace entry a put reads, as its producing step recorded it.
	at workspace.At
}

func (l *leg) stepName() string {
	if l.task.Step == nil {
		return ""
	}
	return l.task.Step.Name
}

// recordOutput reads back the entry a get just wrote, so a later reader can be held to it.
func (l *leg) recordOutput(ws *workspace.Workspace, kind workspace.Kind) ([]pin.Output, *queue.Outcome) {
	entry, err := ws.StatKind(l.ctx, l.plan.To, kind)
	if err != nil {
		out := l.workspaceFailed("checking "+l.plan.To+" in the workspace", err)
		return nil, &out
	}
	return []pin.Output{{Path: l.plan.To, Kind: string(kind), ETag: entry.ETag, VersionID: entry.VersionID, Size: entry.Size}}, nil
}

// Execute runs the step for one service.
func (x *executor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	l := &leg{x: x, env: env, task: task}
	stepName := ""
	if task.Step != nil {
		stepName = task.Step.Name
	}
	var m manifest.Manifest
	if json.Unmarshal(task.Run.Manifest, &m) != nil {
		env.Log("error", "The run's manifest could not be read.")
		return end("failed", "the run's manifest could not be read", "")
	}
	found := false
	for _, service := range m.Services {
		if service.Name != task.Leg.Service {
			continue
		}
		for _, plan := range service.Steps {
			if plan.Name == stepName {
				l.plan, found = plan, true
			}
		}
	}
	if !found {
		env.Log("error", "The run's plan has nothing for this step and service.")
		return end("failed", "the run's plan has no plan for this step and service", "")
	}
	if l.plan.Unreadable {
		env.Log("error", "The plan could not read what this step works on.")
		return end("failed", "the plan could not read what this step works on", "see the plan's failed checks")
	}

	timeout := x.d.DefaultTimeout
	if task.Step != nil && task.Step.Timeout > 0 {
		timeout = task.Step.Timeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	l.ctx = ctx

	if env.CancelRequested(ctx) {
		ops, err := env.Ops(ctx)
		if err == nil && len(ops) == 0 {
			env.Log("warn", "Cancelled before anything was changed.")
			return end("cancelled", "cancelled before anything was changed", "")
		}
	}
	switch l.plan.Do {
	case "get":
		return l.get()
	case "put":
		return l.put()
	case "delete":
		return l.delete()
	}
	return end("failed", "the plan names no s3-action do", l.plan.Do)
}

func end(state, short, detail string) queue.Outcome {
	return queue.Outcome{State: state, FailureShort: short, FailureDetail: detail}
}

func succeeded(res Result) queue.Outcome {
	raw, _ := json.Marshal(res) // plain numbers cannot fail to encode
	return queue.Outcome{State: "succeeded", Result: raw}
}

// clientFor returns the S3 client of account for bucket, signed in with that
// account's deployment credential.
func (l *leg) clientFor(account, bucket string) (workspace.S3, *queue.Outcome) {
	region := l.x.d.BucketRegion(l.ctx, bucket)
	if region == "" {
		l.env.Log("error", "Could not find the region of bucket "+bucket+".")
		out := end("failed", "could not find the region of bucket "+bucket, "")
		return nil, &out
	}
	cfg, err := l.x.d.AWS(l.ctx, account, region, sessionPrefix+strconv.FormatInt(l.task.Run.ID, 10))
	if err != nil {
		l.env.Log("error", "Could not get credentials for account "+account+".")
		out := end("failed", "could not get credentials for account "+account, resolve.ErrorDetail("sign-in", err))
		return nil, &out
	}
	return l.x.d.S3(cfg), nil
}

func (l *leg) workspace() *workspace.Workspace {
	w := l.x.d.Workspace
	var options []workspace.Option
	if w.PartSize > 0 {
		options = append(options, workspace.WithPartSize(w.PartSize))
	}
	return workspace.New(w.Client, w.Bucket, w.Prefix, l.task.Run.ID, l.task.Leg.Service, w.Limits, options...)
}

// ---- get ----

func (l *leg) get() queue.Outcome {
	source, err := spec.ParseS3Location(l.plan.From)
	if err != nil || l.plan.Source == nil {
		return end("failed", "the plan did not pin the source", "run the plan again")
	}
	api, out := l.clientFor(l.plan.FromAccount, source.Bucket)
	if out != nil {
		return *out
	}
	ws := l.workspace()
	if !l.plan.Source.Prefix {
		return l.getObject(api, ws, source)
	}
	return l.getPrefix(api, ws, source)
}

func (l *leg) getObject(api workspace.S3, ws *workspace.Workspace, source spec.S3Location) queue.Outcome {
	if len(l.plan.Source.Objects) != 1 {
		return end("failed", "the plan pinned no single object", "run the plan again")
	}
	pinned := l.plan.Source.Objects[0]
	body, size, out := l.fetch(api, source.Bucket, pinned)
	if out != nil {
		return *out
	}
	defer func() { _ = body.Close() }()
	written, err := ws.WriteFile(l.ctx, l.plan.To, body)
	if err != nil {
		return l.workspaceFailed("writing "+l.plan.To, err)
	}
	if written != size {
		return end("failed", "the object changed since planning", fmt.Sprintf("%d bytes were read, the plan pinned %d", written, size))
	}
	kept, outcome := l.recordOutput(ws, workspace.File)
	if outcome != nil {
		return *outcome
	}
	l.env.Log("ok", fmt.Sprintf("Copied s3://%s/%s (%d bytes) to the workspace as %s.", source.Bucket, pinned.Key, written, l.plan.To))
	return succeeded(Result{Objects: 1, Bytes: written, KeptOutputs: kept})
}

func (l *leg) getPrefix(api workspace.S3, ws *workspace.Workspace, source spec.S3Location) queue.Outcome {
	listed, err := resolve.ListPrefix(l.ctx, api, source.Bucket, source.Key)
	if err != nil {
		if errors.Is(err, resolve.ErrTooManyObjects) {
			return end("failed", fmt.Sprintf("more than %d objects under %s", resolve.MaxListedObjects, l.plan.From), "")
		}
		return end("failed", "could not list "+l.plan.From, resolve.ErrorDetail("s3:ListObjectsV2", err))
	}
	now := resolve.PinPrefix(listed)
	if now.ListHash != l.plan.Source.ListHash || now.Count != l.plan.Source.Count {
		return end("failed", "the objects changed since planning",
			fmt.Sprintf("%d objects were planned under %s, now there are %d, or some changed", l.plan.Source.Count, l.plan.From, now.Count))
	}
	var objects int
	var total int64
	var outcome *queue.Outcome
	err = ws.WriteFolder(l.ctx, l.plan.To, func(folder *workspace.FolderWriter) error {
		for _, object := range listed {
			if strings.HasSuffix(object.Key, "/") { // a folder marker holds nothing
				continue
			}
			name := strings.TrimPrefix(object.Key, source.Key)
			body, size, out := l.fetch(api, source.Bucket, object)
			if out != nil {
				outcome = out
				return errors.New("fetch failed")
			}
			err := folder.Add(name, size, body)
			_ = body.Close()
			if err != nil {
				return fmt.Errorf("%q cannot be kept in the workspace: %w", object.Key, err)
			}
			objects++
			total += size
		}
		return nil
	})
	if outcome != nil {
		return *outcome
	}
	if err != nil {
		return l.workspaceFailed("keeping "+l.plan.From+" in the workspace", err)
	}
	kept, recorded := l.recordOutput(ws, workspace.Folder)
	if recorded != nil {
		return *recorded
	}
	l.env.Log("ok", fmt.Sprintf("Copied %d objects (%d bytes) from %s to the workspace as the folder %s.", objects, total, l.plan.From, l.plan.To))
	return succeeded(Result{Objects: objects, Bytes: total, KeptOutputs: kept})
}

// fetch opens one pinned object: the read is conditional on the ETag the plan
// saw, so an object replaced in between is refused by S3 itself.
func (l *leg) fetch(api workspace.S3, bucket string, pinned manifest.PinnedObject) (io.ReadCloser, int64, *queue.Outcome) {
	callCtx := l.ctx
	input := &s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String(pinned.Key)}
	if pinned.ETag != "" {
		input.IfMatch = aws.String(pinned.ETag)
	}
	if pinned.VersionID != "" {
		input.VersionId = aws.String(pinned.VersionID)
	}
	got, err := api.GetObject(callCtx, input)
	if err != nil {
		var noKey *s3types.NoSuchKey
		if errors.As(err, &noKey) || resolve.ErrorCode(err) == "PreconditionFailed" || statusOf(err) == http.StatusPreconditionFailed {
			out := end("failed", "the object changed since planning", "s3://"+bucket+"/"+pinned.Key+" is not the object the plan saw")
			return nil, 0, &out
		}
		out := end("failed", "could not read s3://"+bucket+"/"+pinned.Key, resolve.ErrorDetail("s3:GetObject", err))
		return nil, 0, &out
	}
	if size := aws.ToInt64(got.ContentLength); size != pinned.Size {
		_ = got.Body.Close()
		out := end("failed", "the object changed since planning", fmt.Sprintf("s3://%s/%s is %d bytes, the plan pinned %d", bucket, pinned.Key, size, pinned.Size))
		return nil, 0, &out
	}
	return got.Body, pinned.Size, nil
}

func (l *leg) workspaceFailed(what string, err error) queue.Outcome {
	var missing *workspace.ErrNotWritten
	var swapped *workspace.ErrChanged
	var unverified *pin.ErrCannotVerify
	switch {
	case errors.As(err, &missing), errors.As(err, &swapped), errors.As(err, &unverified):
		return end("failed", err.Error(), "")
	case errors.Is(err, workspace.ErrUnsafeEntry), errors.Is(err, workspace.ErrTooLarge), errors.Is(err, workspace.ErrTooManyEntries), errors.Is(err, workspace.ErrCorruptArchive):
		return end("failed", what+" failed: "+err.Error(), "")
	}
	l.env.Log("error", "The workspace could not be used ("+resolve.ErrorCode(err)+").")
	return end("failed", what+" failed", resolve.ErrorDetail("the workspace", err))
}

// ---- put ----

func (l *leg) put() queue.Outcome {
	destination, err := spec.ParseS3Location(l.plan.To)
	if err != nil {
		return end("failed", "the plan's destination is not usable", "")
	}
	ws := l.workspace()
	entry, at, err := pin.Verify(l.ctx, l.env, ws, l.task.Run, l.stepName(), l.task.Leg.Service, l.plan.From)
	if err != nil {
		return l.workspaceFailed("reading "+l.plan.From, err)
	}
	l.at = at
	if entry.Kind == workspace.Folder && destination.Key != "" && !strings.HasSuffix(destination.Key, "/") {
		return end("failed", "a folder needs a destination ending in /", l.plan.To)
	}
	api, out := l.clientFor(l.plan.ToAccount, destination.Bucket)
	if out != nil {
		return *out
	}
	var uploaded Result
	call := func(ctx context.Context) (any, error) {
		uploaded = Result{}
		var err error
		if entry.Kind == workspace.File {
			err = l.putFile(ctx, api, ws, destination, entry.Size, &uploaded)
		} else {
			err = l.putFolder(ctx, api, ws, destination, &uploaded)
		}
		return uploaded, err
	}
	intent := map[string]string{"from": l.plan.From, "to": l.plan.To, "account": l.plan.ToAccount}
	outcome := l.change(opPut, intent, call, func() (done, leftover bool, err error) { return false, true, nil })
	if outcome != nil {
		return *outcome
	}
	l.env.Log("ok", fmt.Sprintf("Copied %s to %s (%d objects, %d bytes).", l.plan.From, l.plan.To, uploaded.Objects, uploaded.Bytes))
	return succeeded(uploaded)
}

func (l *leg) putFile(ctx context.Context, api workspace.S3, ws *workspace.Workspace, destination spec.S3Location, expected int64, res *Result) error {
	key := destination.Key
	if key == "" || strings.HasSuffix(key, "/") {
		key += path.Base(l.plan.From)
	}
	body, err := ws.ReadFileAt(ctx, l.plan.From, l.at)
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	stored, err := workspace.UploadObject(ctx, api, destination.Bucket, key, workspace.Headers{ContentType: mimetype.ForFile(key)}, body, l.partSize())
	n := stored.Size
	res.Objects, res.Bytes = res.Objects+1, res.Bytes+n
	if err == nil {
		res.record(destination.Bucket, key, stored)
	}
	if err == nil && n != expected {
		// Whatever was written is an object of the wrong size: it may be at the destination.
		return fmt.Errorf("%w: %d bytes were read from the workspace, it holds %d", runner.ErrMaybeApplied, n, expected)
	}
	return err
}

func (l *leg) putFolder(ctx context.Context, api workspace.S3, ws *workspace.Workspace, destination spec.S3Location, res *Result) error {
	err := ws.ReadFolderAt(ctx, l.plan.From, l.at, func(name string, _ int64, r io.Reader) error {
		key := destination.Key + name
		stored, err := workspace.UploadObject(ctx, api, destination.Bucket, key, workspace.Headers{ContentType: mimetype.ForFile(key)}, r, l.partSize())
		if err == nil {
			res.Objects, res.Bytes = res.Objects+1, res.Bytes+stored.Size
			res.record(destination.Bucket, key, stored)
		}
		return err
	})
	if err != nil && res.Objects > 0 && isRefusal(err) {
		// Earlier objects went up: a refusal now is a partly applied change.
		return fmt.Errorf("%w: %w", runner.ErrMaybeApplied, err)
	}
	return err
}

// record notes an object a put stored, while the list can still be all of them.
func (r *Result) record(bucket, key string, stored workspace.Uploaded) {
	if r.Objects > manifest.MaxPinnedObjects {
		r.Written, r.WrittenComplete = nil, false
		return
	}
	r.Written = append(r.Written, manifest.WrittenObject{Bucket: bucket, Key: key, ETag: stored.ETag, VersionID: stored.VersionID, Size: stored.Size})
	r.WrittenComplete = true
}

func (l *leg) partSize() int64 {
	if l.x.d.Workspace.PartSize > 0 {
		return l.x.d.Workspace.PartSize
	}
	return 16 << 20
}

// ---- delete ----

func (l *leg) delete() queue.Outcome {
	target, err := spec.ParseS3Location(l.plan.Target)
	if err != nil || target.Key == "" || l.plan.Matched == nil {
		return end("failed", "the plan's target is not usable", "")
	}
	api, out := l.clientFor(l.plan.Account, target.Bucket)
	if out != nil {
		return *out
	}
	matches := func(ctx context.Context) ([]manifest.PinnedObject, error) {
		if strings.HasSuffix(target.Key, "/") {
			return resolve.ListPrefix(ctx, api, target.Bucket, target.Key)
		}
		got, err := api.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(target.Bucket), Key: aws.String(target.Key)})
		if err != nil {
			var notFound *s3types.NotFound
			if errors.As(err, &notFound) || resolve.ErrorCode(err) == "NotFound" {
				return nil, nil
			}
			return nil, err
		}
		return []manifest.PinnedObject{{Key: target.Key, Size: aws.ToInt64(got.ContentLength)}}, nil
	}

	// What may be deleted is fixed before anything is: the first attempt may only
	// delete objects the plan saw, and every later attempt only what the first
	// one checked and saved (objects can disappear, never appear).
	ops, _ := l.env.Ops(l.ctx)
	takeover := len(ops) > 0
	var saved deleteCheckpoint
	resumed, _ := l.env.Resume(&saved)
	current, err := matches(l.ctx)
	if err != nil {
		return end("failed", "could not list "+l.plan.Target, resolve.ErrorDetail("s3:ListObjectsV2", err))
	}
	allowed := saved.Keys
	if !resumed || saved.Keys == nil {
		allowed = l.plan.Matched.Keys
	}
	if err := l.guardDelete(current, takeover, allowed); err != nil {
		var changed *changedError
		if errors.As(err, &changed) {
			return end("failed", changed.short, "nothing was deleted")
		}
		return end("failed", err.Error(), "")
	}
	if !takeover {
		allowed = keysOf(current)
		if err := l.env.Checkpoint(l.ctx, deleteCheckpoint{Keys: allowed}); err != nil {
			return end("failed", "could not save the objects to delete", resolve.ErrorDetail("saving the plan of the delete", err))
		}
	}

	var deleted Result
	call := func(ctx context.Context) (any, error) {
		deleted = Result{}
		now, err := matches(ctx)
		if err != nil {
			return nil, err
		}
		if err := l.guardDelete(now, takeover || l.retrying, allowed); err != nil {
			return nil, err
		}
		return deleted, l.deleteAll(ctx, api, target.Bucket, now, &deleted)
	}
	intent := map[string]any{"target": l.plan.Target, "account": l.plan.Account, "planned": l.plan.Matched.Count}
	reconcile := func() (done, leftover bool, err error) {
		left, err := matches(l.ctx)
		return len(left) == 0, len(left) > 0, err
	}
	if outcome := l.change(opDelete, intent, call, reconcile); outcome != nil {
		return *outcome
	}
	l.env.Log("ok", fmt.Sprintf("Deleted %d objects (%d bytes) from %s.", deleted.Objects, deleted.Bytes, l.plan.Target))
	return succeeded(deleted)
}

// deleteCheckpoint is what a delete saves before it deletes: the keys it
// checked, which no later attempt may exceed.
type deleteCheckpoint struct {
	Keys []string `json:"delete_keys"`
}

// changedError says the objects to delete are not the ones that were planned
// or saved; nothing was deleted.
type changedError struct{ short string }

func (e *changedError) Error() string { return e.short }

func keysOf(objects []manifest.PinnedObject) []string {
	keys := make([]string, len(objects))
	for i, object := range objects {
		keys[i] = object.Key
	}
	sort.Strings(keys)
	return keys
}

// guardDelete checks a fresh listing at the moment of deleting. It must stay
// within max_objects. On the first attempt it may hold only keys the plan saw:
// the planned keys, or for a long list the same hash. On a later attempt it may
// hold only keys of allowed (what the first attempt saved, else the plan's keys).
func (l *leg) guardDelete(fresh []manifest.PinnedObject, later bool, allowed []string) error {
	keys := keysOf(fresh)
	if limit := l.plan.MaxObjects; limit > 0 && len(keys) > limit {
		return &changedError{short: fmt.Sprintf("%d objects match, more than max_objects %d", len(keys), limit)}
	}
	changed := &changedError{short: fmt.Sprintf("the objects under %s changed since planning: %d found, %d planned", l.plan.Target, len(keys), l.plan.Matched.Count)}
	matched := l.plan.Matched
	switch {
	case later:
		if allowed == nil && matched.Count > manifest.MaxPinnedObjects {
			return errors.New("the keys the first attempt checked were not saved, so the objects to delete cannot be verified")
		}
		known := make(map[string]bool, len(allowed))
		for _, key := range allowed {
			known[key] = true
		}
		for _, key := range keys {
			if !known[key] {
				return changed
			}
		}
	case matched.KeysHash == "":
		return errors.New("the plan did not pin the objects to delete: run the plan again")
	case matched.Count > manifest.MaxPinnedObjects:
		if resolve.HashKeys(keys) != matched.KeysHash {
			return changed
		}
	default:
		known := make(map[string]bool, len(matched.Keys))
		for _, key := range matched.Keys {
			known[key] = true
		}
		for _, key := range keys {
			if !known[key] {
				return changed
			}
		}
	}
	return nil
}

func (l *leg) deleteAll(ctx context.Context, api workspace.S3, bucket string, objects []manifest.PinnedObject, res *Result) error {
	for start := 0; start < len(objects); start += deleteBatch {
		batch := objects[start:min(start+deleteBatch, len(objects))]
		ids := make([]s3types.ObjectIdentifier, len(batch))
		for i, object := range batch {
			ids[i] = s3types.ObjectIdentifier{Key: aws.String(object.Key)}
		}
		out, err := api.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: aws.String(bucket), Delete: &s3types.Delete{Objects: ids, Quiet: aws.Bool(true)}})
		if err != nil {
			if res.Objects > 0 && isRefusal(err) {
				// Earlier batches went through: a refusal now is a partial change.
				return fmt.Errorf("%w: %w", runner.ErrMaybeApplied, err)
			}
			return err
		}
		if len(out.Errors) > 0 {
			return fmt.Errorf("%w: %d objects were not deleted (%s)", runner.ErrMaybeApplied, len(out.Errors), aws.ToString(out.Errors[0].Code))
		}
		for _, object := range batch {
			res.Objects++
			res.Bytes += object.Size
		}
	}
	return nil
}

// ---- changes through Env.Do ----

// change makes one change through Env.Do. A 4xx answer is a definite refusal
// and ends the leg failed; anything else that stops the call leaves the change
// maybe applied and ends it unknown. After an interrupted attempt reconcile
// reports whether the change is done already and whether anything is left to
// do; when something is, it is done under a retry key.
func (l *leg) change(name string, intent any, call func(ctx context.Context) (any, error), reconcile func() (done, leftover bool, err error)) *queue.Outcome {
	key := name + ":" + strconv.FormatInt(l.task.Leg.ID, 10)
	var fnErr error
	fnRan, refused := false, false
	var changed *changedError
	run := func(key string) error {
		fnRan, refused, fnErr = false, false, nil
		_, err := l.env.Do(l.ctx, name, key, intent, func() (any, error) {
			fnRan = true
			result, err := call(l.ctx)
			if err != nil {
				fnErr = err
				if errors.As(err, &changed) {
					refused = true // nothing was deleted
					return nil, err
				}
				if isRefusal(err) && !errors.Is(err, runner.ErrMaybeApplied) && l.ctx.Err() == nil {
					refused = true
					return nil, err
				}
				if errors.Is(err, runner.ErrMaybeApplied) {
					return nil, err
				}
				return nil, fmt.Errorf("%w: no answer: %w", runner.ErrMaybeApplied, err)
			}
			return result, nil
		})
		return err
	}

	err := run(key)
	if errors.Is(err, runner.ErrAmbiguous) {
		done, leftover, rerr := reconcile()
		if rerr != nil {
			l.env.Log("error", "An interrupted attempt could not be checked ("+resolve.ErrorCode(rerr)+").")
			out := end("unknown", "could not check an interrupted attempt", resolve.ErrorDetail("checking the interrupted "+name, rerr))
			return &out
		}
		if done && !leftover {
			l.env.Log("ok", "An earlier attempt did the whole change.")
			return nil
		}
		if l.env.CancelRequested(l.ctx) {
			out := end("unknown", "cancelled while an interrupted attempt may have changed things", "")
			return &out
		}
		l.retrying = true
		err = run(fmt.Sprintf("%s:retry-%d", key, l.task.Leg.Attempt))
	}
	switch {
	case err == nil:
		return nil
	case errors.Is(err, runner.ErrPreviouslyFailed):
		l.env.Log("error", "An earlier attempt's change was refused and is not repeated.")
		out := end("failed", "an earlier attempt's change was refused", "")
		return &out
	case refused && changed != nil:
		l.env.Log("error", "The objects to delete changed since planning; nothing was deleted.")
		out := end("failed", changed.short, "nothing was deleted")
		return &out
	case refused:
		code := resolve.ErrorCode(fnErr)
		l.env.Log("error", "S3 refused the change ("+code+").")
		out := end("failed", code+" from S3: the change was refused", resolve.ErrorDetail("s3", fnErr))
		return &out
	case !fnRan:
		l.env.Log("error", "The change could not be recorded.")
		out := end("unknown", "could not record the change", resolve.ErrorDetail("recording the change", err))
		return &out
	}
	// The call ran and its outcome is not known. A failure that only concerns the
	// workspace (nothing was written to S3) is a plain failure.
	var missing *workspace.ErrNotWritten
	if errors.As(fnErr, &missing) {
		out := end("failed", missing.Error(), "")
		return &out
	}
	// The pinned entry was refused when it was opened: nothing was read, so nothing was written.
	var swapped *workspace.ErrChanged
	if errors.As(fnErr, &swapped) && !l.retrying {
		out := end("failed", swapped.Error(), "")
		return &out
	}
	l.env.Log("error", "It is not known whether the change went through.")
	out := end("unknown", "could not confirm the change", resolve.ErrorDetail("s3", fnErr))
	return &out
}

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
