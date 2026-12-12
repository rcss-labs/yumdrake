package s3publish

import (
	"context"
	"crypto/md5" //nolint:gosec // S3 ETags of plain objects are MD5; this compares with them
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/rcss-labs/yumdrake/internal/artifacts"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/steps/sitediff"
	"github.com/rcss-labs/yumdrake/internal/workspace"
)

// The "restore-publish" step puts a published site back the way the publish
// (or an earlier restore) found it, from the archive and the plan that step
// saved. It is the same discipline as the publish: the plan is worked out
// before the first change, the previous state of everything it will overwrite
// or delete is archived first (so a restore can itself be restored), every
// write names the ETag it saw, and a takeover follows the saved plan only.
//
// A file is put back, or removed, only when the live object is still exactly
// what the source step left there; anything another writer changed since is
// left alone and reported by key.

// restoreExecutor is the "restore-publish" executor.
type restoreExecutor struct{ d Deps }

// NewRestore returns the "restore-publish" executor. It takes the same Deps as
// the publish; the workspace is not used.
func NewRestore(d Deps) runner.Executor { return &restoreExecutor{d: d.withDefaults()} }

// archivedObject is one object of the source archive, unpacked on the runner's disk.
type archivedObject struct {
	meta ObjectMeta
	path string
	md5  string
}

// Execute runs the step for one service.
func (x *restoreExecutor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	l := newLeg(x.d, env, task)
	l.restoring = true
	ctx, cancel, out := l.begin(ctx)
	if out != nil {
		return *out
	}
	defer cancel()
	if l.plan.Restore == nil {
		env.Log("error", "The run's plan does not say which site to restore.")
		return l.fail("the run's plan does not say which site to restore", "")
	}
	if out := l.connect(ctx); out != nil {
		return *out
	}
	dir, out := l.tempDir()
	if out != nil {
		return *out
	}
	defer func() { _ = os.RemoveAll(dir) }()
	return l.restoreSite(dir)
}

// storedCopyProblem words why a stored copy of the source step could not be read.
func storedCopyProblem(what string, err error) string {
	switch {
	case resolve.IsMissing(err):
		return "the saved copy of the previous site has expired or is missing"
	case errors.Is(err, artifacts.ErrCorrupt):
		return "the saved copy of the previous site does not match its checksum"
	case errors.Is(err, artifacts.ErrTooLarge):
		return "the saved copy of the previous site is larger than the store allows"
	}
	return "the saved copy of the previous site could not be read: " + resolve.ErrorDetail(what, err)
}

