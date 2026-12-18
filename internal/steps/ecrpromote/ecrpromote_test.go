package ecrpromote_test

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	"github.com/aws/smithy-go"

	"github.com/rcss-labs/yumdrake/internal/ecrimage"
	"github.com/rcss-labs/yumdrake/internal/ecrimage/ecrfake"
	"github.com/rcss-labs/yumdrake/internal/ecrscan"
	"github.com/rcss-labs/yumdrake/internal/ecrsigning"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/steps/ecrpromote"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	runAccount = "111122223333"
	destRegion = "eu-west-1"
	srcAccount = "555566667777"
	srcRegion  = "eu-central-1"
	destRepo   = "api"
	srcRepo    = "apps/api"
	destURI    = runAccount + ".dkr.ecr." + destRegion + ".amazonaws.com/" + destRepo
	version    = "1.4.2"
)

var (
	configBlob = []byte("config of the image")
	layerOne   = []byte("the first layer, long enough to need several parts")
	layerTwo   = []byte("short")
	layerThree = []byte("the third layer is also more than one part")
)

type fixture struct {
	t      *testing.T
	world  *ecrfake.World
	env    *runnertest.Env
	deps   ecrpromote.Deps
	plan   manifest.StepPlan
	digest string
	// startedAt is the leg's recorded first start; nil means a first attempt.
	startedAt *time.Time
	attempt   int
	// legVersion is the version the leg carries; the default is version.
	legVersion *string
	mu         sync.Mutex
	sessions   []string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	world := ecrfake.NewWorld()
	world.PartSize = 16 // a layer spans several parts
	t.Cleanup(world.Close)
	world.AddRepository(runAccount, destRegion, destRepo, false)
	world.AddRepository(srcAccount, srcRegion, srcRepo, false)
	digest, _ := world.PushImage(srcAccount, srcRegion, srcRepo, configBlob, [][]byte{layerOne, layerTwo, layerThree}, version)
	f := &fixture{t: t, world: world, env: &runnertest.Env{}, digest: digest, attempt: 1}
	f.plan = manifest.StepPlan{
		Name: "promote", Use: "ecr-promote", From: srcRepo, FromAccount: srcAccount, FromRegion: srcRegion, To: destURI, Digest: digest, Outcome: "copy",
	}
	f.deps = ecrpromote.Deps{
		AWS: func(_ context.Context, account, region, session string) (aws.Config, error) {
			f.mu.Lock()
			f.sessions = append(f.sessions, account+" "+region+" "+session)
			f.mu.Unlock()
			return aws.Config{Region: region, AppID: account}, nil
		},
		ECR:       func(cfg aws.Config) ecrimage.API { return world.Client(cfg.AppID, cfg.Region) },
		Scan:      func(cfg aws.Config) ecrscan.API { return world.Client(cfg.AppID, cfg.Region) },
		Signing:   func(cfg aws.Config) ecrsigning.API { return world.Client(cfg.AppID, cfg.Region) },
		ScanPoll:  time.Minute,
		RetryBase: time.Millisecond,
		HTTP:      world.HTTPClient(),
	}
	return f
}

func (f *fixture) image() ecrimage.Image {
	f.t.Helper()
	image, err := ecrimage.Load(context.Background(), f.world.Client(srcAccount, srcRegion), ecrimage.Repository{Account: srcAccount, Name: srcRepo}, f.digest)
	if err != nil {
		f.t.Fatal(err)
	}
	return image
}

// pinSize records what the plan saw of the source.
func (f *fixture) pinSize() {
	f.plan.Bytes = f.image().Size()
}

func (f *fixture) run() queue.Outcome {
	f.t.Helper()
	return f.runCtx(context.Background())
}

func (f *fixture) runCtx(ctx context.Context) queue.Outcome {
	f.t.Helper()
	m := manifest.Manifest{RunID: 9, Environment: "prod-1", AWSAccount: runAccount, Services: []manifest.Service{{
		Name: "api", Version: version, ImageDigest: f.digest, ECRRepository: destURI, Steps: []manifest.StepPlan{f.plan},
	}}}
	raw, err := json.Marshal(m)
	if err != nil {
		f.t.Fatal(err)
	}
	f.env.Attempt = f.attempt
	task := queue.Claimed{
		Leg:  store.Leg{ID: 31, RunID: 9, Kind: "step", Service: "api", Version: f.versionOfLeg(), Attempt: f.attempt, StartedAt: f.startedAt},
		Run:  store.Run{ID: 9, Environment: "prod-1", AWSAccount: runAccount, Manifest: raw},
		Step: &store.RunStep{Name: "promote", Use: "ecr-promote"},
	}
	return ecrpromote.New(f.deps).Execute(ctx, f.env, task)
}

func (f *fixture) versionOfLeg() string {
	if f.legVersion != nil {
		return *f.legVersion
	}
	return version
}

func (f *fixture) want(out queue.Outcome, state string) {
	f.t.Helper()
	if out.State != state {
		f.t.Fatalf("State = %q (%s: %s), want %q\nlog:\n%s", out.State, out.FailureShort, out.FailureDetail, state, f.log())
	}
}

