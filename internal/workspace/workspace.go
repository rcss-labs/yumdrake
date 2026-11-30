// Package workspace is the place a run keeps files between steps. It is one S3
// prefix per run and service, in Yumdrake's own account, used with the
// service's own identity:
//
//	<prefix>runs/<run id>/<service>/files/<path>       a file entry: one object
//	<prefix>runs/<run id>/<service>/dirs/<path>.tgz    a folder entry: one tar.gz object
//
// A folder is never stored as one object per file. Archives are read as
// untrusted input: ReadFolder refuses absolute paths, ".." segments, links,
// device files and duplicate paths, and bounds the entry count and the
// unpacked size. Files stream between S3 and the caller; nothing is held in
// memory beyond one multipart part.
package workspace

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

// S3 is the part of the S3 client the workspace uses; *s3.Client satisfies it.
type S3 interface {
	GetObject(ctx context.Context, in *s3.GetObjectInput, opts ...func(*s3.Options)) (*s3.GetObjectOutput, error)
	PutObject(ctx context.Context, in *s3.PutObjectInput, opts ...func(*s3.Options)) (*s3.PutObjectOutput, error)
	HeadObject(ctx context.Context, in *s3.HeadObjectInput, opts ...func(*s3.Options)) (*s3.HeadObjectOutput, error)
	ListObjectsV2(ctx context.Context, in *s3.ListObjectsV2Input, opts ...func(*s3.Options)) (*s3.ListObjectsV2Output, error)
	DeleteObjects(ctx context.Context, in *s3.DeleteObjectsInput, opts ...func(*s3.Options)) (*s3.DeleteObjectsOutput, error)
	CreateMultipartUpload(ctx context.Context, in *s3.CreateMultipartUploadInput, opts ...func(*s3.Options)) (*s3.CreateMultipartUploadOutput, error)
	UploadPart(ctx context.Context, in *s3.UploadPartInput, opts ...func(*s3.Options)) (*s3.UploadPartOutput, error)
	CompleteMultipartUpload(ctx context.Context, in *s3.CompleteMultipartUploadInput, opts ...func(*s3.Options)) (*s3.CompleteMultipartUploadOutput, error)
	AbortMultipartUpload(ctx context.Context, in *s3.AbortMultipartUploadInput, opts ...func(*s3.Options)) (*s3.AbortMultipartUploadOutput, error)
}

// Limits bound what unpacking one folder entry may produce.
type Limits struct {
	MaxUnpackedBytes int64
	MaxEntries       int
}

// Default limits, the same as the configuration's defaults.
const (
	DefaultMaxUnpackedBytes = 2 << 30
	DefaultMaxEntries       = 100000
)

// Kind says whether an entry is a file or a folder.
type Kind string

// The two kinds of entry.
const (
	File   Kind = "file"
	Folder Kind = "folder"
)

// Workspace is the workspace of one service of one run.
type Workspace struct {
	client   S3
	bucket   string
	prefix   string // ends with "/"
	limits   Limits
	partSize int64
}

// Option changes a Workspace.
type Option func(*Workspace)

// WithPartSize sets the multipart part size; only tests use a size below 5 MiB.
func WithPartSize(n int64) Option { return func(w *Workspace) { w.partSize = n } }

// RunPrefix is the prefix of everything a run keeps: <prefix>runs/<run id>/.
// configPrefix is YUMDRAKE_WORKSPACE_PREFIX.
func RunPrefix(configPrefix string, runID int64) string {
	return configPrefix + "runs/" + strconv.FormatInt(runID, 10) + "/"
}

// New returns the workspace of service in run runID.
func New(client S3, bucket, configPrefix string, runID int64, service string, limits Limits, options ...Option) *Workspace {
	if limits.MaxUnpackedBytes <= 0 {
		limits.MaxUnpackedBytes = DefaultMaxUnpackedBytes
	}
	if limits.MaxEntries <= 0 {
		limits.MaxEntries = DefaultMaxEntries
	}
	w := &Workspace{
		client: client, bucket: bucket, prefix: RunPrefix(configPrefix, runID) + service + "/",
		limits: limits, partSize: defaultPartSize,
	}
	for _, option := range options {
		option(w)
	}
	return w
}

// Bucket and Prefix say where the workspace is.
func (w *Workspace) Bucket() string { return w.bucket }

// Prefix is the key prefix of the workspace, ending with "/".
func (w *Workspace) Prefix() string { return w.prefix }

// FileKey is the object key of a file entry.
func (w *Workspace) FileKey(entry string) string { return w.prefix + "files/" + entry }

// FolderKey is the object key of a folder entry.
func (w *Workspace) FolderKey(entry string) string { return w.prefix + "dirs/" + entry + ".tgz" }

// ErrNotWritten says no step put the path in the workspace.
type ErrNotWritten struct{ Path string }

func (e *ErrNotWritten) Error() string { return fmt.Sprintf("nothing put %s in the workspace", e.Path) }

