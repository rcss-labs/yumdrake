package s3publish

import (
	"bytes"
	"context"
	"crypto/md5" //nolint:gosec // S3 ETags are MD5; this is a fixture
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

// object is one stored S3 object.
type object struct {
	data                      []byte
	etag                      string
	contentType, cacheControl string
	contentEncoding, language string
	contentDisposition        string
	metadata                  map[string]string
	redirect                  string
}

// world is a set of S3 accounts, each with its own buckets, and the ordered
// record of every call (S3 and artifact store) with the account that made it.
type world struct {
	mu      sync.Mutex
	objects map[string]map[string]object // account -> "bucket/key"
	calls   []string
	// fail makes calls whose "<account> <op> <target>" contains the text answer with the error.
	fail    map[string]error
	uploads map[string]*pendingUpload
	// afterPut runs once a PutObject whose target contains the key has stored
	// its object: what it returns is the reply the caller gets.
	afterPut map[string]func(ctx context.Context) error
	// conditions records, per "PutObject <bucket/key>" and "CompleteMultipartUpload <bucket/key>", the
	// conditions the request carried as "if-match=<etag> if-none-match=<value>".
	conditions map[string]string
	// deleteETags records, per deleted "bucket/key", the ETag the delete named.
	deleteETags map[string]string
	// deleteErrors makes DeleteObjects answer 200 with a per-key error for a key containing the text.
	deleteErrors map[string]string
	// missingKeyCode is the per-key error code a conditional delete of a key that is not there answers
	// with; "" means NoSuchKey. (What S3 really says is not documented.)
	missingKeyCode string
	// owners maps a bucket to the account that owns it. A request whose expected
	// bucket owner (the account its client's configuration is bound to) is not
	// that account is refused with 403, as S3 does. A bucket not listed has no owner check.
	owners map[string]string
}

type pendingUpload struct {
	account, key         string
	contentType, control string
	parts                map[int32][]byte
	headers              object // the other headers the upload was created with
}

func newWorld() *world {
	return &world{objects: map[string]map[string]object{}, fail: map[string]error{}, uploads: map[string]*pendingUpload{}, conditions: map[string]string{}, owners: map[string]string{}, deleteETags: map[string]string{}}
}

func etagOf(data []byte) string {
	sum := md5.Sum(data) //nolint:gosec // see import
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

func (w *world) put(account, bucketKey string, data []byte) {
	w.putObject(account, bucketKey, object{data: data, etag: etagOf(data)})
}

func (w *world) putObject(account, bucketKey string, o object) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.objects[account] == nil {
		w.objects[account] = map[string]object{}
	}
	w.objects[account][bucketKey] = o
}

func (w *world) get(account, bucketKey string) (object, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	o, ok := w.objects[account][bucketKey]
	return o, ok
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

// record adds a call to the log and returns the error injected for it.
func (w *world) record(account, op, target string) error {
	call := account + " " + op + " " + target
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls = append(w.calls, call)
	for fragment, err := range w.fail {
		if strings.Contains(call, fragment) {
			return err
		}
	}
	return nil
}

func (w *world) log() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.calls...)
}

// indexOf is the position of the first call containing text, or -1.
func (w *world) indexOf(text string) int {
	for i, call := range w.log() {
		if strings.Contains(call, text) {
			return i
		}
	}
	return -1
}

func (w *world) count(text string) int {
	n := 0
	for _, call := range w.log() {
		if strings.Contains(call, text) {
			n++
		}
	}
	return n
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
		return &apiError{code: "Forbidden", status: 403}
	}
	return nil
}

// record logs the call, then answers as S3 would for it.
func (a acct) record(op, target string) error {
	if err := a.w.record(a.account, op, target); err != nil {
		return err
	}
	return a.ownerRefusal(target)
}

