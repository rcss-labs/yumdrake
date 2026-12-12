package sitediff

import (
	"encoding/json"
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

func TestPluralUsesTheSingularForOneOnly(t *testing.T) {
	for n, want := range map[int]string{0: "0 files", 1: "1 file", 2: "2 files"} {
		if got := Plural(n, "file", "files"); got != want {
			t.Errorf("Plural(%d) = %q, want %q", n, got, want)
		}
	}
}
