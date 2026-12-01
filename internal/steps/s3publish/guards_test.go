package s3publish

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/mimetype"
)

// ---- guards of correct logic (each fails against the mutation named) ----

// crafted builds an archive by hand: entries are written in order as given.
type craftedEntry struct {
	name string
	data []byte
}

func craftArchive(t *testing.T, entries ...craftedEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		if err := tw.WriteHeader(&tar.Header{Name: e.name, Mode: 0o600, Size: int64(len(e.data))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(e.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func jsonOf(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// Mutation: holdsBytes compares by size only for an ETag that is not an MD5.
func TestARestoreLeavesAMultipartStyleObjectWithOtherBytesAlone(t *testing.T) {
	f, r := aSite(t)
	f.world.putObject(dstAccount, siteBucket+"/live/a.html", object{data: []byte("ZZ"), etag: `"0123456789abcdef0123456789abcdef-3"`}) // the size of "A1", not its bytes
	out := f.restore(r)
	f.wantRestored(out, "succeeded", r)
	if got := f.object("a.html"); string(got.data) != "ZZ" {
		t.Errorf("a.html = %q, want it left alone", got.data)
	}
	var text []string
	for _, l := range r.env.Lines() {
		text = append(text, l.Text)
	}
	if !strings.Contains(strings.Join(text, "\n"), "a.html: changed since run #77") {
		t.Errorf("the log does not say a.html changed:\n%s", strings.Join(text, "\n"))
	}
}

// The same object with the bytes the publish wrote is the publish's own and is put back.
func TestARestorePutsBackAMultipartStyleObjectWithTheBytesThePublishWrote(t *testing.T) {
	f, r := aSite(t)
	f.world.putObject(dstAccount, siteBucket+"/live/a.html", object{data: []byte("A1"), etag: `"0123456789abcdef0123456789abcdef-3"`})
	f.wantRestored(f.restore(r), "succeeded", r)
	if got := f.object("a.html"); string(got.data) != "A0" {
		t.Errorf("a.html = %q, want the archived bytes back", got.data)
	}
}

// Mutation: a 412 on the re-read counts as "same bytes" (restore.go holdsBytes).
func TestAPreconditionFailureWhileReReadingMeansChangedNotSame(t *testing.T) {
	f, r := aSite(t)
	f.world.putObject(dstAccount, siteBucket+"/live/a.html", object{data: []byte("A1"), etag: `"0123456789abcdef0123456789abcdef-3"`})
	f.world.fail[" GetObject "+siteBucket+"/live/a.html"] = &apiError{code: "PreconditionFailed", status: 412} // it changed between the listing and the read
	f.wantRestored(f.restore(r), "succeeded", r)
	if got := f.object("a.html"); string(got.data) != "A1" {
		t.Errorf("a.html = %q, want it left alone", got.data)
	}
}

// Mutation: the publish's takeover treats a same-size object as its own (upload.go liveHolds).
func TestATakeoverRefusesASameSizeObjectWithSomeoneElsesBytes(t *testing.T) {
	f := newFixture(t)
	f.live(map[string]string{"a.js": "A0"})
	f.folder(map[string]string{"a.js": "A1", "z.html": "Z1"})
	f.world.fail[" PutObject "+siteBucket+"/live/z.html"] = errDropped // the first attempt stops before a.html-style last files
	f.world.fail[" PutObject "+siteBucket+"/live/a.js"] = errDropped
	f.want(f.run(), "unknown")
	for fragment := range f.world.fail {
		delete(f.world.fail, fragment)
	}
	f.world.put(dstAccount, siteBucket+"/live/a.js", []byte("ZZ")) // somebody else, the size of "A1"
	f.env.Attempt = 2
	out := f.run()
	if out.State == "succeeded" {
		t.Fatalf("the takeover took someone else's object for its own: %s", f.logText())
	}
	if got := f.object("a.js"); string(got.data) != "ZZ" {
		t.Errorf("a.js = %q, want somebody else's object untouched", got.data)
	}
}

// What an earlier attempt wrote as a multipart object (no MD5 ETag) is recognised by its bytes and not sent again.
func TestATakeoverKeepsAnObjectWithTheRightBytesAndNoMD5ETag(t *testing.T) {
	f := newFixture(t)
	f.live(map[string]string{"a.js": "A0"})
	f.folder(map[string]string{"a.js": "A1", "z.html": "Z1"})
	f.world.fail[" PutObject "+siteBucket+"/live/z.html"] = errDropped
	f.want(f.run(), "unknown")
	delete(f.world.fail, " PutObject "+siteBucket+"/live/z.html")
	f.world.putObject(dstAccount, siteBucket+"/live/a.js", object{data: []byte("A1"), etag: `"0123456789abcdef0123456789abcdef-3"`, contentType: mimetype.ForFile("a.js")})
	before := f.world.count(" PutObject " + siteBucket + "/live/a.js")
	f.env.Attempt = 2
	f.want(f.run(), "succeeded")
	if f.world.count(" PutObject "+siteBucket+"/live/a.js") != before {
		t.Error("an object an earlier attempt wrote was sent again")
	}
}

// A restore whose pinned archive names another bucket, prefix or account is refused before any change.
func TestARestoreRefusesAnArchiveMadeForAnotherDestination(t *testing.T) {
	for name, header := range map[string]ArchiveManifest{
		"bucket":  {Version: 1, Bucket: "other-bucket", Prefix: "live/", Account: dstAccount},
		"prefix":  {Version: 1, Bucket: siteBucket, Prefix: "elsewhere/", Account: dstAccount},
		"account": {Version: 1, Bucket: siteBucket, Prefix: "live/", Account: "999900001111"},
	} {
		t.Run(name, func(t *testing.T) {
			f, r := aSite(t)
			path := filepath.Join(t.TempDir(), "forged.tgz")
			if err := os.WriteFile(path, craftArchive(t, craftedEntry{archiveManifestName, jsonOf(t, header)}), 0o600); err != nil {
				t.Fatal(err)
			}
			key, sum, _, err := f.store.PutFile(context.Background(), runNumber, "web", ArchiveKind, "forged.tgz", true, path)
			if err != nil {
				t.Fatal(err)
			}
			r.tamper = func(p *manifest.RestorePublish) { p.ArchiveKey, p.ArchiveSHA256 = key, sum }
			before := len(f.world.log())
			out := f.restore(r)
			f.wantRestored(out, "failed", r)
			if !strings.Contains(out.FailureShort, "another destination or account") {
				t.Errorf("failure = %q", out.FailureShort)
			}
			for _, call := range f.world.log()[before:] {
				if strings.Contains(call, " PutObject ") || strings.Contains(call, " DeleteObjects ") {
					t.Errorf("something was changed: %s", call)
				}
			}
		})
	}
}

// The destination pinned for the restore and the step's own `to` must be the same.
func TestARestoreRefusesAPinnedDestinationThatIsNotTheStepsTo(t *testing.T) {
	for name, tamper := range map[string]func(*manifest.RestorePublish){
		"bucket": func(p *manifest.RestorePublish) { p.Bucket = "other-bucket" },
		"prefix": func(p *manifest.RestorePublish) { p.Prefix = "other/" },
	} {
		t.Run(name, func(t *testing.T) {
			f, r := aSite(t)
			r.tamper = tamper
			before := len(f.world.log())
			out := f.restore(r)
			f.wantRestored(out, "failed", r)
			if !strings.Contains(out.FailureShort, "is not the one run #77 recorded") {
				t.Errorf("failure = %q", out.FailureShort)
			}
			for _, call := range f.world.log()[before:] {
				if strings.Contains(call, " PutObject ") || strings.Contains(call, " DeleteObjects ") {
					t.Errorf("something was changed: %s", call)
				}
			}
		})
	}
}
