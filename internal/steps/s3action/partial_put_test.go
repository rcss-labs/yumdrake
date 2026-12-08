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
	cases := []struct {
		name      string
		failKey   string
		wantState string
		check     func(t *testing.T, f *fixture)
	}{
		{
			name:      "refused after the first object went up",
			failKey:   "site-bucket/live/a/b.js",
			wantState: "unknown",
			check: func(t *testing.T, f *fixture) {
				if _, ok := f.world.get(dstAccount, "site-bucket/live/index.html"); !ok {
					t.Error("the first object should have been written before the refusal")
				}
			},
		},
		{
			name:      "refused before anything went up",
			failKey:   "site-bucket/live/index.html",
			wantState: "failed",
			check: func(t *testing.T, f *fixture) {
				if got := f.world.keys(dstAccount, "site-bucket/"); len(got) != 0 {
					t.Errorf("destination holds %v", got)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := folderPutFixture(t)
			f.world.fail[dstAccount+" PutObject "+tc.failKey] = refusal(403)
			out := f.run()
			f.want(out, tc.wantState)
			f.noRawText(out)
			tc.check(t, f)
		})
	}
}
