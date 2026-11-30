package workspace_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/rcss-labs/yumdrake/internal/workspace"
)

// memS3 is an in-memory S3 with multipart uploads.
type memS3 struct {
	mu        sync.Mutex
	objects   map[string][]byte
	uploads   map[string]*upload
	puts      int
	multipart int
	aborted   int
	failPart  int // fail the UploadPart with this number
}

type upload struct {
	key   string
	parts map[int32][]byte
}

func newMemS3() *memS3 { return &memS3{objects: map[string][]byte{}, uploads: map[string]*upload{}} }

func (m *memS3) PutObject(_ context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	data, err := io.ReadAll(in.Body)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	m.objects[aws.ToString(in.Key)] = data
	m.puts++
	m.mu.Unlock()
	return &s3.PutObjectOutput{}, nil
}

func (m *memS3) GetObject(_ context.Context, in *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	m.mu.Lock()
	data, ok := m.objects[aws.ToString(in.Key)]
	m.mu.Unlock()
	if !ok {
		return nil, &s3types.NoSuchKey{}
	}
	return &s3.GetObjectOutput{Body: io.NopCloser(bytes.NewReader(data)), ContentLength: aws.Int64(int64(len(data)))}, nil
}

func (m *memS3) HeadObject(_ context.Context, in *s3.HeadObjectInput, _ ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	m.mu.Lock()
	data, ok := m.objects[aws.ToString(in.Key)]
	m.mu.Unlock()
	if !ok {
		return nil, &s3types.NotFound{}
	}
	return &s3.HeadObjectOutput{
		ContentLength: aws.Int64(int64(len(data))), ETag: aws.String(fmt.Sprintf(`"etag-%d"`, len(data))),
		VersionId: aws.String("v1"), LastModified: aws.Time(time.Unix(1_700_000_000, 0)),
	}, nil
}

func (m *memS3) ListObjectsV2(_ context.Context, in *s3.ListObjectsV2Input, _ ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var keys []string
	for key := range m.objects {
		if strings.HasPrefix(key, aws.ToString(in.Prefix)) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	limit := int(aws.ToInt32(in.MaxKeys))
	if limit == 0 || limit > len(keys) {
		limit = len(keys)
	}
	out := &s3.ListObjectsV2Output{}
	for _, key := range keys[:limit] {
		out.Contents = append(out.Contents, s3types.Object{Key: aws.String(key), Size: aws.Int64(int64(len(m.objects[key])))})
	}
	return out, nil
}

func (m *memS3) DeleteObjects(_ context.Context, in *s3.DeleteObjectsInput, _ ...func(*s3.Options)) (*s3.DeleteObjectsOutput, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, id := range in.Delete.Objects {
		delete(m.objects, aws.ToString(id.Key))
	}
	return &s3.DeleteObjectsOutput{}, nil
}

func (m *memS3) CreateMultipartUpload(_ context.Context, in *s3.CreateMultipartUploadInput, _ ...func(*s3.Options)) (*s3.CreateMultipartUploadOutput, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := fmt.Sprintf("u%d", len(m.uploads)+1)
	m.uploads[id] = &upload{key: aws.ToString(in.Key), parts: map[int32][]byte{}}
	return &s3.CreateMultipartUploadOutput{UploadId: aws.String(id)}, nil
}

func (m *memS3) UploadPart(_ context.Context, in *s3.UploadPartInput, _ ...func(*s3.Options)) (*s3.UploadPartOutput, error) {
	data, err := io.ReadAll(in.Body)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failPart != 0 && int32(m.failPart) == aws.ToInt32(in.PartNumber) { //nolint:gosec // test
		return nil, errors.New("part refused")
	}
	m.uploads[aws.ToString(in.UploadId)].parts[aws.ToInt32(in.PartNumber)] = data
	return &s3.UploadPartOutput{ETag: aws.String(fmt.Sprintf("p%d", aws.ToInt32(in.PartNumber)))}, nil
}

func (m *memS3) CompleteMultipartUpload(_ context.Context, in *s3.CompleteMultipartUploadInput, _ ...func(*s3.Options)) (*s3.CompleteMultipartUploadOutput, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	up := m.uploads[aws.ToString(in.UploadId)]
	var all []byte
	for _, part := range in.MultipartUpload.Parts {
		all = append(all, up.parts[aws.ToInt32(part.PartNumber)]...)
	}
	m.objects[up.key] = all
	delete(m.uploads, aws.ToString(in.UploadId))
	m.multipart++
	return &s3.CompleteMultipartUploadOutput{}, nil
}

func (m *memS3) AbortMultipartUpload(_ context.Context, in *s3.AbortMultipartUploadInput, _ ...func(*s3.Options)) (*s3.AbortMultipartUploadOutput, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.uploads, aws.ToString(in.UploadId))
	m.aborted++
	return &s3.AbortMultipartUploadOutput{}, nil
}

