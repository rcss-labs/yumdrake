package s3publish

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/md5" //nolint:gosec // S3 ETags of plain objects are MD5; this compares with them
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/rcss-labs/yumdrake/internal/artifacts"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/mimetype"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/steps/sitediff"
	"github.com/rcss-labs/yumdrake/internal/workspace"
)

// fileEntry is one file of the new tree, unpacked on the runner's disk.
type fileEntry struct {
	Rel          string // the path inside the folder; the key is the destination prefix plus this
	Path         string // where it lies on the runner's disk
	Size         int64
	MD5          string // hex
	ContentType  string
	CacheControl string
	Last         bool // uploaded after everything else
}

// plannedFile is a file the plan uploads.
type plannedFile struct {
	Key  string `json:"key"` // relative to the destination prefix
	Size int64  `json:"size"`
	MD5  string `json:"md5"`
	// ETag is the ETag of the live object the upload overwrites, as it was
	// archived: the write is conditional on it (If-Match). Empty means the key
	// is new and the write is If-None-Match: *.
	ETag string `json:"etag,omitempty"`
	// ContentType and CacheControl are the headers the upload writes, recorded
	// so a restore can tell a file somebody changed since (Version 2 on).
	ContentType  string `json:"content_type,omitempty"`
	CacheControl string `json:"cache_control,omitempty"`
}

// savedPlan is what the first attempt works out before it changes anything,
// kept in the artifact store: a later attempt follows it and nothing else.
type savedPlan struct {
	Version   int           `json:"version"`
	Uploads   []plannedFile `json:"uploads"`
	Unchanged int           `json:"unchanged"`
	// Deletes are full keys, sorted. Only these are ever deleted.
	Deletes []string `json:"deletes"`
	// DeleteETags holds, for each key of Deletes, the ETag it had when it was
	// archived: the delete names it, so an object that changed since is kept.
	DeleteETags map[string]string `json:"delete_etags,omitempty"`
	// LeftAlone is set by a restore: the keys it did not touch and why.
	LeftAlone []skippedKey `json:"left_alone,omitempty"`
}

// skippedKey is a file a restore leaves as it is.
type skippedKey struct {
	Key    string `json:"key"`
	Reason string `json:"reason"`
}

// unpack streams the folder entry to disk under dir and describes every file.
func (l *leg) unpack(dir string) ([]fileEntry, int64, error) {
	root := filepath.Join(dir, "tree")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, 0, err
	}
	var files []fileEntry
	var total int64
	err := l.ws.ReadFolderAt(l.ctx, l.plan.From, l.at, func(name string, size int64, r io.Reader) error {
		path := filepath.Join(root, filepath.FromSlash(name))
		if rel, err := filepath.Rel(root, path); err != nil || strings.HasPrefix(rel, "..") {
			return fmt.Errorf("%w: %q", workspace.ErrUnsafeEntry, name)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // path is under root, checked above
		if err != nil {
			return err
		}
		sum := md5.New() //nolint:gosec // see import
		written, err := io.Copy(io.MultiWriter(f, sum), r)
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
		entry := fileEntry{Rel: name, Path: path, Size: written, MD5: hex.EncodeToString(sum.Sum(nil)), ContentType: mimetype.ForFile(name)}
		for _, rule := range l.plan.CacheControl {
			if match(rule.Match, name) {
				entry.CacheControl = rule.Value
				break
			}
		}
		for _, pattern := range l.plan.Last {
			if match(pattern, name) {
				entry.Last = true
				break
			}
		}
		files = append(files, entry)
		total += written
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Rel < files[j].Rel })
	return files, total, nil
}

// plainMD5 matches an ETag that is the MD5 of the whole object: not a
// multipart one ("-N") and not an encrypted one (not 32 hex digits).
var plainMD5 = regexp.MustCompile(`^"?[0-9a-f]{32}"?$`)

func etagIsMD5(etag string) (string, bool) {
	if !plainMD5.MatchString(etag) {
		return "", false
	}
	return strings.Trim(etag, `"`), true
}

