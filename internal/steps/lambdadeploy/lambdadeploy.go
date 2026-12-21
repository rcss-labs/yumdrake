// Package lambdadeploy is the "lambda-deploy" step: put a package on the Lambda
// function the service's lambda block names, and, when the step names an alias,
// point the alias at a new version of it.
//
// The package is a zip in S3, a zip or a folder of the run's workspace (a
// folder is zipped here, the same bytes for the same files), or the container
// image of the service's ECR repository at the group's version. The plan pinned
// what the source was; the executor reads it only as pinned.
//
// The leg goes in stages, each safe to take again after a crash: update the
// code, wait for the update to settle, publish a version (only when there is an
// alias), move the alias from the version the plan pinned to the new one. The
// package's identity is recorded in the checkpoint before the first change, so
// an attempt that finds another package refuses to go on instead of uploading
// it. After an unanswered call the leg reads the function (code hash, update
// status, versions, alias) and continues from what is true. A published version
// carries the leg's number in its description, which is how an unanswered
// publish is found again and never made twice.
//
// Log lines and outcomes name AWS failures by error code and request id; AWS
// error messages are not copied.
//
// IAM actions called: lambda:GetFunction, lambda:UpdateFunctionCode,
// lambda:PublishVersion, lambda:ListVersionsByFunction, lambda:GetAlias and
// lambda:UpdateAlias; s3:GetObject and s3:GetObjectVersion on a package in S3
// are used by Lambda itself with the caller's permissions, and s3:HeadObject
// (s3:GetObject) by the leg to check the pin.
package lambdadeploy

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
	lambdatypes "github.com/aws/aws-sdk-go-v2/service/lambda/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/rcss-labs/yumdrake/internal/approval"
	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/lambdametrics"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/steps/pin"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/workspace"
)

// Operation names. A restore finds what to undo from the done "update-alias":
// every step that leaves an alias somewhere new (lambda-deploy, lambda-alias,
// the last step of a lambda-shift, restore-lambda) records that move as one,
// with the intent {function, region, alias, from, to} (and from_weights when
// the alias was split before). A lambda-shift's moves of the weights in
// between are "shift-alias", and its move back after a failed check
// "revert-alias": neither is a source of a restore.
const (
	OpUpdateCode     = "update-code"
	OpPublishVersion = "publish-version"
	OpUpdateAlias    = "update-alias"
	OpShiftAlias     = "shift-alias"
	OpRevertAlias    = "revert-alias"
)

const (
	sessionPrefix = "yumdrake-runner-run-"
	// MaxPackageBytes is the largest zip Lambda takes in a direct upload.
	MaxPackageBytes = 50 << 20
	// readGrace is how long a function or version Lambda has just answered for
	// may be reported missing before that is believed.
	readGrace = 30 * time.Second
	// readFailureLimit is how long reads may fail in a row before the outcome is unknown.
	readFailureLimit = 2 * time.Minute
	// maxTries bounds how many keys a throttled change walks through.
	maxTries = 50
)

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

// WorkspaceDeps is the run workspace as the runner uses it.
type WorkspaceDeps struct {
	Client workspace.S3
	Bucket string
	Prefix string
	Limits workspace.Limits
}

// Deps are what the executor needs from the outside.
type Deps struct {
	// AWS returns an SDK configuration with the deployment credentials of an
	// account. session names the assumed role session.
	AWS func(ctx context.Context, accountID, region, session string) (aws.Config, error)
	// Clients builds the AWS clients; nil means NewClients(cfg, Options).
	Clients func(cfg aws.Config) Clients
	// S3 builds the S3 client that checks a package in S3; nil means the SDK client.
	S3        func(cfg aws.Config) workspace.S3
	Options   awsx.Options
	Workspace WorkspaceDeps
	// MaxPackageBytes is the largest zip sent directly; 0 means MaxPackageBytes.
	MaxPackageBytes int64
	PollEvery       time.Duration // default 3s
	DefaultTimeout  time.Duration // default 10m
	Clock           Clock         // nil means real time
	// Approvals decides the lambda-alias and lambda-shift steps that name
	// approve; nil fails such a step before it changes anything.
	Approvals approval.Waiter
	// Evaluator builds the check evaluator of a lambda-shift over the
	// CloudWatch client; nil means lambdametrics.New.
	Evaluator func(api lambdametrics.CloudWatchAPI) lambdametrics.Evaluator
}

// Result is the leg's result. A restore reads Alias, Version and PreviousVersion.
// For a service with several functions, Function, Version, PreviousVersion
// and CodeSHA256 are empty and Functions holds one entry per function, in the
// order of the block; lambda-shift's to: step reads the versions from it.
type Result struct {
	Function        string `json:"function"`
	Region          string `json:"region"`
	Alias           string `json:"alias,omitempty"`
	Version         string `json:"version,omitempty"`
	PreviousVersion string `json:"previous_version,omitempty"`
	CodeSHA256      string `json:"code_sha256,omitempty"`
	Package         string `json:"package"`
	// Unchanged says the function already held the package, so no update was made.
	Unchanged bool `json:"unchanged,omitempty"`
	// Functions are the per-function results of a service with several functions.
	Functions []FunctionResult `json:"functions,omitempty"`
}

// FunctionResult is one function's part of a several-function leg.
type FunctionResult struct {
	Function        string `json:"function"`
	Alias           string `json:"alias,omitempty"`
	Version         string `json:"version,omitempty"`
	PreviousVersion string `json:"previous_version,omitempty"`
	CodeSHA256      string `json:"code_sha256,omitempty"`
	Unchanged       bool   `json:"unchanged,omitempty"`
	// State is what became of the function: "succeeded", or for a leg that
	// failed "moved back" (its alias was put back after another function's
	// move failed), "not moved", "failed" or "unknown".
	State string `json:"state,omitempty"`
	// Detail says why, for a State other than succeeded.
	Detail string `json:"detail,omitempty"`
}

// PublishedVersions reads a lambda-deploy leg's Result: the version it
// published for each function. A single-function result gives one entry.
func PublishedVersions(result []byte) (map[string]string, error) {
	var res Result
	if err := json.Unmarshal(result, &res); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, fn := range res.Functions {
		if fn.Version != "" {
			out[fn.Function] = fn.Version
		}
	}
	if len(res.Functions) == 0 && res.Function != "" && res.Version != "" {
		out[res.Function] = res.Version
	}
	return out, nil
}

type executor struct{ d Deps }

// New returns the "lambda-deploy" executor.
func New(d Deps) runner.Executor {
	if d.Clients == nil {
		options := d.Options
		d.Clients = func(cfg aws.Config) Clients { return NewClients(cfg, options) }
	}
	if d.S3 == nil {
		options := d.Options
		d.S3 = func(cfg aws.Config) workspace.S3 {
			return s3.NewFromConfig(cfg, func(o *s3.Options) {
				if options.EndpointURL != "" {
					o.BaseEndpoint = aws.String(options.EndpointURL)
					o.UsePathStyle = true
				}
			})
		}
	}
	if d.MaxPackageBytes <= 0 {
		d.MaxPackageBytes = MaxPackageBytes
	}
	if d.PollEvery <= 0 {
		d.PollEvery = 3 * time.Second
	}
	if d.DefaultTimeout <= 0 {
		d.DefaultTimeout = 10 * time.Minute
	}
	if d.Clock == nil {
		d.Clock = realClock{}
	}
	if d.Evaluator == nil {
		d.Evaluator = lambdametrics.New
	}
	return &executor{d: d}
}

// checkpoint is what the leg saves before its first change.
type checkpoint struct {
	// Started is when the leg first started; its timeout counts from then.
	Started time.Time `json:"started"`
	// Package is the identity of the package the leg sends: the hash of a zip,
	// the pinned S3 object or the image with its digest.
	Package string `json:"package"`
	// Version is the version this leg published, once it has.
	Version string `json:"version,omitempty"`
	// CodeSHA256 is the code this leg put on the function: the hash the answer
	// to its update named (or, for a zip or an image, what the comparison with
	// the package confirmed). What is published must be this code.
	CodeSHA256 string `json:"code_sha256,omitempty"`
	// Settled says the function was seen settled with that code after this
	// leg's update: a Failed update status seen later is somebody else's.
	Settled bool `json:"settled,omitempty"`
}

