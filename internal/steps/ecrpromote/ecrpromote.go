// Package ecrpromote is the "ecr-promote" step: it copies the version's image,
// by digest, from a source ECR repository (possibly in another account) into
// the service's repository in the run's environment, so that an ecs-deploy
// later in the run deploys exactly that image.
//
// The copy uses the ECR API only. For every layer the destination lacks, the
// layer is read from the source in ranges through its download link and sent
// to the destination in parts; the bytes are hashed on the way and the upload
// is completed only when the hash is the layer's digest. Nothing larger than
// one part is held in memory and nothing is written to disk. Images of a
// multi-architecture list are put first, then the list, then the version tag.
//
// Doing it again is harmless: layers the destination holds are skipped, an
// image already there is accepted, and an unanswered PutImage is settled by
// reading the destination before anything is put again. The version tag is
// read right before it is put, and never moved.
//
// IAM actions: ecr:BatchGetImage, ecr:GetDownloadUrlForLayer and
// ecr:DescribeImages on the source; ecr:BatchCheckLayerAvailability,
// ecr:InitiateLayerUpload, ecr:UploadLayerPart, ecr:CompleteLayerUpload,
// ecr:PutImage, ecr:BatchGetImage and ecr:DescribeImages on the destination.
// Failure text carries the AWS error code and request id only.
package ecrpromote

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
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"
	"github.com/aws/smithy-go"

	"github.com/rcss-labs/yumdrake/internal/approval"
	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/ecrimage"
	"github.com/rcss-labs/yumdrake/internal/ecrscan"
	"github.com/rcss-labs/yumdrake/internal/ecrsigning"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/snyk"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

const (
	sessionPrefix = "yumdrake-runner-run-"
	opPutImage    = "put-image"
	opPutTag      = "put-tag"

	defaultPartSize = 10 << 20
	maxPartSize     = 32 << 20
	partTries       = 5
	layerTries      = 3
)

// Deps are what the executor needs from the outside.
type Deps struct {
	// AWS returns an SDK configuration with the deployment credentials of an account.
	AWS func(ctx context.Context, accountID, region, session string) (aws.Config, error)
	// ECR builds the ECR client; nil means the SDK client, pointed at Options'
	// endpoint when it names one.
	ECR     func(cfg aws.Config) ecrimage.API
	Options awsx.Options
	// HTTP reads layer download links; nil means a client with a request timeout.
	HTTP *http.Client
	// RetryBase is the first wait between tries of a part; default 1s.
	RetryBase time.Duration
	// MaxBytes (YUMDRAKE_PROMOTE_MAX_BYTES) is the largest image the leg copies; 0 means no limit.
	MaxBytes int64
	// DefaultTimeout bounds a leg whose step has no timeout; default 15m.
	DefaultTimeout time.Duration
	// Scan builds the client that reads scan findings; nil means the SDK
	// client, like ECR.
	Scan func(cfg aws.Config) ecrscan.API
	// Approvals asks for the approval a scan gate needs; nil means none can be
	// asked, so such a gate fails the leg.
	Approvals approval.Waiter
	// ScanPoll is the wait between reads of a scan that has not finished;
	// default 30s.
	ScanPoll time.Duration
	// Snyk returns the client of the Snyk connection, for a scan gate that names
	// snyk; nil, or an error, fails such a gate.
	Snyk func(ctx context.Context) (snyk.API, error)
	// Signing builds the client that reads ECR's signing status; nil means the
	// SDK client, like ECR.
	Signing func(cfg aws.Config) ecrsigning.API
	// Clock lets tests run the waits without real time; nil means real time.
	Clock Clock
}

// Clock lets tests run the waits without real time.
type Clock interface {
	Now() time.Time
	// Sleep waits d or until ctx ends, and returns ctx's error in that case.
	Sleep(ctx context.Context, d time.Duration) error
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }
func (realClock) Sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Result is the leg's result.
type Result struct {
	Digest        string `json:"digest"`
	Layers        int    `json:"layers"`
	SkippedLayers int    `json:"skipped_layers"`
	Copied        bool   `json:"copied"`
	// Regions are the extra regions (to_regions), in the order they were copied.
	Regions []RegionResult `json:"regions,omitempty"`
	// Scan is what the scan gate saw and decided (findings cut to maxResultFindings).
	Scan *manifest.ScanPlan `json:"scan,omitempty"`
	// ApprovedBy names the people who approved the scan gate's request.
	ApprovedBy []string `json:"approved_by,omitempty"`
	// Signing is what signed_by saw.
	Signing *manifest.SigningPlan `json:"signing,omitempty"`
}

// RegionResult is what the leg did in one extra region.
type RegionResult struct {
	Region        string `json:"region"`
	Copied        bool   `json:"copied"`
	Layers        int    `json:"layers"`
	SkippedLayers int    `json:"skipped_layers"`
}

