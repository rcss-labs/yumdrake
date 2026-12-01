package s3publish

import (
	"context"
	"crypto/md5" //nolint:gosec // see liveHolds
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"sort"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/workspace"
)

// uploadAll uploads the files the plan lists: everything that is not a "last"
// file first, in parallel, then the last files one at a time in name order.
// When retry is set the prefix is listed again first and a file that is
// already there with the planned bytes is not uploaded again.
func (l *leg) uploadAll(ctx context.Context, files []fileEntry, plan *savedPlan, retry bool) error {
	planned := make(map[string]plannedFile, len(plan.Uploads))
	for _, upload := range plan.Uploads {
		planned[upload.Key] = upload
	}
	var done map[string]bool
	if retry {
		live, err := resolve.ListPrefix(ctx, l.api, l.dest.Bucket, l.dest.Key)
		if err != nil {
			return err
		}
		done = make(map[string]bool, len(live))
		byKey := map[string]fileEntry{}
		for _, file := range files {
			byKey[l.dest.Key+file.Rel] = file
		}
		for _, object := range live {
			file, ok := byKey[object.Key]
			if !ok {
				continue
			}
			if headerOnly(planned[file.Rel].ETag, file.MD5) {
				continue // the live bytes say nothing about whether the headers went up: send it again
			}
			if sum, plain := etagIsMD5(object.ETag); plain && sum == file.MD5 && object.Size == file.Size {
				done[file.Rel] = true
				continue
			}
			// An object of another ETag than the archived one may be what an
			// earlier attempt wrote (a multipart or encrypted object has no MD5
			// ETag): read it and compare the bytes. Anything else is somebody
			// else's write, and the conditional upload below will refuse it.
			if want, isPlanned := planned[file.Rel]; isPlanned && object.ETag != want.ETag && object.Size == file.Size {
				same, err := l.liveHolds(ctx, object, file)
				if err != nil {
					return err
				}
				if same {
					done[file.Rel] = true
				}
			}
		}
	}
	var first, last []fileEntry
	for _, file := range files {
		if _, isPlanned := planned[file.Rel]; !isPlanned || done[file.Rel] {
			continue
		}
		if file.Last {
			last = append(last, file)
		} else {
			first = append(first, file)
		}
	}
	sort.Slice(first, func(i, j int) bool { return first[i].Rel < first[j].Rel })
	sort.Slice(last, func(i, j int) bool { return last[i].Rel < last[j].Rel })

	large := make(chan struct{}, largeUploads)
	err := parallelUploads(ctx, l.x.d.Parallel, first, func(ctx context.Context, file fileEntry) error {
		if file.Size > l.x.d.Workspace.PartSize {
			select {
			case large <- struct{}{}:
				defer func() { <-large }()
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return l.putFile(ctx, file, planned[file.Rel])
	})
	if err != nil {
		return err
	}
	if len(last) > 0 {
		l.env.Log("info", "Uploading the last files now that everything else is there.")
	}
	for _, file := range last {
		if err := l.putFile(ctx, file, planned[file.Rel]); err != nil {
			return err
		}
	}
	return nil
}

// headerOnly reports whether an upload only changes headers: the object it
// overwrites (plannedETag, as archived) already holds the bytes (md5, hex) it
// writes. Its ETag is the same before and after, so the live object cannot show
// whether the upload was sent; it is always sent again, which the If-Match on
// the unchanged ETag makes idempotent.
func headerOnly(plannedETag, md5 string) bool {
	sum, plain := etagIsMD5(plannedETag)
	return plain && sum == md5
}

// liveHolds reads a live object (conditional on the ETag the listing showed)
// and says whether it has the bytes of file.
func (l *leg) liveHolds(ctx context.Context, object manifest.PinnedObject, file fileEntry) (bool, error) {
	out, err := l.api.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(l.dest.Bucket), Key: aws.String(object.Key), IfMatch: aws.String(object.ETag)})
	if err != nil {
		if isPreconditionFailed(err) {
			return false, nil // it changed again: not ours
		}
		return false, err
	}
	defer func() { _ = out.Body.Close() }()
	sum := md5.New() //nolint:gosec // compared with the MD5 of the file, not used for security
	n, err := io.Copy(sum, out.Body)
	if err != nil {
		return false, err
	}
	return n == file.Size && hex.EncodeToString(sum.Sum(nil)) == file.MD5, nil
}