func (f *fixture) log() string {
	var lines []string
	for _, line := range f.env.Lines() {
		lines = append(lines, line.Level+": "+line.Text)
	}
	return strings.Join(lines, "\n")
}

func (f *fixture) destTag(tag string) string {
	return f.world.Tag(runAccount, destRegion, destRepo, tag)
}

func (f *fixture) result(out queue.Outcome) ecrpromote.Result {
	f.t.Helper()
	var res ecrpromote.Result
	if err := json.Unmarshal(out.Result, &res); err != nil {
		f.t.Fatalf("result: %v", err)
	}
	return res
}

func smithyRefusal(code string) error {
	return &smithy.GenericAPIError{Code: code, Message: "refused", Fault: smithy.FaultClient}
}

// Review Focus 2, single image.
func TestPromoteCopiesAnImageByDigest(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	out := f.run()
	f.want(out, "succeeded")
	if got := f.destTag(version); got != f.digest {
		t.Fatalf("destination tag %s = %q, want the pinned %q", version, got, f.digest)
	}
	for _, layer := range [][]byte{configBlob, layerOne, layerTwo, layerThree} {
		if !f.world.HasLayer(runAccount, destRegion, destRepo, ecrfake.Digest(layer)) {
			t.Errorf("layer %s was not copied", ecrfake.Digest(layer)[:19])
		}
	}
	res := f.result(out)
	if res.Digest != f.digest || res.Layers != 4 || res.SkippedLayers != 0 || !res.Copied {
		t.Errorf("result = %+v", res)
	}
	// Source credentials read, the environment's account writes.
	for _, call := range f.world.Calls() {
		if strings.HasPrefix(call, "PutImage ") && !strings.HasPrefix(call, "PutImage "+runAccount+"/") {
			t.Errorf("a write went to %s", call)
		}
		if strings.HasPrefix(call, "InitiateLayerUpload ") && !strings.HasPrefix(call, "InitiateLayerUpload "+runAccount+"/") {
			t.Errorf("a write went to %s", call)
		}
	}
	wantSessions := []string{srcAccount + " " + srcRegion + " yumdrake-runner-run-9", runAccount + " " + destRegion + " yumdrake-runner-run-9"}
	for _, want := range wantSessions {
		found := false
		for _, got := range f.sessions {
			found = found || got == want
		}
		if !found {
			t.Errorf("credentials %q were not asked for; asked %v", want, f.sessions)
		}
	}
}

// Review Focus 2, multi-architecture: every image of the list, then the list.
func TestPromoteCopiesAMultiArchitectureImageChildrenFirst(t *testing.T) {
	f := newFixture(t)
	media := "application/vnd.docker.distribution.manifest.v2+json"
	arm, armManifest := f.world.PushImage(srcAccount, srcRegion, srcRepo, []byte("arm config"), [][]byte{layerOne, []byte("arm layer")})
	amd, amdManifest := f.world.PushImage(srcAccount, srcRegion, srcRepo, []byte("amd config"), [][]byte{layerOne, []byte("amd layer")})
	list, _ := f.world.PushIndex(srcAccount, srcRegion, srcRepo, []ecrfake.ChildImage{
		{MediaType: media, Digest: arm, Size: int64(len(armManifest))}, {MediaType: media, Digest: amd, Size: int64(len(amdManifest))},
	}, "2.0.0")
	f.digest, f.plan.Digest = list, list
	f.pinSize()
	out := f.run()
	f.want(out, "succeeded")
	if got := f.world.Tag(runAccount, destRegion, destRepo, version); got != list {
		t.Fatalf("destination tag = %q, want the list %q", got, list)
	}
	for _, digest := range []string{arm, amd, list} {
		if !f.world.HasImage(runAccount, destRegion, destRepo, digest) {
			t.Errorf("image %s is not in the destination", digest[:19])
		}
	}
	var puts []string
	for _, call := range f.world.Calls() {
		if strings.HasPrefix(call, "PutImage ") {
			puts = append(puts, call)
		}
	}
	if len(puts) != 3 {
		t.Fatalf("PutImage calls = %v, want the two images and then the list", puts)
	}
	// The shared layer is uploaded once.
	if got := f.world.Count("CompleteLayerUpload"); got != 5 { // 2 configs, the shared layer, 2 own layers
		t.Errorf("layers completed = %d, want 4", got)
	}
}

func TestPromoteSkipsLayersTheDestinationHolds(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	f.world.PutLayer(runAccount, destRegion, destRepo, layerOne)
	f.world.PutLayer(runAccount, destRegion, destRepo, configBlob)
	out := f.run()
	f.want(out, "succeeded")
	if got := f.world.Count("InitiateLayerUpload"); got != 2 {
		t.Errorf("uploads started = %d, want only the two missing layers", got)
	}
	if res := f.result(out); res.Layers != 2 || res.SkippedLayers != 2 {
		t.Errorf("result = %+v", res)
	}
}

