package s3publish

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
)

// archived reads the archive a result points to.
func (f *fixture) archived(res Result) (map[string]ObjectMeta, map[string]string) {
	f.t.Helper()
	dest := filepath.Join(f.t.TempDir(), "a.tgz")
	if err := f.store.GetFile(context.Background(), res.Archive.Key, res.Archive.SHA256, dest); err != nil {
		f.t.Fatal(err)
	}
	fh, err := os.Open(dest) //nolint:gosec // a path of this test
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = fh.Close() }()
	metas, data := map[string]ObjectMeta{}, map[string]string{}
	if _, err := ReadArchive(fh, func(meta ObjectMeta, r io.Reader) error {
		b, _ := io.ReadAll(r)
		metas[meta.Key], data[meta.Key] = meta, string(b)
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
	return metas, data
}

// ---- headers of unchanged files (point 8) ----

func TestAChangedCacheControlRuleReuploadsAnIdenticalFile(t *testing.T) {
	cases := []struct {
		name  string
		setup func(f *fixture)
		check func(t *testing.T, f *fixture, out queue.Outcome)
	}{
		{
			name: "cache-control rule changed",
			setup: func(f *fixture) {
				f.live(map[string]string{"app.js": "js", "index.html": "<html>"}) // as published under the old rules: no cache header
				f.plan.CacheControl = []manifest.CacheHeader{{Match: "*.js", Value: "public, max-age=31536000, immutable"}}
				f.folder(map[string]string{"app.js": "js", "index.html": "<html>"})
			},
			check: func(t *testing.T, f *fixture, out queue.Outcome) {
				res := f.result(out)
				if res.Uploaded != 1 || res.Unchanged != 1 {
					t.Errorf("result = %+v, want the identical app.js uploaded again for its header and index.html left alone", res)
				}
				if o, _ := f.world.get(dstAccount, siteBucket+"/live/app.js"); o.cacheControl != "public, max-age=31536000, immutable" {
					t.Errorf("app.js cache control = %q", o.cacheControl)
				}
				if !strings.Contains(f.logText(), "1 files only need new headers") {
					t.Errorf("the log does not count them:\n%s", f.logText())
				}
				metas, _ := f.archived(res)
				if metas["app.js"].Reason != "overwritten" {
					t.Errorf("the replaced header copy is not archived as overwritten: %+v", metas)
				}
			},
		},
		{
			name: "content type changed",
			setup: func(f *fixture) {
				f.world.putObject(dstAccount, siteBucket+"/live/index.html", object{data: []byte("<html>"), etag: etagOf([]byte("<html>")), contentType: "binary/octet-stream"})
				f.folder(map[string]string{"index.html": "<html>"})
			},
			check: func(t *testing.T, f *fixture, out queue.Outcome) {
				if res := f.result(out); res.Uploaded != 1 {
					t.Errorf("result = %+v", res)
				}
				if o, _ := f.world.get(dstAccount, siteBucket+"/live/index.html"); o.contentType != "text/html; charset=utf-8" {
					t.Errorf("content type = %q", o.contentType)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			tc.setup(f)
			out := f.run()
			f.want(out, "succeeded")
			tc.check(t, f, out)
		})
	}
}

func TestIdenticalFilesWithTheRightHeadersAreStillSkipped(t *testing.T) {
	f := newFixture(t)
	f.plan.CacheControl = []manifest.CacheHeader{{Match: "*.js", Value: "max-age=60"}}
	f.live(map[string]string{"app.js": "js", "index.html": "<html>"})
	f.folder(map[string]string{"app.js": "js", "index.html": "<html>"})
	out := f.run()
	f.want(out, "succeeded")
	if res := f.result(out); res.Uploaded != 0 || res.Unchanged != 2 {
		t.Errorf("result = %+v", res)
	}
	if f.world.count(" PutObject ") != 0 {
		t.Error("an identical file was uploaded")
	}
	if strings.Contains(f.logText(), "only need new headers") {
		t.Errorf("nothing needs new headers:\n%s", f.logText())
	}
}

func TestAHeadFailureFailsBeforeAnyChange(t *testing.T) {
	f := newFixture(t)
	f.live(map[string]string{"app.js": "js", "old.js": "gone"})
	f.folder(map[string]string{"app.js": "js", "new.js": "n"})
	f.world.fail[" HeadObject "+siteBucket+"/live/app.js"] = refusal(403)
	out := f.run()
	f.want(out, "failed")
	f.noChange()
	f.noRawText(out)
	f.tempEmpty()
}

// ---- archive completeness and the plan's keys (point 9) ----

func TestTheArchiveKeepsUserMetadataAndTheRedirect(t *testing.T) {
	f := newFixture(t)
	f.world.putObject(dstAccount, siteBucket+"/live/old", object{data: []byte("x"), etag: etagOf([]byte("x")), contentType: "text/plain", metadata: map[string]string{"owner": "web", "build": "7"}, redirect: "/new"})
	f.folder(map[string]string{"old": "y"})
	out := f.run()
	f.want(out, "succeeded")
	metas, _ := f.archived(f.result(out))
	meta := metas["old"]
	if meta.Metadata["owner"] != "web" || meta.Metadata["build"] != "7" || meta.WebsiteRedirectLocation != "/new" {
		t.Errorf("meta = %+v", meta)
	}
}

func TestAKeyLongerThanS3AllowsIsRefusedBeforeAnyChange(t *testing.T) {
	prefix := strings.Repeat("p", 520) + "/" // 521 bytes: a file name of 504 bytes makes a key of 1,025
	f := newFixture(t)
	f.plan.To = "s3://" + siteBucket + "/" + prefix
	dirs := strings.Repeat(strings.Repeat("a", 99)+"/", 5) // 500 bytes in segments the workspace accepts
	long := dirs + "z.js"                                  // 504 bytes: key of 1,025
	f.folder(map[string]string{"ok.html": "<html>", long: "x"})
	out := f.run()
	f.want(out, "failed")
	if want := long[:30]; !strings.Contains(out.FailureShort, want) || !strings.HasSuffix(out.FailureShort, " would get a key longer than S3 allows") {
		t.Errorf("failure = %q", out.FailureShort)
	}
	f.noChange()

	// Exactly 1,024 bytes is fine.
	g := newFixture(t)
	g.plan.To = "s3://" + siteBucket + "/" + prefix
	g.folder(map[string]string{dirs + "zzz": "x"}) // 503 bytes: key of exactly 1,024
	g.want(g.run(), "succeeded")
}

func TestASavedPlanWithKeysOutsideThePrefixIsNotUsed(t *testing.T) {
	f := newFixture(t)
	f.folder(map[string]string{"a.js": "1", "index.html": "<html>"})
	f.world.fail[" PutObject "+siteBucket+"/live/index.html"] = errDropped
	f.want(f.run(), "unknown")
	delete(f.world.fail, " PutObject "+siteBucket+"/live/index.html")

	// Replace the saved plan by one that deletes a key outside the destination prefix.
	var cp checkpoint
	if err := json.Unmarshal(f.env.Resumed, &cp); err != nil {
		t.Fatal(err)
	}
	evil := savedPlan{Version: 1, Uploads: []plannedFile{}, Deletes: []string{"other/keep.txt"}}
	raw, _ := json.Marshal(evil)
	planKey, planSum, err := f.store.FileStore.Put(context.Background(), runNumber, "web", ArchiveKind, PlanName("publish"), false, raw)
	if err != nil {
		t.Fatal(err)
	}
	cp.Archive.PlanKey, cp.Archive.PlanSHA256 = planKey, planSum
	f.env.Resumed, _ = json.Marshal(cp)
	f.world.put(dstAccount, siteBucket+"/other/keep.txt", []byte("not ours"))

	f.env.Attempt = 2
	out := f.run()
	f.want(out, "unknown")
	if _, ok := f.world.get(dstAccount, siteBucket+"/other/keep.txt"); !ok {
		t.Error("a key outside the prefix was deleted")
	}
	if !strings.Contains(out.FailureShort, "the plan saved by an earlier attempt cannot be used") || !strings.Contains(out.FailureDetail, "outside") {
		t.Errorf("failure = %q / %q", out.FailureShort, out.FailureDetail)
	}
}

func TestShrinkGuardBoundaries(t *testing.T) {
	cases := []struct {
		name          string
		live, markers int
		newFiles      int
		ok            bool
	}{
		{"exactly half of an even count", 4, 0, 2, true},
		{"one below half of an even count", 4, 0, 1, false},
		{"just over half of an odd count", 5, 0, 3, true},
		{"just below half of an odd count", 5, 0, 2, false},
		{"folder markers are not counted on the live side", 4, 10, 2, true},
		{"folder markers do not make a small tree look big", 2, 50, 1, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			live := map[string]string{}
			for i := 0; i < tc.live; i++ {
				live[strings.Repeat("l", i+1)] = "x"
			}
			f.live(live)
			for i := 0; i < tc.markers; i++ {
				f.world.put(dstAccount, siteBucket+"/live/dir"+strings.Repeat("d", i+1)+"/", nil)
			}
			files := map[string]string{}
			for i := 0; i < tc.newFiles; i++ {
				files[strings.Repeat("l", i+1)] = "x"
			}
			f.folder(files)
			out := f.run()
			if tc.ok {
				f.want(out, "succeeded")
				return
			}
			f.want(out, "failed")
			if !strings.Contains(out.FailureShort, "less than half the live one") {
				t.Errorf("failure = %q", out.FailureShort)
			}
			f.noChange()
		})
	}
}

// ---- conditional overwrites and deletes (point 10) ----

func TestOverwritesNewFilesAndDeletesNameWhatWasArchived(t *testing.T) {
	f := newFixture(t)
	f.live(map[string]string{"a.js": "old", "stale.js": "gone"})
	f.folder(map[string]string{"a.js": "new", "b.js": "brand new"})
	f.want(f.run(), "succeeded")

	if got, want := f.world.conditions["PutObject "+siteBucket+"/live/a.js"], "if-match="+etagOf([]byte("old"))+" if-none-match="; got != want {
		t.Errorf("an overwrite sent %q, want %q", got, want)
	}
	if got, want := f.world.conditions["PutObject "+siteBucket+"/live/b.js"], "if-match= if-none-match=*"; got != want {
		t.Errorf("a new file sent %q, want %q", got, want)
	}
	if got := f.world.deleteETags[siteBucket+"/stale.js"]; got != "" {
		t.Errorf("key prefix mix-up: %q", got)
	}
	if got, want := f.world.deleteETags[siteBucket+"/live/stale.js"], etagOf([]byte("gone")); got != want {
		t.Errorf("the delete named ETag %q, want the archived %q", got, want)
	}
}

func TestALargeFileOverwriteAndNewFileAreConditionalToo(t *testing.T) {
	f := newFixture(t)
	f.partSize = 1024
	big := strings.Repeat("x", 3000)
	f.world.putObject(dstAccount, siteBucket+"/live/big.bin", object{data: []byte("small old"), etag: etagOf([]byte("small old")), contentType: "application/octet-stream"})
	f.folder(map[string]string{"big.bin": big, "huge.bin": big + "y"})
	f.want(f.run(), "succeeded")
	if got, want := f.world.conditions["CompleteMultipartUpload "+siteBucket+"/live/big.bin"], "if-match="+etagOf([]byte("small old"))+" if-none-match="; got != want {
		t.Errorf("a multipart overwrite sent %q, want %q", got, want)
	}
	if got, want := f.world.conditions["CompleteMultipartUpload "+siteBucket+"/live/huge.bin"], "if-match= if-none-match=*"; got != want {
		t.Errorf("a new multipart file sent %q, want %q", got, want)
	}
}

func TestAnObjectChangedByAnotherWriterBeforeTheFirstChangeFailsAndNothingIsOverwritten(t *testing.T) {
	f := newFixture(t)
	f.live(map[string]string{"a.js": "old"})
	f.folder(map[string]string{"a.js": "new"})
	// Somebody else replaces the object after it was archived and before it is overwritten.
	f.store.afterPlan = func() { f.world.put(dstAccount, siteBucket+"/live/a.js", []byte("someone else's")) }
	out := f.run()
	f.want(out, "failed")
	if out.FailureShort != "the site changed while it was being published: live/a.js" {
		t.Errorf("failure = %q", out.FailureShort)
	}
	if o, _ := f.world.get(dstAccount, siteBucket+"/live/a.js"); string(o.data) != "someone else's" {
		t.Error("the other writer's object was overwritten")
	}
	f.noRawText(out)
}

func TestAnObjectChangedByAnotherWriterAfterTheFirstChangeIsUnknown(t *testing.T) {
	f := newFixture(t)
	f.plan.Last = []string{"z.js"}
	f.live(map[string]string{"a.js": "old", "z.js": "old z"})
	f.folder(map[string]string{"a.js": "new", "z.js": "new z"})
	f.world.afterPut = map[string]func(context.Context) error{"/live/a.js": func(context.Context) error {
		f.world.put(dstAccount, siteBucket+"/live/z.js", []byte("someone else's"))
		return nil
	}}
	f.env.Attempt = 1
	out := f.run()
	f.want(out, "unknown")
	if out.FailureShort != "the site changed while it was being published: live/z.js" {
		t.Errorf("failure = %q", out.FailureShort)
	}
	if o, _ := f.world.get(dstAccount, siteBucket+"/live/z.js"); string(o.data) != "someone else's" {
		t.Error("the other writer's object was overwritten")
	}
}

func TestADeleteOfAnObjectChangedMeanwhileIsUnknownAndKeepsIt(t *testing.T) {
	f := newFixture(t)
	f.live(map[string]string{"stale.js": "gone"})
	f.folder(map[string]string{"a.js": "1"})
	f.world.afterPut = map[string]func(context.Context) error{"/live/a.js": func(context.Context) error {
		f.world.put(dstAccount, siteBucket+"/live/stale.js", []byte("rewritten by someone"))
		return nil
	}}
	out := f.run()
	f.want(out, "unknown")
	if !strings.Contains(out.FailureShort, "the site changed while it was being published: live/stale.js") {
		t.Errorf("failure = %q", out.FailureShort)
	}
	if _, ok := f.world.get(dstAccount, siteBucket+"/live/stale.js"); !ok {
		t.Error("an object nobody archived was deleted")
	}
}

func TestATakeoverAfterAnInterruptedUploadStillWorksWithConditions(t *testing.T) {
	f := newFixture(t)
	f.partSize = 1024
	f.live(map[string]string{"a.js": "old a", "z.js": "old z"})
	big := strings.Repeat("x", 3000)
	f.world.putObject(dstAccount, siteBucket+"/live/big.bin", object{data: []byte("old big"), etag: etagOf([]byte("old big")), contentType: "application/octet-stream"})
	f.folder(map[string]string{"a.js": "new a", "z.js": "new z", "big.bin": big, "index.html": "<html>"})
	// The first attempt gets as far as uploading everything but loses the reply of the last file.
	f.world.fail[" PutObject "+siteBucket+"/live/index.html"] = errDropped
	f.want(f.run(), "unknown")
	delete(f.world.fail, " PutObject "+siteBucket+"/live/index.html")
	f.env.Attempt = 2
	f.want(f.run(), "succeeded")
	if o, _ := f.world.get(dstAccount, siteBucket+"/live/big.bin"); len(o.data) != 3000 {
		t.Errorf("big.bin = %d bytes", len(o.data))
	}
}
