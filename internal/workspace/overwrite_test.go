package workspace_test

import (
	"context"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/workspace"
)

func writeOneFileFolder(t *testing.T, w *workspace.Workspace, entry string) {
	t.Helper()
	err := w.WriteFolder(context.Background(), entry, func(f *workspace.FolderWriter) error {
		return f.Add("x", 1, strings.NewReader("x"))
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAFolderWrittenOverAFileOfTheSamePathReplacesIt(t *testing.T) {
	m := newMemS3()
	w := newWorkspace(m, workspace.Limits{})
	ctx := context.Background()
	if _, err := w.WriteFile(ctx, "dist", strings.NewReader("old file")); err != nil {
		t.Fatal(err)
	}
	writeOneFileFolder(t, w, "dist")
	entry, err := w.Stat(ctx, "dist")
	if err != nil || entry.Kind != workspace.Folder {
		t.Errorf("stat = %+v, %v; the later write must win", entry, err)
	}
	if got := keys(m); len(got) != 1 || !strings.HasSuffix(got[0], "/dirs/dist.tgz") {
		t.Errorf("objects = %v", got)
	}
}

func TestAFileWrittenOverAFolderOfTheSamePathReplacesIt(t *testing.T) {
	m := newMemS3()
	w := newWorkspace(m, workspace.Limits{})
	ctx := context.Background()
	writeOneFileFolder(t, w, "dist")
	if _, err := w.WriteFile(ctx, "dist", strings.NewReader("new file")); err != nil {
		t.Fatal(err)
	}
	entry, err := w.Stat(ctx, "dist")
	if err != nil || entry.Kind != workspace.File {
		t.Errorf("stat = %+v, %v", entry, err)
	}
	if got := keys(m); len(got) != 1 || !strings.HasSuffix(got[0], "/files/dist") {
		t.Errorf("objects = %v", got)
	}
}

func TestAFailedWriteLeavesTheEarlierEntryOfTheOtherKind(t *testing.T) {
	m := newMemS3()
	w := newWorkspace(m, workspace.Limits{}, workspace.WithPartSize(1024))
	ctx := context.Background()
	if _, err := w.WriteFile(ctx, "dist", strings.NewReader("old file")); err != nil {
		t.Fatal(err)
	}
	err := w.WriteFolder(ctx, "dist", func(*workspace.FolderWriter) error { return context.DeadlineExceeded })
	if err == nil {
		t.Fatal("the failed write succeeded")
	}
	if entry, err := w.Stat(ctx, "dist"); err != nil || entry.Kind != workspace.File {
		t.Errorf("stat = %+v, %v; a failed write must not remove the earlier entry", entry, err)
	}
}