func TestPromoteOfAnImageThatIsAlreadyThereChangesNothing(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	f.want(f.run(), "succeeded")
	before := f.world.Count("PutImage")
	f.env = &runnertest.Env{}
	out := f.run()
	f.want(out, "succeeded")
	if f.world.Count("PutImage") != before || f.world.Count("InitiateLayerUpload") != 4 {
		t.Errorf("a second run wrote again: %v", f.world.Calls())
	}
	if res := f.result(out); res.Copied {
		t.Errorf("result = %+v: nothing was copied", res)
	}
}

func TestPromotePutsTheExtraTagAndSaysWhereItMovedFrom(t *testing.T) {
	f := newFixture(t)
	f.plan.Tag = "stable"
	f.pinSize()
	old, _ := f.world.PushImage(runAccount, destRegion, destRepo, []byte("old config"), [][]byte{[]byte("old layer")}, "stable")
	out := f.run()
	f.want(out, "succeeded")
	if f.destTag("stable") != f.digest || f.destTag(version) != f.digest {
		t.Fatalf("tags: stable=%q version=%q", f.destTag("stable"), f.destTag(version))
	}
	if !strings.Contains(f.log(), "stable moved from "+old) {
		t.Errorf("the log should say where stable moved from:\n%s", f.log())
	}
}

func TestPromoteWithAnImmutableRepositoryCannotMoveTheExtraTag(t *testing.T) {
	f := newFixture(t)
	f.world.RemoveRepository(runAccount, destRegion, destRepo)
	f.world.AddRepository(runAccount, destRegion, destRepo, true)
	f.plan.Tag = "stable"
	f.pinSize()
	old, _ := f.world.PushImage(runAccount, destRegion, destRepo, []byte("old config"), [][]byte{[]byte("old layer")}, "stable")
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureDetail, "ImageTagAlreadyExistsException") || !strings.Contains(out.FailureShort, "stable") {
		t.Errorf("outcome = %q / %q", out.FailureShort, out.FailureDetail)
	}
	if f.destTag("stable") != old {
		t.Errorf("stable moved to %q in an immutable repository", f.destTag("stable"))
	}
}

// Review Focus 1, run half: the version tag appeared with another image after the plan.
func TestPromoteNeverOverwritesTheVersionTag(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	other, _ := f.world.PushImage(runAccount, destRegion, destRepo, []byte("other config"), [][]byte{[]byte("other layer")}, version)
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "already points at a different image") {
		t.Errorf("short = %q", out.FailureShort)
	}
	if f.destTag(version) != other {
		t.Errorf("the version tag is now %q", f.destTag(version))
	}
	for _, write := range []string{"InitiateLayerUpload", "PutImage"} {
		if n := f.world.Count(write); n != 0 {
			t.Errorf("%s was called %d times: nothing may be put", write, n)
		}
	}
}

// The tag can also appear while the layers are being copied: it is read again
// right before the manifest is put.
func TestPromoteReadsTheVersionTagAgainBeforeItPutsTheManifest(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	var other string
	var once sync.Once
	f.world.BlobHook = func(string, int) ecrfake.BlobFault {
		once.Do(func() {
			other, _ = f.world.PushImage(runAccount, destRegion, destRepo, []byte("other config"), [][]byte{[]byte("other layer")}, version)
		})
		return ecrfake.BlobFault{}
	}
	out := f.run()
	f.want(out, "failed")
	if f.destTag(version) != other {
		t.Errorf("the version tag is now %q, want it left at %q", f.destTag(version), other)
	}
	if n := f.world.Count("PutImage"); n != 0 {
		t.Errorf("PutImage was called %d times after the tag moved", n)
	}
}

func TestPromoteRefusesAnImageLargerThanTheLimit(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	f.deps.MaxBytes = 10
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "YUMDRAKE_PROMOTE_MAX_BYTES") || f.world.Count("InitiateLayerUpload") != 0 {
		t.Errorf("outcome = %q, uploads = %d", out.FailureShort, f.world.Count("InitiateLayerUpload"))
	}
}

func TestPromoteRefusesASourceThatIsNotTheImagePlanned(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	f.plan.Bytes++ // the plan saw another image under this digest, or the source answers otherwise
	f.want(f.run(), "failed")
	f.plan.Bytes--
	f.plan.Digest = ecrfake.Digest([]byte("no such image"))
	f.digest = f.plan.Digest
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "changed since planning") {
		t.Errorf("short = %q", out.FailureShort)
	}
	if f.world.Count("InitiateLayerUpload") != 0 {
		t.Error("nothing may be copied from an image that is not the planned one")
	}
}

