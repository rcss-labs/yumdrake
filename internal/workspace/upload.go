package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
)

const (
	// defaultPartSize is the size of one multipart part: 16 MiB leaves room for
	// objects up to 160 GB within S3's 10000 parts.
	defaultPartSize = 16 << 20
	maxParts        = 10000
)

// upload streams r into key. An object that fits in one part is one PutObject;
// a larger one is a multipart upload that is aborted if anything fails, so no
// half-written object is left. It returns the bytes stored.
func (w *Workspace) upload(ctx context.Context, key string, r io.Reader) (int64, error) {
	return Upload(ctx, w.client, w.bucket, key, r, w.partSize)
}

// Upload streams r to s3://bucket/key as described for workspace uploads.
func Upload(ctx context.Context, client S3, bucket, key string, source io.Reader, partSize int64) (int64, error) {
	return UploadWithType(ctx, client, bucket, key, "", source, partSize)
}

// UploadWithType is Upload with the object's Content-Type; "" leaves it to S3's default.
func UploadWithType(ctx context.Context, client S3, bucket, key, contentType string, source io.Reader, partSize int64) (int64, error) {
	return UploadWithHeaders(ctx, client, bucket, key, Headers{ContentType: contentType}, source, partSize)
}

// Headers are the response headers an uploaded object is stored with; an
// empty one is left to S3's default.
type Headers struct {
	ContentType  string
	CacheControl string
	// The rest are set only when an object is put back as it was: the other
	// headers, the user metadata and the website redirect it had.
	ContentEncoding, ContentDisposition, ContentLanguage string
	Metadata                                             map[string]string
	WebsiteRedirectLocation                              string
	// IfMatch makes the write succeed only when the stored object has this ETag;
	// IfNoneMatch ("*") only when there is none. S3 answers 412 otherwise. Both
	// go on the PutObject, or on the CompleteMultipartUpload of a large object.
	IfMatch, IfNoneMatch string
}

// UploadWithHeaders is Upload with the object's Content-Type and Cache-Control.
func UploadWithHeaders(ctx context.Context, client S3, bucket, key string, headers Headers, source io.Reader, partSize int64) (int64, error) {
	stored, err := UploadObject(ctx, client, bucket, key, headers, source, partSize)
	return stored.Size, err
}

// Uploaded is the object an upload stored, as S3 answered: its size, its ETag
// (quotes included) and, in a versioned bucket, its version id.
type Uploaded struct {
	Size      int64
	ETag      string
	VersionID string
}