func (l *leg) restoreSite(dir string) queue.Outcome {
	src := l.plan.Restore
	sourceRun := src.SourceRun
	refuse := func(short, detail string) queue.Outcome {
		l.env.Log("error", short+".")
		return l.fail(short, detail)
	}
	target := "s3://" + l.dest.Bucket + "/" + l.dest.Key
	if src.Bucket != l.dest.Bucket || src.Prefix != l.dest.Key {
		return refuse(fmt.Sprintf("the destination %s is not the one run #%d recorded (s3://%s/%s)", target, sourceRun, src.Bucket, src.Prefix), "")
	}
	if src.ArchiveKey == "" || src.PlanKey == "" {
		return refuse(fmt.Sprintf("run #%d recorded no saved copy of the previous site", sourceRun), "")
	}
	store := l.x.d.Artifacts
	if store == nil {
		return refuse("the runner has no artifact store", "")
	}

	// What the source step did, from its saved plan and archive.
	planBytes, err := store.Get(l.ctx, src.PlanKey, src.PlanSHA256)
	if err != nil {
		return refuse(storedCopyProblem("reading the saved plan", err), "")
	}
	var source sitediff.Plan
	if err := json.Unmarshal(planBytes, &source); err != nil || !sitediff.ReadableVersion(source.Version) {
		return refuse("the saved plan of run #"+fmt.Sprint(sourceRun)+" cannot be read", "")
	}
	objects, err := l.readSourceArchive(dir, src)
	if err != nil {
		return refuse(err.Error(), "")
	}
	l.env.Log("info", fmt.Sprintf("Read the saved copy of the previous site of run #%d: %s.", sourceRun, sitediff.Plural(len(objects), "object", "objects")))

	var cp checkpoint
	resumed, err := l.env.Resume(&cp)
	if err != nil {
		l.env.Log("error", "The checkpoint of an earlier attempt cannot be read.")
		return l.fail("the checkpoint of an earlier attempt cannot be read", resolve.ErrorDetail("reading the checkpoint", err))
	}
	var saved *savedPlan
	if resumed && cp.Archive.PlanKey != "" {
		if saved, err = l.loadRestorePlan(cp, objects); err != nil {
			l.env.Log("error", "The plan saved by an earlier attempt cannot be used.")
			return l.fail("the plan saved by an earlier attempt cannot be used", err.Error())
		}
		l.env.Log("info", fmt.Sprintf("Continuing the plan an earlier attempt saved: %d to put back, %d to remove.", cp.Uploads, cp.Deletes))
	} else {
		if l.changed.Load() {
			l.env.Log("error", "An earlier attempt changed the site but its plan was not saved.")
			return l.fail("an earlier attempt changed the site but its plan was not saved", "")
		}
		var out *queue.Outcome
		if saved, cp, out = l.deriveRestore(dir, source, objects); out != nil {
			return *out
		}
	}

	if !l.changed.Load() && l.env.CancelRequested(l.ctx) {
		l.env.Log("warn", "Cancelled before anything was changed.")
		return end("cancelled", "cancelled before anything was changed", "")
	}
	if len(saved.Uploads) > 0 {
		if out := l.change(opUpload, map[string]any{"put_back": len(saved.Uploads), "archive": cp.Archive.Key, "to": l.plan.To}, func(ctx context.Context, retry bool) error {
			return l.putBackAll(ctx, objects, saved, retry)
		}); out != nil {
			return *out
		}
	}
	if len(saved.Deletes) > 0 {
		if out := l.change(opPrune, map[string]any{"deletes": len(saved.Deletes), "to": l.plan.To}, func(ctx context.Context, _ bool) error {
			return l.deleteAll(ctx, saved.Deletes, saved.DeleteETags)
		}); out != nil {
			return *out
		}
	}
	res := Result{Bucket: l.dest.Bucket, Prefix: l.dest.Key, Uploaded: cp.Uploads, Unchanged: cp.Unchanged, Deleted: cp.Deletes, LeftAlone: len(saved.LeftAlone), Bytes: cp.Bytes, Archive: &cp.Archive}
	l.env.Log("ok", fmt.Sprintf("Restored s3://%s/%s to how run #%d found it: %d put back (%d bytes), %d removed, %d left alone.",
		l.dest.Bucket, l.dest.Key, sourceRun, res.Uploaded, res.Bytes, res.Deleted, res.LeftAlone))
	raw, _ := json.Marshal(res) // plain numbers and strings cannot fail to encode
	return queue.Outcome{State: "succeeded", Result: raw}
}

