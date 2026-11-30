package artifacts

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func writeSource(t *testing.T, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "source.tgz")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDirStoreKeepsALargeFileAndChecksItOnTheWayBack(t *testing.T) {
	s, _ := newTestStore(t)
	files, ok := s.(FileStore)
	if !ok {
		t.Fatal("the directory store must keep files")
	}
	ctx := context.Background()
	data := make([]byte, MaxObjectBytes+1024) // more than a byte-slice copy may be
	for i := range data {
		data[i] = byte(i % 251)
	}
	key, sum, size, err := files.PutFile(ctx, 7, "web", "publish", "site.tgz", true, writeSource(t, data))
	if err != nil {
		t.Fatalf("PutFile: %v", err)
	}
	if want := "manifests/7/web/previous/publish/site.tgz"; key != want {
		t.Errorf("key = %q, want %q", key, want)
	}
	if size != int64(len(data)) || sum != sha256Hex(data) {
		t.Errorf("size %d sum %s", size, sum)
	}
	dest := filepath.Join(t.TempDir(), "back.tgz")
	if err := files.GetFile(ctx, key, sum, dest); err != nil {
		t.Fatalf("GetFile: %v", err)
	}
	got, _ := os.ReadFile(dest) //nolint:gosec // a path of this test
	if string(got) != string(data) {
		t.Error("the file came back different")
	}
	if err := files.GetFile(ctx, key, sha256Hex([]byte("other")), dest+"2"); !errors.Is(err, ErrCorrupt) {
		t.Errorf("a wrong checksum gave %v, want ErrCorrupt", err)
	}
	if _, err := os.Stat(dest + "2"); err == nil {
		t.Error("a file that failed its checksum must not be left behind")
	}
}
