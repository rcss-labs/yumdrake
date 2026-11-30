package artifacts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// MaxFileBytes is the largest file the S3 store keeps: one PutObject takes up
// to 5 GiB, and the store stays below it.
const MaxFileBytes = 4 << 30

// MaxDirFileBytes is the largest file the directory store keeps. Its cipher
// works on a byte slice, so the file is held in memory while it is sealed or
// opened; the directory store is for development setups.
const MaxDirFileBytes = 256 << 20

// FileStore is a Store that can also keep a large object from a file and give
// it back into a file, so nothing holds the whole object in memory (with the
// exception noted at MaxDirFileBytes). Both stores of this package satisfy it.
type FileStore interface {
	Store
	// PutFile stores the file at path under the key objectKey builds and returns
	// the key, the hex SHA-256 and the size of the file.
	PutFile(ctx context.Context, runID int64, service, kind, name string, previous bool, path string) (key, sha256hex string, size int64, err error)
	// GetFile writes the object under key to dest after checking it against
	// wantSHA256. On any failure nothing is left at dest; a checksum mismatch is ErrCorrupt.
	GetFile(ctx context.Context, key, wantSHA256, dest string) error
}

var (
	_ FileStore = (*S3Store)(nil)
	_ FileStore = (*dirStore)(nil)
)

// hashFile returns the SHA-256 and size of the file at path.
func hashFile(path string) (sum string, size int64, err error) {
	f, err := os.Open(path) //nolint:gosec // the caller names its own temp file
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	size, err = io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), size, nil
}

// PutFile implements FileStore.
func (s *S3Store) PutFile(ctx context.Context, runID int64, service, kind, name string, previous bool, path string) (string, string, int64, error) {
	key, err := objectKey(runID, service, kind, name, previous)
	if err != nil {
		return "", "", 0, err
	}
	sum, size, err := hashFile(path)
	if err != nil {
		return "", "", 0, fmt.Errorf("artifacts: read %s: %w", path, err)
	}
	if size > MaxFileBytes {
		return "", "", 0, fmt.Errorf("%w: %d bytes, limit %d", ErrTooLarge, size, int64(MaxFileBytes))
	}
	f, err := os.Open(path) //nolint:gosec // see hashFile
	if err != nil {
		return "", "", 0, fmt.Errorf("artifacts: read %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	input := &s3.PutObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key), Body: f, ContentLength: aws.Int64(size)}
	if s.kmsKeyID != "" {
		input.ServerSideEncryption = s3types.ServerSideEncryptionAwsKms
		input.SSEKMSKeyId = aws.String(s.kmsKeyID)
	} else {
		input.ServerSideEncryption = s3types.ServerSideEncryptionAes256
	}
	if _, err := s.client.PutObject(ctx, input); err != nil {
		return "", "", 0, fmt.Errorf("artifacts: put %s: %w", key, err)
	}
	return key, sum, size, nil
}

// GetFile implements FileStore.
func (s *S3Store) GetFile(ctx context.Context, key, wantSHA256, dest string) error {
	if !strings.HasPrefix(key, keyPrefix) || strings.Contains(key, "..") {
		return fmt.Errorf("artifacts: key %q is outside %s", key, keyPrefix)
	}
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key)})
	if err != nil {
		return fmt.Errorf("artifacts: get %s: %w", key, err)
	}
	defer func() { _ = out.Body.Close() }()
	if aws.ToInt64(out.ContentLength) > MaxFileBytes {
		return fmt.Errorf("%w: %s exceeds %d bytes", ErrTooLarge, key, int64(MaxFileBytes))
	}
	return writeChecked(out.Body, key, wantSHA256, dest, MaxFileBytes)
}

// writeChecked copies r to dest through a temporary file next to it, and keeps
// the result only when it hashes to want.
func writeChecked(r io.Reader, key, want, dest string, limit int64) (err error) {
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".artifact-*")
	if err != nil {
		return fmt.Errorf("artifacts: write %s: %w", dest, err)
	}
	defer func() {
		_ = tmp.Close()
		if err != nil {
			_ = os.Remove(tmp.Name())
		}
	}()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(r, limit+1))
	if err != nil {
		return fmt.Errorf("artifacts: read %s: %w", key, err)
	}
	if n > limit {
		return fmt.Errorf("%w: %s exceeds %d bytes", ErrTooLarge, key, limit)
	}
	if !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), want) {
		return fmt.Errorf("%w: %s", ErrCorrupt, key)
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dest)
}

// PutFile implements FileStore. The file is read into memory to be sealed, so
// it must fit MaxDirFileBytes.
func (s *dirStore) PutFile(ctx context.Context, runID int64, service, kind, name string, previous bool, path string) (string, string, int64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", "", 0, fmt.Errorf("artifacts: read %s: %w", path, err)
	}
	if info.Size() > MaxDirFileBytes {
		return "", "", 0, fmt.Errorf("%w: %d bytes, the directory store keeps at most %d", ErrTooLarge, info.Size(), int64(MaxDirFileBytes))
	}
	data, err := os.ReadFile(path) //nolint:gosec // the caller names its own temp file
	if err != nil {
		return "", "", 0, fmt.Errorf("artifacts: read %s: %w", path, err)
	}
	key, err := objectKey(runID, service, kind, name, previous)
	if err != nil {
		return "", "", 0, err
	}
	sealed, err := s.cipher.Encrypt(ctx, artifactPurpose, data)
	if err != nil {
		return "", "", 0, fmt.Errorf("artifacts: encrypt %s: %w", key, err)
	}
	target := filepath.Join(s.dir, filepath.FromSlash(key))
	parent := filepath.Dir(target)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", "", 0, fmt.Errorf("artifacts: create %s: %w", parent, err)
	}
	if err := s.writeAtomic(parent, target, sealed); err != nil {
		return "", "", 0, fmt.Errorf("artifacts: store %s: %w", key, err)
	}
	sum := sha256.Sum256(data)
	return key, hex.EncodeToString(sum[:]), int64(len(data)), nil
}

// GetFile implements FileStore.
func (s *dirStore) GetFile(ctx context.Context, key, wantSHA256, dest string) error {
	full, err := s.resolve(key)
	if err != nil {
		return err
	}
	info, err := os.Stat(full)
	if err != nil {
		return fmt.Errorf("artifacts: read %s: %w", key, err)
	}
	if info.Size() > MaxDirFileBytes+cipherOverhead {
		return fmt.Errorf("%w: %s", ErrTooLarge, key)
	}
	sealed, err := os.ReadFile(full) //nolint:gosec // full is confined to the store by resolve
	if err != nil {
		return fmt.Errorf("artifacts: read %s: %w", key, err)
	}
	data, err := s.cipher.Decrypt(ctx, artifactPurpose, sealed)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrCorrupt, key)
	}
	return writeChecked(bytes.NewReader(data), key, wantSHA256, dest, MaxDirFileBytes)
}
