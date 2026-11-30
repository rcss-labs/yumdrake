package s3publish

import (
	"context"
	"fmt"
	"os"
	"sort"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/workspace"
)

// uploadAll uploads the files the plan lists: everything that is not a "last"
// file first, in parallel, then the last files one at a time in name order.
// When retry is set the prefix is listed again first and a file that is
// already there with the planned bytes is not uploaded again.
func (l *leg) uploadAll(ctx context.Context, files []fileEntry, plan *savedPlan, retry bool) error {
	planned := make(map[string]bool, len(plan.Uploads))
	for _, upload := range plan.Uploads {
		planned[upload.Key] = true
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
			if file, ok := byKey[object.Key]; ok {
				if sum, plain := etagIsMD5(object.ETag); plain && sum == file.MD5 && object.Size == file.Size {
					done[file.Rel] = true
				}
			}
		}
	}
	var first, last []fileEntry
	for _, file := range files {
		if !planned[file.Rel] || done[file.Rel] {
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
		return l.putFile(ctx, file)
	})
	if err != nil {
		return err
	}
	if len(last) > 0 {
		l.env.Log("info", "Uploading the last files now that everything else is there.")
	}
	for _, file := range last {
		if err := l.putFile(ctx, file); err != nil {
			return err
		}
	}
	return nil
}

// putFile uploads one file with its Content-Type and Cache-Control.
func (l *leg) putFile(ctx context.Context, file fileEntry) error {
	f, err := os.Open(file.Path)
	if err != nil {
		return &localError{err}
	}
	defer func() { _ = f.Close() }()
	key := l.dest.Key + file.Rel
	partSize := l.x.d.Workspace.PartSize
	sent := l.sending()
	defer func() { sent(err) }()
	if file.Size > partSize {
		_, err = workspace.UploadWithHeaders(ctx, l.api, l.dest.Bucket, key, workspace.Headers{ContentType: file.ContentType, CacheControl: file.CacheControl}, f, partSize)
	} else {
		input := &s3.PutObjectInput{Bucket: aws.String(l.dest.Bucket), Key: aws.String(key), Body: f, ContentLength: aws.Int64(file.Size)}
		if file.ContentType != "" {
			input.ContentType = aws.String(file.ContentType)
		}
		if file.CacheControl != "" {
			input.CacheControl = aws.String(file.CacheControl)
		}
		_, err = l.api.PutObject(ctx, input)
	}
	return err
}

// deleteAll removes the keys the plan lists, in batches. A key that is
// already gone is not an error: S3 answers a delete of a missing key with
// success.
func (l *leg) deleteAll(ctx context.Context, keys []string) error {
	for start := 0; start < len(keys); start += deleteBatch {
		batch := keys[start:min(start+deleteBatch, len(keys))]
		ids := make([]s3types.ObjectIdentifier, len(batch))
		for i, key := range batch {
			ids[i] = s3types.ObjectIdentifier{Key: aws.String(key)}
		}
		sent := l.sending()
		out, err := l.api.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: aws.String(l.dest.Bucket), Delete: &s3types.Delete{Objects: ids, Quiet: aws.Bool(true)}})
		sent(err)
		if err != nil {
			return err
		}
		if len(out.Errors) > 0 {
			return fmtMaybe("%d objects were not removed (%s)", len(out.Errors), aws.ToString(out.Errors[0].Code))
		}
	}
	return nil
}

func fmtMaybe(format string, args ...any) error {
	return &maybeAppliedError{text: fmt.Sprintf(format, args...)}
}

type maybeAppliedError struct{ text string }

func (e *maybeAppliedError) Error() string { return e.text }
func (e *maybeAppliedError) Unwrap() error { return runner.ErrMaybeApplied }