// derive works the plan out from the live prefix, guards it, archives the
// previous state and saves everything, all before the first change.
func (l *leg) derive(dir string, files []fileEntry) (*savedPlan, checkpoint, *queue.Outcome) {
	var cp checkpoint
	refuse := func(short, detail string) (*savedPlan, checkpoint, *queue.Outcome) {
		l.env.Log("error", short+".")
		out := l.fail(short, detail)
		return nil, cp, &out
	}
	if len(files) == 0 {
		return refuse("nothing to publish: "+l.plan.From+" holds no files", "")
	}
	for _, file := range files {
		if len(l.dest.Key)+len(file.Rel) > maxKeyBytes {
			return refuse(file.Rel+" would get a key longer than S3 allows", "")
		}
	}
	target := "s3://" + l.dest.Bucket + "/" + l.dest.Key
	live, err := resolve.ListPrefix(l.ctx, l.api, l.dest.Bucket, l.dest.Key)
	if errors.Is(err, resolve.ErrTooManyObjects) {
		return refuse(fmt.Sprintf("more than %d objects under %s: refusing to publish over a prefix this size", resolve.MaxListedObjects, target), "")
	}
	if err != nil {
		return refuse("could not list "+target, resolve.ErrorDetail("s3:ListObjectsV2", err))
	}
	liveByKey := make(map[string]manifest.PinnedObject, len(live))
	liveFiles := 0
	for _, object := range live {
		liveByKey[object.Key] = object
		if !strings.HasSuffix(object.Key, "/") { // a folder marker is not a file of the site
			liveFiles++
		}
	}
	l.env.Log("info", fmt.Sprintf("%s holds %s.", target, sitediff.Plural(len(live), "object", "objects")))
	if !l.plan.AllowShrink && len(files)*2 < liveFiles {
		return refuse(fmt.Sprintf("refusing to publish %s over %d: the new tree is less than half the live one; set allow_shrink: true if that is intended", sitediff.Plural(len(files), "file", "files"), liveFiles), "")
	}

	plan := &savedPlan{Version: sitediff.HeadersVersion}
	newKeys := make(map[string]bool, len(files))
	var overwritten, deleted []manifest.PinnedObject
	var added []string
	var sameBytes []fileEntry
	upload := func(file fileEntry, current manifest.PinnedObject, exists bool) {
		planned := plannedFile{Key: file.Rel, Size: file.Size, MD5: file.MD5, ContentType: file.ContentType, CacheControl: file.CacheControl}
		if exists {
			planned.ETag = current.ETag
		}
		plan.Uploads = append(plan.Uploads, planned)
		cp.Bytes += file.Size
		if exists {
			overwritten = append(overwritten, current)
		} else {
			added = append(added, file.Rel)
		}
	}
	for _, file := range files {
		key := l.dest.Key + file.Rel
		newKeys[key] = true
		current, exists := liveByKey[key]
		// replace_all writes every file fresh: nothing counts as unchanged.
		if sum, plain := etagIsMD5(current.ETag); !l.plan.ReplaceAll && exists && plain && sum == file.MD5 && current.Size == file.Size {
			sameBytes = append(sameBytes, file)
			continue
		}
		upload(file, current, exists)
	}
	// A file whose bytes are already live still goes up when its Content-Type
	// or Cache-Control is not what the rules say now (a corrected rule must
	// reach files that did not change).
	stale, err := l.headersToFix(sameBytes)
	if err != nil {
		l.env.Log("error", "The headers of the live files could not be read; nothing was changed.")
		return refuse("could not read the headers of the live files; nothing was changed", resolve.ErrorDetail("s3:HeadObject", err))
	}
	for _, file := range sameBytes {
		if stale[file.Rel] {
			upload(file, liveByKey[l.dest.Key+file.Rel], true)
		} else {
			plan.Unchanged++
		}
	}
	if len(stale) > 0 {
		l.env.Log("info", sitediff.Plural(len(stale), "file only needs", "files only need")+" new headers.")
	}
	sort.Slice(plan.Uploads, func(i, j int) bool { return plan.Uploads[i].Key < plan.Uploads[j].Key })
	sort.Strings(added)
	if l.plan.Delete == nil || *l.plan.Delete {
		plan.DeleteETags = map[string]string{}
		for _, object := range live {
			if !newKeys[object.Key] {
				deleted = append(deleted, object)
				plan.Deletes = append(plan.Deletes, object.Key)
				plan.DeleteETags[object.Key] = object.ETag
			}
		}
	}
	sort.Strings(plan.Deletes)
	cp.Uploads, cp.Unchanged, cp.Deletes = len(plan.Uploads), plan.Unchanged, len(plan.Deletes)
	if l.plan.ReplaceAll {
		if cp.Uploads == 1 {
			l.env.Log("info", fmt.Sprintf("replace_all: the 1 file will be uploaded, %d to remove.", cp.Deletes))
		} else {
			l.env.Log("info", fmt.Sprintf("replace_all: all %d files will be uploaded, %d to remove.", cp.Uploads, cp.Deletes))
		}
	} else {
		l.env.Log("info", fmt.Sprintf("%d to upload, %d unchanged, %d to remove.", cp.Uploads, cp.Unchanged, cp.Deletes))
	}

	archived := append(append([]manifest.PinnedObject(nil), overwritten...), deleted...)
	reasons := map[string]string{}
	for _, object := range overwritten {
		reasons[object.Key] = "overwritten"
	}
	for _, object := range deleted {
		reasons[object.Key] = "deleted"
	}
	sort.Slice(archived, func(i, j int) bool { return archived[i].Key < archived[j].Key })
	archivePath := filepath.Join(dir, "previous.tgz")
	archiveBytes, err := l.writeArchive(archivePath, archived, reasons, added)
	if err != nil {
		l.env.Log("error", "The previous state of the site could not be archived; nothing was changed.")
		return refuse("could not save the previous state of the site; nothing was changed", archiveDetail(err))
	}
	store := l.x.d.Artifacts
	if store == nil {
		return refuse("could not save the previous state of the site; nothing was changed", "the runner has no artifact store")
	}
	runID, service := l.task.Run.ID, l.task.Leg.Service
	key, sum, size, err := store.PutFile(l.ctx, runID, service, ArchiveKind, ArchiveName(l.step), true, archivePath)
	if err != nil {
		l.env.Log("error", "The previous state of the site could not be stored; nothing was changed.")
		return refuse("could not save the previous state of the site; nothing was changed", resolve.ErrorDetail("storing the archive", err))
	}
	encoded, err := json.Marshal(plan)
	if err != nil { // plain strings and numbers cannot fail to encode
		return refuse("could not save the plan of the publish; nothing was changed", "")
	}
	planKey, planSum, err := store.Put(l.ctx, runID, service, ArchiveKind, PlanName(l.step), false, encoded)
	if err != nil {
		l.env.Log("error", "The plan could not be stored; nothing was changed.")
		return refuse("could not save the plan of the publish; nothing was changed", resolve.ErrorDetail("storing the plan", err))
	}
	cp.Started = l.started
	cp.Archive = ArchiveRef{Key: key, SHA256: sum, Bytes: size, Objects: len(archived), Added: len(added), PlanKey: planKey, PlanSHA256: planSum}
	if err := l.env.Checkpoint(l.ctx, cp); err != nil {
		return refuse("could not save the plan of the publish; nothing was changed", resolve.ErrorDetail("saving the checkpoint", err))
	}
	l.env.Log("ok", fmt.Sprintf("Saved the previous state of the site (%s, %d bytes) and the plan; %s can be removed again.", sitediff.Plural(len(archived), "object", "objects"), archiveBytes, sitediff.Plural(len(added), "new file", "new files")))
	return plan, cp, nil
}