// Review Focus 4: interrupted mid-layer.
func TestPromoteSecondPassFinishesWithoutUploadingFinishedLayersAgain(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	third := ecrfake.Digest(layerThree)
	f.world.BlobHook = func(digest string, _ int) ecrfake.BlobFault {
		if digest == third {
			return ecrfake.BlobFault{Status: 500}
		}
		return ecrfake.BlobFault{}
	}
	f.want(f.run(), "failed")
	finished := f.world.Layers(runAccount, destRegion, destRepo)
	if len(finished) == 0 || len(finished) >= 4 || f.world.HasLayer(runAccount, destRegion, destRepo, third) {
		t.Fatalf("after the first pass the destination holds %d layers, want some but not all", len(finished))
	}
	uploads := f.world.Count("InitiateLayerUpload")
	f.world.BlobHook = nil
	f.attempt = 2
	out := f.run()
	f.want(out, "succeeded")
	if got := f.world.Count("InitiateLayerUpload") - uploads; got != 4-len(finished) {
		t.Errorf("second pass started %d uploads, want %d (only what was missing)", got, 4-len(finished))
	}
	if f.destTag(version) != f.digest {
		t.Errorf("version tag = %q", f.destTag(version))
	}
}

// Review Focus 4: a PutImage whose answer never came.
func TestPromoteUnansweredPutImageThatWasAppliedIsSettledByReadingTheDestination(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	f.world.Inject(ecrfake.Fault{Op: "PutImage", Times: 1, Err: errors.New("connection reset"), AfterApply: true})
	out := f.run()
	f.want(out, "unknown")
	if f.destTag(version) != f.digest {
		t.Fatal("the fault should have let the put take effect")
	}
	puts := f.world.Count("PutImage")
	f.attempt = 2
	out = f.run()
	f.want(out, "succeeded")
	if f.world.Count("PutImage") != puts {
		t.Error("the image is there: it must not be put again")
	}
	if !strings.Contains(f.log(), "An earlier attempt") {
		t.Errorf("the log should say an earlier attempt did it:\n%s", f.log())
	}
}

func TestPromoteUnansweredPutImageThatWasNotAppliedIsDoneAgain(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	f.world.Inject(ecrfake.Fault{Op: "PutImage", Times: 1, Err: errors.New("connection reset")})
	f.want(f.run(), "unknown")
	if f.destTag(version) != "" {
		t.Fatal("the fault should have stopped the put")
	}
	f.attempt = 2
	f.want(f.run(), "succeeded")
	if f.destTag(version) != f.digest {
		t.Errorf("version tag = %q", f.destTag(version))
	}
}

func TestPromoteAcceptsAnImageThatAlreadyExistsUnderTheSameTag(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	// Another run put the image and tag between the early check and the put.
	var once sync.Once
	f.world.BlobHook = func(string, int) ecrfake.BlobFault {
		once.Do(func() {
			for _, layer := range [][]byte{configBlob, layerOne, layerTwo, layerThree} {
				f.world.PutLayer(runAccount, destRegion, destRepo, layer)
			}
			raw := ecrfake.ImageManifest("application/vnd.docker.distribution.manifest.v2+json", configBlob, layerOne, layerTwo, layerThree)
			f.world.PutManifest(runAccount, destRegion, destRepo, "application/vnd.docker.distribution.manifest.v2+json", raw, version)
		})
		return ecrfake.BlobFault{}
	}
	out := f.run()
	f.want(out, "succeeded")
	if f.destTag(version) != f.digest {
		t.Errorf("version tag = %q", f.destTag(version))
	}
}

func TestPromoteRefusedPutImageFailsAndAPreviouslyFailedKeyDoesNotBlockACheckAgain(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	f.world.Inject(ecrfake.Fault{Op: "PutImage", Times: 1, Err: smithyRefusal("AccessDeniedException")})
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureDetail, "ecr:PutImage failed: AccessDeniedException") {
		t.Errorf("detail = %q", out.FailureDetail)
	}
	f.attempt = 2
	f.want(f.run(), "succeeded")
}

// Review Focus 5: the link fails or returns short data.
func TestPromoteRetriesAPartThatCameShort(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	var mu sync.Mutex
	asked := map[string]int{}
	f.world.BlobHook = func(digest string, _ int) ecrfake.BlobFault {
		mu.Lock()
		defer mu.Unlock()
		asked[digest]++
		if asked[digest] == 2 { // the second request of every layer
			return ecrfake.BlobFault{Short: 3}
		}
		return ecrfake.BlobFault{}
	}
	f.want(f.run(), "succeeded")
	if f.destTag(version) != f.digest {
		t.Errorf("version tag = %q", f.destTag(version))
	}
}

func TestPromoteNeverCompletesALayerThatCameShort(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	f.world.BlobHook = func(digest string, _ int) ecrfake.BlobFault {
		if digest == ecrfake.Digest(layerOne) {
			return ecrfake.BlobFault{Short: 2}
		}
		return ecrfake.BlobFault{}
	}
	out := f.run()
	f.want(out, "failed")
	if f.world.HasLayer(runAccount, destRegion, destRepo, ecrfake.Digest(layerOne)) {
		t.Error("a short layer was stored")
	}
	if f.world.Count("PutImage") != 0 || f.destTag(version) != "" {
		t.Error("no image may be put when a layer is missing")
	}
}

