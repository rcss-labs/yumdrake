package terragrunt

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/rcss-labs/yumdrake/internal/secrets"
	"github.com/rcss-labs/yumdrake/internal/steps/runcode"
	"github.com/rcss-labs/yumdrake/internal/workspace"
)

func TestOpenMatchesOpenSSL(t *testing.T) {
	requireOpenSSL(t)
	key, err := NewPlanKey()
	if err != nil {
		t.Fatal(err)
	}
	want := []byte(`{"resource_changes":[]}` + strings.Repeat("x", 1000))
	dir := t.TempDir()
	plain := filepath.Join(dir, "plain")
	if err := os.WriteFile(plain, want, 0o600); err != nil {
		t.Fatal(err)
	}
	iv := "00112233445566778899aabbccddeeff"
	cmd := exec.Command("openssl", "enc", "-aes-256-cbc", "-K", key.Hex(), "-iv", iv, "-a", "-in", plain) //nolint:gosec // openssl with this test's own key and files
	body, err := cmd.Output()
	if err != nil {
		t.Fatalf("openssl: %v", err)
	}
	sealed := append([]byte(iv+"\n"), body...)
	got, err := Open(key, sealed)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("Open returned %d bytes that differ from the %d sealed", len(got), len(want))
	}
}

func TestOpenRefusesGarbage(t *testing.T) {
	key, _ := NewPlanKey()
	other, _ := NewPlanKey()
	goodIV := strings.Repeat("ab", 16)
	cases := map[string]string{
		"empty":           "",
		"no newline":      goodIV,
		"short iv":        "abcd\nAAAA\n",
		"non hex iv":      strings.Repeat("zz", 16) + "\nAAAA\n",
		"not base64":      goodIV + "\n!!!!\n",
		"not a block":     goodIV + "\nAAAA\n",
		"empty body":      goodIV + "\n",
		"wrong key bytes": goodIV + "\n" + strings.Repeat("A", 44) + "\n",
	}
	for name, sealed := range cases {
		got, err := Open(key, []byte(sealed))
		if err == nil {
			t.Errorf("%s: Open succeeded with %q", name, got)
			continue
		}
		if strings.Contains(err.Error(), "AAAA") || strings.Contains(err.Error(), key.Hex()) {
			t.Errorf("%s: the error quotes content: %v", name, err)
		}
	}
	// A real file opened with another key must not return the content.
	requireOpenSSL(t)
	sealed := sealWithOpenSSL(t, key, []byte("secret plan"))
	if got, err := Open(other, sealed); err == nil && string(got) == "secret plan" {
		t.Error("Open with another key returned the content")
	}
}