// source is the package the leg sends.
type source struct {
	identity string // checkpoint.Package
	zip      []byte // for a zip made here or taken from the workspace
	sha      string // the hash of zip, as Lambda reports it
	bucket   string
	key      string
	version  string
	image    string
}

// leg is one execution of the step for one service.
type leg struct {
	x       *executor
	ctx     context.Context
	env     runner.Env
	task    queue.Claimed
	plan    manifest.StepPlan
	cl      Clients
	ops     []store.Op
	timeout time.Duration
	started time.Time
	cp      checkpoint
	src     source
	// pending names the operations an earlier attempt left intended and this
	// attempt has not yet reconciled against AWS.
	pending      map[string]bool
	cancelLogged bool
	version      string // the version this leg published
	waitOut      *queue.Outcome
	// serviceVersion is the version the plan was made for ("" when the group takes none).
	serviceVersion string
	// updateSent says this leg's update of the code is recorded as done: only
	// then does a Failed update status mean this leg's update failed.
	updateSent bool
	// codeUpdated says this leg's update of the code is in place (for the cancel text).
	codeUpdated bool
	// alias is what the last read of the alias found.
	alias aliasState
	// keySuffix tells apart the operation keys of the changes of one leg that
	// share a name: "" on a single-function leg (its keys are what they always
	// were), ":<function>" (and more, such as a lambda-shift's step) when a leg
	// changes several functions. change and nextTry append it to name:leg.
	keySuffix string
	// objectClient and objectETag check an unversioned S3 package right before the update.
	objectClient workspace.S3
	objectETag   string
	// put is the code this leg put on the function (checkpoint.CodeSHA256).
	put string
	// confirmed is the code hash of the read in which the function was found to
	// hold the package already (a zip or an image only).
	confirmed string
	// aliasChecked says the alias was already held to the plan before anything
	// was changed (a several-function leg does that for every function first).
	aliasChecked bool
}

// aliasState is what a read of the alias found.
type aliasState struct {
	version  string
	revision string
	// split says the alias sends part of its traffic to a second version.
	split bool
	// weights are the additional version weights when split (nil otherwise).
	weights map[string]float64
}

// Execute runs the step for one service.
func (x *executor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	l := &leg{x: x, ctx: ctx, env: env, task: task, timeout: x.d.DefaultTimeout, pending: map[string]bool{}}
	if task.Step != nil && task.Step.Timeout > 0 {
		l.timeout = task.Step.Timeout
	}
	planned := l.readPlan() && !l.plan.Unreadable
	if planned && len(l.plan.Lambdas) > 0 {
		return x.executeMany(l)
	}
	if !planned || l.plan.Lambda == nil || l.plan.Lambda.Function == "" || l.plan.Lambda.Region == "" {
		env.Log("error", "The run's plan has no usable entry for this step.")
		return l.end("failed", "the run's plan has no usable entry for this step", "")
	}
	ops, err := env.Ops(ctx)
	if err != nil {
		env.Log("error", "The leg's earlier operations could not be read.")
		return l.end("unknown", "could not read the leg's earlier operations", resolve.ErrorDetail("reading operations", err))
	}
	l.ops = ops
	for _, op := range ops {
		if op.State == "intended" {
			l.pending[op.Name] = true
		}
	}
	resumed, err := env.Resume(&l.cp)
	if err != nil {
		env.Log("error", "The checkpoint of an earlier attempt cannot be read.")
		return l.end("failed", "the checkpoint of an earlier attempt cannot be read", resolve.ErrorDetail("reading the checkpoint", err))
	}
	l.started = l.cp.Started
	if !resumed || l.started.IsZero() {
		l.started = x.d.Clock.Now()
		if len(ops) > 0 {
			l.started = ops[0].At // a change was made before any checkpoint: count from it
		}
	}
	l.version = l.cp.Version
	l.put = l.recordedPut()
	if len(ops) == 0 && env.CancelRequested(ctx) {
		env.Log("warn", "Cancelled before anything was changed.")
		return l.end("cancelled", "cancelled before the function was changed", "")
	}

	region := l.plan.Lambda.Region
	cfg, err := x.d.AWS(ctx, task.Run.AWSAccount, region, sessionPrefix+strconv.FormatInt(task.Run.ID, 10))
	if err != nil {
		env.Log("error", fmt.Sprintf("Could not get credentials for account %s.", task.Run.AWSAccount))
		return l.end("failed", "could not get credentials for account "+task.Run.AWSAccount, resolve.ErrorDetail("sign-in", err))
	}
	l.cl = x.d.Clients(cfg)
	if out := l.prepare(cfg); out != nil {
		return *out
	}
	return l.deploy()
}

func (l *leg) readPlan() bool {
	if l.task.Step == nil {
		return false
	}
	var m manifest.Manifest
	if json.Unmarshal(l.task.Run.Manifest, &m) != nil {
		return false
	}
	for _, service := range m.Services {
		if service.Name != l.task.Leg.Service {
			continue
		}
		for _, step := range service.Steps {
			if step.Name == l.task.Step.Name {
				l.plan = step
				l.serviceVersion = service.Version
				return true
			}
		}
	}
	return false
}

// --- the package ------------------------------------------------------------------

// prepare finds the package, holds it to what the plan pinned, and records its
// identity in the checkpoint before anything is changed. An earlier attempt's
// identity that differs ends the leg: a different package is never uploaded.
func (l *leg) prepare(cfg aws.Config) *queue.Outcome {
	if out := l.findSource(cfg); out != nil {
		return out
	}
	switch {
	case l.cp.Package != "" && l.cp.Package != l.src.identity:
		short := "the package is not the one an earlier attempt of this leg began with: nothing more was uploaded"
		l.env.Log("error", short+".")
		return l.stopped("failed", short, "")
	case l.cp.Package == "":
		l.cp = checkpoint{Started: l.started, Package: l.src.identity, Version: l.cp.Version, CodeSHA256: l.cp.CodeSHA256, Settled: l.cp.Settled}
		if err := l.env.Checkpoint(l.ctx, l.cp); err != nil {
			l.env.Log("error", "The checkpoint could not be saved; nothing was changed.")
			return l.stopped("failed", "could not save the checkpoint", resolve.ErrorDetail("saving the checkpoint", err))
		}
	}
	return nil
}

// findSource finds the package and holds it to what the plan pinned.
func (l *leg) findSource(cfg aws.Config) *queue.Outcome {
	switch {
	case l.plan.From == "":
		if l.plan.Lambda.Image == "" {
			return l.stopped("failed", "the plan has no image for this step", "")
		}
		l.src = source{identity: l.plan.Lambda.Image, image: l.plan.Lambda.Image}
	case strings.HasPrefix(l.plan.From, "s3://"):
		if out := l.prepareObject(cfg); out != nil {
			return out
		}
	default:
		if out := l.prepareWorkspace(); out != nil {
			return out
		}
	}
	return nil
}