func TestPromoteNeverCompletesALayerWhoseBytesAreWrong(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	f.world.BlobHook = func(digest string, _ int) ecrfake.BlobFault {
		if digest == ecrfake.Digest(layerOne) {
			return ecrfake.BlobFault{Corrupt: true}
		}
		return ecrfake.BlobFault{}
	}
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "digest") {
		t.Errorf("short = %q", out.FailureShort)
	}
	// The client hashes the bytes as they come: a layer with wrong bytes is
	// abandoned and never offered to ECR. Only the config blob before it completed.
	if got := f.world.Count("CompleteLayerUpload"); got != 1 {
		t.Errorf("layers completed = %d, want 1 (the config)", got)
	}
	if f.world.HasLayer(runAccount, destRegion, destRepo, ecrfake.Digest(layerOne)) {
		t.Error("a corrupt layer was stored")
	}
}

func TestPromoteRetriesAWholeLayerThatCameCorruptOnce(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	var mu sync.Mutex
	first := true
	f.world.BlobHook = func(digest string, request int) ecrfake.BlobFault {
		mu.Lock()
		defer mu.Unlock()
		// The second request is the second part (the first request asks for more
		// than a part and most of it is not used), so the flipped byte is kept.
		if digest == ecrfake.Digest(layerOne) && request == 2 && first {
			first = false
			return ecrfake.BlobFault{Corrupt: true}
		}
		return ecrfake.BlobFault{}
	}
	f.want(f.run(), "succeeded")
	if !f.world.HasLayer(runAccount, destRegion, destRepo, ecrfake.Digest(layerOne)) {
		t.Error("the layer should be there after the second try")
	}
	if first {
		t.Fatal("the corruption never happened")
	}
	if got := f.world.Count("InitiateLayerUpload"); got != 5 { // four layers and layer one again
		t.Errorf("uploads started = %d, want 5: the corrupt layer starts again from its first byte", got)
	}
}

func TestPromoteRetriesAServerThatAnswersBusy(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	var mu sync.Mutex
	busy := 2
	f.world.BlobHook = func(string, int) ecrfake.BlobFault {
		mu.Lock()
		defer mu.Unlock()
		if busy > 0 {
			busy--
			return ecrfake.BlobFault{Status: 503}
		}
		return ecrfake.BlobFault{}
	}
	f.want(f.run(), "succeeded")
}

func TestPromoteGivesUpOnAServerThatNeverAnswers(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	f.world.BlobHook = func(string, int) ecrfake.BlobFault { return ecrfake.BlobFault{Status: 503} }
	f.want(f.run(), "failed")
	if f.world.Count("CompleteLayerUpload") != 0 {
		t.Error("nothing was downloaded, nothing may be completed")
	}
}

// The time limit runs from the first start of the leg, not from each takeover.
func TestPromoteTimeoutRunsFromTheRecordedFirstStart(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	f.deps.DefaultTimeout = time.Minute
	long := time.Now().Add(-2 * time.Minute)
	f.startedAt = &long
	f.attempt = 2
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "time") || f.world.Count("InitiateLayerUpload") != 0 {
		t.Errorf("short = %q, uploads = %d", out.FailureShort, f.world.Count("InitiateLayerUpload"))
	}
	recent := time.Now().Add(-10 * time.Second)
	f.startedAt = &recent
	f.env = &runnertest.Env{}
	f.want(f.run(), "succeeded")
}

func TestPromoteWithAStepTimeoutUsesIt(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	f.deps.DefaultTimeout = time.Hour
	long := time.Now().Add(-2 * time.Minute)
	f.startedAt = &long
	// The leg's step carries its own timeout; the default is not used.
	m := manifest.Manifest{RunID: 9, AWSAccount: runAccount, Services: []manifest.Service{{Name: "api", Steps: []manifest.StepPlan{f.plan}}}}
	raw, _ := json.Marshal(m)
	task := queue.Claimed{
		Leg:  store.Leg{ID: 31, RunID: 9, Kind: "step", Service: "api", Version: version, StartedAt: f.startedAt, Attempt: 2},
		Run:  store.Run{ID: 9, AWSAccount: runAccount, Manifest: raw},
		Step: &store.RunStep{Name: "promote", Use: "ecr-promote", Timeout: time.Minute},
	}
	out := ecrpromote.New(f.deps).Execute(context.Background(), f.env, task)
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "time limit (1m0s)") || f.world.Count("InitiateLayerUpload") != 0 {
		t.Errorf("short = %q, uploads = %d: the step's own timeout is what ran out", out.FailureShort, f.world.Count("InitiateLayerUpload"))
	}
}

func TestPromoteSettlesAnInterruptedPutEvenWhenTheTimeIsUp(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	f.world.Inject(ecrfake.Fault{Op: "PutImage", Times: 1, Err: errors.New("connection reset"), AfterApply: true})
	f.want(f.run(), "unknown")
	// "Check again" comes long after the time limit; the answer is still read.
	long := time.Now().Add(-3 * time.Hour)
	f.startedAt = &long
	f.deps.DefaultTimeout = time.Minute
	f.attempt = 2
	f.want(f.run(), "succeeded")
}