// readSourceArchive downloads the source archive (checking its SHA-256) and
// unpacks its objects to disk, each with the MD5 of its bytes. The archive's
// own manifest must name the destination the plan pinned; it is never what
// decides the destination.
func (l *leg) readSourceArchive(dir string, src *manifest.RestorePublish) (map[string]*archivedObject, error) {
	archivePath := filepath.Join(dir, "source.tgz")
	if err := l.x.d.Artifacts.GetFile(l.ctx, src.ArchiveKey, src.ArchiveSHA256, archivePath); err != nil {
		return nil, errors.New(storedCopyProblem("reading the saved copy", err))
	}
	f, err := os.Open(archivePath) //nolint:gosec // a file of the run's own temp dir
	if err != nil {
		return nil, errors.New("the saved copy of the previous site could not be read")
	}
	defer func() { _ = f.Close() }()
	objects := map[string]*archivedObject{}
	n := 0
	head, err := ReadArchive(f, func(meta ObjectMeta, data io.Reader) error {
		n++
		if _, dup := objects[meta.Key]; dup || meta.Key == "" || !l.underDestination(l.dest.Key+meta.Key) {
			return fmt.Errorf("%w: a key it holds is outside %s", ErrBadArchive, l.dest.Key)
		}
		path := filepath.Join(dir, fmt.Sprintf("object-%d", n))
		out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // a file of the run's own temp dir
		if err != nil {
			return &localError{err}
		}
		sum := md5.New() //nolint:gosec // see import
		written, err := io.Copy(io.MultiWriter(out, sum), data)
		if closeErr := out.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return &localError{err}
		}
		if written != meta.Size {
			return fmt.Errorf("%w: an object has %d bytes, its description says %d", ErrBadArchive, written, meta.Size)
		}
		objects[meta.Key] = &archivedObject{meta: meta, path: path, md5: hex.EncodeToString(sum.Sum(nil))}
		return nil
	})
	var local *localError
	switch {
	case errors.As(err, &local):
		return nil, errors.New("the runner could not unpack the saved copy: " + resolve.ErrorDetail("writing a file", local.err))
	case err != nil:
		return nil, errors.New("the saved copy of the previous site is not readable")
	case head.Bucket != l.dest.Bucket || head.Prefix != l.dest.Key || head.Account != l.plan.ToAccount:
		return nil, errors.New("the saved copy was made for another destination or account than the plan names")
	}
	return objects, nil
}

// holdsBytes says whether the live object has exactly the bytes with this MD5
// and size: by its ETag when that is an MD5, else by reading it (conditional
// on the ETag the listing showed).
func (l *leg) holdsBytes(object manifest.PinnedObject, md5sum string, size int64) (bool, error) {
	if sum, plain := etagIsMD5(object.ETag); plain {
		return sum == md5sum && object.Size == size, nil
	}
	if object.Size != size {
		return false, nil
	}
	out, err := l.api.GetObject(l.ctx, &s3.GetObjectInput{Bucket: aws.String(l.dest.Bucket), Key: aws.String(object.Key), IfMatch: aws.String(object.ETag)})
	if err != nil {
		if isPreconditionFailed(err) {
			return false, nil // it changed again: not what the source left
		}
		return false, err
	}
	defer func() { _ = out.Body.Close() }()
	sum := md5.New() //nolint:gosec // see import
	n, err := io.Copy(sum, out.Body)
	if err != nil {
		return false, err
	}
	return n == size && hex.EncodeToString(sum.Sum(nil)) == md5sum, nil
}