// prepareObject holds the S3 package to the object the plan pinned.
func (l *leg) prepareObject(cfg aws.Config) *queue.Outcome {
	location, err := awsx.ParseS3(l.plan.From)
	if err != nil || l.plan.Source == nil || len(l.plan.Source.Objects) != 1 {
		return l.stopped("failed", "the plan has no pinned S3 object for this step", "")
	}
	pinned := l.plan.Source.Objects[0]
	client := l.x.d.S3(cfg)
	callCtx, cancel := l.callContext()
	defer cancel()
	input := &s3.HeadObjectInput{Bucket: aws.String(location.Bucket), Key: aws.String(pinned.Key)}
	if pinned.VersionID != "" {
		input.VersionId = aws.String(pinned.VersionID) // the pinned version, whatever was uploaded since
	}
	head, err := client.HeadObject(callCtx, input)
	if err != nil {
		l.env.Log("error", "The package in S3 could not be read ("+codeOf(err)+").")
		return l.stopped("failed", "the package in S3 could not be read: "+codeOf(err), resolve.ErrorDetail("s3:HeadObject", err))
	}
	if aws.ToString(head.ETag) != pinned.ETag {
		short := location.Bucket + "/" + pinned.Key + " changed since planning: nothing was uploaded"
		l.env.Log("error", short+".")
		return l.stopped("failed", short, "")
	}
	identity := "s3://" + location.Bucket + "/" + pinned.Key + "@etag:" + pinned.ETag
	if pinned.VersionID != "" {
		identity = "s3://" + location.Bucket + "/" + pinned.Key + "@version:" + pinned.VersionID
	}
	l.src = source{identity: identity, bucket: location.Bucket, key: pinned.Key, version: pinned.VersionID}
	l.objectClient, l.objectETag = client, pinned.ETag
	return nil
}

// prepareWorkspace reads the zip, or zips the folder, the step's producer left
// in the workspace, held to the entry the producer recorded.
func (l *leg) prepareWorkspace() *queue.Outcome {
	w := l.x.d.Workspace
	ws := workspace.New(w.Client, w.Bucket, w.Prefix, l.task.Run.ID, l.task.Leg.Service, w.Limits)
	entry, at, err := pin.Verify(l.ctx, l.env, ws, l.task.Run, l.task.Step.Name, l.task.Leg.Service, l.plan.From)
	if err != nil {
		return l.workspaceFailed("reading "+l.plan.From, err)
	}
	var data []byte
	switch entry.Kind {
	case workspace.Folder:
		l.env.Log("info", "The workspace does not keep file modes: only a top-level bootstrap is made executable; when other files must be executable, build a .zip in run-code and deploy that.")
		data, err = zipFolder(func(visit func(string, int64, io.Reader) error) error {
			return ws.ReadFolderAt(l.ctx, l.plan.From, at, visit)
		})
	default:
		if !strings.HasSuffix(strings.ToLower(l.plan.From), ".zip") {
			short := fmt.Sprintf("from %q is a file, not a folder or a .zip", l.plan.From)
			l.env.Log("error", short+".")
			return l.stopped("failed", short, "")
		}
		if entry.Size > l.x.d.MaxPackageBytes {
			return l.stopped("failed", tooLarge(entry.Size, l.x.d.MaxPackageBytes), "")
		}
		var body io.ReadCloser
		if body, err = ws.ReadFileAt(l.ctx, l.plan.From, at); err == nil {
			data, err = io.ReadAll(io.LimitReader(body, l.x.d.MaxPackageBytes+1))
			_ = body.Close()
		}
	}
	if err != nil {
		return l.workspaceFailed("reading "+l.plan.From, err)
	}
	if int64(len(data)) > l.x.d.MaxPackageBytes {
		short := tooLarge(int64(len(data)), l.x.d.MaxPackageBytes)
		l.env.Log("error", short+".")
		return l.stopped("failed", short, "")
	}
	l.src = source{zip: data, sha: codeSHA256(data)}
	l.src.identity = "zip:" + l.src.sha
	l.env.Log("info", fmt.Sprintf("Package %s: %d bytes, hash %s.", l.plan.From, len(data), l.src.sha))
	return nil
}

func (l *leg) workspaceFailed(what string, err error) *queue.Outcome {
	var missing *workspace.ErrNotWritten
	var changed *workspace.ErrChanged
	var unverified *pin.ErrCannotVerify
	switch {
	case errors.As(err, &missing), errors.As(err, &changed), errors.As(err, &unverified):
		return l.stopped("failed", err.Error(), "")
	case errors.Is(err, workspace.ErrUnsafeEntry), errors.Is(err, workspace.ErrTooLarge), errors.Is(err, workspace.ErrTooManyEntries), errors.Is(err, workspace.ErrCorruptArchive):
		return l.stopped("failed", what+" failed: "+err.Error(), "")
	}
	l.env.Log("error", "The workspace could not be used ("+codeOf(err)+").")
	return l.stopped("failed", what+" failed", resolve.ErrorDetail("the workspace", err))
}

// --- the deployment -----------------------------------------------------------------

// state is what the function is now.
type state struct {
	config   *lambdatypes.FunctionConfiguration
	imageURI string // the image the function runs, with its digest
}

func (l *leg) deploy() queue.Outcome {
	function := l.plan.Lambda.Function
	alias := l.plan.Lambda.Alias
	res := Result{Function: function, Region: l.plan.Lambda.Region, Alias: alias, PreviousVersion: l.plan.Lambda.AliasVersion, Package: l.src.identity}
	if out := l.deployCode(&res); out != nil {
		return *out
	}
	res.Version = l.version
	if alias == "" {
		if res.Unchanged {
			l.env.Log("ok", fmt.Sprintf("The code of %s was already up to date (%s); version %s is the current published version. The step has no alias, so no alias was moved and nothing can be restored.", function, l.sameAs(), l.version))
			return l.finish(res)
		}
		l.env.Log("ok", fmt.Sprintf("The code of %s is updated and version %s is published. The step has no alias, so no alias was moved and nothing can be restored.", function, l.version))
		return l.finish(res)
	}
	if out := l.moveAlias(); out != nil {
		return *out
	}
	l.env.Log("ok", fmt.Sprintf("Alias %s of %s now points at version %s.", alias, function, l.version))
	return l.finish(res)
}

// checkAliasAsPlanned reads the alias of a function nothing was changed on and
// holds it to the version the plan pinned: another deployment may have moved
// it since planning, and the version a restore would go back to is then no
// longer the one this run found.
func (l *leg) checkAliasAsPlanned() *queue.Outcome {
	alias := l.plan.Lambda.Alias
	live, err := l.readAlias(l.plan.Lambda.Function, alias)
	switch {
	case err != nil:
		return l.readFailed("alias "+alias, "lambda:GetAlias", err)
	case live.split:
		return l.splitFailure()
	case live.version != l.plan.Lambda.AliasVersion:
		short := fmt.Sprintf("alias %q points at version %s, not at version %s as planned: nothing was changed", alias, live.version, l.plan.Lambda.AliasVersion)
		l.env.Log("error", short+".")
		return l.stopped("failed", short, "")
	}
	return nil
}

