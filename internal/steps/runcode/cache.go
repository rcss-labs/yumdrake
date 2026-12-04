package runcode

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/workspace"
)

// cacheRun is the opt-in reuse of a step's kept entries (cache: true). The
// entries live under <workspace prefix>cache/<key>/, which is outside every
// run's prefix (<prefix>runs/<run id>/), so cleaning a run never touches it and
// no run's entry can be mistaken for it. The key covers everything the code
// can observe: the image, the code, the working path, the kept paths, the
// step's env, the YD_* values and vars except the run number, and the identity
// of every workspace entry the step downloads. An input whose identity cannot
// be told for certain leaves the step uncached.
type cacheRun struct {
	l    *leg
	base string // key prefix ending in "/"
	// kept is what restore confirmed in the workspace after a hit.
	kept []KeptOutput
}

type cacheMarker struct {
	Entries []cacheEntry `json:"entries"`
}

type cacheEntry struct {
	Path string `json:"path"`
	Kind string `json:"kind"`
}

const cacheKeyVersion = 1

func (l *leg) newCache(inputs []input, vars []Var) *cacheRun {
	if l.step.Cache == nil || !*l.step.Cache {
		return nil
	}
	if len(l.plan.Keep) == 0 {
		l.env.Log("info", "cache is on, but the step keeps nothing, so there is nothing to reuse.")
		return nil
	}
	type identity struct {
		Path string `json:"path"`
		Kind string `json:"kind"`
		ID   string `json:"id"`
	}
	ids := make([]identity, 0, len(inputs))
	for _, in := range inputs {
		id, why := l.inputIdentity(in)
		if id == "" {
			l.env.Log("info", "The output is not cached: "+why+".")
			return nil
		}
		ids = append(ids, identity{in.Entry.Path, string(in.Entry.Kind), id})
	}
	observed := map[string]string{}
	for _, v := range vars {
		if v.Name != "YD_RUN" { // the run number differs every time; the code can still read it, so it must not matter
			observed[v.Name] = v.Value
		}
	}
	keep := append([]string(nil), l.plan.Keep...)
	sort.Strings(keep)
	key := map[string]any{
		"v": cacheKeyVersion, "image": l.plan.Image, "code": l.step.Code, "path": l.plan.Path, "keep": keep,
		"env": observed, "arch": l.x.d.Config.CPUArchitecture, "inputs": ids,
	}
	if refs := l.secretRefs(); len(refs) > 0 {
		// Names and ARNs, never values: a rotated value does not change the key.
		key["secrets"] = refs
	}
	raw, _ := json.Marshal(key)
	sum := sha256.Sum256(raw)
	return &cacheRun{l: l, base: l.x.d.Workspace.Prefix + "cache/" + hex.EncodeToString(sum[:]) + "/"}
}

// inputIdentity is what makes an input the same input again, or "" and why not.
// An entry that an s3-action get of this run wrote is identified by what the
// plan pinned in S3 (key, ETag, version, size), which does not change with the
// archive that holds it. Any other entry is identified by its object's ETag,
// which is a hash of the content unless the object is encrypted with a KMS key.
func (l *leg) inputIdentity(in input) (id, why string) {
	if get := l.soleGet(in.Entry.Path); get != nil {
		raw, _ := json.Marshal(struct {
			From   string                 `json:"from"`
			Source *manifest.PinnedSource `json:"source"`
		}{get.From, get.Source})
		sum := sha256.Sum256(raw)
		return "pin:" + hex.EncodeToString(sum[:]), ""
	}
	switch {
	case in.KMS:
		return "", "the workspace entry " + in.Entry.Path + " is encrypted with a KMS key, so its ETag says nothing about its content"
	case in.ETag == "":
		return "", "the workspace entry " + in.Entry.Path + " has no ETag"
	}
	return "etag:" + in.ETag, ""
}

// soleGet is the plan of the s3-action get that wrote path, when it is the only
// step of the job that writes that path or anything overlapping it.
func (l *leg) soleGet(path string) *manifest.StepPlan {
	var job spec.Job
	if err := json.Unmarshal(l.task.Run.JobSnapshot, &job); err != nil {
		return nil
	}
	var writer *manifest.StepPlan
	for _, step := range job.AllSteps() {
		for _, written := range step.WorkspaceWrites() {
			if !spec.WorkspaceCovers(written, path) {
				continue
			}
			if step.Use != "s3-action" || step.Do != "get" || written != path || writer != nil {
				return nil
			}
			for i := range l.plans {
				if l.plans[i].Name == step.Name && l.plans[i].Source != nil {
					writer = &l.plans[i]
				}
			}
			if writer == nil {
				return nil
			}
		}
	}
	return writer
}

func copySource(bucket, key string) string {
	segments := strings.Split(key, "/")
	for i, s := range segments {
		segments[i] = strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
	}
	return bucket + "/" + strings.Join(segments, "/")
}

func (c *cacheRun) copy(ctx context.Context, fromKey, toKey string) error {
	bucket := c.l.ws.Bucket()
	_, err := c.l.x.d.Store.CopyObject(ctx, &s3.CopyObjectInput{
		Bucket: aws.String(bucket), Key: aws.String(toKey), CopySource: aws.String(copySource(bucket, fromKey)),
	})
	return err
}

