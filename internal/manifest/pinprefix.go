package manifest

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

// PinPrefix pins a listing (sorted by key): the count, the total size, a hash of
// the key, ETag and version list and, for a short listing, the objects themselves.
// The plan of an s3-action get and the executor that checks it use it, so the two
// hashes are comparable, and so does the engine when it rebases a plan on what the
// run's own tree wrote.
func PinPrefix(objects []PinnedObject) *PinnedSource {
	pinned := &PinnedSource{Prefix: true, Count: len(objects)}
	hash := sha256.New()
	for _, object := range objects {
		pinned.TotalSize += object.Size
		_, _ = fmt.Fprintf(hash, "%s\t%s\t%s\n", object.Key, object.ETag, object.VersionID)
	}
	pinned.ListHash = hex.EncodeToString(hash.Sum(nil))
	if len(objects) <= MaxPinnedObjects {
		pinned.Objects = objects
	}
	return pinned
}

// WrittenObject is one S3 object a step stored, as S3 answered: what the leg's
// operation records so a later step of the same run tree can be held to it.
type WrittenObject struct {
	Bucket    string `json:"bucket"`
	Key       string `json:"key"`
	ETag      string `json:"etag"`
	VersionID string `json:"version_id,omitempty"`
	Size      int64  `json:"size"`
}

// HashKeys is the hash of a sorted key list that Matched.KeysHash holds.
func HashKeys(sortedKeys []string) string {
	hash := sha256.New()
	for _, key := range sortedKeys {
		_, _ = fmt.Fprintf(hash, "%s\n", key)
	}
	return hex.EncodeToString(hash.Sum(nil))
}