func TestPromoteCancelledBeforeAnythingChangedSaysSo(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	f.env.Cancel = true
	f.want(f.run(), "cancelled")
	if f.world.Count("InitiateLayerUpload") != 0 {
		t.Error("nothing may be copied after a cancel")
	}
}

func TestPromoteWithAnUnreadablePlanFails(t *testing.T) {
	f := newFixture(t)
	f.plan.Unreadable = true
	f.want(f.run(), "failed")
	f.plan.Unreadable = false
	f.plan.Digest = ""
	f.want(f.run(), "failed")
}

func TestPromoteLogsNeverCarryAWSMessages(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	f.world.Inject(ecrfake.Fault{Op: "BatchCheckLayerAvailability", Times: 1, Err: &smithy.GenericAPIError{Code: "AccessDeniedException", Message: "arn:aws:iam::1:role/leak", Fault: smithy.FaultClient}})
	out := f.run()
	f.want(out, "failed")
	all := f.log() + out.FailureShort + out.FailureDetail
	if strings.Contains(all, "arn:aws:iam") {
		t.Errorf("an AWS message leaked: %s", all)
	}
}

// F1: the write is made with the environment's credentials, so a repository in
// another account is refused before any call.
func TestPromoteRefusesARepositoryInAnotherAccountBeforeAnyCall(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	setup := len(f.world.Calls())
	f.plan.To = "999900001111.dkr.ecr." + destRegion + ".amazonaws.com/" + destRepo
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "which is in account 999900001111, not the environment's account "+runAccount) {
		t.Errorf("short = %q", out.FailureShort)
	}
	if len(f.world.Calls()) != setup || len(f.sessions) != 0 {
		t.Errorf("calls = %v, credentials asked = %v: nothing may be asked first", f.world.Calls()[setup:], f.sessions)
	}
}

// F7: without a version the put would leave the image untagged.
func TestPromoteRefusesALegWithoutAVersionBeforeAnyCall(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	setup := len(f.world.Calls())
	empty := ""
	f.legVersion = &empty
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "no version") || len(f.world.Calls()) != setup || len(f.sessions) != 0 {
		t.Errorf("short = %q, calls = %v", out.FailureShort, f.world.Calls()[setup:])
	}
}

// F2: a cancel is seen before the next part, not after the layer.
func TestPromoteCancelDuringALayerStopsWithinOnePart(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	f.world.BlobHook = func(digest string, request int) ecrfake.BlobFault {
		if digest == ecrfake.Digest(layerOne) && request == 2 {
			f.env.SetCancel(true) // asked for while the second part is being read
		}
		return ecrfake.BlobFault{}
	}
	out := f.run()
	f.want(out, "cancelled")
	// The config is 2 parts; layer one gets its second part and then stops.
	if got := f.world.Count("UploadLayerPart"); got != 4 {
		t.Errorf("parts uploaded = %d, want 4: the layer must stop at the part after the cancel", got)
	}
	if f.world.HasLayer(runAccount, destRegion, destRepo, ecrfake.Digest(layerOne)) || f.world.Count("PutImage") != 0 || f.destTag(version) != "" {
		t.Error("a cancelled leg completed a layer, put an image or moved a tag")
	}
	// A second attempt of a cancelled run does nothing more.
	f.attempt = 2
	uploads := f.world.Count("UploadLayerPart")
	f.want(f.run(), "cancelled")
	if f.world.Count("UploadLayerPart") != uploads {
		t.Error("a second attempt of a cancelled run uploaded again")
	}
}

// F3: a layer that takes longer than a link lives.
func TestPromoteAsksForANewLinkWhenTheOldOneExpiresAndKeepsGoing(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	f.world.LinkLife = 2
	out := f.run()
	f.want(out, "succeeded")
	if f.destTag(version) != f.digest {
		t.Errorf("version tag = %q", f.destTag(version))
	}
	if got := f.world.Count("GetDownloadUrlForLayer"); got <= 4 {
		t.Errorf("links asked for = %d, want more than one per layer", got)
	}
	// The layers were not started again: the hash and the offset were kept.
	if got := f.world.Count("InitiateLayerUpload"); got != 4 {
		t.Errorf("uploads started = %d, want 4", got)
	}
}

func TestPromoteGivesUpOnALayerWhoseFreshLinksAreRefusedAtOnce(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	f.world.BlobHook = func(digest string, _ int) ecrfake.BlobFault {
		if digest == ecrfake.Digest(layerOne) {
			return ecrfake.BlobFault{Status: 403}
		}
		return ecrfake.BlobFault{}
	}
	out := f.run()
	f.want(out, "failed")
	if got := f.world.Count("GetDownloadUrlForLayer"); got != 1+2 { // the config, then two links for layer one
		t.Errorf("links asked for = %d, want 3: a fresh link refused twice in a row fails the layer", got)
	}
	if f.world.HasLayer(runAccount, destRegion, destRepo, ecrfake.Digest(layerOne)) || f.world.Count("PutImage") != 0 {
		t.Error("a layer that could not be read was stored or the image put")
	}
}

