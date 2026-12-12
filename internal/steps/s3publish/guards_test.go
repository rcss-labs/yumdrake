package s3publish

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/mimetype"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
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
	// the headers the publish wrote for a.html: a restore leaves a file whose headers changed
	f.world.putObject(dstAccount, siteBucket+"/live/a.html", object{data: []byte("A1"), etag: `"0123456789abcdef0123456789abcdef-3"`, contentType: "text/html; charset=utf-8"})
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

// ---- ReadArchive refuses what it was not made to read ----

func readCrafted(t *testing.T, raw []byte) (visited int, err error) {
	t.Helper()
	_, err = ReadArchive(bytes.NewReader(raw), func(ObjectMeta, io.Reader) error {
		visited++
		return nil
	})
	return visited, err
}

func goodObject(t *testing.T, n int, data string) []craftedEntry {
	t.Helper()
	meta := ObjectMeta{Key: "a.html", Size: int64(len(data)), ETag: etagOf([]byte(data)), Reason: "overwritten"}
	return []craftedEntry{
		{fmt.Sprintf("object-%d.json", n), jsonOf(t, meta)},
		{fmt.Sprintf("object-%d.bin", n), []byte(data)},
	}
}

func TestReadArchiveReadsWhatItDeclares(t *testing.T) {
	entries := append([]craftedEntry{{archiveManifestName, jsonOf(t, ArchiveManifest{Version: 1, Bucket: "b", Prefix: "p/", Objects: 1})}}, goodObject(t, 1, "A0")...)
	if visited, err := readCrafted(t, craftArchive(t, entries...)); err != nil || visited != 1 {
		t.Fatalf("a well-formed archive: visited %d, %v", visited, err)
	}
}

func TestReadArchiveRefusesEntriesAfterTheDeclaredObjects(t *testing.T) {
	entries := append([]craftedEntry{{archiveManifestName, jsonOf(t, ArchiveManifest{Version: 1, Bucket: "b", Prefix: "p/", Objects: 1})}}, goodObject(t, 1, "A0")...)
	entries = append(entries, craftedEntry{"object-2.json", []byte(`{}`)})
	if _, err := readCrafted(t, craftArchive(t, entries...)); !errors.Is(err, ErrBadArchive) {
		t.Errorf("an archive with an entry after its objects = %v, want ErrBadArchive", err)
	}
}

func TestReadArchiveRefusesAManifestWithMoreObjectsThanAListingHolds(t *testing.T) {
	raw := craftArchive(t, craftedEntry{archiveManifestName, jsonOf(t, ArchiveManifest{Version: 1, Bucket: "b", Prefix: "p/", Objects: resolve.MaxListedObjects + 1})})
	visited, err := readCrafted(t, raw)
	if !errors.Is(err, ErrBadArchive) || visited != 0 || !strings.Contains(err.Error(), "more than") {
		t.Errorf("visited %d, %v; want ErrBadArchive saying the manifest lists more objects than allowed", visited, err)
	}
	if _, err := readCrafted(t, craftArchive(t, craftedEntry{archiveManifestName, jsonOf(t, ArchiveManifest{Version: 1, Objects: -1})})); !errors.Is(err, ErrBadArchive) {
		t.Errorf("a negative object count = %v, want ErrBadArchive", err)
	}
}

// The tar header of the second object declares more bytes than the archive may hold; none follow.
func TestReadArchiveStopsWhenTheSizesAddUpToMoreThanTheLimit(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	write := func(name string, data []byte, size int64) {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: size}); err != nil {
			t.Fatal(err)
		}
		if data != nil {
			if _, err := tw.Write(data); err != nil {
				t.Fatal(err)
			}
		}
	}
	write(archiveManifestName, jsonOf(t, ArchiveManifest{Version: 1, Bucket: "b", Prefix: "p/", Objects: 2}), int64(len(jsonOf(t, ArchiveManifest{Version: 1, Bucket: "b", Prefix: "p/", Objects: 2}))))
	first := jsonOf(t, ObjectMeta{Key: "a", Size: 2, Reason: "overwritten"})
	write("object-1.json", first, int64(len(first)))
	write("object-1.bin", []byte("A0"), 2)
	huge := jsonOf(t, ObjectMeta{Key: "b", Size: MaxArchiveBytes, Reason: "overwritten"})
	write("object-2.json", huge, int64(len(huge)))
	write("object-2.bin", nil, MaxArchiveBytes) // 2 + MaxArchiveBytes bytes in all: over the limit; the data never comes
	if err := gz.Close(); err != nil {          // the tar writer is left open: the declared data never follows
		t.Fatal(err)
	}
	visited, err := readCrafted(t, buf.Bytes())
	if !errors.Is(err, ErrBadArchive) || visited != 1 {
		t.Errorf("visited %d, %v; want the first object read and then ErrBadArchive", visited, err)
	}
}