// underDestination says whether key lies under the destination prefix, with no
// "." or ".." segment that could lead out of it.
func (l *leg) underDestination(key string) bool {
	if !strings.HasPrefix(key, l.dest.Key) {
		return false
	}
	for _, segment := range strings.Split(key, "/") {
		if segment == ".." || segment == "." {
			return false
		}
	}
	return true
}

// archiveDetail never carries a secret: archive errors name keys, not contents.
func archiveDetail(err error) string {
	if errors.Is(err, errArchiveTooLarge) {
		return fmt.Sprintf("the live objects that would change hold more than %d bytes", int64(MaxArchiveBytes))
	}
	return resolve.ErrorDetail("reading the live objects", err)
}

var errArchiveTooLarge = errors.New("archive too large")

// writeArchive downloads the live objects that the publish will overwrite or
// delete into one tar.gz at path (layout in archive.go). Each read is
// conditional on the ETag the listing showed, so an object replaced meanwhile
// stops the publish before it changes anything.
func (l *leg) writeArchive(path string, objects []manifest.PinnedObject, reasons map[string]string, added []string) (int64, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // path is in the run's own temp dir
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	put := func(name string, data []byte) error {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Size: int64(len(data)), Mode: 0o600, ModTime: time.Unix(0, 0)}); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}
	head, _ := json.Marshal(ArchiveManifest{
		Version: archiveVersion, Step: l.step, Bucket: l.dest.Bucket, Prefix: l.dest.Key, Account: l.plan.ToAccount,
		Added: added, Objects: len(objects),
	})
	if added == nil {
		head, _ = json.Marshal(ArchiveManifest{Version: archiveVersion, Step: l.step, Bucket: l.dest.Bucket, Prefix: l.dest.Key, Account: l.plan.ToAccount, Added: []string{}, Objects: len(objects)})
	}
	if err := put(archiveManifestName, head); err != nil {
		return 0, err
	}
	var total int64
	for i, object := range objects {
		total += object.Size
		if total > MaxArchiveBytes {
			return 0, errArchiveTooLarge
		}
		out, err := l.api.GetObject(l.ctx, &s3.GetObjectInput{Bucket: aws.String(l.dest.Bucket), Key: aws.String(object.Key), IfMatch: aws.String(object.ETag)})
		if err != nil {
			return 0, err
		}
		meta, _ := json.Marshal(ObjectMeta{
			Key: strings.TrimPrefix(object.Key, l.dest.Key), Size: object.Size, ETag: object.ETag, Reason: reasons[object.Key],
			ContentType: aws.ToString(out.ContentType), CacheControl: aws.ToString(out.CacheControl), ContentEncoding: aws.ToString(out.ContentEncoding),
			ContentDisposition: aws.ToString(out.ContentDisposition), ContentLanguage: aws.ToString(out.ContentLanguage),
			Metadata: out.Metadata, WebsiteRedirectLocation: aws.ToString(out.WebsiteRedirectLocation),
		})
		if err := put(fmt.Sprintf("object-%d.json", i+1), meta); err != nil {
			_ = out.Body.Close()
			return 0, err
		}
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: fmt.Sprintf("object-%d.bin", i+1), Size: object.Size, Mode: 0o600, ModTime: time.Unix(0, 0)}); err != nil {
			_ = out.Body.Close()
			return 0, err
		}
		n, err := io.Copy(tw, out.Body)
		_ = out.Body.Close()
		if err != nil {
			return 0, err
		}
		if n != object.Size {
			return 0, fmt.Errorf("%s is %d bytes, the listing said %d", object.Key, n, object.Size)
		}
	}
	if err := tw.Close(); err != nil {
		return 0, err
	}
	if err := gz.Close(); err != nil {
		return 0, err
	}
	return total, f.Sync()
}