func TestWrapUnwrapKey(t *testing.T) {
	ctx := context.Background()
	keys := secrets.LocalKeys{Shared: bytes.Repeat([]byte{1}, 32), Runner: bytes.Repeat([]byte{2}, 32)}
	cipher, err := secrets.NewLocalFor(secrets.ServiceRunner, keys)
	if err != nil {
		t.Fatalf("NewLocalFor: %v", err)
	}
	key, err := NewPlanKey()
	if err != nil {
		t.Fatal(err)
	}
	if len(key.Hex()) != 64 {
		t.Fatalf("Hex has %d characters, want 64", len(key.Hex()))
	}
	if _, err := hex.DecodeString(key.Hex()); err != nil {
		t.Fatalf("Hex is not hex: %v", err)
	}
	other, _ := NewPlanKey()
	if other == key {
		t.Fatal("two keys are equal")
	}
	wrapped, err := WrapKey(ctx, cipher, key)
	if err != nil {
		t.Fatalf("WrapKey: %v", err)
	}
	if bytes.Contains(wrapped, key[:]) || strings.Contains(string(wrapped), key.Hex()) {
		t.Error("the wrapped key holds the key in the clear")
	}
	got, err := UnwrapKey(ctx, cipher, wrapped)
	if err != nil || got != key {
		t.Fatalf("UnwrapKey = %v, %v", got == key, err)
	}
	// Wrapped for another purpose does not unwrap.
	foreign, err := cipher.Encrypt(ctx, "artifact", key[:])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := UnwrapKey(ctx, cipher, foreign); err == nil {
		t.Error("UnwrapKey accepted a value sealed for another purpose")
	}
	// The right purpose but the wrong length is refused.
	short, err := cipher.Encrypt(ctx, KeyPurpose, []byte("short"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := UnwrapKey(ctx, cipher, short); err == nil {
		t.Error("UnwrapKey accepted a key of the wrong length")
	}
}

func TestReadPlans(t *testing.T) {
	requireOpenSSL(t)
	ctx := context.Background()
	key, _ := NewPlanKey()
	files := map[string][]byte{
		"index":                  []byte("live/b\nlive/a\n.\n"),
		"live/a/tfplan.enc":      []byte("opaque plan a"),
		"live/a/tfplan.json.enc": sealWithOpenSSL(t, key, []byte(`{"unit":"a"}`)),
		"live/b/tfplan.enc":      []byte("opaque plan b"),
		"live/b/tfplan.json.enc": sealWithOpenSSL(t, key, []byte(`{"unit":"b"}`)),
		"tfplan.enc":             []byte("opaque root"),
		"tfplan.json.enc":        sealWithOpenSSL(t, key, []byte(`{"unit":"root"}`)),
	}
	ws, kept := workspaceWithFolder(t, "plans", files)
	plans, err := ReadPlans(ctx, ws, kept, key)
	if err != nil {
		t.Fatalf("ReadPlans: %v", err)
	}
	var got []string
	for _, p := range plans {
		got = append(got, p.Unit+"="+string(p.ShowJSON))
	}
	want := `.={"unit":"root"} live/a={"unit":"a"} live/b={"unit":"b"}`
	if strings.Join(got, " ") != want {
		t.Errorf("ReadPlans = %q, want %q", strings.Join(got, " "), want)
	}
}

func TestReadPlansRefusesUnlistedUnit(t *testing.T) {
	requireOpenSSL(t)
	ctx := context.Background()
	key, _ := NewPlanKey()
	sealed := sealWithOpenSSL(t, key, []byte(`{}`))
	cases := map[string]map[string][]byte{
		"unit in the folder but not in the index": {
			"index": []byte("a\n"), "a/tfplan.json.enc": sealed, "b/tfplan.json.enc": sealed,
		},
		"unit in the index without a file": {
			"index": []byte("a\nb\n"), "a/tfplan.json.enc": sealed,
		},
		"parent segment": {
			"index": []byte("../a\n"), "a/tfplan.json.enc": sealed,
		},
		"inner parent segment": {
			"index": []byte("a/../b\n"), "a/tfplan.json.enc": sealed,
		},
		"leading slash": {
			"index": []byte("/a\n"), "a/tfplan.json.enc": sealed,
		},
		"no index": {
			"a/tfplan.json.enc": sealed,
		},
	}
	for name, files := range cases {
		ws, kept := workspaceWithFolder(t, "plans", files)
		if plans, err := ReadPlans(ctx, ws, kept, key); err == nil {
			t.Errorf("%s: ReadPlans succeeded with %d units", name, len(plans))
		}
	}
}

func TestReadPlansRefusesAChangedFolder(t *testing.T) {
	requireOpenSSL(t)
	key, _ := NewPlanKey()
	ws, kept := workspaceWithFolder(t, "plans", map[string][]byte{
		"index": []byte("a\n"), "a/tfplan.json.enc": sealWithOpenSSL(t, key, []byte(`{}`)),
	})
	kept.ETag = `"someone-else"`
	_, err := ReadPlans(context.Background(), ws, kept, key)
	var changed *workspace.ErrChanged
	if !errors.As(err, &changed) {
		t.Fatalf("ReadPlans error = %v, want *workspace.ErrChanged", err)
	}
}

func TestReadOutputs(t *testing.T) {
	requireOpenSSL(t)
	ctx := context.Background()
	key, _ := NewPlanKey()
	store := newMemS3()
	ws := workspace.New(store, "bucket", "p/", 7, "runner", workspace.Limits{})
	if _, err := ws.WriteFile(ctx, "out/outputs.json.enc", bytes.NewReader(sealWithOpenSSL(t, key, []byte(`{"a":1}`)))); err != nil {
		t.Fatal(err)
	}
	entry, err := ws.Stat(ctx, "out/outputs.json.enc")
	if err != nil {
		t.Fatal(err)
	}
	kept := runcode.KeptOutput{Path: "out/outputs.json.enc", Kind: "file", ETag: entry.ETag, VersionID: entry.VersionID}
	got, err := ReadOutputs(ctx, ws, kept, key)
	if err != nil || string(got) != `{"a":1}` {
		t.Fatalf("ReadOutputs = %q, %v", got, err)
	}
}

func requireOpenSSL(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("openssl is not installed")
	}
}

// sealWithOpenSSL seals plain exactly as the task scripts do.
func sealWithOpenSSL(t *testing.T, key PlanKey, plain []byte) []byte {
	t.Helper()
	iv := "0123456789abcdef0123456789abcdef"
	cmd := exec.Command("openssl", "enc", "-aes-256-cbc", "-K", key.Hex(), "-iv", iv, "-a") //nolint:gosec // openssl with this test's own key and files
	cmd.Stdin = bytes.NewReader(plain)
	body, err := cmd.Output()
	if err != nil {
		t.Fatalf("openssl: %v", err)
	}
	return append([]byte(iv+"\n"), body...)
}

// workspaceWithFolder stores files as one folder entry and returns the
// workspace and the KeptOutput pinned to it.
func workspaceWithFolder(t *testing.T, entry string, files map[string][]byte) (*workspace.Workspace, runcode.KeptOutput) {
	t.Helper()
	ctx := context.Background()
	store := newMemS3()
	ws := workspace.New(store, "bucket", "p/", 7, "runner", workspace.Limits{})
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "./" + name, Size: int64(len(content)), Mode: 0o644}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	store.objects[ws.FolderKey(entry)] = archive.Bytes()
	e, err := ws.StatKind(ctx, entry, workspace.Folder)
	if err != nil {
		t.Fatalf("StatKind: %v", err)
	}
	return ws, runcode.KeptOutput{Path: entry, Kind: "folder", ETag: e.ETag, VersionID: e.VersionID}
}

