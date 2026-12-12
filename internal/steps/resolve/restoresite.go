package resolve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"golang.org/x/sync/errgroup"

	"github.com/rcss-labs/yumdrake/internal/artifacts"
	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/sitediff"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// checkPreviousSite is the check that the saved copy of the site a publish
// replaced can be read; it is followed by " <step name>".
const checkPreviousSite = "previous site copy"

const siteCopyExpired = "the saved copy of the previous site has expired or is missing"

// restoreForeignChanges works out the foreign change accounts of a restore
// from the sites its services put back, for the freeze check: a freeze on
// the job's environments in such an account holds the restore, as for a
// deploy. It reads the pinned job and inventory only when there is a site.
func (x *executor) restoreForeignChanges(ctx context.Context, run store.Run, results []serviceResult) []spec.ForeignChange {
	var refs []engine.RestorePublishRef
	for _, result := range results {
		for _, step := range result.service.Steps {
			if step.Restore != nil {
				refs = append(refs, engine.RestorePublishRef{Service: result.service.Name, SourceStep: step.Restore.SourceStep, Account: step.ToAccount})
			}
			if step.RestoreCFOrigin != nil {
				account, _ := spec.DistributionAccount(step.Distribution)
				refs = append(refs, engine.RestorePublishRef{Service: result.service.Name, SourceStep: step.RestoreCFOrigin.SourceStep, Account: account, Name: step.Name})
			}
			if step.RestoreRoute53 != nil && step.Route53 != nil {
				refs = append(refs, engine.RestorePublishRef{Service: result.service.Name, SourceStep: step.RestoreRoute53.SourceStep, Account: step.Route53.Account, Name: step.Name})
			}
		}
	}
	if len(refs) == 0 || x.d.Inventory == nil {
		return nil
	}
	inv, err := x.d.Inventory(ctx, run.InventorySnapshotID)
	if err != nil {
		return nil
	}
	environment, ok := inv.Environment(run.Environment)
	if !ok {
		return nil
	}
	var job spec.Job
	_ = json.Unmarshal(run.JobSnapshot, &job) // a job that cannot be read has no environments of another account
	return engine.RestoreForeignChanges(job, inv, environment, refs)
}

