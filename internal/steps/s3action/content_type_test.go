package s3action

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/workspace"
)

func TestPutSetsTheContentTypeFromTheFileExtension(t *testing.T) {
	f := newFixture(t, putPlan("s3://site-bucket/releases/"))
	_, _ = f.workspace().WriteFile(context.Background(), "out/site.zip", strings.NewReader("payload"))
	f.want(f.run(), "succeeded")
	if got := f.world.types["site-bucket/releases/site.zip"]; got != "application/zip" {
		t.Errorf("content type = %q", got)
	}
}

func TestPutOfAFolderSetsEachFilesContentTypeAndLargeFilesToo(t *testing.T) {
	plan := putPlan("s3://site-bucket/live/")
	plan.From = "out"
	f := newFixture(t, plan)
	big := bytes.Repeat([]byte("x"), 3000) // several 1024-byte parts: a multipart upload
	err := f.workspace().WriteFolder(context.Background(), "out", func(w *workspace.FolderWriter) error {
		if err := w.Add("index.html", 3, strings.NewReader("<h>")); err != nil {
			return err
		}
		if err := w.Add("a/app.js", int64(len(big)), bytes.NewReader(big)); err != nil {
			return err
		}
		return w.Add("LICENSE", 1, strings.NewReader("x"))
	})
	if err != nil {
		t.Fatal(err)
	}
	f.want(f.run(), "succeeded")
	want := map[string]string{
		"site-bucket/live/index.html": "text/html; charset=utf-8",
		"site-bucket/live/a/app.js":   "text/javascript; charset=utf-8",
		"site-bucket/live/LICENSE":    "application/octet-stream",
	}
	for key, contentType := range want {
		if got := f.world.types[key]; got != contentType {
			t.Errorf("%s content type = %q, want %q", key, got, contentType)
		}
	}
}