// Entry is one thing in the workspace.
type Entry struct {
	Path string
	Kind Kind
	Size int64 // the stored size: a folder's is its archive's
	// ETag, VersionID and LastModified identify the stored object. Stat and
	// StatKind fill them (ETag as S3 gives it, quotes included; VersionID only
	// on a versioned bucket); List does not.
	ETag         string
	VersionID    string
	LastModified time.Time
}

// Stat finds an entry by path: a file entry first, then a folder entry. A path
// no step wrote gives *ErrNotWritten.
func (w *Workspace) Stat(ctx context.Context, entry string) (Entry, error) {
	for _, kind := range []Kind{File, Folder} {
		found, err := w.StatKind(ctx, entry, kind)
		var missing *ErrNotWritten
		if errors.As(err, &missing) {
			continue
		}
		return found, err
	}
	return Entry{}, &ErrNotWritten{Path: entry}
}

// StatKind looks at one kind of entry only: a path can hold a file entry and a
// folder entry at the same time when a task wrote one over the other. A kind
// that is not there gives *ErrNotWritten.
func (w *Workspace) StatKind(ctx context.Context, entry string, kind Kind) (Entry, error) {
	if err := spec.ValidWorkspacePath(entry); err != nil {
		return Entry{}, fmt.Errorf("workspace path %q: %w", entry, err)
	}
	key := w.FileKey(entry)
	if kind == Folder {
		key = w.FolderKey(entry)
	}
	out, err := w.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(w.bucket), Key: aws.String(key)})
	if isMissing(err) {
		return Entry{}, &ErrNotWritten{Path: entry}
	}
	if err != nil {
		return Entry{}, fmt.Errorf("workspace: head %s: %w", key, err)
	}
	return Entry{
		Path: entry, Kind: kind, Size: aws.ToInt64(out.ContentLength),
		ETag: aws.ToString(out.ETag), VersionID: aws.ToString(out.VersionId), LastModified: aws.ToTime(out.LastModified),
	}, nil
}

// RemoveKind deletes one kind of entry; one that is not there is not an error.
func (w *Workspace) RemoveKind(ctx context.Context, entry string, kind Kind) error {
	if err := spec.ValidWorkspacePath(entry); err != nil {
		return fmt.Errorf("workspace path %q: %w", entry, err)
	}
	if kind == Folder {
		return w.remove(ctx, w.FolderKey(entry))
	}
	return w.remove(ctx, w.FileKey(entry))
}

// List lists every entry of the workspace, sorted by key.
func (w *Workspace) List(ctx context.Context) ([]Entry, error) {
	var entries []Entry
	var token *string
	for {
		out, err := w.client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(w.bucket), Prefix: aws.String(w.prefix), ContinuationToken: token})
		if err != nil {
			return nil, fmt.Errorf("workspace: list: %w", err)
		}
		for _, object := range out.Contents {
			key := strings.TrimPrefix(aws.ToString(object.Key), w.prefix)
			switch {
			case strings.HasPrefix(key, "files/"):
				entries = append(entries, Entry{Path: strings.TrimPrefix(key, "files/"), Kind: File, Size: aws.ToInt64(object.Size)})
			case strings.HasPrefix(key, "dirs/") && strings.HasSuffix(key, ".tgz"):
				entries = append(entries, Entry{Path: strings.TrimSuffix(strings.TrimPrefix(key, "dirs/"), ".tgz"), Kind: Folder, Size: aws.ToInt64(object.Size)})
			}
		}
		if !aws.ToBool(out.IsTruncated) || out.NextContinuationToken == nil {
			return entries, nil
		}
		token = out.NextContinuationToken
	}
}

// WriteFile stores r as the file entry; a later write of the same path
// replaces it, and so does it replace a folder entry of that path: once the
// file is stored the folder is removed, so the path holds one entry.
func (w *Workspace) WriteFile(ctx context.Context, entry string, r io.Reader) (int64, error) {
	if err := spec.ValidWorkspacePath(entry); err != nil {
		return 0, fmt.Errorf("workspace path %q: %w", entry, err)
	}
	n, err := w.upload(ctx, w.FileKey(entry), r)
	if err != nil {
		return 0, err
	}
	if err := w.remove(ctx, w.FolderKey(entry)); err != nil {
		return 0, err
	}
	return n, nil
}

// remove deletes the object at key; a missing one is not an error.
func (w *Workspace) remove(ctx context.Context, key string) error {
	out, err := w.client.DeleteObjects(ctx, &s3.DeleteObjectsInput{
		Bucket: aws.String(w.bucket), Delete: &s3types.Delete{Objects: []s3types.ObjectIdentifier{{Key: aws.String(key)}}, Quiet: aws.Bool(true)},
	})
	if err != nil {
		return fmt.Errorf("workspace: remove %s: %w", key, err)
	}
	if len(out.Errors) > 0 {
		return fmt.Errorf("workspace: remove %s: %s", key, aws.ToString(out.Errors[0].Code))
	}
	return nil
}