// F4: the read-back after the put is compared with the pin.
func TestPromoteFailsWhenTheVersionTagNamesAnotherImageAfterThePut(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	other, _ := f.world.PushImage(runAccount, destRegion, destRepo, []byte("other config"), [][]byte{[]byte("other layer")})
	f.world.Inject(ecrfake.Fault{Op: "PutImage", Times: 1, AfterApply: true, MoveTag: version, MoveTo: other})
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, other) || !strings.Contains(out.FailureShort, f.digest) {
		t.Errorf("short = %q, want both digests", out.FailureShort)
	}
	// A second attempt reads the tag first and refuses it: a version is never overwritten.
	f.attempt = 2
	again := f.run()
	f.want(again, "failed")
	if !strings.Contains(again.FailureShort, "already points at a different image") {
		t.Errorf("second attempt: %q", again.FailureShort)
	}
}

// failingTransport fails like a network that drops, with an error that quotes the URL.
type failingTransport struct{}

func (failingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return nil, errors.New("dial failed for " + request.URL.String())
}

// F4: a failed download never puts the presigned link in a log or a failure.
func TestPromoteNeverShowsTheDownloadLink(t *testing.T) {
	cases := map[string]func(f *fixture){
		"the connection fails": func(f *fixture) { f.deps.HTTP = &http.Client{Transport: failingTransport{}} },
		"the server is busy": func(f *fixture) {
			f.world.BlobHook = func(string, int) ecrfake.BlobFault { return ecrfake.BlobFault{Status: 503} }
		},
		"the part comes back short": func(f *fixture) {
			f.world.BlobHook = func(string, int) ecrfake.BlobFault { return ecrfake.BlobFault{Short: 2} }
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.pinSize()
			setup(f)
			out := f.run()
			f.want(out, "failed")
			all := f.log() + "\n" + out.FailureShort + "\n" + out.FailureDetail
			for _, secret := range []string{"X-Amz-Signature", "sig1", "https://", "127.0.0.1"} {
				if strings.Contains(all, secret) {
					t.Errorf("%q leaked:\n%s", secret, all)
				}
			}
		})
	}
}

// F4: a short answer is asked again for the same part, once.
func TestPromoteAsksAgainForTheSamePartAfterAShortAnswer(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	third := ecrfake.Digest(layerThree)
	f.world.BlobHook = func(digest string, request int) ecrfake.BlobFault {
		if digest == third && request == 2 {
			return ecrfake.BlobFault{Short: 3}
		}
		return ecrfake.BlobFault{}
	}
	f.want(f.run(), "succeeded")
	// 1 request for the first part (all 42 bytes asked, 16 used), 2 more for the
	// rest, and 1 to ask again for the part that came short.
	if got := f.world.BlobRequests(third); got != 4 {
		t.Errorf("requests for the layer = %d, want 4", got)
	}
}

// F4: only a 206 answers a range request; a server that ignores the range is refused.
func TestPromoteRefusesAnAnswerThatIsNotAPartialContent(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	f.world.BlobHook = func(digest string, _ int) ecrfake.BlobFault {
		return ecrfake.BlobFault{IgnoreRange: digest == ecrfake.Digest(layerOne)}
	}
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureDetail, "status 200") {
		t.Errorf("detail = %q: the answer was refused as it is, not found wrong by its bytes", out.FailureDetail)
	}
	if f.world.HasLayer(runAccount, destRegion, destRepo, ecrfake.Digest(layerOne)) || f.world.Count("PutImage") != 0 {
		t.Error("a layer read from a server that ignored the range was stored")
	}
}

// F6: ECR cannot complete an upload that has no part.
func TestPromoteFailsOnceOnAnEmptyLayerBeforeCopyingAnything(t *testing.T) {
	f := newFixture(t)
	empty := []byte{}
	digest, _ := f.world.PushImage(srcAccount, srcRegion, srcRepo, configBlob, [][]byte{layerOne, empty}, "2.0.0")
	f.digest, f.plan.Digest = digest, digest
	f.pinSize()
	out := f.run()
	f.want(out, "failed")
	want := "layer " + ecrfake.Digest(empty) + " is empty and cannot be copied through the ECR API"
	if !strings.Contains(out.FailureShort, want) {
		t.Errorf("short = %q, want %q", out.FailureShort, want)
	}
	if f.world.Count("InitiateLayerUpload") != 0 {
		t.Error("nothing may be copied when a layer cannot be")
	}
}

// F8: a link is https, and a redirect is never followed.
func TestPromoteRefusesALinkThatIsNotHTTPS(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	f.deps.ECR = func(cfg aws.Config) ecrimage.API {
		return rewritingLinks{API: f.world.Client(cfg.AppID, cfg.Region), rewrite: func(link string) string { return strings.Replace(link, "https://", "http://", 1) }}
	}
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort+out.FailureDetail, "https") || f.world.Count("InitiateLayerUpload") != 0 {
		t.Errorf("outcome = %q / %q", out.FailureShort, out.FailureDetail)
	}
}