// deriveRestore works out what to put back and remove from the live prefix,
// guards it, archives what it will change and saves everything, all before
// the first change.
func (l *leg) deriveRestore(dir string, source sitediff.Plan, objects map[string]*archivedObject) (*savedPlan, checkpoint, *queue.Outcome) {
	var cp checkpoint
	sourceRun := l.plan.Restore.SourceRun
	refuse := func(short, detail string) (*savedPlan, checkpoint, *queue.Outcome) {
		l.env.Log("error", short+".")
		out := l.fail(short, detail)
		return nil, cp, &out
	}
	target := "s3://" + l.dest.Bucket + "/" + l.dest.Key
	live, err := resolve.ListPrefix(l.ctx, l.api, l.dest.Bucket, l.dest.Key)
	if errors.Is(err, resolve.ErrTooManyObjects) {
		return refuse(fmt.Sprintf("more than %d objects under %s: refusing to restore over a prefix this size", resolve.MaxListedObjects, target), "")
	}
	if err != nil {
		return refuse("could not list "+target, resolve.ErrorDetail("s3:ListObjectsV2", err))
	}
	liveByKey := make(map[string]manifest.PinnedObject, len(live))
	for _, object := range live {
		liveByKey[object.Key] = object
	}
	l.env.Log("info", fmt.Sprintf("%s holds %s.", target, sitediff.Plural(len(live), "object", "objects")))
	for _, key := range source.Deletes {
		if !l.underDestination(key) || source.DeleteETags[key] == "" {
			return refuse("the saved plan of run #"+fmt.Sprint(sourceRun)+" lists a key it should not", "")
		}
	}
	for _, u := range source.Uploads {
		if !l.underDestination(l.dest.Key + u.Key) {
			return refuse("the saved plan of run #"+fmt.Sprint(sourceRun)+" lists a key it should not", "")
		}
	}
	var holdsErr, headersErr error
	var liveHeaders map[string]sitediff.Headers
	if source.Version >= sitediff.HeadersVersion {
		candidates := make([]string, 0, len(source.Uploads))
		for _, u := range source.Uploads {
			if _, there := liveByKey[l.dest.Key+u.Key]; there {
				candidates = append(candidates, l.dest.Key+u.Key)
			}
		}
		liveHeaders, headersErr = l.liveHeaders(candidates)
	}
	var items []sitediff.Item
	if headersErr == nil {
		items, err = sitediff.Classify(source, l.dest.Key, liveByKey, sourceRun, func(object manifest.PinnedObject, md5sum string, size int64) (bool, error) {
			ok, err := l.holdsBytes(object, md5sum, size)
			holdsErr = err
			return ok, err
		}, func(object manifest.PinnedObject) (sitediff.Headers, error) {
			headers, read := liveHeaders[object.Key]
			if !read {
				headersErr = fmt.Errorf("the headers of %s were not read", object.Key)
				return sitediff.Headers{}, headersErr
			}
			return headers, nil
		})
	}
	if headersErr != nil {
		l.env.Log("error", "The headers of the live files could not be read; nothing was changed.")
		return refuse("could not read the headers of the live files; nothing was changed", resolve.ErrorDetail("s3:HeadObject", headersErr))
	}
	if err != nil {
		l.env.Log("error", "The live files could not be compared; nothing was changed.")
		return refuse("could not compare the live files with what run #"+fmt.Sprint(sourceRun)+" left; nothing was changed", resolve.ErrorDetail("s3:GetObject", holdsErr))
	}
	counts := sitediff.Count(items)
	l.env.Log("info", fmt.Sprintf("%d to put back, %d to remove, %d already as before, %d left alone.", counts.PutBack, counts.Remove, counts.AlreadyBack, counts.LeftAlone))
	shown := 0
	for _, item := range items {
		if item.Action == sitediff.Leave && shown < 20 {
			l.env.Log("warn", fmt.Sprintf("Left alone: %s: %s.", item.Key, item.Reason))
			shown++
		}
	}
	if counts.PutBack+counts.Remove == 0 {
		return refuse(sitediff.Nothing(counts, sourceRun), "")
	}

	plan := &savedPlan{Version: sitediff.HeadersVersion, Unchanged: counts.AlreadyBack, DeleteETags: map[string]string{}}
	var archived []manifest.PinnedObject
	reasons := map[string]string{}
	var added []string
	for _, item := range items {
		full := l.dest.Key + item.Key
		switch item.Action {
		case sitediff.PutBack:
			object, ok := objects[item.Key]
			if !ok {
				return refuse("the saved copy of the previous site does not hold "+item.Key, "")
			}
			planned := plannedFile{Key: item.Key, Size: object.meta.Size, MD5: object.md5, ContentType: object.meta.ContentType, CacheControl: object.meta.CacheControl}
			if item.Live.Key != "" {
				planned.ETag = item.Live.ETag
				archived = append(archived, item.Live)
				reasons[full] = "overwritten"
			} else {
				added = append(added, item.Key)
			}
			plan.Uploads = append(plan.Uploads, planned)
			cp.Bytes += object.meta.Size
		case sitediff.Remove:
			plan.Deletes = append(plan.Deletes, full)
			plan.DeleteETags[full] = item.Live.ETag
			archived = append(archived, item.Live)
			reasons[full] = "deleted"
		case sitediff.Leave:
			plan.LeftAlone = append(plan.LeftAlone, skippedKey{Key: item.Key, Reason: item.Reason})
		}
	}
	sort.Slice(plan.Uploads, func(i, j int) bool { return plan.Uploads[i].Key < plan.Uploads[j].Key })
	sort.Strings(plan.Deletes)
	sort.Strings(added)
	sort.Slice(archived, func(i, j int) bool { return archived[i].Key < archived[j].Key })
	cp.Uploads, cp.Unchanged, cp.Deletes = len(plan.Uploads), plan.Unchanged, len(plan.Deletes)

	archivePath := filepath.Join(dir, "previous.tgz")
	archiveBytes, err := l.writeArchive(archivePath, archived, reasons, added)
	if err != nil {
		l.env.Log("error", "The current state of the site could not be archived; nothing was changed.")
		return refuse("could not save the current state of the site; nothing was changed", archiveDetail(err))
	}
	runID, service := l.task.Run.ID, l.task.Leg.Service
	key, sum, size, err := l.x.d.Artifacts.PutFile(l.ctx, runID, service, ArchiveKind, ArchiveName(l.step), true, archivePath)
	if err != nil {
		l.env.Log("error", "The current state of the site could not be stored; nothing was changed.")
		return refuse("could not save the current state of the site; nothing was changed", resolve.ErrorDetail("storing the archive", err))
	}
	encoded, err := json.Marshal(plan)
	if err != nil { // plain strings and numbers cannot fail to encode
		return refuse("could not save the plan of the restore; nothing was changed", "")
	}
	planKey, planSum, err := l.x.d.Artifacts.Put(l.ctx, runID, service, ArchiveKind, PlanName(l.step), false, encoded)
	if err != nil {
		l.env.Log("error", "The plan could not be stored; nothing was changed.")
		return refuse("could not save the plan of the restore; nothing was changed", resolve.ErrorDetail("storing the plan", err))
	}
	cp.Started = l.started
	cp.Archive = ArchiveRef{Key: key, SHA256: sum, Bytes: size, Objects: len(archived), Added: len(added), PlanKey: planKey, PlanSHA256: planSum}
	if err := l.env.Checkpoint(l.ctx, cp); err != nil {
		return refuse("could not save the plan of the restore; nothing was changed", resolve.ErrorDetail("saving the checkpoint", err))
	}
	l.env.Log("ok", fmt.Sprintf("Saved the current state of the site (%s, %d bytes) and the plan; %s can be removed again.", sitediff.Plural(len(archived), "object", "objects"), archiveBytes, sitediff.Plural(len(added), "restored file", "restored files")))
	return plan, cp, nil
}