// deployCode is the leg's work on the code of one function: settle, update the
// code unless it holds the package, settle, publish a version. It leaves the
// published version in l.version and what it learnt in res.
func (l *leg) deployCode(res *Result) *queue.Outcome {
	function := l.plan.Lambda.Function
	alias := l.plan.Lambda.Alias

	current, out := l.settle()
	if out != nil {
		return out
	}
	if got := packageTypeOf(current.config); got != l.plan.Lambda.PackageType {
		short := fmt.Sprintf("function %q is now deployed from a %s, but the plan was made for a %s: nothing was changed", function, strings.ToLower(got), strings.ToLower(l.plan.Lambda.PackageType))
		l.env.Log("error", short+".")
		return l.stopped("failed", short, "")
	}
	if len(l.ops) == 0 && alias != "" && !l.aliasChecked {
		if out := l.checkAliasAsPlanned(); out != nil {
			return out
		}
	}
	// Update the code, unless this leg's update was answered already or the
	// function already holds the package.
	if !l.updateDone() {
		// A hash recorded without a done update of this leg's was only found
		// in place: this run put nothing, so the comparison decides again.
		l.put = ""
	}
	switch {
	case l.put != "":
		// What is published must be the code that answer named; publish checks it.
		l.codeUpdated = true
		l.env.Log("info", "An earlier attempt's update of the code was answered; it is not sent again.")
	case l.holdsPackage(current):
		switch {
		case l.pending[OpUpdateCode]:
			delete(l.pending, OpUpdateCode)
			l.codeUpdated = true
			l.env.Log("ok", "An earlier attempt's update of the code is in place.")
		case !l.hasOp(OpUpdateCode):
			res.Unchanged = true
			l.explainComparison(current, true)
		}
		l.put = aws.ToString(current.config.CodeSha256)
	default:
		l.explainComparison(current, false)
		if out := l.updateCode(); out != nil {
			return out
		}
		l.codeUpdated = true
		if current, out = l.settle(); out != nil {
			return out
		}
		if l.src.sha != "" && aws.ToString(current.config.CodeSha256) != l.src.sha {
			short := "the function holds other code than the package after the update: someone else changed it"
			l.env.Log("error", short+".")
			return l.stopped("failed", short, "")
		}
		if l.src.image != "" && !sameImage(current.imageURI, l.src.image) {
			short := "the function holds another image than the plan pinned after the update: someone else changed it"
			l.env.Log("error", short+".")
			return l.stopped("failed", short, "")
		}
		if l.put == "" && l.canCompare() {
			// An image, or no answer named the hash: the read that just
			// matched the package decides.
			l.put = aws.ToString(current.config.CodeSha256)
		}
	}
	if l.put == "" {
		l.env.Log("error", "The update of the code was answered without the hash of the code it put; the outcome is not known.")
		return l.stopped("unknown", "could not tell which code the update put on the function", "")
	}
	l.saveSettled()
	res.CodeSHA256 = l.put

	if l.version == "" {
		if out := l.publish(); out != nil {
			return out
		}
	}
	return nil
}

// sameImage says two image references are the same image: the same digest when
// both have one, else the same text.
func sameImage(a, b string) bool {
	digest := func(ref string) string {
		if _, after, found := strings.Cut(ref, "@"); found {
			return after
		}
		return ""
	}
	if da, db := digest(a), digest(b); da != "" && db != "" {
		return da == db
	}
	return a == b
}

// updateDone says this leg's update of the code is recorded as done, by this
// attempt or an earlier one. Only then is a Failed update status this leg's own.
func (l *leg) updateDone() bool {
	if l.updateSent {
		return true
	}
	for _, op := range l.ops {
		if op.Name == OpUpdateCode && op.State == "done" {
			return true
		}
	}
	return false
}

func (l *leg) finish(res Result) queue.Outcome {
	out := l.end("succeeded", "", "")
	out.Result, _ = json.Marshal(res)
	out.Outputs = map[string]string{"version": res.Version, "code_sha256": res.CodeSHA256}
	return out
}

// holdsPackage says whether the function already runs the package.
func (l *leg) holdsPackage(s state) bool {
	switch {
	case l.src.sha != "":
		return aws.ToString(s.config.CodeSha256) == l.src.sha
	case l.src.image != "":
		return sameImage(s.imageURI, l.src.image)
	}
	return false // a package in S3 cannot be compared; the update is made
}

// canCompare says the package can be compared with what the function holds: a
// zip by its hash, an image by its digest. A package in S3 cannot.
func (l *leg) canCompare() bool { return l.src.zip != nil || l.src.image != "" }

// recordedPut is the code an earlier attempt's answered update put: from the
// checkpoint, else from the done update's recorded result (the runner may have
// stopped between recording the answer and saving the checkpoint).
func (l *leg) recordedPut() string {
	if l.cp.CodeSHA256 != "" {
		return l.cp.CodeSHA256
	}
	for _, op := range l.ops {
		var recorded struct {
			CodeSHA256 string `json:"code_sha256"`
		}
		if op.Name == OpUpdateCode && op.State == "done" && json.Unmarshal(op.Result, &recorded) == nil && recorded.CodeSHA256 != "" {
			return recorded.CodeSHA256
		}
	}
	return ""
}

// forgetPut clears the saved hash and settled flag before an update may be
// sent: once it is, they no longer describe what the function holds. Saved
// before the call, so a later attempt never trusts them.
func (l *leg) forgetPut() *queue.Outcome {
	l.put = ""
	if l.cp.CodeSHA256 == "" && !l.cp.Settled {
		return nil
	}
	l.cp.CodeSHA256, l.cp.Settled = "", false
	if err := l.env.Checkpoint(l.ctx, l.cp); err != nil {
		l.env.Log("error", "The checkpoint could not be saved; the code was not updated.")
		return l.stopped("failed", "could not save the checkpoint", resolve.ErrorDetail("saving the checkpoint", err))
	}
	return nil
}

// savePut records the code this leg put in the checkpoint. A failure costs
// little: the done update's result holds it too.
func (l *leg) savePut() {
	if l.put == "" || l.cp.CodeSHA256 == l.put {
		return
	}
	l.cp.CodeSHA256 = l.put
	if err := l.env.Checkpoint(l.ctx, l.cp); err != nil {
		l.env.Log("warn", "The checkpoint could not be saved after the update of the code.")
	}
}

// saveSettled records the code this leg put and that the function was seen
// settled with it.
func (l *leg) saveSettled() {
	if l.cp.Settled && l.cp.CodeSHA256 == l.put {
		return
	}
	l.cp.CodeSHA256, l.cp.Settled = l.put, true
	if err := l.env.Checkpoint(l.ctx, l.cp); err != nil {
		l.env.Log("warn", "The checkpoint could not be saved after the update of the code settled.")
	}
}

// nextTry is the try number after the last key an earlier attempt used for name.
func (l *leg) nextTry(name string) int {
	base := l.keyBase(name)
	next := 1
	for _, op := range l.ops {
		if op.Name != name || (op.Key != base && !strings.HasPrefix(op.Key, base+":t")) {
			continue // another function's (or another shift step's) change of the same name
		}
		try := 1
		if rest, found := strings.CutPrefix(op.Key, base+":t"); found {
			if n, err := strconv.Atoi(rest); err == nil {
				try = n
			}
		}
		next = max(next, try+1)
	}
	return next
}

// keyBase is the key of the first try of the change called name.
func (l *leg) keyBase(name string) string {
	return name + ":" + strconv.FormatInt(l.task.Leg.ID, 10) + l.keySuffix
}

func (l *leg) hasOp(name string) bool {
	for _, op := range l.ops {
		if op.Name == name {
			return true
		}
	}
	return false
}

func packageTypeOf(config *lambdatypes.FunctionConfiguration) string {
	if config.PackageType == lambdatypes.PackageTypeImage {
		return "Image"
	}
	return "Zip"
}

// updateCode sends the package and keeps the hash its answer names as the code
// this leg put. A repeated call after an unanswered one sends the same package,
// so it is made again only when the function does not hold it (a package in S3
// cannot be compared, and is sent again: the same object). An S3 update
// recorded done without that hash is sent again under the next key, so the
// hash comes from an answer and never from a read of the function.
func (l *leg) updateCode() *queue.Outcome {
	function := l.plan.Lambda.Function
	needed := func() (bool, error) {
		s, out := l.settle()
		if out != nil {
			l.waitOut = out
			return false, errUnsettled
		}
		if l.holdsPackage(s) {
			l.confirmed = aws.ToString(s.config.CodeSha256)
			return false, nil
		}
		if err := l.checkObjectUnchanged(); err != nil {
			return false, err
		}
		return true, nil
	}
	call := func(ctx context.Context) (any, error) {
		input := &lambda.UpdateFunctionCodeInput{FunctionName: aws.String(function)}
		switch {
		case l.src.zip != nil:
			input.ZipFile = l.src.zip
		case l.src.image != "":
			input.ImageUri = aws.String(l.src.image)
		default:
			input.S3Bucket, input.S3Key = aws.String(l.src.bucket), aws.String(l.src.key)
			if l.src.version != "" {
				input.S3ObjectVersion = aws.String(l.src.version)
			}
		}
		answer, err := l.cl.Lambda.UpdateFunctionCode(ctx, input, singleAttempt)
		if err != nil {
			return nil, err
		}
		result := map[string]string{"package": l.src.identity}
		if l.src.image == "" {
			// For an image nothing says the answer's hash is the one later reads
			// report: the read that matches the image's digest decides instead.
			result["code_sha256"] = aws.ToString(answer.CodeSha256)
		}
		return result, nil
	}
	if out := l.forgetPut(); out != nil {
		return out
	}
	first := 1
	if !l.canCompare() && l.updateDone() {
		first = l.nextTry(OpUpdateCode)
	}
	op, out := l.change(first, OpUpdateCode, "update of the function's code", "lambda:UpdateFunctionCode",
		map[string]string{"function": function, "package": l.src.identity}, needed, call)
	if out != nil {
		return out
	}
	delete(l.pending, OpUpdateCode)
	l.updateSent = true
	var recorded struct {
		CodeSHA256 string `json:"code_sha256"`
	}
	switch {
	case op.Key == "":
		l.put = l.confirmed // the function was found holding the package
	case json.Unmarshal(op.Result, &recorded) == nil:
		l.put = recorded.CodeSHA256
	}
	l.savePut()
	return nil
}

