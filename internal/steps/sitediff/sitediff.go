// Package sitediff works out what a restore of a published site can do: given
// the plan a publish (or restore) saved and the live prefix now, which files
// are put back, which are removed, which are already as they were and which
// are left alone because something else changed them since. The plan check
// and the restore step both use it, so what the plan shows is what the step
// decides. It reads no storage itself.
package sitediff

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/rcss-labs/yumdrake/internal/manifest"
)

// Plan is the saved plan of a publish step as the restore needs it; the JSON
// is the one s3publish saves (plan.json in the artifact store).
type Plan struct {
	Version int      `json:"version"`
	Uploads []Upload `json:"uploads"`
	// Deletes are full keys; DeleteETags the ETag each had when archived.
	Deletes     []string          `json:"deletes,omitempty"`
	DeleteETags map[string]string `json:"delete_etags,omitempty"`
}

// HeadersVersion is the first plan version that records the headers each
// upload wrote; an older plan (version 1) is compared by content only.
const HeadersVersion = 2

// ReadableVersion says whether a restore can read a saved plan of version v.
func ReadableVersion(v int) bool { return v >= 1 && v <= HeadersVersion }

// Headers are the headers of an object a restore compares with what the
// publish wrote.
type Headers struct {
	ContentType  string
	CacheControl string
}

// HeadersOf reads the headers of a live object. Classify calls it only for a
// key whose bytes are the ones the source wrote, and only for a plan of
// HeadersVersion or later.
type HeadersOf func(live manifest.PinnedObject) (Headers, error)

// Upload is one file a publish (or restore) wrote, as its saved plan records it.
type Upload struct {
	Key  string `json:"key"` // relative to the destination prefix
	Size int64  `json:"size"`
	MD5  string `json:"md5"`
	// ETag is the live object the upload overwrote, as archived; "" for a new key.
	ETag string `json:"etag,omitempty"`
	// ContentType and CacheControl are the headers the upload wrote. Only a
	// plan of HeadersVersion or later records them ("" may then be a real
	// value of Cache-Control).
	ContentType  string `json:"content_type,omitempty"`
	CacheControl string `json:"cache_control,omitempty"`
}

// Action is what a restore does with one key.
type Action string

const (
	PutBack     Action = "put-back"     // write the archived object again
	Remove      Action = "remove"       // delete a file the publish added
	AlreadyBack Action = "already-back" // the live object is the archived one already
	AlreadyGone Action = "already-gone" // a file the publish added is not there any more
	Leave       Action = "left-alone"   // something else changed it since
)

// Item is the decision for one key, relative to the prefix.
type Item struct {
	Key    string
	Action Action
	Reason string // for Leave
	// Live is the live object the action is conditional on (PutBack of an
	// existing key, Remove); zero for a key that is not there.
	Live manifest.PinnedObject
	// Archived says the key is an archived object (PutBack), not an added key.
	Archived bool
	// MD5 and Size are what the source wrote (Remove, PutBack of an overwrite).
	MD5  string
	Size int64
}

// Holds says whether the live object has exactly the given bytes. The
// caller answers it by comparing ETag and size when the ETag is a plain MD5
// and by reading the object otherwise.
type Holds func(live manifest.PinnedObject, md5 string, size int64) (bool, error)

// Classify decides every key the source step touched. live maps full keys to
// the live objects under prefix; sourceRun is named in the reasons. headers,
// when not nil, reads the headers of a live object whose bytes the source
// wrote: a header that differs from what the plan records means the file
// changed since (see HeadersVersion).
func Classify(p Plan, prefix string, live map[string]manifest.PinnedObject, sourceRun int64, holds Holds, headers HeadersOf) ([]Item, error) {
	changed := fmt.Sprintf("changed since run #%d", sourceRun)
	var items []Item
	for _, u := range p.Uploads {
		now, exists := live[prefix+u.Key]
		item := Item{Key: u.Key, Live: now, Archived: u.ETag != "", MD5: u.MD5, Size: u.Size}
		wrote := false
		if exists {
			var err error
			if wrote, err = holds(now, u.MD5, u.Size); err != nil {
				return nil, err
			}
		}
		headersChanged := false
		if wrote && headers != nil && p.Version >= HeadersVersion {
			h, err := headers(now)
			if err != nil {
				return nil, err
			}
			headersChanged = (u.ContentType != "" && h.ContentType != u.ContentType) || h.CacheControl != u.CacheControl
			if headersChanged {
				wrote = false
			}
		}
		switch {
		case wrote && item.Archived:
			item.Action = PutBack
		case wrote:
			item.Action = Remove
		case headersChanged:
			item.Action, item.Reason = Leave, changed+": its headers changed"
		case !item.Archived && !exists:
			item.Action = AlreadyGone
		case item.Archived && exists && now.ETag == u.ETag:
			item.Action = AlreadyBack
		case item.Archived && !exists:
			item.Action, item.Reason = Leave, changed+": it was removed"
		default:
			item.Action, item.Reason = Leave, changed
		}
		items = append(items, item)
	}
	for _, full := range p.Deletes {
		key := strings.TrimPrefix(full, prefix)
		now, exists := live[full]
		item := Item{Key: key, Live: now, Archived: true}
		switch {
		case !exists:
			item.Action = PutBack
		case now.ETag == p.DeleteETags[full]:
			item.Action = AlreadyBack
		default:
			item.Action, item.Reason = Leave, changed+": another file is there now"
		}
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Key < items[j].Key })
	return items, nil
}

// Counts totals the actions of items.
type Counts struct{ PutBack, Remove, AlreadyBack, LeftAlone int }

// Count totals items; a key that is already gone counts for nothing.
func Count(items []Item) Counts {
	var c Counts
	for _, item := range items {
		switch item.Action {
		case PutBack:
			c.PutBack++
		case Remove:
			c.Remove++
		case AlreadyBack:
			c.AlreadyBack++
		case Leave:
			c.LeftAlone++
		}
	}
	return c
}

// Left lists the left-alone items as the manifest pins them, up to manifest.MaxPinnedLeft.
func Left(items []Item) []manifest.LeftAlone {
	var out []manifest.LeftAlone
	for _, item := range items {
		if item.Action == Leave && len(out) < manifest.MaxPinnedLeft {
			out = append(out, manifest.LeftAlone{Key: item.Key, Reason: item.Reason})
		}
	}
	return out
}

var plainMD5 = regexp.MustCompile(`^"?[0-9a-f]{32}"?$`)

// PlainMD5 returns the MD5 an ETag stands for when it is the MD5 of the whole
// object (not a multipart or encrypted one), without its quotes.
func PlainMD5(etag string) (string, bool) {
	if !plainMD5.MatchString(etag) {
		return "", false
	}
	return strings.Trim(etag, `"`), true
}

// Plural writes n with the noun in the form the count needs: "1 file", "2 files", "0 files".
func Plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}

// Nothing words why there is nothing to restore, for counts that have no put-back or removal.
func Nothing(c Counts, sourceRun int64) string {
	if c.LeftAlone > 0 {
		if c.LeftAlone == 1 {
			return fmt.Sprintf("nothing can be restored: the only file changed since run #%d and is left alone", sourceRun)
		}
		return fmt.Sprintf("nothing can be restored: all %d files changed since run #%d and are left alone", c.LeftAlone, sourceRun)
	}
	return fmt.Sprintf("nothing to restore: the site already is what it was before run #%d", sourceRun)
}