// liveHeaders reads the headers of the given full keys, with at most
// headCalls requests at a time.
func (l *leg) liveHeaders(keys []string) (map[string]sitediff.Headers, error) {
	read := make(map[string]sitediff.Headers, len(keys))
	var mu sync.Mutex
	err := parallelUploads(l.ctx, headCalls, keys, func(ctx context.Context, key string) error {
		out, err := l.api.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(l.dest.Bucket), Key: aws.String(key)})
		if err != nil {
			return err
		}
		mu.Lock()
		read[key] = sitediff.Headers{ContentType: aws.ToString(out.ContentType), CacheControl: aws.ToString(out.CacheControl)}
		mu.Unlock()
		return nil
	})
	return read, err
}

// loadRestorePlan reads the plan an earlier attempt saved and checks that the
// source archive still holds exactly what it puts back.
func (l *leg) loadRestorePlan(cp checkpoint, objects map[string]*archivedObject) (*savedPlan, error) {
	data, err := l.x.d.Artifacts.Get(l.ctx, cp.Archive.PlanKey, cp.Archive.PlanSHA256)
	if err != nil {
		if errors.Is(err, artifacts.ErrCorrupt) {
			return nil, errors.New("the saved plan does not match its checksum")
		}
		return nil, errors.New(resolve.ErrorDetail("reading the saved plan", err))
	}
	var plan savedPlan
	if err := json.Unmarshal(data, &plan); err != nil || !sitediff.ReadableVersion(plan.Version) {
		return nil, errors.New("the saved plan cannot be read")
	}
	for _, key := range plan.Deletes {
		if !l.underDestination(key) {
			return nil, fmt.Errorf("the plan lists a key outside %s", l.dest.Key)
		}
		if plan.DeleteETags[key] == "" {
			return nil, errors.New("the plan names no ETag for a key it deletes")
		}
	}
	for _, planned := range plan.Uploads {
		if !l.underDestination(l.dest.Key + planned.Key) {
			return nil, fmt.Errorf("the plan lists a key outside %s", l.dest.Key)
		}
		if object, ok := objects[planned.Key]; !ok || object.md5 != planned.MD5 || object.meta.Size != planned.Size {
			return nil, fmt.Errorf("the saved copy is not the one the plan was made from: %s differs", planned.Key)
		}
	}
	return &plan, nil
}

