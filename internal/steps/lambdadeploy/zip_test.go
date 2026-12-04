package lambdadeploy

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/workspace"
)

// tarball is a tar.gz of regular files in the order given.
func tarball(t *testing.T, files [][2]string, extra ...tar.Header) []byte {
	t.Helper()
	var buffer bytes.Buffer
	gz := gzip.NewWriter(&buffer)
	tw := tar.NewWriter(gz)
	for _, file := range files {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: file[0], Size: int64(len(file[1])), Mode: 0o600}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(file[1]))
	}
	for i := range extra {
		if err := tw.WriteHeader(&extra[i]); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func zipOfTarball(t *testing.T, archive []byte) ([]byte, error) {
	t.Helper()
	return zipFolder(func(visit func(string, int64, io.Reader) error) error {
		return workspace.Unpack(bytes.NewReader(archive), workspace.Limits{MaxUnpackedBytes: 1 << 20, MaxEntries: 100}, visit)
	})
}

// Review focus 1: the same files give the same bytes, whatever order they
// came in and whenever they were made.
func TestTheSameFolderZippedTwiceGivesTheSameBytes(t *testing.T) {
	first, err := zipOfTarball(t, tarball(t, [][2]string{{"index.js", "console.log(1)"}, {"lib/util.js", "x"}, {"bootstrap", "#!/bin/sh"}}))
	if err != nil {
		t.Fatal(err)
	}
	second, err := zipOfTarball(t, tarball(t, [][2]string{{"bootstrap", "#!/bin/sh"}, {"lib/util.js", "x"}, {"index.js", "console.log(1)"}}))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) || codeSHA256(first) != codeSHA256(second) {
		t.Fatal("the same files in another order gave other bytes")
	}
	reader, err := zip.NewReader(bytes.NewReader(first), int64(len(first)))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, file := range reader.File {
		names = append(names, file.Name)
		wantMode := uint32(0o644)
		if file.Name == "bootstrap" {
			wantMode = 0o755
		}
		if uint32(file.Mode().Perm()) != wantMode {
			t.Errorf("%s has mode %o, want %o", file.Name, file.Mode().Perm(), wantMode)
		}
		if !file.Modified.Equal(zipTime) {
			t.Errorf("%s has time %v", file.Name, file.Modified)
		}
	}
	if strings.Join(names, ",") != "bootstrap,index.js,lib/util.js" {
		t.Errorf("names = %v", names)
	}
}

func TestADifferentFileGivesADifferentHash(t *testing.T) {
	a, _ := zipOfTarball(t, tarball(t, [][2]string{{"index.js", "console.log(1)"}}))
	b, _ := zipOfTarball(t, tarball(t, [][2]string{{"index.js", "console.log(2)"}}))
	c, _ := zipOfTarball(t, tarball(t, [][2]string{{"other.js", "console.log(1)"}}))
	if codeSHA256(a) == codeSHA256(b) || codeSHA256(a) == codeSHA256(c) {
		t.Fatal("different files gave the same hash")
	}
}

func TestALinkInTheWorkspaceFolderIsRefused(t *testing.T) {
	archive := tarball(t, [][2]string{{"index.js", "x"}}, tar.Header{Typeflag: tar.TypeSymlink, Name: "evil", Linkname: "/etc/passwd"})
	if _, err := zipOfTarball(t, archive); !errors.Is(err, workspace.ErrUnsafeEntry) {
		t.Fatalf("err = %v, want an unsafe entry", err)
	}
}
