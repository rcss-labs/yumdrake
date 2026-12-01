package workspace_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/workspace"
)

// cutShort yields data and then fails the way Go's HTTP client does when a
// response body ends before its Content-Length.
func cutShort(data []byte) io.Reader {
	return io.MultiReader(bytes.NewReader(data), failingReader{io.ErrUnexpectedEOF})
}

type failingReader struct{ err error }

func (f failingReader) Read([]byte) (int, error) { return 0, f.err }

func TestUploadOfASourceCutShortStoresNothingAndAbortsTheMultipart(t *testing.T) {
	for name, size := range map[string]int{"inside the first part": 100, "after one full part": 1024, "inside the second part": 1500, "after two full parts": 2048} {
		t.Run(name, func(t *testing.T) {
			m := newMemS3()
			_, err := workspace.Upload(context.Background(), m, "ws-bucket", "k", cutShort(bytes.Repeat([]byte("x"), size)), 1024)
			if err == nil {
				t.Fatal("a truncated source was stored as a complete object")
			}
			if len(m.objects) != 0 || m.puts != 0 || m.multipart != 0 {
				t.Errorf("stored %v (puts %d, multipart %d)", keys(m), m.puts, m.multipart)
			}
			if len(m.uploads) != 0 {
				t.Errorf("%d multipart uploads left open (aborted %d)", len(m.uploads), m.aborted)
			}
			if size >= 1024 && m.aborted != 1 {
				t.Errorf("aborted = %d, want 1", m.aborted)
			}
		})
	}
}

func TestUploadOfACleanSourceStillEndsAtEOF(t *testing.T) {
	m := newMemS3()
	n, err := workspace.Upload(context.Background(), m, "ws-bucket", "k", bytes.NewReader(bytes.Repeat([]byte("y"), 2048)), 1024)
	if err != nil || n != 2048 || len(m.objects["k"]) != 2048 {
		t.Errorf("n = %d, err = %v", n, err)
	}
}

func TestWriteFolderWhoseFillFailsStoresNoEntry(t *testing.T) {
	for name, size := range map[string]int{"small": 10, "past one part": 5000} {
		t.Run(name, func(t *testing.T) {
			m := newMemS3()
			w := newWorkspace(m, workspace.Limits{}, workspace.WithPartSize(1024))
			payload := make([]byte, size)
			_, _ = rand.Read(payload) // incompressible, so the archive spans parts
			err := w.WriteFolder(context.Background(), "d", func(f *workspace.FolderWriter) error {
				if err := f.Add("a", int64(len(payload)), bytes.NewReader(payload)); err != nil {
					return err
				}
				return io.ErrUnexpectedEOF
			})
			if !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Errorf("err = %v, want the fill function's error", err)
			}
			if len(m.objects) != 0 || len(m.uploads) != 0 {
				t.Errorf("stored %v, open uploads %d", keys(m), len(m.uploads))
			}
			if _, statErr := w.Stat(context.Background(), "d"); statErr == nil {
				t.Error("an entry exists for a failed fill")
			}
		})
	}
}
