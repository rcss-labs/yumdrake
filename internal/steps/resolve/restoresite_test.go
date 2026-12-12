package resolve_test

import (
	"context"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	sitePlanKey    = "manifests/40/site/publish/publish.plan.json"
	siteArchiveKey = "manifests/40/site/previous/publish/publish.tgz"
)

// The publish of run #40 overwrote a.html, deleted b.css and added c.js.
const sitePlan = `{"version":1,
 "uploads":[
  {"key":"a.html","size":2,"md5":"` + "AAAA" + `","etag":"\"old-a\""},
  {"key":"c.js","size":2,"md5":"CCCC"}],
 "deletes":["live/b.css"],"delete_etags":{"live/b.css":"\"old-b\""}}`

// siteRestoreHarness is a frontend harness plus a finished source run #40 that
// published the site step "publish" to s3://site-bucket/live/ in another
// account, and a restore task for it.
func siteRestoreHarness(t *testing.T, plan string) (*frontendHarness, queue.Claimed) {
	t.Helper()
	step := spec.Step{Name: "publish", Use: "s3-publish", Group: "site", From: "dist", To: "s3://{bucket}/live/", ToAccount: siteAccount}
	h, task := newFrontendHarness(t, []spec.Step{step})
	source := manifest.Manifest{
		RunID: sourceRunID, Environment: "prod-1", Label: "prod", AWSAccount: account,
		Services: []manifest.Service{{Name: "site", Group: "site", Steps: []manifest.StepPlan{
			{Name: "publish", Use: "s3-publish", From: "dist", To: "s3://site-bucket/live/", ToAccount: siteAccount},
		}}},
	}
	source.ID = manifest.Identity(source)
	h.deps.SourceRun = func(context.Context, int64) (store.Run, error) {
		return store.Run{ID: sourceRunID, Kind: "deploy", Manifest: mustJSON(t, source)}, nil
	}
	planSum := ""
	if plan != "" {
		h.artifacts.items[sitePlanKey] = []byte(plan)
		planSum = sha([]byte(plan))
	}
	h.deps.RestoreScopes = func(context.Context, int64) (engine.RestoreScopes, error) {
		return engine.RestoreScopes{"site": &engine.RestoreScope{Publishes: []engine.PublishSource{{
			Step: "publish", Use: "s3-publish", Bucket: "site-bucket", Prefix: "live/",
			ArchiveKey: siteArchiveKey, ArchiveSHA256: strings.Repeat("a", 64), PlanKey: sitePlanKey, PlanSHA256: planSum,
		}}}}, nil
	}
	restore := claimed(t, "prod", engine.Selection{"restore": {Services: map[string]string{"site": ""}}})
	parent := int64(sourceRunID)
	restore.Run.Kind, restore.Run.ParentRunID = "restore", &parent
	restore.Run.JobSnapshot = task.Run.JobSnapshot
	return h, restore
}

func md5Of(data string) string { return strings.Trim(etagOf([]byte(data)), `"`) }

func TestARestoreOfAPublishPlansWhatItPutsBackRemovesAndLeavesAlone(t *testing.T) {
	plan := strings.NewReplacer("AAAA", md5Of("A1"), "CCCC", md5Of("C1")).Replace(sitePlan)
	h, task := siteRestoreHarness(t, plan)
	h.world.put(siteAccount, "site-bucket/live/a.html", []byte("A1")) // still what the publish wrote: put back
	h.world.put(siteAccount, "site-bucket/live/c.js", []byte("C1"))   // added by it, still there: removed
	h.world.put(siteAccount, "site-bucket/live/b.css", []byte("B2"))  // deleted by it, somebody wrote it again: left alone
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	site := serviceOf(t, m, "site")
	if len(site.Steps) != 1 || site.Steps[0].Name != "restore-publish-publish" || site.Steps[0].Use != "restore-publish" ||
		site.Steps[0].To != "s3://site-bucket/live/" || site.Steps[0].ToAccount != siteAccount {
		t.Fatalf("steps = %+v", site.Steps)
	}
	pin := site.Steps[0].Restore
	if pin == nil || pin.SourceRun != sourceRunID || pin.SourceStep != "publish" || pin.PutBack != 1 || pin.Remove != 1 || pin.LeftAlone != 1 ||
		len(pin.Left) != 1 || pin.Left[0].Key != "b.css" || !strings.Contains(pin.Left[0].Reason, "changed since run #40") {
		t.Errorf("restore plan = %+v", pin)
	}
	if site.TargetTaskDefinition != "" || site.ECSService != "" {
		t.Errorf("a service that only published has no ECS side: %+v", site)
	}
	copyCheck, _ := check(m, "site", "previous site copy publish")
	dest, _ := check(m, "site", "destination reachable publish")
	if copyCheck.Status != "passed" || dest.Status != "passed" ||
		!strings.Contains(dest.Detail, "1 file will be put back, 1 removed and 1 left alone because it changed since run #") {
		t.Errorf("checks = %+v / %+v", copyCheck, dest)
	}
	for _, call := range h.world.callsBy(account) {
		if strings.Contains(call, "site-bucket") {
			t.Errorf("the environment's account touched the destination: %s", call)
		}
	}
	// What the plan saw of the live prefix is not part of the identity.
	before := m.ID
	h.world.put(siteAccount, "site-bucket/live/b.css", []byte("B3"))
	_, m2 := h.run(t, task)
	if m2.ID != before {
		t.Error("a change of the live prefix changed the manifest identity")
	}
}

