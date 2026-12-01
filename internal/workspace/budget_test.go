package workspace_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/workspace"
)

func TestManySmallEntriesWhoseTotalExceedsTheLimitAreRefused(t *testing.T) {
	var entries []entry
	for i := 0; i < 30; i++ {
		entries = append(entries, entry{header: tar.Header{Name: fmt.Sprintf("f%02d", i)}, body: strings.Repeat("x", 100)})
	}
	// Each file is far below the limit; 30 of them are 3000 bytes.
	_, err := readHostile(t, archive(t, entries...), workspace.Limits{MaxUnpackedBytes: 1000, MaxEntries: 100})
	if !errors.Is(err, workspace.ErrTooLarge) {
		t.Errorf("err = %v, want ErrTooLarge", err)
	}
	// Just under the limit still unpacks.
	got, err := readHostile(t, archive(t, entries[:10]...), workspace.Limits{MaxUnpackedBytes: 1000, MaxEntries: 100})
	if err != nil || len(got) != 10 {
		t.Errorf("a total at the limit was refused: %d files, %v", len(got), err)
	}
}

// bloatedHeaders is a tar stream that expands to far more than the unpacked
// limit before its first entry header: a chain of extended headers, each as big
// as a reader accepts, followed by one small file.
func bloatedHeaders(t *testing.T, chunks int) []byte {
	t.Helper()
	var one bytes.Buffer
	tw := tar.NewWriter(&one)
	big := strings.Repeat("a", 900_000)
	if err := tw.WriteHeader(&tar.Header{Name: "pad", Typeflag: tar.TypeReg, Mode: 0o644, PAXRecords: map[string]string{"comment": big}}); err != nil {
		t.Fatal(err)
	}
	// The writer has produced the extended header and the file's header block; keep only the extended header.
	extended := one.Bytes()[:one.Len()-512]

	var raw bytes.Buffer
	for i := 0; i < chunks; i++ {
		raw.Write(extended)
	}
	tail := tar.NewWriter(&raw)
	if err := tail.WriteHeader(&tar.Header{Name: "a", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1}); err != nil {
		t.Fatal(err)
	}
	_, _ = tail.Write([]byte("x"))
	if err := tail.Close(); err != nil {
		t.Fatal(err)
	}
	var packed bytes.Buffer
	gz := gzip.NewWriter(&packed)
	_, _ = gz.Write(raw.Bytes())
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return packed.Bytes()
}

func TestAGzipStreamThatExpandsBeforeTheFirstEntryIsStoppedByTheBudget(t *testing.T) {
	data := bloatedHeaders(t, 12) // about 10 MB of headers for a 1 KiB limit
	_, err := readHostile(t, data, workspace.Limits{MaxUnpackedBytes: 1 << 10, MaxEntries: 2})
	if !errors.Is(err, workspace.ErrTooLarge) {
		t.Errorf("err = %v, want ErrTooLarge", err)
	}
}
