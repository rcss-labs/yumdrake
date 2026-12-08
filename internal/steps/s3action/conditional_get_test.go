package s3action

import (
	"context"
	"strings"
	"testing"
)

// A changed object must fail as changed since planning and never reach the workspace.
// The same-size case has the size the plan pinned but other bytes, so only the
// conditional read (If-Match on the pinned ETag) can tell it changed.
func TestGetOfAnObjectReplacedByOneOfTheSameSizeFailsAsChangedSincePlanning(t *testing.T) {
	cases := []struct {
		name     string
		pinned   []byte
		replaced []byte
	}{
		{name: "same size, other bytes", pinned: []byte("planned!"), replaced: []byte("replaced")},
		{name: "size changed", pinned: []byte("planned"), replaced: []byte("replaced afterwards")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan := getPlan()
			plan.Source = pinOne("1.2.3/site.zip", tc.pinned)
			f := newFixture(t, plan)
			f.world.put(srcAccount, "builds/1.2.3/site.zip", tc.replaced)
			out := f.run()
			f.want(out, "failed")
			if !strings.Contains(out.FailureShort, "changed since planning") {
				t.Errorf("failure = %q", out.FailureShort)
			}
			if _, err := f.workspace().Stat(context.Background(), "in/site.zip"); err == nil {
				t.Error("an object that is not the planned one reached the workspace")
			}
			f.noRawText(out)
		})
	}
}