// headersToFix returns the files (by Rel) whose live object has another
// Content-Type or Cache-Control than the rules give, reading the live headers
// with at most headCalls requests at a time.
func (l *leg) headersToFix(files []fileEntry) (map[string]bool, error) {
	stale := map[string]bool{}
	var mu sync.Mutex
	err := parallelUploads(l.ctx, headCalls, files, func(ctx context.Context, file fileEntry) error {
		out, err := l.api.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(l.dest.Bucket), Key: aws.String(l.dest.Key + file.Rel)})
		if err != nil {
			return err
		}
		if aws.ToString(out.ContentType) != file.ContentType || aws.ToString(out.CacheControl) != file.CacheControl {
			mu.Lock()
			stale[file.Rel] = true
			mu.Unlock()
		}
		return nil
	})
	return stale, err
}

// loadPlan reads the plan an earlier attempt saved and checks that the folder
// in the workspace is still the one it was made from.
func (l *leg) loadPlan(cp checkpoint, files []fileEntry) (*savedPlan, error) {
	if l.x.d.Artifacts == nil {
		return nil, errors.New("the runner has no artifact store")
	}
	data, err := l.x.d.Artifacts.Get(l.ctx, cp.Archive.PlanKey, cp.Archive.PlanSHA256)
	if err != nil {
		if errors.Is(err, artifacts.ErrCorrupt) {
			return nil, errors.New("the saved plan does not match its checksum")
		}
		return nil, errors.New(resolve.ErrorDetail("reading the saved plan", err))
	}
	var plan savedPlan
	if err := json.Unmarshal(data, &plan); err != nil || !sitediff.ReadableVersion(plan.Version) {
		return nil, errors.New("the saved plan cannot be read")
	}
	// Defence in depth: whatever was stored, the plan only ever touches keys
	// under the destination prefix, and every delete names an archived ETag.
	for _, key := range plan.Deletes {
		if !l.underDestination(key) {
			return nil, fmt.Errorf("the plan lists a key outside %s", l.dest.Key)
		}
		if plan.DeleteETags[key] == "" {
			return nil, errors.New("the plan names no ETag for a key it deletes")
		}
	}
	for _, planned := range plan.Uploads {
		if !l.underDestination(l.dest.Key + planned.Key) {
			return nil, fmt.Errorf("the plan lists a key outside %s", l.dest.Key)
		}
	}
	byRel := make(map[string]fileEntry, len(files))
	for _, file := range files {
		byRel[file.Rel] = file
	}
	for _, planned := range plan.Uploads {
		if file, ok := byRel[planned.Key]; !ok || file.MD5 != planned.MD5 || file.Size != planned.Size {
			return nil, fmt.Errorf("the folder %s is not the one the plan was made from: %s differs", l.plan.From, planned.Key)
		}
	}
	return &plan, nil
}