func TestPromoteDoesNotFollowARedirectAndNamesOnlyItsHost(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }))
	defer target.Close()
	redirector := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/layer?X-Amz-Signature=secret", http.StatusFound)
	}))
	defer redirector.Close()
	f.deps.HTTP = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // a test server
	f.deps.ECR = func(cfg aws.Config) ecrimage.API {
		return rewritingLinks{API: f.world.Client(cfg.AppID, cfg.Region), rewrite: func(string) string { return redirector.URL + "/layer?X-Amz-Signature=secret" }}
	}
	out := f.run()
	f.want(out, "failed")
	host := strings.TrimPrefix(target.URL, "https://")
	all := f.log() + out.FailureShort + out.FailureDetail
	if !strings.Contains(all, "redirect") || !strings.Contains(all, host) || strings.Contains(all, "X-Amz-Signature") {
		t.Errorf("a redirect must be refused naming only its host (%s):\n%s", host, all)
	}
	if f.world.Count("InitiateLayerUpload") != 0 {
		t.Error("nothing was read, so nothing may be uploaded")
	}
}

// rewritingLinks changes the download link the source hands out.
type rewritingLinks struct {
	ecrimage.API
	rewrite func(string) string
}

func (r rewritingLinks) GetDownloadUrlForLayer(ctx context.Context, in *ecr.GetDownloadUrlForLayerInput, opts ...func(*ecr.Options)) (*ecr.GetDownloadUrlForLayerOutput, error) {
	out, err := r.API.GetDownloadUrlForLayer(ctx, in, opts...)
	if err == nil {
		out.DownloadUrl = aws.String(r.rewrite(aws.ToString(out.DownloadUrl)))
	}
	return out, err
}

// A cancel that arrives during the last part, or while the last layer is being
// completed, is seen before the manifest is put.
func TestPromoteCancelDuringTheLastPartPutsNothing(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	f.world.BlobHook = func(digest string, request int) ecrfake.BlobFault {
		if digest == ecrfake.Digest(layerThree) && request == 3 { // its last part
			f.env.SetCancel(true)
		}
		return ecrfake.BlobFault{}
	}
	f.want(f.run(), "cancelled")
	if f.world.Count("PutImage") != 0 || f.destTag(version) != "" {
		t.Error("a cancelled leg put an image or a tag")
	}
}

// A cancel after the version tag is put leaves the extra tag where it is.
func TestPromoteCancelAfterTheVersionTagLeavesTheExtraTagAlone(t *testing.T) {
	f := newFixture(t)
	f.plan.Tag = "stable"
	f.pinSize()
	f.env.AfterDo = func(e *runnertest.Env) { e.SetCancel(true) } // the version put is the first Do
	f.want(f.run(), "cancelled")
	if f.destTag(version) != f.digest || f.destTag("stable") != "" {
		t.Errorf("version = %q, stable = %q: only the extra tag must be left alone", f.destTag(version), f.destTag("stable"))
	}
}

// A link that serves one part and then expires, again and again, is never two
// refusals in a row: the layer completes.
func TestPromoteFinishesALayerWhoseLinksEachServeOnePart(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	f.world.LinkLife = 1
	f.want(f.run(), "succeeded")
	if f.destTag(version) != f.digest {
		t.Errorf("version tag = %q", f.destTag(version))
	}
}

// A 400 from the download is the other answer of a link that is no longer good.
func TestPromoteAsksForANewLinkAfterA400(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	f.world.BlobHook = func(digest string, request int) ecrfake.BlobFault {
		if digest == ecrfake.Digest(layerOne) && request == 2 {
			return ecrfake.BlobFault{Status: 400}
		}
		return ecrfake.BlobFault{}
	}
	f.want(f.run(), "succeeded")
	if got := f.world.Count("GetDownloadUrlForLayer"); got != 5 { // four layers, and layer one again
		t.Errorf("links asked for = %d, want 5", got)
	}
}

// A new engine try has no recorded operations. A try that put the image and was
// cut off before the extra tag leaves the image under the version tag; the next
// try finishes the extra tag without putting the image again.
func TestPromoteNewTryWithNoRecordedOperationsFinishesTheExtraTag(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	f.want(f.run(), "succeeded") // the version tag, as the cut-off try left it
	f.plan.Tag = "stable"
	f.env = &runnertest.Env{}
	f.attempt = 2
	puts := f.world.Count("PutImage")
	out := f.run()
	f.want(out, "succeeded")
	if f.destTag("stable") != f.digest || f.destTag(version) != f.digest {
		t.Errorf("tags: stable=%q version=%q", f.destTag("stable"), f.destTag(version))
	}
	if got := f.world.Count("PutImage") - puts; got != 1 {
		t.Errorf("the new try made %d puts, want 1 (the extra tag only)", got)
	}
}