type executor struct{ d Deps }

// New returns the "ecr-promote" executor.
func New(d Deps) runner.Executor {
	if d.ECR == nil {
		options := d.Options
		d.ECR = func(cfg aws.Config) ecrimage.API {
			return ecr.NewFromConfig(cfg, func(o *ecr.Options) {
				if options.EndpointURL != "" {
					o.BaseEndpoint = aws.String(options.EndpointURL)
				}
			})
		}
	}
	sdk := func(cfg aws.Config) *ecr.Client {
		options := d.Options
		return ecr.NewFromConfig(cfg, func(o *ecr.Options) {
			if options.EndpointURL != "" {
				o.BaseEndpoint = aws.String(options.EndpointURL)
			}
		})
	}
	if d.Scan == nil {
		d.Scan = func(cfg aws.Config) ecrscan.API { return sdk(cfg) }
	}
	if d.Signing == nil {
		d.Signing = func(cfg aws.Config) ecrsigning.API { return sdk(cfg) }
	}
	if d.Clock == nil {
		d.Clock = realClock{}
	}
	if d.ScanPoll <= 0 {
		d.ScanPoll = 30 * time.Second
	}
	if d.HTTP == nil {
		d.HTTP = &http.Client{Timeout: 5 * time.Minute}
	}
	// A download link is used where it points and nowhere else: a redirect is
	// refused (the client given is copied, not changed).
	client := *d.HTTP
	client.CheckRedirect = func(request *http.Request, _ []*http.Request) error {
		return redirectError{host: request.URL.Host}
	}
	d.HTTP = &client
	if d.RetryBase <= 0 {
		d.RetryBase = time.Second
	}
	if d.DefaultTimeout <= 0 {
		d.DefaultTimeout = 15 * time.Minute
	}
	return &executor{d: d}
}

func end(state, short, detail string) queue.Outcome {
	return queue.Outcome{State: state, FailureShort: short, FailureDetail: detail}
}

// Execute runs the step for one service.
func (x *executor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	plan, out := planOf(env, task)
	if out != nil {
		return *out
	}
	destination, ok := spec.ParseRepositoryURI(plan.To)
	if !ok || plan.Digest == "" {
		env.Log("error", "The plan's destination or image is not usable.")
		return end("failed", "the plan's destination or image is not usable", plan.To)
	}
	// Second guard behind validation and the plan: the write is made with the
	// environment's credentials, so the repository must be in that account.
	if problem := spec.PromoteDestinationProblem(task.Run.AWSAccount, plan.To); problem != "" {
		env.Log("error", problem+".")
		return end("failed", problem, "")
	}
	if task.Leg.Version == "" {
		env.Log("error", "The leg has no version, so the image would be put without its version tag.")
		return end("failed", "the leg has no version to tag the image with", "")
	}
	session := sessionPrefix + strconv.FormatInt(task.Run.ID, 10)
	source := spec.RepositoryRef{Account: plan.FromAccount, Region: plan.FromRegion, Name: plan.From}
	if source.Account == "" {
		source.Account = task.Run.AWSAccount
	}
	if source.Region == "" {
		source.Region = destination.Region
	}
	sourceConfig, err := x.d.AWS(ctx, source.Account, source.Region, session)
	if err != nil {
		env.Log("error", "Could not get credentials for account "+source.Account+".")
		return end("failed", "could not get credentials for account "+source.Account, resolve.ErrorDetail("sign-in", err))
	}
	// The primary destination first, then the plan's extra regions in order.
	targets := []target{{region: destination.Region, uri: plan.To, repo: ecrimage.Repository{Account: destination.Account, Name: destination.Name}}}
	for _, extra := range plan.Regions {
		parsed, ok := spec.ParseRepositoryURI(extra.To)
		if !ok {
			env.Log("error", "The plan's destination in region "+extra.Region+" is not usable.")
			return end("failed", "the plan's destination in region "+extra.Region+" is not usable", extra.To)
		}
		if problem := spec.PromoteDestinationProblem(task.Run.AWSAccount, extra.To); problem != "" {
			env.Log("error", problem+".")
			return end("failed", "region "+parsed.Region+": "+problem, "")
		}
		targets = append(targets, target{region: parsed.Region, uri: extra.To, extra: true, repo: ecrimage.Repository{Account: parsed.Account, Name: parsed.Name}})
	}
	for i := range targets {
		config, err := x.d.AWS(ctx, task.Run.AWSAccount, targets[i].region, session)
		if err != nil {
			env.Log("error", "Could not get credentials for account "+task.Run.AWSAccount+".")
			return end("failed", "could not get credentials for account "+task.Run.AWSAccount, resolve.ErrorDetail("sign-in", err))
		}
		targets[i].client = x.d.ECR(config)
	}
	sourceRepo := ecrimage.Repository{Account: source.Account, Name: source.Name}
	from := x.d.ECR(sourceConfig)

	// signed_by and the scan gate come before anything is written, and before
	// the copy's time limit starts to run.
	g := &gates{x: x, env: env, task: task, plan: plan, source: sourceRepo, from: from, cfg: sourceConfig}
	if plan.Scan != nil || plan.Signing != nil {
		if found, err := env.Resume(&g.cp); err != nil || !found {
			g.cp = checkpoint{}
		}
	}
	gated, out := g.run(ctx)
	if out != nil {
		return *out
	}
	timeout := x.d.DefaultTimeout
	if task.Step != nil && task.Step.Timeout > 0 {
		timeout = task.Step.Timeout
	}
	// The limit counts from the leg's first start, which a takeover keeps, or
	// from the moment the last gate passed when that is later: waiting for a
	// signing record, a scan or an approval never uses the step's timeout.
	started := time.Now()
	if task.Leg.StartedAt != nil && !task.Leg.StartedAt.IsZero() {
		started = *task.Leg.StartedAt
	}
	if gated.passedAt.After(started) {
		started = gated.passedAt
	}

	total := Result{Digest: plan.Digest, Scan: gated.scan, ApprovedBy: gated.approvedBy, Signing: gated.signing}
	uris := map[string]string{}
	for i, t := range targets {
		if i > 0 {
			if env.CancelRequested(ctx) {
				env.Log("warn", "Cancelled before region "+t.region+".")
				return end("cancelled", "cancelled before region "+t.region, "copied: "+copiedRegions(targets[:i]))
			}
			env.Log("info", "Copying into region "+t.region+".")
		}
		l := &leg{
			x: x, env: env, task: task, plan: plan, version: task.Leg.Version,
			from: from, to: t.client,
			source:      sourceRepo,
			destination: t.repo,
			keyRegion:   "",
			deadline:    started.Add(timeout), timeout: timeout,
		}
		if t.extra {
			l.keyRegion = t.region
		}
		out := l.run(ctx)
		if out.State != "succeeded" {
			if len(targets) > 1 {
				out.FailureShort = "in region " + t.region + ": " + out.FailureShort
			}
			return out
		}
		uris[t.region] = t.uri + "@" + plan.Digest
		if !t.extra {
			total.Layers, total.SkippedLayers, total.Copied = l.result.Layers, l.result.SkippedLayers, l.result.Copied
			continue
		}
		total.Regions = append(total.Regions, RegionResult{Region: t.region, Copied: l.result.Copied, Layers: l.result.Layers, SkippedLayers: l.result.SkippedLayers})
	}
	return succeeded(total, plan.To+"@"+plan.Digest, uris)
}

