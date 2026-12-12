package s3publish

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/steps/sitediff"
)

// savedPlanOf reads the plan a step saved, from the artifact store.
func (f *fixture) savedPlanOf(ref *ArchiveRef) savedPlan {
	f.t.Helper()
	data, err := f.store.Get(context.Background(), ref.PlanKey, ref.PlanSHA256)
	if err != nil {
		f.t.Fatal(err)
	}
	var plan savedPlan
	if err := json.Unmarshal(data, &plan); err != nil {
		f.t.Fatal(err)
	}
	return plan
}

func uploadOf(t *testing.T, plan savedPlan, key string) plannedFile {
	t.Helper()
	for _, u := range plan.Uploads {
		if u.Key == key {
			return u
		}
	}
	t.Fatalf("the plan has no upload of %s: %+v", key, plan.Uploads)
	return plannedFile{}
}

func TestAPublishRecordsTheHeadersItWroteInItsPlan(t *testing.T) {
	f := newFixture(t)
	f.plan.CacheControl = []manifest.CacheHeader{{Match: "*.js", Value: "public, max-age=31536000, immutable"}}
	f.folder(map[string]string{"index.html": "<html>", "app.js": "js"})
	out := f.run()
	f.want(out, "succeeded")
	plan := f.savedPlanOf(f.result(out).Archive)
	if plan.Version != sitediff.HeadersVersion {
		t.Errorf("plan version = %d, want %d", plan.Version, sitediff.HeadersVersion)
	}
	if u := uploadOf(t, plan, "app.js"); u.ContentType != "text/javascript; charset=utf-8" || u.CacheControl != "public, max-age=31536000, immutable" {
		t.Errorf("app.js upload = %+v", u)
	}
	if u := uploadOf(t, plan, "index.html"); u.ContentType != "text/html; charset=utf-8" || u.CacheControl != "" {
		t.Errorf("index.html upload = %+v", u)
	}
	for _, key := range []string{"app.js", "index.html"} {
		u, o := uploadOf(t, plan, key), f.object(key)
		if o.contentType != u.ContentType || o.cacheControl != u.CacheControl {
			t.Errorf("%s: wrote %q %q, plan says %q %q", key, o.contentType, o.cacheControl, u.ContentType, u.CacheControl)
		}
	}
}

func TestARestorePutBackRecordsTheArchivedHeaders(t *testing.T) {
	f, r := aSite(t)
	out := f.restore(r)
	f.wantRestored(out, "succeeded", r)
	plan := f.savedPlanOf(f.result(out).Archive)
	if plan.Version != sitediff.HeadersVersion {
		t.Errorf("plan version = %d, want %d", plan.Version, sitediff.HeadersVersion)
	}
	if u := uploadOf(t, plan, "a.html"); u.ContentType != "text/html; charset=latin1" || u.CacheControl != "max-age=1" {
		t.Errorf("a.html put back = %+v", u)
	}
	if u := uploadOf(t, plan, "b.css"); u.ContentType != "text/css" || u.CacheControl != "" {
		t.Errorf("b.css put back = %+v", u)
	}
}

// A plan saved before headers were recorded (version 1) still restores, and
// the live headers are not read for it.
func TestARestoreReadsAVersion1Plan(t *testing.T) {
	f, r := aSite(t)
	data, err := f.store.Get(context.Background(), r.result.Archive.PlanKey, r.result.Archive.PlanSHA256)
	if err != nil {
		t.Fatal(err)
	}
	var plan savedPlan
	if err := json.Unmarshal(data, &plan); err != nil {
		t.Fatal(err)
	}
	plan.Version = 1
	for i := range plan.Uploads {
		plan.Uploads[i].ContentType, plan.Uploads[i].CacheControl = "", ""
	}
	old, _ := json.Marshal(plan)
	key, sum, err := f.store.Put(context.Background(), runNumber, "web", ArchiveKind, "publish.v1.plan.json", false, old)
	if err != nil {
		t.Fatal(err)
	}
	r.tamper = func(pin *manifest.RestorePublish) { pin.PlanKey, pin.PlanSHA256 = key, sum }
	f.world.mu.Lock()
	f.world.calls = nil
	f.world.mu.Unlock()
	f.wantRestored(f.restore(r), "succeeded", r)
	if got := liveFiles(f.world, "live/"); !equalMaps(got, map[string]string{"a.html": "A0", "b.css": "B0"}) {
		t.Errorf("after the restore: %v", got)
	}
	if n := f.world.count(" HeadObject "); n != 0 {
		t.Errorf("%d HeadObject calls for a version 1 plan", n)
	}
}

// Depends on sitediff.Classify comparing headers (task T5).
func TestARestoreLeavesAFileWhoseCacheControlChangedSinceThePublish(t *testing.T) {
	f, r := aSite(t)
	// Somebody changes only the Cache-Control of a.html and c.js in place: the bytes and the ETag stay.
	for _, key := range []string{"a.html", "c.js"} {
		o := f.object(key)
		o.cacheControl = "no-store"
		f.world.putObject(dstAccount, siteBucket+"/live/"+key, o)
	}

	out := f.restore(r)
	f.wantRestored(out, "succeeded", r)
	for key, data := range map[string]string{"a.html": "A1", "c.js": "C1"} {
		if got := f.object(key); string(got.data) != data || got.cacheControl != "no-store" {
			t.Errorf("%s = %+v, want it left alone", key, got)
		}
	}
	if got := f.object("b.css"); string(got.data) != "B0" {
		t.Errorf("b.css = %+v, want it put back", got)
	}
	plan := f.savedPlanOf(f.result(out).Archive)
	left := map[string]bool{}
	for _, skipped := range plan.LeftAlone {
		left[skipped.Key] = true
	}
	if !left["a.html"] || !left["c.js"] {
		t.Errorf("left alone = %+v, want a.html and c.js named", plan.LeftAlone)
	}
}

// Depends on sitediff.Classify reading headers through the HeadersOf hook (task T5).
func TestARestoreThatCannotReadHeadersChangesNothing(t *testing.T) {
	f, r := aSite(t)
	f.world.fail[" HeadObject "+siteBucket+"/live/"] = errDropped
	f.world.mu.Lock()
	f.world.calls = nil
	f.world.mu.Unlock()
	r.env = &runnertest.Env{Attempt: 1}
	out := f.restore(r)
	f.wantRestored(out, "failed", r)
	if out.FailureShort != "could not read the headers of the live files; nothing was changed" {
		t.Errorf("failure = %q", out.FailureShort)
	}
	f.noRawText(out)
	f.noChange()
	if got := liveFiles(f.world, "live/"); !equalMaps(got, map[string]string{"a.html": "A1", "c.js": "C1"}) {
		t.Errorf("the site changed: %v", got)
	}
}

func TestPublishLogsCountOneFileInTheSingular(t *testing.T) {
	f := newFixture(t)
	f.live(map[string]string{"a.js": "old"})
	f.folder(map[string]string{"a.js": "new"})
	f.want(f.run(), "succeeded")
	text := f.logText()
	for _, want := range []string{"Read 1 file (", "holds 1 object.", "(1 object, ", "0 new files can be removed again"} {
		if !strings.Contains(text, want) {
			t.Errorf("the log lacks %q:\n%s", want, text)
		}
	}
	for _, bad := range []string{"1 files", "1 objects"} {
		if strings.Contains(text, bad) {
			t.Errorf("the log says %q:\n%s", bad, text)
		}
	}
}