// errSourceChanged is what needed returns when an unversioned S3 package is no
// longer the object the plan saw.
var errSourceChanged = errors.New("the package in S3 changed since planning")

// checkObjectUnchanged holds an S3 package that the plan could not pin by
// version id to its ETag, right before the update.
func (l *leg) checkObjectUnchanged() error {
	if l.objectClient == nil || l.src.bucket == "" || l.src.version != "" {
		return nil
	}
	callCtx, cancel := l.callContext()
	defer cancel()
	head, err := l.objectClient.HeadObject(callCtx, &s3.HeadObjectInput{Bucket: aws.String(l.src.bucket), Key: aws.String(l.src.key)})
	if err != nil {
		return fmt.Errorf("s3:HeadObject: %w", err)
	}
	if aws.ToString(head.ETag) != l.objectETag {
		return errSourceChanged
	}
	return nil
}

// publishMarker starts the description of the version this leg publishes, which
// is how an unanswered publish is found again.
func (l *leg) publishMarker() string {
	return fmt.Sprintf("yumdrake run %d leg %d", l.task.Run.ID, l.task.Leg.ID)
}

// maxDescribedVersion bounds the version text of a description (Lambda allows 256 characters).
const maxDescribedVersion = 120

// publishDescription is "<marker>, <version or "no version">".
func (l *leg) publishDescription() string {
	version := "no version"
	if l.serviceVersion != "" {
		version = l.serviceVersion
		if runes := []rune(version); len(runes) > maxDescribedVersion {
			version = string(runes[:maxDescribedVersion])
		}
	}
	return l.publishMarker() + ", " + version
}

// isPublishMarker says a version's description is this leg's: the marker, then
// the end or the comma (leg 90 is not leg 901).
func (l *leg) isPublishMarker(description string) bool {
	marker := l.publishMarker()
	return description == marker || strings.HasPrefix(description, marker+",")
}

// errCodeReplaced is what publish's needed returns when the function no longer
// holds the code this leg put.
var errCodeReplaced = errors.New("the function no longer holds the code this leg put")

// publish makes the version the alias will point at, once for this leg, and
// only of the code this leg put: the function must hold it, and the call is
// pinned to it so that AWS refuses to publish anything else.
func (l *leg) publish() *queue.Outcome {
	function := l.plan.Lambda.Function
	needed := func() (bool, error) {
		found, err := l.findPublished()
		if err != nil {
			return false, err
		}
		if found != "" {
			l.version = found
			return false, nil
		}
		// No version of this leg's: an earlier publish, pinned to the same code, did not happen.
		delete(l.pending, OpPublishVersion)
		s, out := l.settle()
		if out != nil {
			l.waitOut = out
			return false, errUnsettled
		}
		if aws.ToString(s.config.CodeSha256) != l.put {
			return false, errCodeReplaced
		}
		return true, nil
	}
	call := func(ctx context.Context) (any, error) {
		out, err := l.cl.Lambda.PublishVersion(ctx, &lambda.PublishVersionInput{
			FunctionName: aws.String(function), Description: aws.String(l.publishDescription()),
			CodeSha256: aws.String(l.put),
		}, singleAttempt)
		if err != nil {
			return nil, err
		}
		return map[string]string{"version": aws.ToString(out.Version)}, nil
	}
	op, out := l.change(1, OpPublishVersion, "publishing of a version", "lambda:PublishVersion",
		map[string]string{"function": function, "description": l.publishDescription(), "code_sha256": l.put}, needed, call)
	if out != nil {
		return out
	}
	delete(l.pending, OpPublishVersion)
	if l.version == "" {
		var recorded struct {
			Version string `json:"version"`
		}
		if json.Unmarshal(op.Result, &recorded) != nil || recorded.Version == "" {
			if found, err := l.findPublished(); err == nil {
				recorded.Version = found
			}
		}
		if recorded.Version == "" {
			return l.stopped("unknown", "could not find the version that was published", "")
		}
		l.version = recorded.Version
	}
	l.env.Log("info", "Version "+l.version+" of "+function+" is published.")
	l.cp.Version = l.version
	if err := l.env.Checkpoint(l.ctx, l.cp); err != nil {
		// The version is found again by its description; losing the note costs a read.
		l.env.Log("warn", "The checkpoint could not be saved after publishing.")
	}
	return nil
}

// findPublished lists the versions and returns the one this leg published: its
// description and the code this leg put. A version with the description and
// other code is not this leg's.
func (l *leg) findPublished() (string, error) {
	var marker *string
	for {
		var page *lambda.ListVersionsByFunctionOutput
		err := resolve.Retry(l.ctx, 4, time.Second, func(ctx context.Context) error {
			callCtx, cancel := context.WithTimeout(ctx, resolve.CallTimeout)
			defer cancel()
			var callErr error
			page, callErr = l.cl.Lambda.ListVersionsByFunction(callCtx, &lambda.ListVersionsByFunctionInput{
				FunctionName: aws.String(l.plan.Lambda.Function), Marker: marker,
			})
			return callErr
		})
		if err != nil {
			return "", err
		}
		for _, version := range page.Versions {
			if l.isPublishMarker(aws.ToString(version.Description)) && aws.ToString(version.Version) != "$LATEST" && aws.ToString(version.CodeSha256) == l.put {
				return aws.ToString(version.Version), nil
			}
		}
		if page.NextMarker == nil || aws.ToString(page.NextMarker) == "" {
			return "", nil
		}
		marker = page.NextMarker
	}
}

// readAlias reads the alias of function and keeps what it found: its version,
// its revision and whether (and how) it splits traffic.
func (l *leg) readAlias(function, alias string) (aliasState, error) {
	var state aliasState
	err := resolve.Retry(l.ctx, 4, time.Second, func(ctx context.Context) error {
		callCtx, cancel := context.WithTimeout(ctx, resolve.CallTimeout)
		defer cancel()
		out, err := l.cl.Lambda.GetAlias(callCtx, &lambda.GetAliasInput{
			FunctionName: aws.String(function), Name: aws.String(alias),
		})
		if err == nil {
			state = aliasState{version: aws.ToString(out.FunctionVersion), revision: aws.ToString(out.RevisionId)}
			if out.RoutingConfig != nil && len(out.RoutingConfig.AdditionalVersionWeights) > 0 {
				state.split = true
				state.weights = maps.Clone(out.RoutingConfig.AdditionalVersionWeights)
			}
		}
		return err
	})
	if err == nil {
		l.alias = state
	}
	return state, err
}

// errAliasSplit is what a needed returns for an alias that splits traffic.
var errAliasSplit = errors.New("the alias splits traffic between versions")

// splitFailure ends the leg for an alias that splits traffic: moving it would
// drop the split.
func (l *leg) splitFailure() *queue.Outcome {
	short := fmt.Sprintf("alias %q of function %q splits traffic between versions; lambda-deploy cannot move it", l.plan.Lambda.Alias, l.plan.Lambda.Function)
	l.env.Log("error", short+".")
	return l.stopped("failed", short, "")
}

