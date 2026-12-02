package resolve

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// A local file failure (the runner's temp directory, say) names the system error, not "RequestFailed",
// and does not print the path.
func TestErrorDetailNamesLocalFileErrors(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{&fs.PathError{Op: "mkdir", Path: "/tmp/yumdrake-publish-123", Err: syscall.EACCES}, "making a directory failed: permission denied"},
		{&fs.PathError{Op: "write", Path: "/tmp/x", Err: syscall.ENOSPC}, "making a directory failed: no space left on device"},
	} {
		got := ErrorDetail("making a directory", tc.err)
		if got != tc.want {
			t.Errorf("ErrorDetail(%v) = %q, want %q", tc.err, got, tc.want)
		}
		if strings.Contains(got, "/tmp") {
			t.Errorf("ErrorDetail leaks the path: %q", got)
		}
	}
}

func TestErrorDetailOfARealMkdirInAReadOnlyDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write anywhere")
	}
	dir := t.TempDir()
	// Read and search only: creating an entry fails. The directory stays empty, so the test's
	// cleanup can still remove it.
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	_, err := os.MkdirTemp(filepath.Join(dir), "x-")
	if got := ErrorDetail("making a directory", err); got != "making a directory failed: permission denied" {
		t.Errorf("ErrorDetail = %q", got)
	}
}
