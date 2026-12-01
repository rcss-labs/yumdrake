package workspace

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

// Errors of reading an archive. Each names the entry and the rule it broke;
// none quotes archive content beyond the entry's name.
var (
	// ErrUnsafeEntry says an archive entry could escape the folder or is not a plain file.
	ErrUnsafeEntry = errors.New("unsafe archive entry")
	// ErrTooManyEntries says an archive has more entries than the limit.
	ErrTooManyEntries = errors.New("archive has too many entries")
	// ErrTooLarge says an archive unpacks to more than the limit.
	ErrTooLarge = errors.New("archive unpacks to more than the limit")
	// ErrCorruptArchive says the object is not a readable tar.gz.
	ErrCorruptArchive = errors.New("archive is not a readable tar.gz")
)

// validEntryName checks the name of a file inside a folder entry. It is a
// workspace path without the braces rule: file names of a build are not ours to restrict.
func validEntryName(name string) error {
	if strings.ContainsRune(name, 0) || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return errors.New("contains a control character")
	}
	probe := strings.NewReplacer("{", "x", "}", "x").Replace(name)
	if err := spec.ValidWorkspacePath(probe); err != nil {
		return err
	}
	return nil
}

// FolderWriter adds files to a folder entry being written.
type FolderWriter struct {
	tw    *tar.Writer
	names map[string]bool
	dirs  map[string]bool
}

// Add writes one file. size must be the exact number of bytes r yields.
func (f *FolderWriter) Add(name string, size int64, r io.Reader) error {
	if err := validEntryName(name); err != nil {
		return fmt.Errorf("%w: %q %w", ErrUnsafeEntry, name, err)
	}
	if err := claim(f.names, f.dirs, name); err != nil {
		return err
	}
	if err := f.tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Size: size, Mode: 0o644, ModTime: time.Unix(0, 0)}); err != nil {
		return err
	}
	written, err := io.Copy(f.tw, r)
	if err != nil {
		return err
	}
	if written != size {
		return fmt.Errorf("workspace: %s is %d bytes, not the %d that were announced", name, written, size)
	}
	return nil
}

// claim records a file name and refuses a repeat, a file below a file and a
// file where a folder is.
func claim(names, dirs map[string]bool, name string) error {
	if names[name] || dirs[name] {
		return fmt.Errorf("%w: %q appears more than once or is both a file and a folder", ErrUnsafeEntry, name)
	}
	for i := 0; i < len(name); i++ {
		if name[i] == '/' {
			parent := name[:i]
			if names[parent] {
				return fmt.Errorf("%w: %q is below the file %q", ErrUnsafeEntry, name, parent)
			}
			dirs[parent] = true
		}
	}
	names[name] = true
	return nil
}

// WriteFolder stores a folder entry: fill adds the files, which are packed into
// one tar.gz object as they are added and streamed to S3.
func (w *Workspace) WriteFolder(ctx context.Context, entry string, fill func(*FolderWriter) error) error {
	if err := spec.ValidWorkspacePath(entry); err != nil {
		return fmt.Errorf("workspace path %q: %w", entry, err)
	}
	pr, pw := io.Pipe()
	var fillErr error
	packed := make(chan struct{})
	go func() {
		defer close(packed)
		gz := gzip.NewWriter(pw)
		fw := &FolderWriter{tw: tar.NewWriter(gz), names: map[string]bool{}, dirs: map[string]bool{}}
		err := fill(fw)
		fillErr = err
		if err == nil {
			err = fw.tw.Close()
		}
		if err == nil {
			err = gz.Close()
		}
		pw.CloseWithError(err)
	}()
	_, err := w.upload(ctx, w.FolderKey(entry), pr)
	_ = pr.CloseWithError(err) // lets the packing goroutine end if the upload gave up
	<-packed
	if err != nil {
		return err
	}
	if fillErr != nil {
		// The upload reported success but the folder was not filled completely: do not keep it.
		_, _ = w.client.DeleteObjects(context.WithoutCancel(ctx), &s3.DeleteObjectsInput{
			Bucket: aws.String(w.bucket), Delete: &s3types.Delete{Objects: []s3types.ObjectIdentifier{{Key: aws.String(w.FolderKey(entry))}}, Quiet: aws.Bool(true)},
		})
		return fillErr
	}
	// The new folder is stored: it replaces a file entry of the same path.
	return w.remove(ctx, w.FileKey(entry))
}