// errAliasMoved is what moveAlias's needed returns when the alias points
// neither at the planned version nor at the new one.
var errAliasMoved = errors.New("the alias points at another version")

// moveAlias points the alias at the published version. It does so only from the
// version the plan pinned, so another deployment's change is never overwritten.
func (l *leg) moveAlias() *queue.Outcome {
	function, alias := l.plan.Lambda.Function, l.plan.Lambda.Alias
	needed := func() (bool, error) {
		live, err := l.readAlias(function, alias)
		if err != nil {
			return false, err
		}
		switch live.version {
		case l.version:
			return false, nil
		case l.plan.Lambda.AliasVersion:
			if live.split {
				return false, errAliasSplit
			}
			return true, nil
		}
		return false, errAliasMoved
	}
	call := func(ctx context.Context) (any, error) {
		_, err := l.cl.Lambda.UpdateAlias(ctx, l.aliasInput(function, alias, l.version), singleAttempt)
		return map[string]string{"version": l.version}, err
	}
	intent := map[string]string{"function": function, "region": l.plan.Lambda.Region, "alias": alias, "from": l.plan.Lambda.AliasVersion, "to": l.version}
	_, out := l.change(1, OpUpdateAlias, "move of the alias", "lambda:UpdateAlias", intent, needed, call)
	if out != nil {
		return out
	}
	delete(l.pending, OpUpdateAlias)
	return nil
}

// aliasInput moves the alias to version, only if its revision is still the one
// the last read found: AWS refuses the call when somebody changed the alias since.
func (l *leg) aliasInput(function, alias, version string) *lambda.UpdateAliasInput {
	input := &lambda.UpdateAliasInput{FunctionName: aws.String(function), Name: aws.String(alias), FunctionVersion: aws.String(version)}
	if l.alias.revision != "" {
		input.RevisionId = aws.String(l.alias.revision)
	}
	return input
}

// routingInput points the alias at primary with the additional version
// weights (nil or empty: primary alone, any split cleared), only if its
// revision is still the one the last read found. lambda-alias, lambda-shift
// and a restore of a split use it; lambda-deploy's move keeps aliasInput.
func (l *leg) routingInput(function, alias, primary string, weights map[string]float64) *lambda.UpdateAliasInput {
	input := l.aliasInput(function, alias, primary)
	routing := map[string]float64{}
	maps.Copy(routing, weights)
	input.RoutingConfig = &lambdatypes.AliasRoutingConfiguration{AdditionalVersionWeights: routing}
	return input
}

// --- waiting --------------------------------------------------------------------------

// errUnsettled is returned by a needed() whose wait ended the leg; the outcome
// is in leg.waitOutcome.
var errUnsettled = errors.New("the function did not settle")

// settle reads the function until neither an update nor a creation is under way.
// Every state has an exit: State Active and Inactive and LastUpdateStatus
// Successful (or none) are settled; Pending and InProgress are waited for;
// State Failed and, once this leg's own update is recorded as done,
// LastUpdateStatus Failed end the leg; before that a Failed status is an earlier
// update's, and deploying a good package is how the function is recovered. A function reported missing is read again for a short grace period.
// The timeout counts from the leg's first start.
func (l *leg) settle() (state, *queue.Outcome) {
	clock := l.x.d.Clock
	var failingSince time.Time
	failing, notFound := false, false
	for {
		if l.ctx.Err() != nil {
			return state{}, l.stopped("unknown", "stopped while waiting for the function", "")
		}
		l.noteCancel()
		s, err := l.read()
		switch {
		case err != nil && l.ctx.Err() != nil:
			return state{}, l.stopped("unknown", "stopped while waiting for the function", "")
		case err != nil:
			missing := resolve.IsLambdaNotFound(err)
			if !failing || missing != notFound {
				failing, notFound, failingSince = true, missing, clock.Now()
				l.env.Log("warn", fmt.Sprintf("The function could not be read (%s); trying again.", codeOf(err)))
			}
			limit := readFailureLimit
			if missing {
				limit = readGrace
			}
			if clock.Now().Sub(failingSince) >= limit {
				if missing {
					short := fmt.Sprintf("function %q was not found", l.plan.Lambda.Function)
					l.env.Log("error", short+".")
					return state{}, l.stopped("failed", short, "")
				}
				l.env.Log("error", "The function could not be read for "+limit.String()+"; the outcome is not known.")
				return state{}, l.stopped("unknown", "could not read the function for "+limit.String(), resolve.LambdaErrorDetail("lambda:GetFunction", err))
			}
		default:
			failing = false
			config := s.config
			switch {
			case config.State == lambdatypes.StateFailed:
				short := "function " + strconv.Quote(l.plan.Lambda.Function) + " is in the Failed state: " + reasonOf(aws.ToString(config.StateReason), string(config.StateReasonCode))
				l.env.Log("error", short+".")
				return state{}, l.stopped("failed", short, "")
			case config.LastUpdateStatus == lambdatypes.LastUpdateStatusFailed && l.updateDone() && l.cp.Settled:
				short := fmt.Sprintf("function %q was updated by someone else after this run's update, and that update failed; nothing was published", l.plan.Lambda.Function)
				if l.version != "" {
					short = fmt.Sprintf("function %q was updated by someone else after this run's update, and that update failed; version %s was published and the alias was not moved", l.plan.Lambda.Function, l.version)
				}
				l.env.Log("error", short+".")
				return state{}, l.stopped("failed", short, "")
			case config.LastUpdateStatus == lambdatypes.LastUpdateStatusFailed && l.updateDone():
				short := "the update of function " + strconv.Quote(l.plan.Lambda.Function) + " failed: " + reasonOf(aws.ToString(config.LastUpdateStatusReason), string(config.LastUpdateStatusReasonCode))
				l.env.Log("error", short+".")
				return state{}, l.stopped("failed", short, "")
			case config.State != lambdatypes.StatePending && config.LastUpdateStatus != lambdatypes.LastUpdateStatusInProgress:
				return s, nil // Active or Inactive, and the last update Successful or Failed before ours (or ours, not yet recorded)
			}
			if clock.Now().Sub(l.started) > l.timeout {
				short := fmt.Sprintf("function %q is still updating after %s", l.plan.Lambda.Function, l.timeout)
				l.env.Log("error", short+".")
				return state{}, l.stopped("failed", short, "")
			}
		}
		if clock.Now().Sub(l.started) > l.timeout && err != nil {
			short := fmt.Sprintf("function %q could not be read within %s", l.plan.Lambda.Function, l.timeout)
			return state{}, l.stopped("unknown", short, resolve.LambdaErrorDetail("lambda:GetFunction", err))
		}
		if err := clock.Sleep(l.ctx, l.x.d.PollEvery); err != nil {
			return state{}, l.stopped("unknown", "stopped while waiting for the function", "")
		}
	}
}

// reasonOf is the reason code Lambda gives for a failed state or update. The
// reason's text is AWS's own message and is not copied.
func reasonOf(_, code string) string {
	if code == "" {
		return "no reason code given"
	}
	return code
}

// read gets the function once.
func (l *leg) read() (state, error) {
	var out *lambda.GetFunctionOutput
	err := resolve.Retry(l.ctx, 4, time.Second, func(ctx context.Context) error {
		callCtx, cancel := context.WithTimeout(ctx, resolve.CallTimeout)
		defer cancel()
		var callErr error
		out, callErr = l.cl.Lambda.GetFunction(callCtx, &lambda.GetFunctionInput{FunctionName: aws.String(l.plan.Lambda.Function)})
		return callErr
	})
	if err != nil {
		return state{}, err
	}
	if out.Configuration == nil {
		return state{}, errors.New("lambda:GetFunction answered without a configuration")
	}
	s := state{config: out.Configuration}
	if out.Code != nil {
		s.imageURI = aws.ToString(out.Code.ResolvedImageUri)
	}
	return s, nil
}