func newWorkspace(m *memS3, limits workspace.Limits, options ...workspace.Option) *workspace.Workspace {
	return workspace.New(m, "ws-bucket", "pre/", 42, "site", limits, options...)
}

func collect(t *testing.T, w *workspace.Workspace, entry string) (map[string]string, error) {
	t.Helper()
	files := map[string]string{}
	err := w.ReadFolder(context.Background(), entry, func(name string, size int64, r io.Reader) error {
		data, err := io.ReadAll(r)
		if int64(len(data)) != size {
			t.Errorf("%s: read %d bytes, header says %d", name, len(data), size)
		}
		files[name] = string(data)
		return err
	})
	return files, err
}

func TestFileRoundTripLayoutAndOverwrite(t *testing.T) {
	m := newMemS3()
	w := newWorkspace(m, workspace.Limits{})
	ctx := context.Background()
	if _, err := w.WriteFile(ctx, "incoming/site.zip", strings.NewReader("one")); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.objects["pre/runs/42/site/files/incoming/site.zip"]; !ok {
		t.Fatalf("keys = %v", keys(m))
	}
	if _, err := w.WriteFile(ctx, "incoming/site.zip", strings.NewReader("two")); err != nil {
		t.Fatal(err)
	}
	r, err := w.ReadFile(ctx, "incoming/site.zip")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(r)
	_ = r.Close()
	if string(got) != "two" {
		t.Errorf("read %q, want the later write", got)
	}
	entry, err := w.Stat(ctx, "incoming/site.zip")
	if err != nil || entry.Kind != workspace.File || entry.Size != 3 {
		t.Errorf("stat = %+v, %v", entry, err)
	}
}

func TestReadingAPathNobodyWroteSaysSo(t *testing.T) {
	w := newWorkspace(newMemS3(), workspace.Limits{})
	_, err := w.ReadFile(context.Background(), "dist")
	var missing *workspace.ErrNotWritten
	if !errors.As(err, &missing) || err.Error() != "nothing put dist in the workspace" {
		t.Errorf("err = %v", err)
	}
	if _, err := w.Stat(context.Background(), "dist"); !errors.As(err, &missing) {
		t.Errorf("stat err = %v", err)
	}
}

