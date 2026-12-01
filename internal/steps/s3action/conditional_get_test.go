package s3action

import (
	"context"
	"strings"
	"testing"
)

// The object has the size the plan pinned but other bytes, so only the
// conditional read (If-Match on the pinned ETag) can tell it changed.
func TestGetOfAnObjectReplacedByOneOfTheSameSizeFailsAsChangedSincePlanning(t *testing.T) {
	plan := getPlan()
	plan.Source = pinOne("1.2.3/site.zip", []byte("planned!"))
	f := newFixture(t, plan)
	f.world.put(srcAccount, "builds/1.2.3/site.zip", []byte("replaced"))
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "changed since planning") {
		t.Errorf("failure = %q", out.FailureShort)
	}
	if _, err := f.workspace().Stat(context.Background(), "in/site.zip"); err == nil {
		t.Error("an object that is not the planned one reached the workspace")
	}
	f.noRawText(out)
}
