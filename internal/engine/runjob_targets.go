package engine

import (
	"encoding/json"
	"sort"
	"strings"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// The targets other than a service's task definition and config files whose
// state a started job's plan pins: a Lambda alias (lambda-deploy), the version
// and origin of a CloudFront distribution (cf-origin) and S3 objects (the source
// of an s3-action get or a lambda-deploy package, the objects an s3-action delete
// may remove). For each, rebaseOnTree takes the state from the last done
// operation of the tree on that target, but only from an operation that recorded
// the resulting state itself; an operation that did not (an older one, a put of
// more objects than a plan lists, a delete or a publish) leaves the planning-time
// state, and the child's step refuses it as before.

// treeTargetOperations are the operation names these targets are changed by.
var treeTargetOperations = []string{
	"update-alias", "update-origin", "put-objects", "delete-objects", "publish-objects", "prune-objects",
}

// targetState is what the tree's done operations left, in the order they were done.
type targetState struct {
	alias   map[string]string // function, region and alias -> the version it points at
	version map[string]string // distribution -> the configuration version, "" when an update did not record one
	origin  map[string]string // distribution and behaviour -> the origin it uses
	objects []objectEffect
}

// objectEffect is what one operation did to S3 objects: written lists the
// objects it stored when it recorded all of them; otherwise it may have changed
// any object under location.
type objectEffect struct {
	location spec.S3Location
	exact    bool // location is one key, not a prefix
	written  []manifest.WrittenObject
	complete bool
	removes  bool // a delete: objects only disappear
}

func newTargetState(ops []store.TreeOperation) targetState {
	state := targetState{alias: map[string]string{}, version: map[string]string{}, origin: map[string]string{}}
	for _, op := range ops {
		switch op.Name {
		case "update-alias":
			var moved struct{ Function, Region, Alias, To string }
			if json.Unmarshal(op.Intent, &moved) == nil && moved.Function != "" && moved.Alias != "" && moved.To != "" {
				state.alias[moved.Function+"\x00"+moved.Region+"\x00"+moved.Alias] = moved.To
			}
		case "update-origin":
			var switched struct {
				Distribution, Behaviour, To string
			}
			var result struct{ ETag string }
			if json.Unmarshal(op.Intent, &switched) != nil || switched.Distribution == "" || switched.Behaviour == "" || switched.To == "" {
				continue
			}
			_ = json.Unmarshal(op.Result, &result)
			// Whatever the update left the configuration at is the version of the
			// distribution, for every behaviour; no version recorded means it is unknown.
			state.version[switched.Distribution] = result.ETag
			state.origin[switched.Distribution+"\x00"+switched.Behaviour] = switched.To
		case "put-objects", "put-config", "delete-objects", "publish-objects", "prune-objects":
			state.noteObjects(op)
		}
	}
	return state
}

func (s *targetState) noteObjects(op store.TreeOperation) {
	var intent struct{ To, Target, Destination string }
	if json.Unmarshal(op.Intent, &intent) != nil {
		return
	}
	where := intent.To
	switch op.Name {
	case "delete-objects":
		where = intent.Target
	case "put-config":
		where = intent.Destination
	}
	location, err := spec.ParseS3Location(where)
	if err != nil {
		return
	}
	effect := objectEffect{location: location, removes: op.Name == "delete-objects"}
	switch op.Name {
	case "put-config":
		effect.exact = true
	case "put-objects", "delete-objects":
		effect.exact = location.Key != "" && !strings.HasSuffix(location.Key, "/")
	}
	if op.Name == "put-objects" || op.Name == "put-config" {
		var result struct {
			Written  []manifest.WrittenObject `json:"written"`
			Complete bool                     `json:"written_complete"`
		}
		if json.Unmarshal(op.Result, &result) == nil && result.Complete {
			effect.written, effect.complete = result.Written, true
		}
	}
	s.objects = append(s.objects, effect)
}

// covers says whether a change at the effect's location can reach the key.
func (e objectEffect) covers(bucket, key string) bool {
	if e.location.Bucket != bucket {
		return false
	}
	if e.exact {
		return key == e.location.Key
	}
	return strings.HasPrefix(key, e.location.Key)
}

// reachesPrefix says whether a change at the effect's location can reach an
// object under prefix.
func (e objectEffect) reachesPrefix(bucket, prefix string) bool {
	if e.location.Bucket != bucket {
		return false
	}
	if e.exact {
		return strings.HasPrefix(e.location.Key, prefix)
	}
	return strings.HasPrefix(e.location.Key, prefix) || strings.HasPrefix(prefix, e.location.Key)
}

// rebase returns the step plans with the state of each target they pin
// replaced by what the tree left there. The slice and the plans it holds are
// copied, never changed in place.
func (s targetState) rebase(steps []manifest.StepPlan) []manifest.StepPlan {
	if len(steps) == 0 {
		return steps
	}
	out := make([]manifest.StepPlan, len(steps))
	copy(out, steps)
	for i := range out {
		step := &out[i]
		switch {
		case step.Use == "lambda-deploy" && step.Lambda != nil:
			s.rebaseAlias(step)
			s.rebaseObject(step)
		case step.Use == "cf-origin" && step.CFOrigin != nil:
			s.rebaseOrigin(step)
		case step.Use == "s3-action" && step.Do == "get" && step.Source != nil:
			s.rebaseObject(step)
		case step.Use == "s3-action" && step.Do == "delete" && step.Matched != nil:
			s.rebaseDelete(step)
		}
	}
	return out
}

func (s targetState) rebaseAlias(step *manifest.StepPlan) {
	lambda := *step.Lambda
	if to, ok := s.alias[lambda.Function+"\x00"+lambda.Region+"\x00"+lambda.Alias]; ok && lambda.Alias != "" {
		lambda.AliasVersion = to
		step.Lambda = &lambda
	}
}

// rebaseOrigin takes the configuration version the tree's last update of the
// distribution left, and the origin the tree switched the behaviour to.
func (s targetState) rebaseOrigin(step *manifest.StepPlan) {
	pin := *step.CFOrigin
	version := s.version[step.Distribution]
	if version == "" { // no update of this distribution by the tree, or one that recorded no version
		return
	}
	pin.ETag = version
	if now, ok := s.origin[step.Distribution+"\x00"+pin.Behaviour]; ok && now != pin.Now {
		if now == pin.Target {
			pin.NowGroup = pin.TargetGroup
		} else {
			pin.NowGroup = false
		}
		pin.Now = now
	}
	pin.Unchanged = pin.Now == pin.Target
	step.CFOrigin = &pin
}

// rebaseObject holds an object source (one object, or a short listing of a
// prefix) to the objects the tree wrote there.
func (s targetState) rebaseObject(step *manifest.StepPlan) {
	if step.Source == nil {
		return
	}
	from, err := spec.ParseS3Location(step.From)
	if err != nil {
		return
	}
	if !step.Source.Prefix {
		if len(step.Source.Objects) != 1 {
			return
		}
		if object, ok := s.objectAfter(from.Bucket, step.Source.Objects[0].Key); ok {
			pinned := *step.Source
			pinned.Objects = []manifest.PinnedObject{{Key: object.Key, ETag: object.ETag, VersionID: object.VersionID, Size: object.Size}}
			pinned.TotalSize = object.Size
			step.Source = &pinned
		}
		return
	}
	if len(step.Source.Objects) != step.Source.Count {
		return // a listing too long to be kept in the plan cannot be rebuilt
	}
	listing := map[string]manifest.PinnedObject{}
	for _, object := range step.Source.Objects {
		listing[object.Key] = object
	}
	changed := false
	for _, effect := range s.objects {
		if !effect.reachesPrefix(from.Bucket, from.Key) {
			continue
		}
		if !effect.complete {
			return // something under the prefix changed that the operation did not list
		}
		for _, written := range effect.written {
			if written.Bucket == from.Bucket && strings.HasPrefix(written.Key, from.Key) {
				// A listing carries no version id.
				listing[written.Key] = manifest.PinnedObject{Key: written.Key, ETag: written.ETag, Size: written.Size}
				changed = true
			}
		}
	}
	if !changed {
		return
	}
	keys := make([]string, 0, len(listing))
	for key := range listing {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	objects := make([]manifest.PinnedObject, len(keys))
	for i, key := range keys {
		objects[i] = listing[key]
	}
	step.Source = manifest.PinPrefix(objects)
}

// objectAfter is the object the tree left at the key, when its last operation
// that could have changed it recorded the object it stored.
func (s targetState) objectAfter(bucket, key string) (manifest.WrittenObject, bool) {
	var object manifest.WrittenObject
	known := false
	for _, effect := range s.objects {
		if effect.complete {
			for _, written := range effect.written {
				if written.Bucket == bucket && written.Key == key {
					object, known = written, true
				}
			}
			continue
		}
		if effect.covers(bucket, key) {
			known = false
		}
	}
	return object, known
}

// rebaseDelete lets an s3-action delete remove the objects the tree wrote under
// its target: it refuses an object under the target that the plan did not see.
// Objects that vanished are never a reason to refuse, so only what was written
// is added.
func (s targetState) rebaseDelete(step *manifest.StepPlan) {
	target, err := spec.ParseS3Location(step.Target)
	if err != nil || target.Key == "" || len(step.Matched.Keys) != step.Matched.Count {
		return
	}
	exact := !strings.HasSuffix(target.Key, "/")
	inTarget := func(key string) bool {
		if exact {
			return key == target.Key
		}
		return strings.HasPrefix(key, target.Key)
	}
	keys := map[string]bool{}
	for _, key := range step.Matched.Keys {
		keys[key] = true
	}
	added := int64(0)
	for _, effect := range s.objects {
		if effect.removes || !effect.reachesPrefix(target.Bucket, target.Key) && !effect.covers(target.Bucket, target.Key) {
			continue
		}
		if !effect.complete {
			return
		}
		for _, written := range effect.written {
			if written.Bucket == target.Bucket && inTarget(written.Key) && !keys[written.Key] {
				keys[written.Key] = true
				added += written.Size
			}
		}
	}
	if added == 0 && len(keys) == step.Matched.Count {
		return
	}
	sorted := make([]string, 0, len(keys))
	for key := range keys {
		sorted = append(sorted, key)
	}
	sort.Strings(sorted)
	matched := *step.Matched
	matched.Count, matched.TotalSize, matched.KeysHash = len(sorted), matched.TotalSize+added, manifest.HashKeys(sorted)
	matched.Keys = nil
	if len(sorted) <= manifest.MaxPinnedObjects {
		matched.Keys = sorted
	}
	step.Matched = &matched
}