// memS3 is the small part of S3 the workspace reads and writes here; a GET
// pinned to an ETag is refused when the object's ETag differs.
type memS3 struct {
	workspace.S3
	objects map[string][]byte
}

func newMemS3() *memS3 { return &memS3{objects: map[string][]byte{}} }

func etagOf(data []byte) string {
	sum := sha256.Sum256(data)
	return `"` + hex.EncodeToString(sum[:8]) + `"`
}

func (m *memS3) PutObject(_ context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	data, err := io.ReadAll(in.Body)
	if err != nil {
		return nil, err
	}
	m.objects[aws.ToString(in.Key)] = data
	return &s3.PutObjectOutput{}, nil
}

func (m *memS3) GetObject(_ context.Context, in *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	data, ok := m.objects[aws.ToString(in.Key)]
	if !ok {
		return nil, &s3types.NoSuchKey{}
	}
	if in.IfMatch != nil && aws.ToString(in.IfMatch) != etagOf(data) {
		return nil, &s3types.NoSuchKey{}
	}
	return &s3.GetObjectOutput{Body: io.NopCloser(bytes.NewReader(data)), ContentLength: aws.Int64(int64(len(data)))}, nil
}

func (m *memS3) HeadObject(_ context.Context, in *s3.HeadObjectInput, _ ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	data, ok := m.objects[aws.ToString(in.Key)]
	if !ok {
		return nil, &s3types.NotFound{}
	}
	return &s3.HeadObjectOutput{ContentLength: aws.Int64(int64(len(data))), ETag: aws.String(etagOf(data))}, nil
}

func (m *memS3) DeleteObjects(_ context.Context, in *s3.DeleteObjectsInput, _ ...func(*s3.Options)) (*s3.DeleteObjectsOutput, error) {
	for _, id := range in.Delete.Objects {
		delete(m.objects, aws.ToString(id.Key))
	}
	return &s3.DeleteObjectsOutput{}, nil
}