// UploadObject is UploadWithHeaders that also returns what S3 answered, so a
// caller can record exactly which object it wrote.
func UploadObject(ctx context.Context, client S3, bucket, key string, headers Headers, source io.Reader, partSize int64) (Uploaded, error) {
	var typeHeader, cacheHeader *string
	if headers.ContentType != "" {
		typeHeader = aws.String(headers.ContentType)
	}
	if headers.CacheControl != "" {
		cacheHeader = aws.String(headers.CacheControl)
	}
	var ifMatch, ifNoneMatch *string
	if headers.IfMatch != "" {
		ifMatch = aws.String(headers.IfMatch)
	}
	if headers.IfNoneMatch != "" {
		ifNoneMatch = aws.String(headers.IfNoneMatch)
	}
	r := &sourceReader{r: source}
	first := make([]byte, partSize)
	n, err := io.ReadFull(r, first)
	switch {
	case r.err != nil:
		// io.ReadFull passes the source's own error through, and a body cut short
		// is io.ErrUnexpectedEOF, which is also ReadFull's "ended early" signal.
		return Uploaded{}, fmt.Errorf("workspace: read the data for %s: %w", key, r.err)
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		put, putErr := client.PutObject(ctx, &s3.PutObjectInput{
			Bucket: aws.String(bucket), Key: aws.String(key), Body: bytes.NewReader(first[:n]), ContentLength: aws.Int64(int64(n)),
			ContentType: typeHeader, CacheControl: cacheHeader, IfMatch: ifMatch, IfNoneMatch: ifNoneMatch,
			ContentEncoding: optional(headers.ContentEncoding), ContentDisposition: optional(headers.ContentDisposition),
			ContentLanguage: optional(headers.ContentLanguage), Metadata: headers.Metadata,
			WebsiteRedirectLocation: optional(headers.WebsiteRedirectLocation),
		})
		if putErr != nil {
			return Uploaded{}, fmt.Errorf("workspace: put %s: %w", key, putErr)
		}
		return Uploaded{Size: int64(n), ETag: aws.ToString(put.ETag), VersionID: aws.ToString(put.VersionId)}, nil
	case err != nil:
		return Uploaded{}, fmt.Errorf("workspace: read the data for %s: %w", key, err)
	}

	created, err := client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{
		Bucket: aws.String(bucket), Key: aws.String(key), ContentType: typeHeader, CacheControl: cacheHeader,
		ContentEncoding: optional(headers.ContentEncoding), ContentDisposition: optional(headers.ContentDisposition),
		ContentLanguage: optional(headers.ContentLanguage), Metadata: headers.Metadata,
		WebsiteRedirectLocation: optional(headers.WebsiteRedirectLocation),
	})
	if err != nil {
		return Uploaded{}, fmt.Errorf("workspace: start the upload of %s: %w", key, err)
	}
	uploadID := created.UploadId
	abort := func() {
		// The caller's context may be what failed; the abort must still go out.
		_, _ = client.AbortMultipartUpload(context.WithoutCancel(ctx), &s3.AbortMultipartUploadInput{
			Bucket: aws.String(bucket), Key: aws.String(key), UploadId: uploadID,
		})
	}
	var parts []s3types.CompletedPart
	total := int64(0)
	buffer := first
	size := n
	for number, finalPart := int32(1), false; ; number++ {
		if number > maxParts {
			abort()
			return Uploaded{}, fmt.Errorf("workspace: %s needs more than %d parts; raise the part size", key, maxParts)
		}
		out, err := client.UploadPart(ctx, &s3.UploadPartInput{
			Bucket: aws.String(bucket), Key: aws.String(key), UploadId: uploadID, PartNumber: aws.Int32(number),
			Body: bytes.NewReader(buffer[:size]), ContentLength: aws.Int64(int64(size)),
		})
		if err != nil {
			abort()
			return Uploaded{}, fmt.Errorf("workspace: upload part %d of %s: %w", number, key, err)
		}
		parts = append(parts, s3types.CompletedPart{ETag: out.ETag, PartNumber: aws.Int32(number)})
		total += int64(size)
		if finalPart {
			break
		}

		size, err = io.ReadFull(r, buffer)
		if r.err != nil {
			abort()
			return Uploaded{}, fmt.Errorf("workspace: read the data for %s: %w", key, r.err)
		}
		if errors.Is(err, io.EOF) { // nothing left after the last full part
			break
		}
		if errors.Is(err, io.ErrUnexpectedEOF) { // the next part is the last, and shorter
			finalPart = true
		} else if err != nil {
			abort()
			return Uploaded{}, fmt.Errorf("workspace: read the data for %s: %w", key, err)
		}
	}
	completed, err := client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket: aws.String(bucket), Key: aws.String(key), UploadId: uploadID,
		MultipartUpload: &s3types.CompletedMultipartUpload{Parts: parts}, IfMatch: ifMatch, IfNoneMatch: ifNoneMatch,
	})
	if err != nil {
		abort()
		return Uploaded{}, fmt.Errorf("workspace: finish the upload of %s: %w", key, err)
	}
	return Uploaded{Size: total, ETag: aws.ToString(completed.ETag), VersionID: aws.ToString(completed.VersionId)}, nil
}

func optional(value string) *string {
	if value == "" {
		return nil
	}
	return aws.String(value)
}

// sourceReader remembers an error of the source other than a clean io.EOF, so
// it cannot be mistaken for the signals io.ReadFull makes itself.
type sourceReader struct {
	r   io.Reader
	err error
}

func (s *sourceReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if err != nil && err != io.EOF { //nolint:errorlint // only a clean, unwrapped EOF is the end of the data
		s.err = err
	}
	return n, err
}