func TestARestoreWhoseSavedCopyHasExpiredFailsTheCheck(t *testing.T) {
	h, task := siteRestoreHarness(t, sitePlan)
	delete(h.artifacts.items, sitePlanKey)
	out, m := h.run(t, task)
	c, found := check(m, "site", "previous site copy publish")
	if out.State != "failed" || !found || c.Status != "failed" || !strings.Contains(c.Detail, "the saved copy of the previous site has expired or is missing") {
		t.Errorf("state %q, check %+v", out.State, c)
	}
}

func TestARestoreWithNothingToPutBackFailsTheCheck(t *testing.T) {
	plan := strings.NewReplacer("AAAA", md5Of("A1"), "CCCC", md5Of("C1")).Replace(sitePlan)
	h, task := siteRestoreHarness(t, plan)
	h.world.put(siteAccount, "site-bucket/live/a.html", []byte("A2"))
	h.world.put(siteAccount, "site-bucket/live/c.js", []byte("C2"))
	h.world.put(siteAccount, "site-bucket/live/b.css", []byte("B2"))
	out, m := h.run(t, task)
	c, _ := check(m, "site", "destination reachable publish")
	if out.State != "failed" || c.Status != "failed" || !strings.Contains(c.Detail, "nothing can be restored: all 3 files changed since run #40") {
		t.Errorf("state %q, check %+v", out.State, c)
	}
}

func TestRestoreCheckReadsAVersion2Plan(t *testing.T) {
	plan := strings.NewReplacer("AAAA", md5Of("A1"), "CCCC", md5Of("C1"), `"version":1`, `"version":2`).Replace(sitePlan)
	h, task := siteRestoreHarness(t, plan)
	h.world.put(siteAccount, "site-bucket/live/a.html", []byte("A1"))
	h.world.put(siteAccount, "site-bucket/live/c.js", []byte("C1"))
	h.world.put(siteAccount, "site-bucket/live/b.css", []byte("B2"))
	_, m := h.run(t, task)
	copyCheck, _ := check(m, "site", "previous site copy publish")
	if copyCheck.Status != "passed" {
		t.Errorf("previous site copy check = %+v", copyCheck)
	}
}

func TestRestoreCheckAsksForTheHeadersOfAFileThePublishWrote(t *testing.T) {
	plan := strings.NewReplacer("AAAA", md5Of("A1"), "CCCC", md5Of("C1"), `"version":1`, `"version":2`).Replace(sitePlan)
	h, task := siteRestoreHarness(t, plan)
	h.world.put(siteAccount, "site-bucket/live/a.html", []byte("A1"))
	h.world.put(siteAccount, "site-bucket/live/c.js", []byte("C1"))
	h.world.put(siteAccount, "site-bucket/live/b.css", []byte("B2"))
	h.run(t, task)
	if calls := strings.Join(h.world.callsBy(siteAccount), "\n"); !strings.Contains(calls, siteAccount+" HeadObject site-bucket/live/a.html") {
		t.Errorf("no HeadObject of the file the publish wrote; calls:\n%s", calls)
	}
}

func TestRestoreCheckFailsWhenTheHeadersOfALiveFileCannotBeRead(t *testing.T) {
	plan := strings.NewReplacer("AAAA", md5Of("A1"), "CCCC", md5Of("C1"), `"version":1`, `"version":2`).Replace(sitePlan)
	h, task := siteRestoreHarness(t, plan)
	h.world.put(siteAccount, "site-bucket/live/a.html", []byte("A1"))
	h.world.put(siteAccount, "site-bucket/live/c.js", []byte("C1"))
	h.world.put(siteAccount, "site-bucket/live/b.css", []byte("B2"))
	h.world.unreadable[siteAccount+" site-bucket/live/a.html"] = true
	out, m := h.run(t, task)
	dest, _ := check(m, "site", "destination reachable publish")
	if out.State != "failed" || dest.Status != "failed" || !strings.Contains(dest.Detail, "comparing the live files") {
		t.Errorf("state %q, destination check %+v", out.State, dest)
	}
}

func TestRestoreCheckReadsTheHeadersOncePerFileAndLogsOneLine(t *testing.T) {
	plan := `{"version":2,"uploads":[
  {"key":"a.html","size":2,"md5":"` + md5Of("A1") + `"},
  {"key":"b.css","size":2,"md5":"` + md5Of("B1") + `"},
  {"key":"c.js","size":2,"md5":"` + md5Of("C1") + `"}]}`
	h, task := siteRestoreHarness(t, plan)
	for key, body := range map[string]string{"a.html": "A1", "b.css": "B1", "c.js": "C1"} {
		h.world.put(siteAccount, "site-bucket/live/"+key, []byte(body))
	}
	out, _ := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	heads := 0
	for _, call := range h.world.callsBy(siteAccount) {
		if strings.Contains(call, " HeadObject site-bucket/live/") {
			heads++
		}
	}
	if heads != 3 {
		t.Errorf("HeadObject calls = %d, want one per file (3)", heads)
	}
	lines := 0
	for _, line := range strings.Split(h.env.text(), "\n") {
		if strings.Contains(line, "s3:HeadObject") {
			lines++
		}
	}
	if lines != 1 {
		t.Errorf("run-log lines for the header reads = %d, want 1:\n%s", lines, h.env.text())
	}
}