// --- changes through Env.Do ---------------------------------------------------------------

// attempt is one call of Env.Do.
type attempt struct {
	fnRan     bool
	fnErr     error // what fn returned, nil on success
	refuse    bool  // fnErr is a definite refusal
	throttled bool  // AWS turned the call away before acting on it
	unsent    bool  // the request provably never left
}

// throttleMarker and unsentMarker start the text of an operation recorded as
// failed because AWS turned the call away or the request never left, so a
// later attempt can tell it from a refusal and ask again under the next key.
const (
	throttleMarker = "yumdrake-throttled: "
	unsentMarker   = "yumdrake-not-sent: "
)

func throttledBefore(op store.Op) bool {
	var recorded struct {
		Error string `json:"error"`
	}
	return json.Unmarshal(op.Result, &recorded) == nil &&
		(strings.HasPrefix(recorded.Error, throttleMarker) || strings.HasPrefix(recorded.Error, unsentMarker))
}

// sendTrace notes whether a request reached a connection. Request bytes can be
// written only once the transport has handed over a connection.
type sendTrace struct{ connected atomic.Bool }

func (s *sendTrace) watch(ctx context.Context) context.Context {
	mark := func() { s.connected.Store(true) }
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn:          func(httptrace.GotConnInfo) { mark() },
		WroteHeaderField: func(string, []string) { mark() },
		WroteHeaders:     mark,
		WroteRequest:     func(httptrace.WroteRequestInfo) { mark() },
	})
}

// neverSent says err proves the request never left: no connection was handed
// over for it, and the error is a failure to dial (DNS included) or a TLS
// handshake that failed. Anything else, a cut context included, may have been
// sent and is not known.
func neverSent(err error, trace *sendTrace) bool {
	if err == nil || trace.connected.Load() || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var (
		dns          *net.DNSError
		opErr        *net.OpError
		verification *tls.CertificateVerificationError
		unknownCA    x509.UnknownAuthorityError
		hostname     x509.HostnameError
		invalid      x509.CertificateInvalidError
		record       tls.RecordHeaderError
		alert        tls.AlertError
	)
	return errors.As(err, &dns) || (errors.As(err, &opErr) && opErr.Op == "dial") ||
		errors.As(err, &verification) || errors.As(err, &unknownCA) || errors.As(err, &hostname) ||
		errors.As(err, &invalid) || errors.As(err, &record) || errors.As(err, &alert)
}

// isBusy says AWS turned the call away without acting on it: a throttle, or a
// conflict with an update that is still under way.
func isBusy(err error) bool {
	code := resolve.ErrorCode(err)
	if _, throttled := retry.DefaultThrottleErrorCodes[code]; throttled {
		return true
	}
	return code == "TooManyRequestsException" || code == "ResourceConflictException"
}

// rejectionCodes are the error codes of a package or request Lambda definitely
// rejects, whatever the HTTP status says (InvalidZipFileException comes with a
// 5xx-class status): nothing was applied, so the leg fails instead of ending unknown.
var rejectionCodes = map[string]bool{
	"InvalidZipFileException":            true,
	"InvalidParameterValueException":     true,
	"InvalidRequestContentException":     true,
	"CodeStorageExceededException":       true,
	"RequestTooLargeException":           true,
	"RequestEntityTooLarge":              true,
	"CodeSigningConfigNotFoundException": true,
	"CodeVerificationFailedException":    true,
	"InvalidCodeSignatureException":      true,
	"ResourceNotFoundException":          true,
	"PreconditionFailedException":        true,
}

// isRefusal reports whether err is an answer that rejected the call: a code
// Lambda gives for a request it will not carry out, or an HTTP 4xx that is not busy.
func isRefusal(err error) bool {
	if isBusy(err) {
		return false
	}
	if rejectionCodes[resolve.ErrorCode(err)] {
		return true
	}
	var response *awshttp.ResponseError
	if !errors.As(err, &response) {
		return false
	}
	status := response.HTTPStatusCode()
	return status >= 400 && status < 500 && status != http.StatusRequestTimeout
}

func (l *leg) callContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(l.ctx, resolve.CallTimeout)
}

// change makes one change through Env.Do. needed reads the live state and says
// whether the change is still to be made; it is asked before the first call
// (the change may be in place) and again after an earlier attempt left the
// change intended and unrecorded. A call AWS turned away is made again under a
// new key after a pause. The op returned is the one that holds the result; it
// is empty when the live state already had the change. first is the try whose
// key is asked first (1 for the change's own key).
func (l *leg) change(first int, name, label, api string, intent any, needed func() (bool, error), call func(ctx context.Context) (any, error)) (store.Op, *queue.Outcome) {
	base := l.keyBase(name)
	todo, err := needed()
	if out := l.readOutcome(label, api, err); out != nil {
		return store.Op{}, out
	}
	if !todo {
		l.env.Log("info", "The "+label+" is already in place.")
		return store.Op{}, nil
	}
	for try := first; try < first+maxTries; try++ {
		// No new change is begun after a cancel. What an earlier attempt left
		// in place was recognised by needed above and is not touched here.
		if l.env.CancelRequested(l.ctx) {
			return store.Op{}, l.cancelled(name)
		}
		key := base
		if try > 1 {
			key = fmt.Sprintf("%s:t%d", base, try)
		}
		var a attempt
		op, err := l.env.Do(l.ctx, name, key, intent, func() (any, error) {
			a.fnRan = true
			callCtx, cancel := l.callContext()
			defer cancel()
			var trace sendTrace
			result, err := call(trace.watch(callCtx))
			if err == nil {
				return result, nil
			}
			switch {
			case neverSent(err, &trace) && l.ctx.Err() == nil:
				a.unsent = true
				a.fnErr = fmt.Errorf("%s%w", unsentMarker, err)
			case isBusy(err):
				a.throttled = true
				a.fnErr = fmt.Errorf("%s%w", throttleMarker, err)
			case isRefusal(err):
				a.fnErr, a.refuse = err, true
			default:
				a.fnErr = fmt.Errorf("%w: no answer: %w", runner.ErrMaybeApplied, err)
			}
			return nil, a.fnErr
		})
		if a.refuse && l.ctx.Err() != nil {
			a.refuse = false
		}
		switch {
		case err == nil:
			l.env.Log("info", "Done: "+label+".")
			return op, nil
		case errors.Is(err, runner.ErrPreviouslyFailed):
			if throttledBefore(op) {
				continue // an earlier try was turned away: ask under the next key
			}
			if name == OpUpdateAlias && strings.Contains(string(op.Result), "PreconditionFailedException") {
				return op, l.aliasMovedFailure()
			}
			l.env.Log("error", fmt.Sprintf("An earlier attempt's %s was refused and is not repeated.", label))
			return op, l.stopped("failed", fmt.Sprintf("an earlier attempt's %s was refused", label), "")
		case errors.Is(err, runner.ErrAmbiguous):
			// An earlier attempt's call may have gone through: look before calling again.
			todo, nerr := needed()
			if out := l.readOutcome("interrupted "+label, api, nerr); out != nil {
				return op, out
			}
			if !todo {
				delete(l.pending, name)
				l.env.Log("ok", "An earlier attempt's "+label+" is in place.")
				return store.Op{}, nil
			}
			// needed found the earlier call not in place, except for a package in
			// S3, which cannot be compared: its update stays unresolved until it
			// is sent again and answered.
			if name != OpUpdateCode || l.canCompare() {
				delete(l.pending, name)
			}
			continue
		case a.throttled:
			if l.x.d.Clock.Now().Sub(l.started) > l.timeout {
				l.env.Log("error", fmt.Sprintf("%s was turned away for %s.", api, l.timeout))
				return op, l.stopped("failed", fmt.Sprintf("%s was turned away for %s, so the %s was not made", codeOf(a.fnErr), l.timeout, label), resolve.ErrorDetail(api, a.fnErr))
			}
			l.env.Log("warn", fmt.Sprintf("%s was turned away (%s); trying again.", api, codeOf(a.fnErr)))
			if err := l.x.d.Clock.Sleep(l.ctx, l.x.d.PollEvery); err != nil {
				return op, l.stopped("unknown", "stopped while waiting to repeat the "+label, "")
			}
			continue
		case a.unsent && op.State == "failed":
			// Recorded as not applied: the request never left, so it is asked again.
			if l.x.d.Clock.Now().Sub(l.started) > l.timeout {
				l.env.Log("error", fmt.Sprintf("%s could not be sent for %s.", api, l.timeout))
				return op, l.stopped("failed", fmt.Sprintf("%s could not be sent for %s, so the %s was not made", api, l.timeout, label), resolve.ErrorDetail(api, a.fnErr))
			}
			l.env.Log("warn", fmt.Sprintf("%s could not be sent; trying again.", api))
			if err := l.x.d.Clock.Sleep(l.ctx, l.x.d.PollEvery); err != nil {
				return op, l.stopped("unknown", "stopped while waiting to repeat the "+label, "")
			}
			continue
		case a.refuse && name == OpUpdateAlias && resolve.ErrorCode(a.fnErr) == "PreconditionFailedException":
			return op, l.aliasMovedFailure()
		case a.refuse && name == OpPublishVersion && l.codeReplaced():
			// AWS refuses a publish pinned to code the function no longer holds.
			return op, l.codeReplacedFailure()
		case a.refuse:
			code := codeOf(a.fnErr)
			l.env.Log("error", fmt.Sprintf("%s was refused (%s).", api, code))
			return op, l.stopped("failed", code+" on "+api, resolve.LambdaErrorDetail(api, a.fnErr))
		case !a.fnRan:
			l.env.Log("error", fmt.Sprintf("The %s could not be recorded.", label))
			return op, l.stopped("unknown", "could not record the "+label, resolve.ErrorDetail("recording the "+label, err))
		default:
			l.env.Log("error", fmt.Sprintf("It is not known whether the %s went through.", label))
			return op, l.stopped("unknown", "could not confirm the "+label, resolve.ErrorDetail(api, err))
		}
	}
	return store.Op{}, l.stopped("failed", "the "+label+" was turned away too often", "")
}

