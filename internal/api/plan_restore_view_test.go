package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
)

// A site restore shows how many files go back, are removed and are left alone,
// and which, but never where the saved copies are kept.
func TestPlanViewShowsASiteRestoreWithoutTheStoredCopyKeys(t *testing.T) {
	site := manifest.Service{Name: "site", Steps: []manifest.StepPlan{{
		Name: "restore-publish-publish", Use: "restore-publish", To: "s3://site/live/", ToAccount: "666677778888",
		Restore: &manifest.RestorePublish{
			SourceRun: 7, SourceStep: "publish", Bucket: "site", Prefix: "live/",
			ArchiveKey: "manifests/7/site/previous/publish/publish.tgz", ArchiveSHA256: "aaaa", PlanKey: "manifests/7/site/publish/publish.plan.json", PlanSHA256: "bbbb",
			PutBack: 4, Remove: 2, LeftAlone: 1, Left: []manifest.LeftAlone{{Key: "a.html", Reason: "changed since run #7"}},
		},
	}}}
	raw, err := json.Marshal(planOf(manifest.Manifest{Services: []manifest.Service{site}}))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"put_back":4`, `"remove":2`, `"left_alone":1`, `"reason":"changed since run #7"`, `"source_run":7`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("plan = %s, want it to contain %s", raw, want)
		}
	}
	for _, leaked := range []string{"manifests/7", "aaaa", "bbbb", "archive_key", "plan_key"} {
		if strings.Contains(string(raw), leaked) {
			t.Errorf("plan = %s leaks %s", raw, leaked)
		}
	}
}