// restorePublish plans the restore of one published site of the run being
// restored: it pins the destination and the saved copy, reads the plan the
// publish saved, and compares the live prefix with what the publish left to
// say how many files are put back, removed and left alone. Nothing it counts
// is final: the step looks at the live prefix again when it runs.
func (s *serviceRun) restorePublish(ctx context.Context, site engine.PublishSource) {
	run := s.t.restore.run
	name := checkPreviousSite + " " + site.Step
	reachable := checkDestinationReachable + " " + site.Step
	plan := manifest.StepPlan{Name: engine.RestorePublishStepName(site.Step), Use: engine.RestorePublishUse, Unreadable: true}
	defer func() { s.svc.Steps = append(s.svc.Steps, plan) }()

	var source manifest.StepPlan
	for _, candidate := range s.t.restore.service.Steps {
		if candidate.Name == site.Step {
			source = candidate
		}
	}
	location, err := spec.ParseS3Location(source.To)
	if source.Name == "" || err != nil || source.ToAccount == "" || location.Key == "" || location.Key == "/" {
		s.add(&s.sources, name, "failed", fmt.Sprintf("the plan of run #%d does not say where step %s published to", run, site.Step))
		return
	}
	plan.To, plan.ToAccount = source.To, source.ToAccount
	if site.Bucket != "" && (site.Bucket != location.Bucket || site.Prefix != location.Key) {
		s.add(&s.sources, name, "failed", fmt.Sprintf("run #%d wrote to s3://%s/%s, which is not the destination of its plan", run, site.Bucket, site.Prefix))
		return
	}
	if site.ArchiveKey == "" || site.PlanKey == "" {
		s.add(&s.sources, name, "failed", fmt.Sprintf("run #%d recorded no saved copy of the previous site of %s", run, site.Step))
		return
	}
	reader, ok := s.r.x.d.Artifacts.(ArtifactReader)
	if !ok {
		s.add(&s.sources, name, "failed", "the artifact store cannot read stored copies")
		return
	}
	var data []byte
	err = s.call(ctx, "artifacts:Get", site.Step+" saved plan", func(ctx context.Context) (callErr error) {
		data, callErr = reader.Get(ctx, site.PlanKey, site.PlanSHA256)
		return callErr
	})
	switch {
	case isMissing(err):
		s.add(&s.sources, name, "failed", siteCopyExpired)
		return
	case errors.Is(err, artifacts.ErrCorrupt):
		s.add(&s.sources, name, "failed", "the saved copy of the previous site does not match its checksum")
		return
	case err != nil:
		s.add(&s.sources, name, "failed", ErrorDetail("reading the saved copy of "+site.Step, err))
		return
	}
	var saved sitediff.Plan
	if json.Unmarshal(data, &saved) != nil || !sitediff.ReadableVersion(saved.Version) {
		s.add(&s.sources, name, "failed", "the saved plan of run #"+fmt.Sprint(run)+" cannot be read")
		return
	}
	pin := &manifest.RestorePublish{
		SourceRun: run, SourceStep: site.Step, Bucket: location.Bucket, Prefix: location.Key,
		ArchiveKey: site.ArchiveKey, ArchiveSHA256: site.ArchiveSHA256, PlanKey: site.PlanKey, PlanSHA256: site.PlanSHA256,
	}
	plan.Restore = pin
	s.add(&s.sources, name, "passed", fmt.Sprintf("the plan of run #%d for %s is stored; its checksum is checked again before anything is changed", run, site.Step))

	api, problem := s.s3Reader(ctx, source.ToAccount, location.Bucket)
	if api == nil {
		s.add(&s.dest, reachable, "failed", problem)
		return
	}
	err = s.call(ctx, "s3:HeadBucket", location.Bucket, func(ctx context.Context) error {
		_, callErr := api.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(location.Bucket)})
		return callErr
	})
	if err != nil {
		s.add(&s.dest, reachable, "failed", bucketCheckDetail(err, location.Bucket, source.ToAccount))
		return
	}
	live, err := s.listObjects(ctx, api, location)
	if err != nil {
		s.add(&s.dest, reachable, "failed", err.Error())
		return
	}
	liveByKey := make(map[string]manifest.PinnedObject, len(live))
	for _, object := range live {
		liveByKey[object.Key] = object
	}
	var liveHeaders map[string]sitediff.Headers
	if saved.Version >= sitediff.HeadersVersion {
		var keys []string
		for _, u := range saved.Uploads {
			if _, there := liveByKey[location.Key+u.Key]; there {
				keys = append(keys, location.Key+u.Key)
			}
		}
		if liveHeaders, err = s.readHeaders(ctx, api, location, keys); err != nil {
			s.add(&s.dest, reachable, "failed", ErrorDetail("comparing the live files", err))
			return
		}
	}
	items, err := sitediff.Classify(saved, location.Key, liveByKey, run, func(object manifest.PinnedObject, md5 string, size int64) (bool, error) {
		if sum, plain := sitediff.PlainMD5(object.ETag); plain {
			return sum == md5 && object.Size == size, nil
		}
		return object.Size == size, nil // read when the step runs
	}, func(object manifest.PinnedObject) (sitediff.Headers, error) {
		headers, read := liveHeaders[object.Key]
		if !read {
			return sitediff.Headers{}, fmt.Errorf("the headers of %s were not read", object.Key)
		}
		return headers, nil
	})
	if err != nil {
		s.add(&s.dest, reachable, "failed", ErrorDetail("comparing the live files", err))
		return
	}
	counts := sitediff.Count(items)
	pin.PutBack, pin.Remove, pin.AlreadyBack, pin.LeftAlone, pin.Left = counts.PutBack, counts.Remove, counts.AlreadyBack, counts.LeftAlone, sitediff.Left(items)
	target := "s3://" + location.Bucket + "/" + location.Key
	if counts.PutBack+counts.Remove == 0 {
		s.add(&s.dest, reachable, "failed", sitediff.Nothing(counts, run))
		return
	}
	plan.Unreadable = false
	pronoun := "they"
	if counts.LeftAlone == 1 {
		pronoun = "it"
	}
	s.add(&s.dest, reachable, "passed", fmt.Sprintf("bucket %s answers to account %s; %s holds %s now: %s will be put back, %d removed and %d left alone because %s changed since run #%d",
		location.Bucket, source.ToAccount, target, sitediff.Plural(len(live), "object", "objects"), sitediff.Plural(counts.PutBack, "file", "files"), counts.Remove, counts.LeftAlone, pronoun, run))
}

// headCalls bounds the header reads of one restore check.
const headCalls = 16

// readHeaders reads the headers of the given live keys, headCalls at a time,
// and writes one run-log line for all of them instead of one per file.
func (s *serviceRun) readHeaders(ctx context.Context, api S3PlanAPI, location spec.S3Location, keys []string) (map[string]sitediff.Headers, error) {
	target := "s3://" + location.Bucket + "/" + location.Key
	read := make(map[string]sitediff.Headers, len(keys))
	var mu sync.Mutex
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(headCalls)
	for _, key := range keys {
		group.Go(func() error {
			if groupCtx.Err() != nil {
				return nil
			}
			callCtx, cancel := context.WithTimeout(groupCtx, CallTimeout)
			defer cancel()
			out, err := api.HeadObject(callCtx, &s3.HeadObjectInput{Bucket: aws.String(location.Bucket), Key: aws.String(key)})
			if err != nil {
				return fmt.Errorf("%s: %w", key, err)
			}
			mu.Lock()
			read[key] = sitediff.Headers{ContentType: aws.ToString(out.ContentType), CacheControl: aws.ToString(out.CacheControl)}
			mu.Unlock()
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		s.logf("error", "s3:HeadObject %s: %s", target, ErrorDetail(APIOf(err, "s3:HeadObject"), err))
		return nil, err
	}
	s.logf("info", "s3:HeadObject %s under %s: ok", sitediff.Plural(len(keys), "object", "objects"), target)
	return read, nil
}
