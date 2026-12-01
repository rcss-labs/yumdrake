package s3action

import (
	"context"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/workspace"
)

func folderPutFixture(t *testing.T) *fixture {
	t.Helper()
	plan := putPlan("s3://site-bucket/live/")
	plan.From = "out"
	f := newFixture(t, plan)
	err := f.workspace().WriteFolder(context.Background(), "out", func(w *workspace.FolderWriter) error {
		if err := w.Add("index.html", 3, strings.NewReader("<h>")); err != nil {
			return err
		}
		return w.Add("a/b.js", 2, strings.NewReader("js"))
	})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestPutOfAFolderRefusedAfterSomeObjectsWentUpIsUnknownNotFailed(t *testing.T) {
	f := folderPutFixture(t)
	f.world.fail[dstAccount+" PutObject site-bucket/live/a/b.js"] = refusal(403)
	out := f.run()
	f.want(out, "unknown")
	f.noRawText(out)
	if _, ok := f.world.get(dstAccount, "site-bucket/live/index.html"); !ok {
		t.Error("the first object should have been written before the refusal")
	}
}

func TestPutOfAFolderRefusedBeforeAnythingWentUpIsFailed(t *testing.T) {
	f := folderPutFixture(t)
	f.world.fail[dstAccount+" PutObject site-bucket/live/index.html"] = refusal(403)
	out := f.run()
	f.want(out, "failed")
	f.noRawText(out)
	if got := f.world.keys(dstAccount, "site-bucket/"); len(got) != 0 {
		t.Errorf("destination holds %v", got)
	}
}
