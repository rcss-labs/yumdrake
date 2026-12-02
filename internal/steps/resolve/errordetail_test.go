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

func TestErrorDetailOfARealMkdirThatFails(t *testing.T) {
	// A temporary directory inside a regular file cannot be made: a real system error, no
	// permission changes needed.
	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := os.MkdirTemp(file, "x-")
	if got := ErrorDetail("making a directory", err); got != "making a directory failed: not a directory" {
		t.Errorf("ErrorDetail = %q", got)
	}
}