// ReadFolder streams the files of a folder entry to visit, in archive order.
// Every entry is checked before visit sees it; the first violation ends the
// read with an error that wraps ErrUnsafeEntry, ErrTooManyEntries, ErrTooLarge
// or ErrCorruptArchive.
func (w *Workspace) ReadFolder(ctx context.Context, entry string, visit func(name string, size int64, r io.Reader) error) error {
	if err := spec.ValidWorkspacePath(entry); err != nil {
		return fmt.Errorf("workspace path %q: %w", entry, err)
	}
	body, err := w.open(ctx, w.FolderKey(entry), entry)
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	return Unpack(body, w.limits, visit)
}

// Unpack reads a tar.gz and hands its regular files to visit under the rules
// of ReadFolder. It is exported so the same checks guard every other reader of
// an archive.
func Unpack(r io.Reader, limits Limits, visit func(name string, size int64, r io.Reader) error) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrCorruptArchive, err)
	}
	defer func() { _ = gz.Close() }()
	// The decompressed stream is bounded as a whole, so a gzip bomb or a header
	// that lies about a size cannot make the reader produce more than this: the
	// payload limit plus one header block and its padding per entry.
	budget := limits.MaxUnpackedBytes + int64(limits.MaxEntries)*1536 + 1<<20
	tr := tar.NewReader(&limitedReader{r: gz, left: budget})

	names, dirs := map[string]bool{}, map[string]bool{}
	entries := 0
	var total int64
	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			if errors.Is(err, errBudget) {
				return fmt.Errorf("%w (%d bytes)", ErrTooLarge, limits.MaxUnpackedBytes)
			}
			return fmt.Errorf("%w", ErrCorruptArchive)
		}
		entries++
		if entries > limits.MaxEntries {
			return fmt.Errorf("%w (limit %d)", ErrTooManyEntries, limits.MaxEntries)
		}
		// tar -C dir . writes names that start with "./"; they mean the same file.
		header.Name = strings.TrimPrefix(header.Name, "./")
		name := strings.TrimSuffix(header.Name, "/")
		switch header.Typeflag {
		case tar.TypeXGlobalHeader:
			continue
		case tar.TypeDir:
			if name == "" || name == "." { // the folder itself
				continue
			}
			if err := validEntryName(name); err != nil {
				return fmt.Errorf("%w: %q %w", ErrUnsafeEntry, header.Name, err)
			}
			if names[name] {
				return fmt.Errorf("%w: %q is both a file and a folder", ErrUnsafeEntry, header.Name)
			}
			dirs[name] = true
		case tar.TypeReg:
			if err := validEntryName(header.Name); err != nil {
				return fmt.Errorf("%w: %q %w", ErrUnsafeEntry, header.Name, err)
			}
			if header.Size < 0 || header.Size > limits.MaxUnpackedBytes-total {
				return fmt.Errorf("%w (%d bytes)", ErrTooLarge, limits.MaxUnpackedBytes)
			}
			if err := claim(names, dirs, header.Name); err != nil {
				return err
			}
			total += header.Size
			if err := visit(header.Name, header.Size, tr); err != nil {
				return err
			}
		case tar.TypeSymlink, tar.TypeLink:
			return fmt.Errorf("%w: %q is a link; links are never unpacked", ErrUnsafeEntry, header.Name)
		default:
			return fmt.Errorf("%w: %q is not a plain file or folder (type %q)", ErrUnsafeEntry, header.Name, string(header.Typeflag))
		}
	}
}

var errBudget = errors.New("budget")

// limitedReader fails with errBudget once more than left bytes were read.
type limitedReader struct {
	r    io.Reader
	left int64
}

func (l *limitedReader) Read(p []byte) (int, error) {
	if l.left <= 0 {
		return 0, errBudget
	}
	if int64(len(p)) > l.left {
		p = p[:l.left]
	}
	n, err := l.r.Read(p)
	l.left -= int64(n)
	return n, err
}