func (c *cacheRun) keys(entry cacheEntry) (cached, live string) {
	if entry.Kind == string(workspace.Folder) {
		return c.base + "dirs/" + entry.Path + ".tgz", c.l.ws.FolderKey(entry.Path)
	}
	return c.base + "files/" + entry.Path, c.l.ws.FileKey(entry.Path)
}

// restore copies the cached entries into the workspace. A miss, and a hit that
// cannot be copied, both mean the code runs.
func (c *cacheRun) restore() (bool, *queue.Outcome) {
	l := c.l
	callCtx, cancel := l.callContext()
	defer cancel()
	got, err := l.x.d.Store.GetObject(callCtx, &s3.GetObjectInput{Bucket: aws.String(l.ws.Bucket()), Key: aws.String(c.base + "ok")})
	if err != nil {
		if resolve.ErrorCode(err) != "NoSuchKey" && resolve.ErrorCode(err) != "NotFound" {
			l.env.Log("warn", "The cache could not be read ("+codeOf(err)+"); the code runs.")
		}
		return false, nil
	}
	raw, err := io.ReadAll(io.LimitReader(got.Body, 1<<20))
	_ = got.Body.Close()
	var marker cacheMarker
	if err != nil || json.Unmarshal(raw, &marker) != nil || !sameKept(marker, l.plan.Keep) {
		l.env.Log("warn", "The cache entry is not usable; the code runs.")
		return false, nil
	}
	for _, entry := range marker.Entries {
		cached, live := c.keys(entry)
		if err := c.copy(callCtx, cached, live); err != nil {
			l.env.Log("warn", "The cached output could not be copied ("+codeOf(err)+"); the code runs.")
			return false, nil
		}
		kind := workspace.File
		if entry.Kind == string(workspace.Folder) {
			kind = workspace.Folder
		}
		if out := l.dropOtherKind(entry.Path, kind); out != nil {
			l.env.Log("warn", "The cached output could not replace what the workspace held; the code runs.")
			return false, nil
		}
	}
	kept, out := l.confirmKept()
	if out != nil {
		l.env.Log("warn", "The cached output is incomplete; the code runs.")
		return false, nil
	}
	c.kept = kept
	return true, nil
}

func sameKept(marker cacheMarker, keep []string) bool {
	if len(marker.Entries) != len(keep) {
		return false
	}
	have := map[string]bool{}
	for _, entry := range marker.Entries {
		have[entry.Path] = true
	}
	for _, k := range keep {
		if !have[k] {
			return false
		}
	}
	return true
}

// store keeps the step's output for the next identical build. Each entry is
// copied only while it is still the object the step verified (its ETag): an
// entry that changed since is a swapped output, which is never cached and fails
// the step, so nothing downstream reads it. Any other failure to cache is a
// warning.
func (c *cacheRun) store(kept []KeptOutput) *queue.Outcome {
	l := c.l
	var marker cacheMarker
	callCtx, cancel := l.callContext()
	defer cancel()
	for _, output := range kept {
		if output.ETag == "" {
			l.env.Log("warn", "The output could not be cached: "+output.Path+" has no ETag to check it against.")
			return nil
		}
		entry := cacheEntry{Path: output.Path, Kind: output.Kind}
		cached, live := c.keys(entry)
		if err := c.copyIfMatch(callCtx, live, cached, output); err != nil {
			if isPreconditionFailed(err) {
				l.env.Log("warn", "the output changed after the step finished; it is not cached")
				l.env.Log("error", "The kept output "+output.Path+" changed after the code finished.")
				out := end("failed", "the kept output "+output.Path+" changed after the code finished", "")
				return &out
			}
			l.env.Log("warn", "The output could not be cached ("+codeOf(err)+").")
			return nil
		}
		marker.Entries = append(marker.Entries, entry)
	}
	raw, _ := json.Marshal(marker)
	// The marker goes last: an entry without it is never used.
	if _, err := workspace.Upload(callCtx, l.x.d.Store, l.ws.Bucket(), c.base+"ok", strings.NewReader(string(raw)), 1<<20); err != nil {
		l.env.Log("warn", "The output could not be cached ("+codeOf(err)+").")
		return nil
	}
	l.env.Log("info", fmt.Sprintf("Cached the output for the next identical build (%d entries).", len(marker.Entries)))
	return nil
}

// copyIfMatch copies a live entry into the cache if it is still the object
// that was verified.
func (c *cacheRun) copyIfMatch(ctx context.Context, fromKey, toKey string, output KeptOutput) error {
	bucket := c.l.ws.Bucket()
	source := copySource(bucket, fromKey)
	if output.VersionID != "" {
		source += "?versionId=" + url.QueryEscape(output.VersionID)
	}
	_, err := c.l.x.d.Store.CopyObject(ctx, &s3.CopyObjectInput{
		Bucket: aws.String(bucket), Key: aws.String(toKey), CopySource: aws.String(source), CopySourceIfMatch: aws.String(output.ETag),
	})
	return err
}

// isPreconditionFailed reports whether S3 refused a conditional request
// because the condition did not hold.
func isPreconditionFailed(err error) bool {
	if resolve.ErrorCode(err) == "PreconditionFailed" {
		return true
	}
	var response *awshttp.ResponseError
	return errors.As(err, &response) && response.HTTPStatusCode() == http.StatusPreconditionFailed
}