// target is one repository the image is copied into.
type target struct {
	region string
	uri    string
	extra  bool // one of the step's to_regions, not the service's own region
	repo   ecrimage.Repository
	client ecrimage.API
}

func copiedRegions(done []target) string {
	names := make([]string, 0, len(done))
	for _, t := range done {
		names = append(names, t.region)
	}
	return strings.Join(names, ", ")
}

// planOf finds this leg's step plan in the run's manifest.
func planOf(env runner.Env, task queue.Claimed) (manifest.StepPlan, *queue.Outcome) {
	fail := func(short, detail string) (manifest.StepPlan, *queue.Outcome) {
		out := end("failed", short, detail)
		return manifest.StepPlan{}, &out
	}
	var m manifest.Manifest
	if json.Unmarshal(task.Run.Manifest, &m) != nil {
		env.Log("error", "The run's manifest could not be read.")
		return fail("the run's manifest could not be read", "")
	}
	for _, service := range m.Services {
		if service.Name != task.Leg.Service {
			continue
		}
		for _, plan := range service.Steps {
			if task.Step == nil || plan.Name != task.Step.Name {
				continue
			}
			if plan.Unreadable {
				env.Log("error", "The plan could not read what this step works on.")
				return fail("the plan could not read what this step works on", "see the plan's failed checks")
			}
			return plan, nil
		}
	}
	env.Log("error", "The run's plan has nothing for this step and service.")
	return fail("the run's plan has no plan for this step and service", "")
}

type leg struct {
	x           *executor
	env         runner.Env
	task        queue.Claimed
	plan        manifest.StepPlan
	version     string
	from, to    ecrimage.API
	source      ecrimage.Repository
	destination ecrimage.Repository
	// keyRegion is put in the ledger keys of an extra region, so that they
	// never collide with the primary's ("" for the primary).
	keyRegion string
	// deadline is when the copy's time limit ends; timeout is what it was.
	deadline time.Time
	timeout  time.Duration
	// result is what this destination got, set when run succeeds.
	result Result
	ctx    context.Context
}

func (l *leg) where() string {
	return fmt.Sprintf("%s in account %s", l.destination.Name, l.destination.Account)
}