// putBackAll puts the planned objects back with the headers they had. When
// retry is set the prefix is listed again first and an object that is already
// there with the planned bytes is not put again.
func (l *leg) putBackAll(ctx context.Context, objects map[string]*archivedObject, plan *savedPlan, retry bool) error {
	done := map[string]bool{}
	if retry {
		live, err := resolve.ListPrefix(ctx, l.api, l.dest.Bucket, l.dest.Key)
		if err != nil {
			return err
		}
		planned := make(map[string]plannedFile, len(plan.Uploads))
		for _, u := range plan.Uploads {
			planned[u.Key] = u
		}
		for _, object := range live {
			rel := strings.TrimPrefix(object.Key, l.dest.Key)
			want, isPlanned := planned[rel]
			if !isPlanned || headerOnly(want.ETag, want.MD5) {
				continue // a header-only put back: the live bytes do not show whether it was sent
			}
			if sum, plain := etagIsMD5(object.ETag); plain && sum == want.MD5 && object.Size == want.Size {
				done[rel] = true
			} else if object.ETag != want.ETag && object.Size == want.Size {
				same, err := l.holdsBytes(object, want.MD5, want.Size)
				if err != nil {
					return err
				}
				done[rel] = same
			}
		}
	}
	var todo []plannedFile
	for _, u := range plan.Uploads {
		if !done[u.Key] {
			todo = append(todo, u)
		}
	}
	large := make(chan struct{}, largeUploads)
	return parallelUploads(ctx, l.x.d.Parallel, todo, func(ctx context.Context, u plannedFile) error {
		object := objects[u.Key]
		if object.meta.Size > l.x.d.Workspace.PartSize {
			select {
			case large <- struct{}{}:
				defer func() { <-large }()
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return l.putArchived(ctx, object, u)
	})
}

// putArchived puts one archived object back with its headers, user metadata
// and redirect, on the condition that the live object is still the one that
// was archived for the restore (If-Match) or that there is none.
func (l *leg) putArchived(ctx context.Context, object *archivedObject, planned plannedFile) error {
	f, err := os.Open(object.path)
	if err != nil {
		return &localError{err}
	}
	defer func() { _ = f.Close() }()
	key := l.dest.Key + object.meta.Key
	sent := l.sending()
	defer func() { sent(err) }()
	m := object.meta
	headers := workspace.Headers{
		ContentType: m.ContentType, CacheControl: m.CacheControl, ContentEncoding: m.ContentEncoding, ContentDisposition: m.ContentDisposition,
		ContentLanguage: m.ContentLanguage, Metadata: m.Metadata, WebsiteRedirectLocation: m.WebsiteRedirectLocation,
	}
	if planned.ETag != "" {
		headers.IfMatch = planned.ETag
	} else {
		headers.IfNoneMatch = "*"
	}
	_, err = workspace.UploadWithHeaders(ctx, l.api, l.dest.Bucket, key, headers, f, l.x.d.Workspace.PartSize)
	if err != nil && isPreconditionFailed(err) {
		return &conflictError{key: key, err: err, restoring: true}
	}
	return err
}