// readOutcome turns a failed read of the live state into an outcome; nil when err is nil.
func (l *leg) readOutcome(label, api string, err error) *queue.Outcome {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errAliasMoved):
		return l.aliasMovedFailure()
	case errors.Is(err, errAliasSplit):
		return l.splitFailure()
	case errors.Is(err, errSourceChanged):
		short := l.src.bucket + "/" + l.src.key + " changed since planning: nothing was uploaded"
		l.env.Log("error", short+".")
		return l.stopped("failed", short, "")
	case errors.Is(err, errUnsettled):
		return l.waitOut
	case errors.Is(err, errCodeReplaced):
		return l.codeReplacedFailure()
	}
	return l.readFailed(label, api, err)
}

// codeReplaced says a read of the function finds other code than this leg put.
func (l *leg) codeReplaced() bool {
	s, err := l.read()
	return err == nil && aws.ToString(s.config.CodeSha256) != l.put
}

// codeReplacedFailure ends the leg for a function that no longer holds the
// code this leg put: somebody else's code is never published as this run's.
func (l *leg) codeReplacedFailure() *queue.Outcome {
	short := fmt.Sprintf("function %q no longer holds the code this run put on it; nothing was published", l.plan.Lambda.Function)
	l.env.Log("error", short+".")
	return l.stopped("failed", short, "")
}

// aliasMovedFailure ends the leg for an alias somebody else moved: it is left as it is.
func (l *leg) aliasMovedFailure() *queue.Outcome {
	short := fmt.Sprintf("alias %q points at another version than planned: it was changed since planning, so it was left as it is", l.plan.Lambda.Alias)
	l.env.Log("error", short+".")
	return l.stopped("failed", short, "")
}

// cancelled ends the leg for a cancel found before the change called name, and
// says what was already done.
func (l *leg) cancelled(name string) *queue.Outcome {
	code := "the function already held the package"
	if l.codeUpdated || l.updateDone() {
		code = "the function's code was updated"
	}
	var short string
	state := "cancelled"
	switch {
	case name == OpUpdateCode:
		short = "cancelled before the function was changed"
		switch {
		case l.pending[name] && !l.canCompare():
			// An earlier attempt's update of an S3 package cannot be compared with the function.
			state = "unknown"
			short = "cancelled while an earlier attempt's update of the code may or may not be in place"
		case l.updateDone():
			// An earlier attempt's update was made; it was about to be sent again for its answer.
			short = code + "; no version was published and the alias was not moved"
		}
	case name == OpPublishVersion:
		short = code + "; no version was published and the alias was not moved"
	case l.plan.RestoreLambda != nil:
		short = "cancelled before the alias was moved"
	default:
		short = fmt.Sprintf("%s and version %s was published; the alias was not moved", code, l.version)
	}
	level := "warn"
	if state == "unknown" {
		level = "error"
	}
	l.env.Log(level, "Cancelled: "+short+".")
	return l.stopped(state, short, "")
}

func (l *leg) readFailed(what, api string, err error) *queue.Outcome {
	code := codeOf(err)
	l.env.Log("error", fmt.Sprintf("The state needed for the %s could not be read (%s).", what, code))
	state := "failed"
	if l.ctx.Err() != nil {
		state = "unknown"
	}
	return l.stopped(state, "could not read the function's state: "+code, resolve.LambdaErrorDetail(api, err))
}

// --- helpers ----------------------------------------------------------------------------

func (l *leg) noteCancel() {
	if l.cancelLogged || !l.env.CancelRequested(l.ctx) {
		return
	}
	l.cancelLogged = true
	l.env.Log("warn", "a cancel was requested; finishing so the outcome is known")
}

func codeOf(err error) string {
	if code := resolve.ErrorCode(err); code != "" {
		return code
	}
	return "RequestFailed"
}

func (l *leg) stopped(state, short, detail string) *queue.Outcome {
	out := l.end(state, short, detail)
	return &out
}

// end builds the outcome. A failure that leaves an earlier attempt's change
// unresolved is reported unknown: failing would release the run's locks over a
// change that may be in place.
func (l *leg) end(state, short, detail string) queue.Outcome {
	if state == "failed" && len(l.pending) > 0 {
		state = "unknown"
	}
	return queue.Outcome{State: state, FailureShort: short, FailureDetail: detail}
}

// shortHash is a hash cut to a prefix readable in a log line.
func shortHash(h string) string {
	if runes := []rune(h); len(runes) > 8 {
		return string(runes[:8]) + "…"
	}
	return h
}

// explainComparison logs why the code is, or is not, going to be updated.
func (l *leg) explainComparison(current state, holds bool) {
	held := aws.ToString(current.config.CodeSha256)
	switch {
	case l.src.sha != "" && holds:
		l.env.Log("ok", fmt.Sprintf("Package hash %s equals the function's current CodeSha256 %s: same code, upload skipped.", shortHash(l.src.sha), shortHash(held)))
	case l.src.sha != "":
		l.env.Log("info", fmt.Sprintf("Package hash %s differs from the function's current CodeSha256 %s: updating the code.", shortHash(l.src.sha), shortHash(held)))
	case l.src.image != "" && holds:
		l.env.Log("ok", fmt.Sprintf("The function already runs the package's image %s: same image, update skipped.", l.src.image))
	case l.src.image != "":
		l.env.Log("info", fmt.Sprintf("The function runs %q, not the package's image %s: updating the code.", current.imageURI, l.src.image))
	default:
		l.env.Log("info", "The package is in S3 and cannot be compared with the function's code: updating the code.")
	}
}

// sameAs words what matched when the function already held the package.
func (l *leg) sameAs() string {
	if l.src.image != "" {
		return "same image"
	}
	return "same hash"
}