func (l *leg) run(ctx context.Context) queue.Outcome {
	l.ctx = ctx
	digest := l.plan.Digest

	// What the destination holds comes first: an image that is already there
	// (copied by an earlier attempt, or by another run) needs no time and no
	// source, and a version tag on another image must stop everything.
	tagged, err := ecrimage.TagDigest(ctx, l.to, l.destination, l.version)
	if err != nil {
		return l.awsFailure("ecr:DescribeImages", "could not read tag "+l.version+" in "+l.where(), err)
	}
	if tagged != "" && tagged != digest {
		return l.refuseOverwrite()
	}
	if tagged == digest {
		present, err := ecrimage.HasImage(ctx, l.to, l.destination, digest)
		if err != nil {
			return l.awsFailure("ecr:DescribeImages", "could not read image in "+l.where(), err)
		}
		if present {
			return l.alreadyThere(ctx)
		}
	}

	if l.env.CancelRequested(ctx) {
		l.env.Log("warn", "Cancelled before the image was put.")
		return end("cancelled", "cancelled before the image was put", "layers copied earlier stay in the repository")
	}
	timeout, deadline := l.timeout, l.deadline
	if !time.Now().Before(deadline) {
		l.env.Log("error", fmt.Sprintf("The step's time limit (%s) ran out before the image was copied.", timeout))
		return end("failed", fmt.Sprintf("the step's time limit (%s) ran out before the image was copied", timeout), "")
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	l.ctx = ctx

	image, err := ecrimage.Load(ctx, l.from, l.source, digest)
	if err != nil {
		if errors.Is(err, ecrimage.ErrImageNotFound) {
			l.env.Log("error", "The image is no longer in the source repository.")
			return end("failed", "image "+shortDigest(digest)+" changed since planning: it is no longer in repository "+l.source.Name, "")
		}
		return l.awsFailure("ecr:BatchGetImage", "could not read the image from "+l.source.Name, err)
	}
	if size := image.Size(); l.plan.Bytes > 0 && size != l.plan.Bytes {
		l.env.Log("error", "The image is not the size the plan saw.")
		return end("failed", fmt.Sprintf("the image changed since planning: it is %d bytes, the plan saw %d", size, l.plan.Bytes), "")
	}
	if limit := l.x.d.MaxBytes; limit > 0 && image.Size() > limit {
		return end("failed", fmt.Sprintf("the image is %d bytes, more than the %d bytes YUMDRAKE_PROMOTE_MAX_BYTES allows", image.Size(), limit), "")
	}

	result := Result{Digest: digest}
	if out := l.copyBlobs(image, &result); out != nil {
		return *out
	}
	if out := l.cancelled("before the image was put"); out != nil {
		return *out
	}
	if out := l.putImages(image); out != nil {
		return *out
	}
	result.Copied = true
	if out := l.cancelled("after the version tag was put; the extra tag was left alone"); out != nil {
		return *out
	}
	if out := l.putExtraTag(); out != nil {
		return *out
	}
	l.env.Log("ok", fmt.Sprintf("Image %s is in %s as %s.", shortDigest(digest), l.where(), l.version))
	return l.succeeded(result)
}

// cancelled ends the leg when a cancel was asked for; the layers and tags put so
// far stay.
func (l *leg) cancelled(when string) *queue.Outcome {
	if !l.env.CancelRequested(l.ctx) {
		return nil
	}
	l.env.Log("warn", "Cancelled "+when+".")
	out := end("cancelled", "cancelled "+when, "")
	return &out
}

// succeeded ends one destination's copy; Execute puts the destinations' results together.
func (l *leg) succeeded(result Result) queue.Outcome {
	l.result = result
	return queue.Outcome{State: "succeeded"}
}

// succeeded is the leg's outcome: the result and the outputs image_digest,
// image_uri (the service's own repository) and image_uris (a JSON object of
// every region's URI@digest, the primary included).
func succeeded(result Result, imageURI string, uris map[string]string) queue.Outcome {
	raw, _ := json.Marshal(result) // plain fields cannot fail to encode
	all, _ := json.Marshal(uris)   // map keys are sorted
	return queue.Outcome{State: "succeeded", Result: raw, Outputs: map[string]string{
		"image_digest": result.Digest, "image_uri": imageURI, "image_uris": string(all),
	}}
}

func shortDigest(digest string) string {
	if len(digest) > 19 {
		return digest[:19]
	}
	return digest
}

func (l *leg) refuseOverwrite() queue.Outcome {
	l.env.Log("error", "Tag "+l.version+" in "+l.where()+" points at a different image; a version is never overwritten.")
	return end("failed", "tag "+l.version+" in "+l.destination.Name+" already points at a different image; a version is never overwritten", "")
}

// alreadyThere finishes a leg whose image is in the destination under the
// version tag, and only the extra tag may still be missing.
func (l *leg) alreadyThere(ctx context.Context) queue.Outcome {
	if ops, err := l.env.Ops(ctx); err == nil {
		for _, op := range ops {
			if op.Name == opPutImage && strings.HasPrefix(op.Key, l.ledgerKey(opPutImage, l.version, l.plan.Digest)) {
				l.env.Log("info", "An earlier attempt put the image; it is there, so nothing is put again.")
				break
			}
		}
	}
	l.env.Log("info", "Image "+shortDigest(l.plan.Digest)+" is already in "+l.where()+" as "+l.version+".")
	if out := l.putExtraTag(); out != nil {
		return *out
	}
	return l.succeeded(Result{Digest: l.plan.Digest})
}

// awsFailure is a failed call whose reason is the AWS error code.
func (l *leg) awsFailure(operation, short string, err error) queue.Outcome {
	l.env.Log("error", short+" ("+resolve.ErrorCode(err)+").")
	state := "failed"
	if l.ctx.Err() != nil {
		state = "unknown"
	}
	return end(state, short, resolve.ErrorDetail(operation, err))
}

// copyBlobs copies every blob of the image that the destination lacks.
func (l *leg) copyBlobs(image ecrimage.Image, result *Result) *queue.Outcome {
	blobs := image.Blobs()
	have := map[string]bool{}
	for start := 0; start < len(blobs); start += 100 {
		batch := blobs[start:min(start+100, len(blobs))]
		digests := make([]string, 0, len(batch))
		for _, blob := range batch {
			digests = append(digests, blob.Digest)
		}
		var out *ecr.BatchCheckLayerAvailabilityOutput
		err := resolve.Retry(l.ctx, 3, l.x.d.RetryBase, func(ctx context.Context) (callErr error) {
			out, callErr = l.to.BatchCheckLayerAvailability(ctx, &ecr.BatchCheckLayerAvailabilityInput{
				RegistryId: aws.String(l.destination.Account), RepositoryName: aws.String(l.destination.Name), LayerDigests: digests,
			})
			return callErr
		})
		if err != nil {
			o := l.awsFailure("ecr:BatchCheckLayerAvailability", "could not check which layers "+l.destination.Name+" holds", err)
			return &o
		}
		for _, layer := range out.Layers {
			if layer.LayerAvailability == ecrtypes.LayerAvailabilityAvailable {
				have[aws.ToString(layer.LayerDigest)] = true
			}
		}
	}
	// ECR cannot complete an upload that has no part, so an empty layer cannot
	// be copied; say so once, before anything else is copied.
	for _, blob := range blobs {
		if !have[blob.Digest] && blob.Size == 0 {
			l.env.Log("error", "Layer "+blob.Digest+" is empty and ECR cannot complete an upload without a part.")
			o := end("failed", "layer "+blob.Digest+" is empty and cannot be copied through the ECR API", "")
			return &o
		}
	}
	for _, blob := range blobs {
		if have[blob.Digest] {
			result.SkippedLayers++
			continue
		}
		if l.env.CancelRequested(l.ctx) {
			l.env.Log("warn", "Cancelled between layers; the image is not put.")
			o := end("cancelled", "cancelled while copying layers", "the layers copied so far stay in the repository; the image was not put")
			return &o
		}
		if err := l.copyLayer(blob); err != nil {
			if errors.Is(err, errCancelled) {
				l.env.Log("warn", "Cancelled while copying layer "+shortDigest(blob.Digest)+"; the upload was abandoned and the image is not put.")
				o := end("cancelled", "cancelled while copying layer "+shortDigest(blob.Digest), "the layers copied so far stay in the repository; the image was not put")
				return &o
			}
			o := l.layerFailure(blob, err)
			return &o
		}
		result.Layers++
		l.env.Log("info", fmt.Sprintf("Copied layer %s (%d bytes).", shortDigest(blob.Digest), blob.Size))
	}
	return nil
}

// errDigest means the bytes read from the source are not the layer.
var errDigest = errors.New("the bytes read do not have the layer's digest")

func (l *leg) layerFailure(blob ecrimage.Descriptor, err error) queue.Outcome {
	name := shortDigest(blob.Digest)
	switch {
	case l.ctx.Err() != nil:
		l.env.Log("error", "Layer "+name+" was not finished in time.")
		return end("failed", "the step's time limit ran out while copying layer "+name, "")
	case errors.Is(err, errDigest):
		l.env.Log("error", "Layer "+name+" came from the source with the wrong digest; it was not completed.")
		return end("failed", "layer "+name+" read from the source does not have its digest; the upload was abandoned", "")
	case resolve.ErrorCode(err) != "":
		return l.awsFailure("ecr layer upload", "could not copy layer "+name, err)
	}
	l.env.Log("error", "Layer "+name+" could not be read from the source: "+err.Error())
	return end("failed", "could not read layer "+name+" from the source", err.Error())
}

// copyLayer streams one layer from the source to the destination. A layer that
// comes back with the wrong digest, or whose upload breaks, is started again
// from its first byte; the upload is completed only for the right digest.
func (l *leg) copyLayer(blob ecrimage.Descriptor) error {
	var err error
	for attempt := 0; attempt < layerTries; attempt++ {
		if l.ctx.Err() != nil {
			return l.ctx.Err()
		}
		err = l.uploadLayer(blob)
		if err == nil {
			return nil
		}
		if !errors.Is(err, errDigest) && !errors.Is(err, errUpload) {
			return err
		}
		l.env.Log("warn", fmt.Sprintf("Layer %s will be copied again from its start.", shortDigest(blob.Digest)))
	}
	return err
}

// errCancelled says a cancel was asked for while a layer was copied.
var errCancelled = errors.New("cancelled")

// errLinkRefused says the source's download link answered that it is no longer
// good (expired or refused), which a fresh link may cure.
var errLinkRefused = errors.New("the download link was refused")

// permanentError is a download failure asking again cannot cure.
type permanentError struct{ message string }

func (e permanentError) Error() string { return e.message }

// errUpload marks a failure of the upload itself, which a fresh upload may cure.
var errUpload = errors.New("the upload failed")

func (l *leg) uploadLayer(blob ecrimage.Descriptor) error {
	link, err := l.downloadURL(blob.Digest)
	if err != nil {
		return err
	}
	hash := sha256.New()
	var uploadID string
	partSize := int64(defaultPartSize)
	// refused counts, in a row, the fresh links that were refused before they
	// served a part; a link that served one and then expired is not a strike.
	refused := 0
	for offset := int64(0); offset < blob.Size; {
		if l.env.CancelRequested(l.ctx) {
			return errCancelled
		}
		n := min(partSize, blob.Size-offset)
		data, err := l.fetchPart(link, offset, n)
		if errors.Is(err, errLinkRefused) {
			refused++
			if refused >= 2 {
				return fmt.Errorf("the source refused two download links in a row: %w", err)
			}
			if link, err = l.downloadURL(blob.Digest); err != nil {
				return err
			}
			l.env.Log("info", fmt.Sprintf("The download link of layer %s was refused; asked for a new one and carrying on from byte %d.", shortDigest(blob.Digest), offset))
			continue // the same offset again; the bytes read so far are kept
		}
		if err != nil {
			return err
		}
		refused = 0
		if uploadID == "" {
			var out *ecr.InitiateLayerUploadOutput
			err := resolve.Retry(l.ctx, 3, l.x.d.RetryBase, func(ctx context.Context) (callErr error) {
				out, callErr = l.to.InitiateLayerUpload(ctx, &ecr.InitiateLayerUploadInput{
					RegistryId: aws.String(l.destination.Account), RepositoryName: aws.String(l.destination.Name),
				})
				return callErr
			})
			if err != nil {
				return err
			}
			uploadID = aws.ToString(out.UploadId)
			if size := aws.ToInt64(out.PartSize); size > 0 {
				partSize = min(size, maxPartSize)
			}
			if int64(len(data)) > partSize {
				// The server's parts are smaller than the first range asked for.
				data = data[:partSize]
				n = partSize
			}
		}
		hash.Write(data)
		err = resolve.Retry(l.ctx, 3, l.x.d.RetryBase, func(ctx context.Context) error {
			_, callErr := l.to.UploadLayerPart(ctx, &ecr.UploadLayerPartInput{
				RegistryId: aws.String(l.destination.Account), RepositoryName: aws.String(l.destination.Name), UploadId: aws.String(uploadID),
				PartFirstByte: aws.Int64(offset), PartLastByte: aws.Int64(offset + n - 1), LayerPartBlob: data,
			})
			return callErr
		})
		if err != nil {
			return fmt.Errorf("%w: %w", errUpload, err)
		}
		offset += n
	}
	if got := "sha256:" + hex.EncodeToString(hash.Sum(nil)); got != blob.Digest || uploadID == "" {
		return errDigest
	}
	err = resolve.Retry(l.ctx, 3, l.x.d.RetryBase, func(ctx context.Context) error {
		_, callErr := l.to.CompleteLayerUpload(ctx, &ecr.CompleteLayerUploadInput{
			RegistryId: aws.String(l.destination.Account), RepositoryName: aws.String(l.destination.Name),
			UploadId: aws.String(uploadID), LayerDigests: []string{blob.Digest},
		})
		return callErr
	})
	var exists *ecrtypes.LayerAlreadyExistsException
	if errors.As(err, &exists) {
		return nil // another run finished the same layer first
	}
	if err != nil {
		return fmt.Errorf("%w: %w", errUpload, err)
	}
	return nil
}

func (l *leg) downloadURL(digest string) (string, error) {
	var out *ecr.GetDownloadUrlForLayerOutput
	err := resolve.Retry(l.ctx, 3, l.x.d.RetryBase, func(ctx context.Context) (callErr error) {
		out, callErr = l.from.GetDownloadUrlForLayer(ctx, &ecr.GetDownloadUrlForLayerInput{
			RegistryId: aws.String(l.source.Account), RepositoryName: aws.String(l.source.Name), LayerDigest: aws.String(digest),
		})
		return callErr
	})
	if err != nil {
		return "", err
	}
	return aws.ToString(out.DownloadUrl), nil
}

// fetchPart reads exactly n bytes at offset from a layer's download link,
// trying again after a short answer, a dropped connection or a busy server.
// A link that is refused or never usable is not asked again: the caller gets a
// new link, or the layer fails. The link is never put in a log or an error.
func (l *leg) fetchPart(link string, offset, n int64) ([]byte, error) {
	var last error
	for try := 0; try < partTries; try++ {
		if try > 0 {
			select {
			case <-l.ctx.Done():
				return nil, l.ctx.Err()
			case <-time.After(l.x.d.RetryBase << (try - 1)):
			}
		}
		data, err := l.getRange(link, offset, n)
		if err == nil {
			return data, nil
		}
		var permanent permanentError
		if errors.Is(err, errLinkRefused) || errors.As(err, &permanent) {
			return nil, err
		}
		last = err
		if l.ctx.Err() != nil {
			return nil, l.ctx.Err()
		}
	}
	return nil, last
}

// redirectError is a redirect the download client refused; it names the host only.
type redirectError struct{ host string }

func (e redirectError) Error() string { return "redirect to " + e.host }

func (l *leg) getRange(link string, offset, n int64) ([]byte, error) {
	parsed, err := url.Parse(link)
	if err != nil || parsed.Host == "" {
		return nil, permanentError{"the download link is not usable"}
	}
	if parsed.Scheme != "https" {
		return nil, permanentError{"the download link is not https, so it is not used"}
	}
	request, err := http.NewRequestWithContext(l.ctx, http.MethodGet, link, nil)
	if err != nil {
		return nil, permanentError{"the download link is not usable"}
	}
	request.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", offset, offset+n-1))
	response, err := l.x.d.HTTP.Do(request)
	if err != nil {
		var redirected redirectError
		if errors.As(err, &redirected) {
			return nil, permanentError{"the download link redirected to " + redirected.host + ", which is refused"}
		}
		return nil, errors.New("the download did not complete")
	}
	defer func() { _ = response.Body.Close() }()
	switch response.StatusCode {
	case http.StatusPartialContent:
	case http.StatusForbidden, http.StatusBadRequest:
		return nil, errLinkRefused
	default:
		return nil, fmt.Errorf("the download answered status %d", response.StatusCode)
	}
	data := make([]byte, n)
	if _, err := io.ReadFull(response.Body, data); err != nil {
		return nil, errors.New("the download came back short")
	}
	return data, nil
}

// putImages puts the images of a list, then the image or list under the
// version tag. The tag is read once more just before it is put.
func (l *leg) putImages(image ecrimage.Image) *queue.Outcome {
	for _, child := range image.Children {
		present, err := ecrimage.HasImage(l.ctx, l.to, l.destination, child.Digest)
		if err != nil {
			o := l.awsFailure("ecr:DescribeImages", "could not read image in "+l.where(), err)
			return &o
		}
		if present {
			continue
		}
		if err := l.put(child, ""); err != nil && !isCode(err, "ImageAlreadyExistsException") {
			o := l.awsFailure("ecr:PutImage", "could not put image "+shortDigest(child.Digest)+" in "+l.destination.Name, err)
			return &o
		}
	}
	tagged, err := ecrimage.TagDigest(l.ctx, l.to, l.destination, l.version)
	if err != nil {
		o := l.awsFailure("ecr:DescribeImages", "could not read tag "+l.version+" in "+l.where(), err)
		return &o
	}
	if tagged != "" && tagged != image.Digest {
		o := l.refuseOverwrite()
		return &o
	}
	if out := l.putTagged(image, l.version, opPutImage); out != nil {
		return out
	}
	// The destination must now hold what was pinned.
	if got, err := ecrimage.TagDigest(l.ctx, l.to, l.destination, l.version); err != nil {
		o := l.awsFailure("ecr:DescribeImages", "could not read back tag "+l.version+" in "+l.where(), err)
		return &o
	} else if got != image.Digest {
		l.env.Log("error", "The destination's tag does not name the pinned image after the put.")
		o := end("failed", fmt.Sprintf("tag %s in %s names %s after the put, not the pinned %s: someone moved it", l.version, l.destination.Name, got, image.Digest), "")
		return &o
	}
	return nil
}

// putExtraTag puts the plan's extra tag on the image, saying where it moved from.
func (l *leg) putExtraTag() *queue.Outcome {
	tag := l.plan.Tag
	if tag == "" {
		return nil
	}
	current, err := ecrimage.TagDigest(l.ctx, l.to, l.destination, tag)
	if err != nil {
		o := l.awsFailure("ecr:DescribeImages", "could not read tag "+tag+" in "+l.where(), err)
		return &o
	}
	if current == l.plan.Digest {
		l.env.Log("info", "Tag "+tag+" already names the image.")
		return nil
	}
	loaded, err := ecrimage.Load(l.ctx, l.to, l.destination, l.plan.Digest)
	if err != nil {
		o := l.awsFailure("ecr:BatchGetImage", "could not read the image back from "+l.where(), err)
		return &o
	}
	if out := l.putTagged(loaded, tag, opPutTag); out != nil {
		return out
	}
	if current != "" {
		l.env.Log("info", fmt.Sprintf("Tag %s moved from %s to %s.", tag, current, l.plan.Digest))
	} else {
		l.env.Log("info", "Tag "+tag+" put on the image.")
	}
	return nil
}

// ledgerKey names an operation of this destination: the primary's keys are
// "<name>:<tag>:<digest>", an extra region's "<name>:<region>:<tag>:<digest>".
func (l *leg) ledgerKey(name, tag, digest string) string {
	if l.keyRegion != "" {
		return name + ":" + l.keyRegion + ":" + tag + ":" + digest
	}
	return name + ":" + tag + ":" + digest
}

// putTagged puts the manifest under a tag through the ledger. An earlier
// attempt's unanswered put was settled by reading the destination before this
// point, so asking again under a new key is safe.
func (l *leg) putTagged(image ecrimage.Image, tag, name string) *queue.Outcome {
	key := l.ledgerKey(name, tag, image.Digest)
	var fnErr error
	fnRan := false
	run := func(key string) error {
		fnRan, fnErr = false, nil
		_, err := l.env.Do(l.ctx, name, key, map[string]string{"repository": l.destination.Name, "tag": tag, "digest": image.Digest}, func() (any, error) {
			fnRan = true
			err := l.put(image, tag)
			switch {
			case err == nil || isCode(err, "ImageAlreadyExistsException"):
				return map[string]string{"digest": image.Digest}, nil
			case l.ctx.Err() != nil || errors.Is(err, runner.ErrMaybeApplied):
				fnErr = err
				return nil, fmt.Errorf("%w: %w", runner.ErrMaybeApplied, err)
			case isRefusal(err):
				fnErr = err
				return nil, err
			}
			fnErr = err
			return nil, fmt.Errorf("%w: no answer: %w", runner.ErrMaybeApplied, err)
		})
		return err
	}
	err := run(key)
	if errors.Is(err, runner.ErrAmbiguous) || errors.Is(err, runner.ErrPreviouslyFailed) {
		l.env.Log("warn", "An earlier attempt's put of tag "+tag+" is not settled; the destination was read and it is not there, so it is put again.")
		err = run(fmt.Sprintf("%s:retry-%d", key, l.task.Leg.Attempt))
	}
	switch {
	case err == nil:
		return nil
	case fnRan && fnErr != nil && isRefusal(fnErr):
		code := resolve.ErrorCode(fnErr)
		l.env.Log("error", "ECR refused tag "+tag+" ("+code+"); nothing was changed.")
		o := end("failed", "could not put tag "+tag+" in "+l.destination.Name+" ("+code+")", resolve.ErrorDetail("ecr:PutImage", fnErr))
		return &o
	case !fnRan:
		l.env.Log("error", "The put could not be recorded.")
		o := end("unknown", "could not record the put of tag "+tag, resolve.ErrorDetail("recording the put", err))
		return &o
	}
	l.env.Log("error", "It is not known whether ECR put tag "+tag+".")
	o := end("unknown", "could not confirm the put of tag "+tag, resolve.ErrorDetail("ecr:PutImage", fnErr))
	return &o
}

// put is one PutImage call.
func (l *leg) put(image ecrimage.Image, tag string) error {
	input := &ecr.PutImageInput{
		RegistryId: aws.String(l.destination.Account), RepositoryName: aws.String(l.destination.Name),
		ImageManifest: aws.String(string(image.Raw)), ImageManifestMediaType: aws.String(image.MediaType), ImageDigest: aws.String(image.Digest),
	}
	if tag != "" {
		input.ImageTag = aws.String(tag)
	}
	callCtx, cancel := context.WithTimeout(l.ctx, resolve.CallTimeout)
	defer cancel()
	_, err := l.to.PutImage(callCtx, input)
	return err
}

func isCode(err error, code string) bool { return resolve.ErrorCode(err) == code }

// isRefusal says the service answered and said no: nothing was applied.
func isRefusal(err error) bool {
	var api smithy.APIError
	return errors.As(err, &api) && api.ErrorFault() == smithy.FaultClient
}