func (a acct) GetObject(_ context.Context, in *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	target := aws.ToString(in.Bucket) + "/" + aws.ToString(in.Key)
	if err := a.record("GetObject", target); err != nil {
		return nil, err
	}
	o, ok := a.w.get(a.account, target)
	if !ok {
		return nil, &s3types.NoSuchKey{}
	}
	if match := aws.ToString(in.IfMatch); match != "" && match != o.etag {
		return nil, &apiError{code: "PreconditionFailed", status: 412}
	}
	return &s3.GetObjectOutput{
		Body: io.NopCloser(bytes.NewReader(o.data)), ContentLength: aws.Int64(int64(len(o.data))), ETag: aws.String(o.etag),
		ContentType: strPtr(o.contentType), CacheControl: strPtr(o.cacheControl), ContentEncoding: strPtr(o.contentEncoding),
		ContentLanguage: strPtr(o.language), ContentDisposition: strPtr(o.contentDisposition),
		Metadata: o.metadata, WebsiteRedirectLocation: strPtr(o.redirect),
	}, nil
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (a acct) PutObject(ctx context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	target := aws.ToString(in.Bucket) + "/" + aws.ToString(in.Key)
	if err := a.record("PutObject", target); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(in.Body)
	if err != nil {
		return nil, err
	}
	a.w.mu.Lock()
	a.w.conditions["PutObject "+target] = "if-match=" + aws.ToString(in.IfMatch) + " if-none-match=" + aws.ToString(in.IfNoneMatch)
	a.w.mu.Unlock()
	if err := a.w.condition(a.account, target, aws.ToString(in.IfMatch), aws.ToString(in.IfNoneMatch)); err != nil {
		return nil, err
	}
	a.w.putObject(a.account, target, object{data: data, etag: etagOf(data), contentType: aws.ToString(in.ContentType), cacheControl: aws.ToString(in.CacheControl),
		contentEncoding: aws.ToString(in.ContentEncoding), language: aws.ToString(in.ContentLanguage), contentDisposition: aws.ToString(in.ContentDisposition),
		metadata: in.Metadata, redirect: aws.ToString(in.WebsiteRedirectLocation)})
	for fragment, hook := range a.w.afterPut {
		if strings.Contains(target, fragment) {
			if err := hook(ctx); err != nil {
				return nil, err
			}
		}
	}
	return &s3.PutObjectOutput{}, nil
}

// condition checks an If-Match / If-None-Match pair against the stored object.
func (w *world) condition(account, target, ifMatch, ifNoneMatch string) error {
	o, exists := w.get(account, target)
	if ifNoneMatch == "*" && exists {
		return &apiError{code: "PreconditionFailed", status: 412}
	}
	if ifMatch != "" && (!exists || o.etag != ifMatch) {
		return &apiError{code: "PreconditionFailed", status: 412}
	}
	return nil
}

func (a acct) HeadObject(_ context.Context, in *s3.HeadObjectInput, _ ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	target := aws.ToString(in.Bucket) + "/" + aws.ToString(in.Key)
	if err := a.record("HeadObject", target); err != nil {
		return nil, err
	}
	o, ok := a.w.get(a.account, target)
	if !ok {
		return nil, &s3types.NotFound{}
	}
	if match := aws.ToString(in.IfMatch); match != "" && match != o.etag {
		return nil, &apiError{code: "PreconditionFailed", status: 412}
	}
	return &s3.HeadObjectOutput{ContentLength: aws.Int64(int64(len(o.data))), ETag: aws.String(o.etag),
		ContentType: strPtr(o.contentType), CacheControl: strPtr(o.cacheControl)}, nil
}

func (a acct) ListObjectsV2(_ context.Context, in *s3.ListObjectsV2Input, _ ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	bucket, prefix := aws.ToString(in.Bucket), aws.ToString(in.Prefix)
	if err := a.record("ListObjectsV2", bucket+"/"+prefix); err != nil {
		return nil, err
	}
	out := &s3.ListObjectsV2Output{}
	for _, bucketKey := range a.w.keys(a.account, bucket+"/"+prefix) {
		o, _ := a.w.get(a.account, bucketKey)
		out.Contents = append(out.Contents, s3types.Object{
			Key: aws.String(strings.TrimPrefix(bucketKey, bucket+"/")), ETag: aws.String(o.etag), Size: aws.Int64(int64(len(o.data))),
		})
	}
	return out, nil
}

func (a acct) DeleteObjects(_ context.Context, in *s3.DeleteObjectsInput, _ ...func(*s3.Options)) (*s3.DeleteObjectsOutput, error) {
	bucket := aws.ToString(in.Bucket)
	var names []string
	etags := map[string]string{}
	for _, id := range in.Delete.Objects {
		names = append(names, aws.ToString(id.Key))
		etags[aws.ToString(id.Key)] = aws.ToString(id.ETag)
	}
	if err := a.record("DeleteObjects", bucket+" "+strings.Join(names, ",")); err != nil {
		return nil, err
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	out := &s3.DeleteObjectsOutput{}
	for _, name := range names {
		denied := false
		if etag := etags[name]; etag != "" {
			a.w.deleteETags[bucket+"/"+name] = etag
			o, exists := a.w.objects[a.account][bucket+"/"+name]
			switch {
			case !exists:
				code := "NoSuchKey"
				if a.w.missingKeyCode != "" {
					code = a.w.missingKeyCode
				}
				out.Errors = append(out.Errors, s3types.Error{Key: aws.String(name), Code: aws.String(code), Message: aws.String("secret detail")})
				denied = true
			case o.etag != etag:
				out.Errors = append(out.Errors, s3types.Error{Key: aws.String(name), Code: aws.String("PreconditionFailed"), Message: aws.String("secret detail")})
				denied = true
			}
		}
		for fragment, code := range a.w.deleteErrors {
			if strings.Contains(name, fragment) {
				out.Errors = append(out.Errors, s3types.Error{Key: aws.String(name), Code: aws.String(code), Message: aws.String("secret detail")})
				denied = true
			}
		}
		if !denied {
			delete(a.w.objects[a.account], bucket+"/"+name)
		}
	}
	return out, nil
}

func (a acct) CreateMultipartUpload(_ context.Context, in *s3.CreateMultipartUploadInput, _ ...func(*s3.Options)) (*s3.CreateMultipartUploadOutput, error) {
	target := aws.ToString(in.Bucket) + "/" + aws.ToString(in.Key)
	if err := a.record("CreateMultipartUpload", target); err != nil {
		return nil, err
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	id := fmt.Sprintf("up-%d", len(a.w.uploads)+1)
	a.w.uploads[id] = &pendingUpload{account: a.account, key: target, contentType: aws.ToString(in.ContentType), control: aws.ToString(in.CacheControl), parts: map[int32][]byte{},
		headers: object{contentEncoding: aws.ToString(in.ContentEncoding), language: aws.ToString(in.ContentLanguage), contentDisposition: aws.ToString(in.ContentDisposition),
			metadata: in.Metadata, redirect: aws.ToString(in.WebsiteRedirectLocation)}}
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
	a.w.conditions["CompleteMultipartUpload "+up.key] = "if-match=" + aws.ToString(in.IfMatch) + " if-none-match=" + aws.ToString(in.IfNoneMatch)
	a.w.mu.Unlock()
	if err := a.w.condition(up.account, up.key, aws.ToString(in.IfMatch), aws.ToString(in.IfNoneMatch)); err != nil {
		return nil, err
	}
	a.w.mu.Lock()
	var all []byte
	for _, part := range in.MultipartUpload.Parts {
		all = append(all, up.parts[aws.ToInt32(part.PartNumber)]...)
	}
	delete(a.w.uploads, aws.ToString(in.UploadId))
	a.w.mu.Unlock()
	stored := up.headers
	stored.data, stored.etag, stored.contentType, stored.cacheControl = all, `"multipart-3"`, up.contentType, up.control
	a.w.putObject(up.account, up.key, stored)
	_ = a.w.record(up.account, "CompleteMultipartUpload", up.key)
	return &s3.CompleteMultipartUploadOutput{}, nil
}

func (a acct) AbortMultipartUpload(_ context.Context, in *s3.AbortMultipartUploadInput, _ ...func(*s3.Options)) (*s3.AbortMultipartUploadOutput, error) {
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	delete(a.w.uploads, aws.ToString(in.UploadId))
	return &s3.AbortMultipartUploadOutput{}, nil
}

// apiError is an API error with a code and an HTTP status.
type apiError struct {
	code   string
	status int
}

func (e *apiError) Error() string                 { return e.code + ": secret detail" }
func (e *apiError) ErrorCode() string             { return e.code }
func (e *apiError) ErrorMessage() string          { return "secret detail" }
func (e *apiError) ErrorFault() smithy.ErrorFault { return smithy.FaultUnknown }
func (e *apiError) HTTPStatusCode() int           { return e.status }