func TestReadArchiveRefusesAnObjectWhoseDataIsNotItsDeclaredSize(t *testing.T) {
	meta := ObjectMeta{Key: "a.html", Size: 5, Reason: "overwritten"}
	entries := []craftedEntry{
		{archiveManifestName, jsonOf(t, ArchiveManifest{Version: 1, Bucket: "b", Prefix: "p/", Objects: 1})},
		{"object-1.json", jsonOf(t, meta)},
		{"object-1.bin", []byte("A0")}, // 2 bytes, described as 5
	}
	if visited, err := readCrafted(t, craftArchive(t, entries...)); !errors.Is(err, ErrBadArchive) || visited != 0 {
		t.Errorf("visited %d, %v; want ErrBadArchive", visited, err)
	}
	entries[1] = craftedEntry{"object-1.json", jsonOf(t, ObjectMeta{Key: "a.html", Size: -2, Reason: "overwritten"})}
	if _, err := readCrafted(t, craftArchive(t, entries...)); !errors.Is(err, ErrBadArchive) {
		t.Errorf("a negative size = %v, want ErrBadArchive", err)
	}
}

// ---- an already-deleted key is done, however S3 words the answer ----

// Whether a conditional DeleteObjects of a key an earlier attempt already
// deleted answers success, NoSuchKey or a precondition error is not documented:
// a key in the checkpointed list that is no longer there is done in every case.
func TestAPruneTakeoverTreatsAnAlreadyDeletedKeyAsDoneWhateverTheAnswer(t *testing.T) {
	for _, code := range []string{"NoSuchKey", "PreconditionFailed", "ConditionalRequestConflict", "InternalError"} {
		t.Run(code, func(t *testing.T) {
			f := newFixture(t)
			f.live(map[string]string{"old.js": "gone"})
			f.folder(map[string]string{"a.js": "1"})
			f.world.fail[" DeleteObjects "] = errDropped
			f.want(f.run(), "unknown")
			delete(f.world.fail, " DeleteObjects ")
			// The first attempt's request did reach S3; only its reply was lost.
			f.world.mu.Lock()
			delete(f.world.objects[dstAccount], siteBucket+"/live/old.js")
			f.world.missingKeyCode = code
			f.world.mu.Unlock()
			f.env.Attempt = 2
			f.want(f.run(), "succeeded")
			if got := liveFiles(f.world, "live/"); !equalMaps(got, map[string]string{"a.js": "1"}) {
				t.Errorf("live = %v", got)
			}
		})
	}
}

// A key that is still there with another ETag than the archived one is somebody
// else's: it is kept and the publish says it changed.
func TestAPruneTakeoverStillRefusesAKeyThatIsThereWithAnotherETag(t *testing.T) {
	f := newFixture(t)
	f.live(map[string]string{"old.js": "gone"})
	f.folder(map[string]string{"a.js": "1"})
	f.world.fail[" DeleteObjects "] = errDropped
	f.want(f.run(), "unknown")
	delete(f.world.fail, " DeleteObjects ")
	f.world.put(dstAccount, siteBucket+"/live/old.js", []byte("somebody else's"))
	f.env.Attempt = 2
	out := f.run()
	f.want(out, "unknown")
	if !strings.Contains(out.FailureShort, "the site changed while it was being published: live/old.js") {
		t.Errorf("failure = %q", out.FailureShort)
	}
	if got := f.object("old.js"); string(got.data) != "somebody else's" {
		t.Errorf("old.js = %q, want it kept", got.data)
	}
}

func TestARestoreTakeoverTreatsAnAlreadyRemovedKeyAsDoneWhateverTheAnswer(t *testing.T) {
	for _, code := range []string{"NoSuchKey", "PreconditionFailed"} {
		t.Run(code, func(t *testing.T) {
			f, r := aSite(t)
			f.world.fail[" DeleteObjects "] = errDropped // the puts go through; the removal of c.js is lost
			f.wantRestored(f.restore(r), "unknown", r)
			delete(f.world.fail, " DeleteObjects ")
			f.world.mu.Lock()
			delete(f.world.objects[dstAccount], siteBucket+"/live/c.js") // it did reach S3
			f.world.missingKeyCode = code
			f.world.mu.Unlock()
			r.env.Attempt = 2
			f.wantRestored(f.restore(r), "succeeded", r)
			if got := liveFiles(f.world, "live/"); !equalMaps(got, map[string]string{"a.html": "A0", "b.css": "B0"}) {
				t.Errorf("live = %v", got)
			}
		})
	}
}