func TestFolderIsOneTarGzObjectAndRoundTrips(t *testing.T) {
	m := newMemS3()
	w := newWorkspace(m, workspace.Limits{})
	ctx := context.Background()
	want := map[string]string{"index.html": "<html>", "assets/app.js": "js", "assets/deep/x.css": "css", "empty.txt": ""}
	err := w.WriteFolder(ctx, "site/dist", func(f *workspace.FolderWriter) error {
		names := make([]string, 0, len(want))
		for name := range want {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if err := f.Add(name, int64(len(want[name])), strings.NewReader(want[name])); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := keys(m); len(got) != 1 || got[0] != "pre/runs/42/site/dirs/site/dist.tgz" {
		t.Fatalf("a folder must be exactly one object: %v", got)
	}
	got, err := collect(t, w, "site/dist")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for name, content := range want {
		if got[name] != content {
			t.Errorf("%s = %q, want %q", name, got[name], content)
		}
	}
	if entry, err := w.Stat(ctx, "site/dist"); err != nil || entry.Kind != workspace.Folder {
		t.Errorf("stat = %+v, %v", entry, err)
	}
	entries, _ := w.List(ctx)
	if len(entries) != 1 || entries[0].Path != "site/dist" || entries[0].Kind != workspace.Folder {
		t.Errorf("list = %+v", entries)
	}
}

func keys(m *memS3) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for key := range m.objects {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}

func TestBadWorkspacePathsAreRefused(t *testing.T) {
	w := newWorkspace(newMemS3(), workspace.Limits{})
	for _, bad := range []string{"", "/abs", "a/../b", "a//b", "./a", "a/", `a\b`, strings.Repeat("a", 513), "a/{env}"} {
		if _, err := w.WriteFile(context.Background(), bad, strings.NewReader("x")); err == nil {
			t.Errorf("path %q was accepted", bad)
		}
		if _, err := w.ReadFile(context.Background(), bad); err == nil {
			t.Errorf("reading path %q was accepted", bad)
		}
	}
}

func TestLargeObjectsGoUpAsMultipartAndAbortOnFailure(t *testing.T) {
	m := newMemS3()
	w := newWorkspace(m, workspace.Limits{}, workspace.WithPartSize(1024))
	data := bytes.Repeat([]byte("0123456789"), 350) // 3500 bytes: 4 parts of 1024
	if n, err := w.WriteFile(context.Background(), "big", bytes.NewReader(data)); err != nil || n != 3500 {
		t.Fatalf("write = %d, %v", n, err)
	}
	if m.multipart != 1 || !bytes.Equal(m.objects["pre/runs/42/site/files/big"], data) {
		t.Errorf("multipart uploads = %d, content equal %v", m.multipart, bytes.Equal(m.objects["pre/runs/42/site/files/big"], data))
	}
	exact := bytes.Repeat([]byte("x"), 2048) // an exact multiple of the part size
	if _, err := w.WriteFile(context.Background(), "exact", bytes.NewReader(exact)); err != nil || !bytes.Equal(m.objects["pre/runs/42/site/files/exact"], exact) {
		t.Errorf("an exact multiple of the part size broke: %v", err)
	}
	small := []byte("small")
	if _, err := w.WriteFile(context.Background(), "small", bytes.NewReader(small)); err != nil || m.puts != 1 {
		t.Errorf("a small object is one PutObject: puts = %d, err %v", m.puts, err)
	}

	m.failPart = 2
	if _, err := w.WriteFile(context.Background(), "broken", bytes.NewReader(data)); err == nil {
		t.Fatal("a refused part must fail the write")
	}
	if m.aborted != 1 || len(m.uploads) != 0 {
		t.Errorf("the failed upload was not aborted: aborted %d, open %d", m.aborted, len(m.uploads))
	}
	if _, ok := m.objects["pre/runs/42/site/files/broken"]; ok {
		t.Error("a failed upload left an object")
	}
}

func TestDeleteRunRemovesEveryServiceOfTheRunAndNothingElse(t *testing.T) {
	m := newMemS3()
	ctx := context.Background()
	for _, key := range []string{
		"pre/runs/42/site/files/a", "pre/runs/42/other/dirs/b.tgz", "pre/runs/42/site/files/c",
		"pre/runs/420/site/files/keep", "pre/runs/41/site/files/keep", "pre/cache/abc/keep", "elsewhere/runs/42/x",
	} {
		m.objects[key] = []byte("x")
	}
	n, err := workspace.DeleteRun(ctx, m, "ws-bucket", "pre/", 42)
	if err != nil || n != 3 {
		t.Fatalf("deleted %d, %v", n, err)
	}
	if got := strings.Join(keys(m), ","); got != "elsewhere/runs/42/x,pre/cache/abc/keep,pre/runs/41/site/files/keep,pre/runs/420/site/files/keep" {
		t.Errorf("left %s", got)
	}
}

// ---- hostile archives ----

type entry struct {
	header tar.Header
	body   string
}

func archive(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		h := e.header
		if h.Typeflag == tar.TypeReg || h.Typeflag == 0 {
			h.Typeflag = tar.TypeReg
			h.Size = int64(len(e.body))
		}
		if h.Mode == 0 {
			h.Mode = 0o644
		}
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func readHostile(t *testing.T, data []byte, limits workspace.Limits) (map[string]string, error) {
	t.Helper()
	m := newMemS3()
	m.objects["pre/runs/42/site/dirs/x.tgz"] = data
	return collect(t, newWorkspace(m, limits), "x")
}

func TestHostileArchivesAreRefused(t *testing.T) {
	reg := func(name string) entry { return entry{header: tar.Header{Name: name}, body: "x"} }
	cases := []struct {
		name    string
		data    []byte
		limits  workspace.Limits
		wantErr error
	}{
		{"absolute path", archive(t, reg("/etc/passwd")), workspace.Limits{}, workspace.ErrUnsafeEntry},
		{"dotdot at the start", archive(t, reg("../escape")), workspace.Limits{}, workspace.ErrUnsafeEntry},
		{"dotdot in the middle", archive(t, reg("a/../../escape")), workspace.Limits{}, workspace.ErrUnsafeEntry},
		{"backslash", archive(t, reg(`a\b`)), workspace.Limits{}, workspace.ErrUnsafeEntry},
		{"empty segment", archive(t, reg("a//b")), workspace.Limits{}, workspace.ErrUnsafeEntry},
		{"symlink", archive(t, entry{header: tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "/etc"}}), workspace.Limits{}, workspace.ErrUnsafeEntry},
		{"symlink inside the folder is refused too", archive(t, reg("a"), entry{header: tar.Header{Name: "b", Typeflag: tar.TypeSymlink, Linkname: "a"}}), workspace.Limits{}, workspace.ErrUnsafeEntry},
		{"hardlink", archive(t, reg("a"), entry{header: tar.Header{Name: "b", Typeflag: tar.TypeLink, Linkname: "a"}}), workspace.Limits{}, workspace.ErrUnsafeEntry},
		{"character device", archive(t, entry{header: tar.Header{Name: "dev", Typeflag: tar.TypeChar}}), workspace.Limits{}, workspace.ErrUnsafeEntry},
		{"block device", archive(t, entry{header: tar.Header{Name: "dev", Typeflag: tar.TypeBlock}}), workspace.Limits{}, workspace.ErrUnsafeEntry},
		{"fifo", archive(t, entry{header: tar.Header{Name: "pipe", Typeflag: tar.TypeFifo}}), workspace.Limits{}, workspace.ErrUnsafeEntry},
		{"duplicate file", archive(t, reg("a"), reg("a")), workspace.Limits{}, workspace.ErrUnsafeEntry},
		{"file below a file", archive(t, reg("a"), reg("a/b")), workspace.Limits{}, workspace.ErrUnsafeEntry},
		{"file where a folder is", archive(t, reg("a/b"), reg("a")), workspace.Limits{}, workspace.ErrUnsafeEntry},
		{"control character in the name", archive(t, reg("a\x07b")), workspace.Limits{}, workspace.ErrUnsafeEntry},
		{"too many entries", archive(t, reg("a"), reg("b"), reg("c")), workspace.Limits{MaxEntries: 2}, workspace.ErrTooManyEntries},
		{"too many bytes", archive(t, entry{header: tar.Header{Name: "a"}, body: strings.Repeat("x", 100)}), workspace.Limits{MaxUnpackedBytes: 99}, workspace.ErrTooLarge},
		{"too many bytes over several files", archive(t,
			entry{header: tar.Header{Name: "a"}, body: strings.Repeat("x", 60)}, entry{header: tar.Header{Name: "b"}, body: strings.Repeat("x", 60)}),
			workspace.Limits{MaxUnpackedBytes: 100}, workspace.ErrTooLarge},
		{"not a gzip", []byte("this is not an archive"), workspace.Limits{}, workspace.ErrCorruptArchive},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := readHostile(t, tc.data, tc.limits)
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("err = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestAGzipBombIsStoppedWhileReading(t *testing.T) {
	// A header that says 10 bytes followed by far more tar data than the budget,
	// as a compressed run of zeros: the reader must stop at the budget.
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	_ = tw.WriteHeader(&tar.Header{Name: "a", Typeflag: tar.TypeReg, Size: 10, Mode: 0o644})
	_, _ = tw.Write([]byte("0123456789"))
	_ = tw.Flush()
	zeros := make([]byte, 1<<20)
	for i := 0; i < 64; i++ { // 64 MiB of padding the tar format treats as end-of-archive blocks and garbage
		_, _ = gz.Write(zeros)
	}
	_ = gz.Close()
	limits := workspace.Limits{MaxUnpackedBytes: 1 << 10, MaxEntries: 4}
	if _, err := readHostile(t, buf.Bytes(), limits); err != nil && !errors.Is(err, workspace.ErrTooLarge) {
		t.Errorf("err = %v, want nil or ErrTooLarge", err)
	}
}

func TestToolMadeArchivesAreAccepted(t *testing.T) {
	// tar -C dir . writes "./" names and a "./" entry for the folder itself.
	data := archive(t,
		entry{header: tar.Header{Name: "./", Typeflag: tar.TypeDir, Mode: 0o755}},
		entry{header: tar.Header{Name: "./index.html"}, body: "<html>"},
		entry{header: tar.Header{Name: "./assets/", Typeflag: tar.TypeDir, Mode: 0o755}},
		entry{header: tar.Header{Name: "./assets/app.js"}, body: "js"},
	)
	got, err := readHostile(t, data, workspace.Limits{})
	if err != nil || got["index.html"] != "<html>" || got["assets/app.js"] != "js" || len(got) != 2 {
		t.Errorf("got %v, %v", got, err)
	}
}

func TestWriterRefusesWhatTheReaderRefuses(t *testing.T) {
	w := newWorkspace(newMemS3(), workspace.Limits{})
	err := w.WriteFolder(context.Background(), "d", func(f *workspace.FolderWriter) error {
		return f.Add("../x", 1, strings.NewReader("x"))
	})
	if !errors.Is(err, workspace.ErrUnsafeEntry) {
		t.Errorf("err = %v", err)
	}
}

func TestStatKindSeesEachKindAloneWithItsIdentityAndRemoveKindDropsOne(t *testing.T) {
	ctx := context.Background()
	client := newMemS3()
	ws := workspace.New(client, "bucket", "p/", 1, "web", workspace.Limits{})
	if _, err := ws.WriteFile(ctx, "out", strings.NewReader("abc")); err != nil {
		t.Fatal(err)
	}
	client.objects[ws.FolderKey("out")] = []byte("archive!")

	file, err := ws.StatKind(ctx, "out", workspace.File)
	if err != nil || file.Kind != workspace.File || file.Size != 3 || file.ETag != `"etag-3"` || file.VersionID != "v1" || file.LastModified.IsZero() {
		t.Fatalf("file = %+v, err = %v", file, err)
	}
	folder, err := ws.StatKind(ctx, "out", workspace.Folder)
	if err != nil || folder.Kind != workspace.Folder || folder.ETag != `"etag-8"` {
		t.Fatalf("folder = %+v, err = %v", folder, err)
	}
	if err := ws.RemoveKind(ctx, "out", workspace.File); err != nil {
		t.Fatal(err)
	}
	var missing *workspace.ErrNotWritten
	if _, err := ws.StatKind(ctx, "out", workspace.File); !errors.As(err, &missing) {
		t.Errorf("the removed file is still there: %v", err)
	}
	if _, err := ws.StatKind(ctx, "out", workspace.Folder); err != nil {
		t.Errorf("the folder went with it: %v", err)
	}
	if err := ws.RemoveKind(ctx, "out", workspace.File); err != nil {
		t.Errorf("removing what is not there failed: %v", err)
	}
}