// ReadFile opens a file entry. The caller closes it.
func (w *Workspace) ReadFile(ctx context.Context, entry string) (io.ReadCloser, error) {
	if err := spec.ValidWorkspacePath(entry); err != nil {
		return nil, fmt.Errorf("workspace path %q: %w", entry, err)
	}
	return w.open(ctx, w.FileKey(entry), entry)
}

// At names one stored object by identity: an entry read "at" it is refused
// when the object is any other.
type At struct {
	ETag      string // as S3 gives it, quotes included
	VersionID string // only on a versioned bucket
}

// ErrChanged says an entry is not the object a read was pinned to.
type ErrChanged struct{ Path string }

func (e *ErrChanged) Error() string {
	return "the workspace entry " + e.Path + " changed after the step that made it finished"
}

// ReadFileAt is ReadFile, conditional on the stored object being at: the GET
// carries If-Match (and the version), so S3 itself refuses a replaced object.
// A refused read is *ErrChanged.
func (w *Workspace) ReadFileAt(ctx context.Context, entry string, at At) (io.ReadCloser, error) {
	if err := spec.ValidWorkspacePath(entry); err != nil {
		return nil, fmt.Errorf("workspace path %q: %w", entry, err)
	}
	return w.openAt(ctx, w.FileKey(entry), entry, &at)
}

// ReadFolderAt is ReadFolder, conditional like ReadFileAt.
func (w *Workspace) ReadFolderAt(ctx context.Context, entry string, at At, visit func(name string, size int64, r io.Reader) error) error {
	if err := spec.ValidWorkspacePath(entry); err != nil {
		return fmt.Errorf("workspace path %q: %w", entry, err)
	}
	body, err := w.openAt(ctx, w.FolderKey(entry), entry, &at)
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	return Unpack(body, w.limits, visit)
}

func (w *Workspace) open(ctx context.Context, key, entry string) (io.ReadCloser, error) {
	return w.openAt(ctx, key, entry, nil)
}

func (w *Workspace) openAt(ctx context.Context, key, entry string, at *At) (io.ReadCloser, error) {
	input := &s3.GetObjectInput{Bucket: aws.String(w.bucket), Key: aws.String(key)}
	if at != nil {
		input.IfMatch = aws.String(at.ETag)
		if at.VersionID != "" {
			input.VersionId = aws.String(at.VersionID)
		}
	}
	out, err := w.client.GetObject(ctx, input)
	if at != nil && (isMissing(err) || isPreconditionFailed(err)) {
		return nil, &ErrChanged{Path: entry}
	}
	if isMissing(err) {
		return nil, &ErrNotWritten{Path: entry}
	}
	if err != nil {
		return nil, fmt.Errorf("workspace: get %s: %w", key, err)
	}
	return out.Body, nil
}

// DeleteRun removes everything a run kept, for every service, and returns how
// many objects it deleted. It is called when the run reaches a final state.
func DeleteRun(ctx context.Context, client S3, bucket, configPrefix string, runID int64) (int, error) {
	prefix := RunPrefix(configPrefix, runID)
	deleted := 0
	for {
		page, err := client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(bucket), Prefix: aws.String(prefix), MaxKeys: aws.Int32(1000)})
		if err != nil {
			return deleted, fmt.Errorf("workspace: list %s: %w", prefix, err)
		}
		if len(page.Contents) == 0 {
			return deleted, nil
		}
		ids := make([]s3types.ObjectIdentifier, len(page.Contents))
		for i, object := range page.Contents {
			ids[i] = s3types.ObjectIdentifier{Key: object.Key}
		}
		out, err := client.DeleteObjects(ctx, &s3.DeleteObjectsInput{
			Bucket: aws.String(bucket), Delete: &s3types.Delete{Objects: ids, Quiet: aws.Bool(true)},
		})
		if err != nil {
			return deleted, fmt.Errorf("workspace: delete under %s: %w", prefix, err)
		}
		if len(out.Errors) > 0 {
			return deleted, fmt.Errorf("workspace: %d objects under %s could not be deleted (first: %s)", len(out.Errors), prefix, aws.ToString(out.Errors[0].Code))
		}
		deleted += len(ids)
	}
}

func isPreconditionFailed(err error) bool {
	var coded interface{ ErrorCode() string }
	if errors.As(err, &coded) && (coded.ErrorCode() == "PreconditionFailed" || coded.ErrorCode() == "NoSuchVersion") {
		return true
	}
	var status interface{ HTTPStatusCode() int }
	return errors.As(err, &status) && status.HTTPStatusCode() == 412
}

func isMissing(err error) bool {
	if err == nil {
		return false
	}
	var noKey *s3types.NoSuchKey
	var notFound *s3types.NotFound
	if errors.As(err, &noKey) || errors.As(err, &notFound) {
		return true
	}
	var coded interface{ ErrorCode() string }
	if errors.As(err, &coded) {
		return coded.ErrorCode() == "NoSuchKey" || coded.ErrorCode() == "NotFound"
	}
	return false
}
