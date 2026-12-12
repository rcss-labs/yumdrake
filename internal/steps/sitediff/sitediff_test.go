package sitediff

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
)

const savedPlan = `{"version":1,
 "uploads":[
  {"key":"a.html","size":3,"md5":"aaa","etag":"\"old-a\""},
  {"key":"c.html","size":3,"md5":"ccc"},
  {"key":"d.html","size":3,"md5":"ddd","etag":"\"old-d\""},
  {"key":"e.html","size":3,"md5":"eee"}],
 "deletes":["live/b.html","live/f.html"],
 "delete_etags":{"live/b.html":"\"old-b\"","live/f.html":"\"old-f\""}}`

func TestClassifyEveryKindOfKey(t *testing.T) {
	var p Plan
	if err := json.Unmarshal([]byte(savedPlan), &p); err != nil {
		t.Fatal(err)
	}
	live := map[string]manifest.PinnedObject{
		"live/a.html": {Key: "live/a.html", ETag: `"aaa"`, Size: 3},     // still what the publish wrote
		"live/c.html": {Key: "live/c.html", ETag: `"other"`, Size: 9},   // an added file somebody replaced
		"live/d.html": {Key: "live/d.html", ETag: `"old-d"`, Size: 3},   // already as before
		"live/f.html": {Key: "live/f.html", ETag: `"newer-f"`, Size: 4}, // a deleted file somebody wrote again
	}
	holds := func(o manifest.PinnedObject, md5 string, size int64) (bool, error) {
		return o.ETag == `"`+md5+`"` && o.Size == size, nil
	}
	items, err := Classify(p, "live/", live, 7, holds, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Action{}
	reasons := map[string]string{}
	for _, item := range items {
		got[item.Key] = item.Action
		reasons[item.Key] = item.Reason
	}
	want := map[string]Action{"a.html": PutBack, "b.html": PutBack, "c.html": Leave, "d.html": AlreadyBack, "e.html": AlreadyGone, "f.html": Leave}
	for key, action := range want {
		if got[key] != action {
			t.Errorf("%s: %s, want %s", key, got[key], action)
		}
	}
	if reasons["c.html"] != "changed since run #7" {
		t.Errorf("reason = %q", reasons["c.html"])
	}
	if c := Count(items); c != (Counts{PutBack: 2, AlreadyBack: 1, LeftAlone: 2}) {
		t.Errorf("counts = %+v", c)
	}
}

func TestAnAddedFileThatIsStillTheOneThePublishWroteIsRemoved(t *testing.T) {
	p := Plan{Uploads: []Upload{{Key: "new.html", Size: 3, MD5: "nnn"}}}
	live := map[string]manifest.PinnedObject{"p/new.html": {Key: "p/new.html", ETag: `"nnn"`, Size: 3}}
	items, err := Classify(p, "p/", live, 1, func(o manifest.PinnedObject, md5 string, size int64) (bool, error) { return true, nil }, nil)
	if err != nil || len(items) != 1 || items[0].Action != Remove {
		t.Fatalf("items = %+v, err = %v", items, err)
	}
}

func TestAnOverwrittenFileWhoseHeadersChangedSinceIsLeftAlone(t *testing.T) {
	p := Plan{Version: 2, Uploads: []Upload{{Key: "a.html", Size: 3, MD5: "aaa", ETag: `"old-a"`, ContentType: "text/html", CacheControl: "max-age=60"}}}
	live := map[string]manifest.PinnedObject{"p/a.html": {Key: "p/a.html", ETag: `"aaa"`, Size: 3}}
	holds := func(manifest.PinnedObject, string, int64) (bool, error) { return true, nil }
	headers := func(manifest.PinnedObject) (Headers, error) {
		return Headers{ContentType: "text/html", CacheControl: "max-age=3600"}, nil
	}
	items, err := Classify(p, "p/", live, 7, holds, headers)
	if err != nil || len(items) != 1 {
		t.Fatalf("items = %+v, err = %v", items, err)
	}
	if items[0].Action != Leave || items[0].Reason != "changed since run #7: its headers changed" {
		t.Errorf("action = %s, reason = %q", items[0].Action, items[0].Reason)
	}
}

func TestAnAddedFileWhoseHeadersChangedSinceIsLeftAlone(t *testing.T) {
	p := Plan{Version: 2, Uploads: []Upload{{Key: "new.html", Size: 3, MD5: "nnn", ContentType: "text/html", CacheControl: "max-age=60"}}}
	live := map[string]manifest.PinnedObject{"p/new.html": {Key: "p/new.html", ETag: `"nnn"`, Size: 3}}
	holds := func(manifest.PinnedObject, string, int64) (bool, error) { return true, nil }
	headers := func(manifest.PinnedObject) (Headers, error) {
		return Headers{ContentType: "text/html", CacheControl: "max-age=3600"}, nil
	}
	items, err := Classify(p, "p/", live, 7, holds, headers)
	if err != nil || len(items) != 1 {
		t.Fatalf("items = %+v, err = %v", items, err)
	}
	if items[0].Action != Leave {
		t.Errorf("action = %s, want %s", items[0].Action, Leave)
	}
}

func TestAHeaderOnlyPublishWhoseHeadersChangedIsLeftAloneNotAlreadyBack(t *testing.T) {
	p := Plan{Version: 2, Uploads: []Upload{{Key: "a.html", Size: 3, MD5: "aaa", ETag: `"aaa"`, ContentType: "text/html", CacheControl: "max-age=60"}}}
	live := map[string]manifest.PinnedObject{"p/a.html": {Key: "p/a.html", ETag: `"aaa"`, Size: 3}}
	holds := func(manifest.PinnedObject, string, int64) (bool, error) { return true, nil }
	headers := func(manifest.PinnedObject) (Headers, error) {
		return Headers{ContentType: "text/html", CacheControl: "max-age=3600"}, nil
	}
	items, err := Classify(p, "p/", live, 7, holds, headers)
	if err != nil || len(items) != 1 {
		t.Fatalf("items = %+v, err = %v", items, err)
	}
	if items[0].Action != Leave {
		t.Errorf("action = %s, want %s", items[0].Action, Leave)
	}
}

func TestAFileWithTheHeadersThePublishWroteIsPutBackOrRemoved(t *testing.T) {
	p := Plan{Version: 2, Uploads: []Upload{
		{Key: "a.html", Size: 3, MD5: "aaa", ETag: `"old-a"`, ContentType: "text/html", CacheControl: "max-age=60"},
		{Key: "new.html", Size: 3, MD5: "nnn", ContentType: "text/html", CacheControl: "max-age=60"},
	}}
	live := map[string]manifest.PinnedObject{
		"p/a.html":   {Key: "p/a.html", ETag: `"aaa"`, Size: 3},
		"p/new.html": {Key: "p/new.html", ETag: `"nnn"`, Size: 3},
	}
	holds := func(manifest.PinnedObject, string, int64) (bool, error) { return true, nil }
	headers := func(manifest.PinnedObject) (Headers, error) {
		return Headers{ContentType: "text/html", CacheControl: "max-age=60"}, nil
	}
	items, err := Classify(p, "p/", live, 7, holds, headers)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Action{}
	for _, item := range items {
		got[item.Key] = item.Action
	}
	if got["a.html"] != PutBack || got["new.html"] != Remove {
		t.Errorf("actions = %v, want a.html put-back and new.html remove", got)
	}
}

func TestAVersion1PlanIsComparedByContentOnly(t *testing.T) {
	p := Plan{Version: 1, Uploads: []Upload{{Key: "a.html", Size: 3, MD5: "aaa", ETag: `"old-a"`}}}
	live := map[string]manifest.PinnedObject{"p/a.html": {Key: "p/a.html", ETag: `"aaa"`, Size: 3}}
	holds := func(manifest.PinnedObject, string, int64) (bool, error) { return true, nil }
	headers := func(manifest.PinnedObject) (Headers, error) {
		t.Fatal("headers read for a version 1 plan")
		return Headers{}, nil
	}
	items, err := Classify(p, "p/", live, 7, holds, headers)
	if err != nil || len(items) != 1 || items[0].Action != PutBack {
		t.Fatalf("items = %+v, err = %v", items, err)
	}
}

func TestAnEmptyRecordedContentTypeIsNotCompared(t *testing.T) {
	p := Plan{Version: 2, Uploads: []Upload{{Key: "a.html", Size: 3, MD5: "aaa", ETag: `"old-a"`, CacheControl: "max-age=60"}}}
	live := map[string]manifest.PinnedObject{"p/a.html": {Key: "p/a.html", ETag: `"aaa"`, Size: 3}}
	holds := func(manifest.PinnedObject, string, int64) (bool, error) { return true, nil }
	headers := func(manifest.PinnedObject) (Headers, error) {
		return Headers{ContentType: "binary/octet-stream", CacheControl: "max-age=60"}, nil
	}
	items, err := Classify(p, "p/", live, 7, holds, headers)
	if err != nil || len(items) != 1 || items[0].Action != PutBack {
		t.Fatalf("items = %+v, err = %v", items, err)
	}
}

func TestAHeadersErrorIsReturned(t *testing.T) {
	p := Plan{Version: 2, Uploads: []Upload{{Key: "a.html", Size: 3, MD5: "aaa", ETag: `"old-a"`, ContentType: "text/html", CacheControl: "max-age=60"}}}
	live := map[string]manifest.PinnedObject{"p/a.html": {Key: "p/a.html", ETag: `"aaa"`, Size: 3}}
	holds := func(manifest.PinnedObject, string, int64) (bool, error) { return true, nil }
	headers := func(manifest.PinnedObject) (Headers, error) { return Headers{}, errors.New("boom") }
	if items, err := Classify(p, "p/", live, 7, holds, headers); err == nil {
		t.Errorf("err = nil, items = %+v; want the headers error", items)
	}
}

func TestNothingNamesTheOnlyFileInTheSingular(t *testing.T) {
	want := "nothing can be restored: the only file changed since run #7 and is left alone"
	if got := Nothing(Counts{LeftAlone: 1}, 7); got != want {
		t.Errorf("Nothing = %q, want %q", got, want)
	}
}

func TestPluralUsesTheSingularForOneOnly(t *testing.T) {
	for n, want := range map[int]string{0: "0 files", 1: "1 file", 2: "2 files"} {
		if got := Plural(n, "file", "files"); got != want {
			t.Errorf("Plural(%d) = %q, want %q", n, got, want)
		}
	}
}