// putFile uploads one file with its Content-Type and Cache-Control, on the
// condition that the live object is still the one that was archived (If-Match)
// or that there is none (If-None-Match: *), so nothing nobody archived is ever
// overwritten.
func (l *leg) putFile(ctx context.Context, file fileEntry, planned plannedFile) error {
	f, err := os.Open(file.Path)
	if err != nil {
		return &localError{err}
	}
	defer func() { _ = f.Close() }()
	key := l.dest.Key + file.Rel
	partSize := l.x.d.Workspace.PartSize
	sent := l.sending()
	defer func() { sent(err) }()
	headers := workspace.Headers{ContentType: file.ContentType, CacheControl: file.CacheControl}
	if planned.ETag != "" {
		headers.IfMatch = planned.ETag
	} else {
		headers.IfNoneMatch = "*"
	}
	if file.Size > partSize {
		_, err = workspace.UploadWithHeaders(ctx, l.api, l.dest.Bucket, key, headers, f, partSize)
	} else {
		input := &s3.PutObjectInput{Bucket: aws.String(l.dest.Bucket), Key: aws.String(key), Body: f, ContentLength: aws.Int64(file.Size)}
		if file.ContentType != "" {
			input.ContentType = aws.String(file.ContentType)
		}
		if file.CacheControl != "" {
			input.CacheControl = aws.String(file.CacheControl)
		}
		if headers.IfMatch != "" {
			input.IfMatch = aws.String(headers.IfMatch)
		} else {
			input.IfNoneMatch = aws.String(headers.IfNoneMatch)
		}
		_, err = l.api.PutObject(ctx, input)
	}
	if err != nil && isPreconditionFailed(err) {
		return &conflictError{key: key, err: err}
	}
	return err
}

// deleteAll removes the keys the plan lists, in batches. A key that is
// already gone is not an error: S3 answers a delete of a missing key with
// success.
func (l *leg) deleteAll(ctx context.Context, keys []string, etags map[string]string) error {
	for start := 0; start < len(keys); start += deleteBatch {
		batch := keys[start:min(start+deleteBatch, len(keys))]
		ids := make([]s3types.ObjectIdentifier, len(batch))
		for i, key := range batch {
			ids[i] = s3types.ObjectIdentifier{Key: aws.String(key), ETag: aws.String(etags[key])}
		}
		sent := l.sending()
		out, err := l.api.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: aws.String(l.dest.Bucket), Delete: &s3types.Delete{Objects: ids, Quiet: aws.Bool(true)}})
		sent(err)
		if err != nil {
			return err
		}
		var failed []s3types.Error
		for _, e := range out.Errors {
			code, key := aws.ToString(e.Code), aws.ToString(e.Key)
			if code == "NoSuchKey" { // already gone: what the delete wanted
				continue
			}
			// How S3 words a conditional delete of a key an earlier attempt already
			// deleted is not documented, so whatever the key's error says, a key that
			// is no longer there is done, and one that is there is looked at as it is.
			state, err := l.keyState(ctx, key, etags[key])
			if err != nil {
				return fmt.Errorf("%w: %w", runner.ErrMaybeApplied, err)
			}
			switch {
			case state == keyGone:
				continue
			case state == keyOther || code == "PreconditionFailed":
				return fmt.Errorf("%w: %w", runner.ErrMaybeApplied, &conflictError{key: key, restoring: l.restoring})
			}
			failed = append(failed, e)
		}
		if len(failed) > 0 {
			return fmtMaybe("%d objects were not removed (%s)", len(failed), aws.ToString(failed[0].Code))
		}
	}
	return nil
}

type keyStateKind int

const (
	keyGone  keyStateKind = iota // no longer there
	keyOther                     // there, with another ETag than the delete named
	keySame                      // there, with that ETag
)

// keyState asks S3 about a key a delete was refused for.
func (l *leg) keyState(ctx context.Context, key, etag string) (keyStateKind, error) {
	head, err := l.api.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(l.dest.Bucket), Key: aws.String(key)})
	if err != nil {
		if resolve.IsMissing(err) {
			return keyGone, nil
		}
		return keySame, err
	}
	if aws.ToString(head.ETag) != etag {
		return keyOther, nil
	}
	return keySame, nil
}

func fmtMaybe(format string, args ...any) error {
	return &maybeAppliedError{text: fmt.Sprintf(format, args...)}
}

type maybeAppliedError struct{ text string }

func (e *maybeAppliedError) Error() string { return e.text }
func (e *maybeAppliedError) Unwrap() error { return runner.ErrMaybeApplied }
