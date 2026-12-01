package s3publish

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

// The previous state of a published prefix is one tar.gz in the artifact
// store, laid out so that a restore can read it as a stream:
//
//	yumdrake-publish.json   ArchiveManifest: where it was, and the keys the run added
//	object-<n>.json         ObjectMeta of the n-th archived object
//	object-<n>.bin          its bytes
//
// n counts from 1. Objects are the live ones the run overwrote or deleted;
// Added are the keys it created, which a restore removes.
const (
	archiveManifestName = "yumdrake-publish.json"
	archiveVersion      = 1

	// MaxArchiveBytes bounds the bytes of the previous objects one archive holds.
	MaxArchiveBytes = 4 << 30

	// ArchiveKind and the names below place the files in the artifact store:
	// manifests/<run>/<service>/previous/publish/<step>.tgz and
	// manifests/<run>/<service>/publish/<step>.plan.json.
	ArchiveKind = "publish"
)

// ArchiveName is the artifact name of the archive of step.
func ArchiveName(step string) string { return step + ".tgz" }

// PlanName is the artifact name of the saved plan of step.
func PlanName(step string) string { return step + ".plan.json" }

// ArchiveManifest is the first entry of an archive.
type ArchiveManifest struct {
	Version int    `json:"version"`
	Step    string `json:"step"`
	Bucket  string `json:"bucket"`
	// Prefix is the key prefix of the publish, ending in "/"; every key below is relative to it.
	Prefix  string `json:"prefix"`
	Account string `json:"account"`
	// Added are the keys the publish created (new files), relative to Prefix.
	Added []string `json:"added"`
	// Objects is how many objects the archive holds.
	Objects int `json:"objects"`
}

// ObjectMeta describes one archived object: what a restore puts back.
type ObjectMeta struct {
	Key                string `json:"key"` // relative to the manifest's Prefix
	Size               int64  `json:"size"`
	ETag               string `json:"etag"`
	ContentType        string `json:"content_type,omitempty"`
	CacheControl       string `json:"cache_control,omitempty"`
	ContentEncoding    string `json:"content_encoding,omitempty"`
	ContentDisposition string `json:"content_disposition,omitempty"`
	ContentLanguage    string `json:"content_language,omitempty"`
	// Metadata is the object's user metadata (x-amz-meta-*), without the prefix.
	Metadata map[string]string `json:"metadata,omitempty"`
	// WebsiteRedirectLocation is the object's x-amz-website-redirect-location.
	WebsiteRedirectLocation string `json:"website_redirect_location,omitempty"`
	// Reason is "overwritten" or "deleted".
	Reason string `json:"reason"`
}

// ErrBadArchive says an archive does not have the layout above.
var ErrBadArchive = errors.New("the publish archive is not readable")

// ReadArchive streams an archive: it returns the manifest and calls visit once
// per object, with a reader that yields exactly meta.Size bytes.
func ReadArchive(r io.Reader, visit func(meta ObjectMeta, data io.Reader) error) (ArchiveManifest, error) {
	var manifest ArchiveManifest
	gz, err := gzip.NewReader(r)
	if err != nil {
		return manifest, fmt.Errorf("%w: %w", ErrBadArchive, err)
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: "+format, append([]any{ErrBadArchive}, args...)...)
	}
	header, err := tr.Next()
	if err != nil || header.Name != archiveManifestName {
		return manifest, bad("the manifest is missing")
	}
	if err := json.NewDecoder(io.LimitReader(tr, 64<<20)).Decode(&manifest); err != nil || manifest.Version != archiveVersion {
		return manifest, bad("the manifest cannot be decoded")
	}
	// A publish archives only objects it listed under its prefix, which is capped.
	if manifest.Objects < 0 || manifest.Objects > resolve.MaxListedObjects {
		return manifest, bad("the manifest lists %d objects, more than the %d a publish can archive", manifest.Objects, resolve.MaxListedObjects)
	}
	var total int64
	for n := 1; n <= manifest.Objects; n++ {
		header, err = tr.Next()
		if err != nil || header.Name != fmt.Sprintf("object-%d.json", n) {
			return manifest, bad("object %d has no description", n)
		}
		var meta ObjectMeta
		if err := json.NewDecoder(io.LimitReader(tr, 1<<20)).Decode(&meta); err != nil {
			return manifest, bad("object %d cannot be decoded", n)
		}
		header, err = tr.Next()
		if err != nil || header.Name != fmt.Sprintf("object-%d.bin", n) || meta.Size < 0 || header.Size != meta.Size {
			return manifest, bad("object %d has no data of its size", n)
		}
		if total += meta.Size; total > MaxArchiveBytes {
			return manifest, bad("the objects hold more than the %d bytes an archive may", MaxArchiveBytes)
		}
		if err := visit(meta, io.LimitReader(tr, meta.Size)); err != nil {
			return manifest, err
		}
	}
	if _, err := tr.Next(); !errors.Is(err, io.EOF) {
		return manifest, bad("it holds more than the %d objects its manifest declares", manifest.Objects)
	}
	return manifest, nil
}
