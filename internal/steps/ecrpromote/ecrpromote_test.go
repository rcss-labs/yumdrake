package ecrpromote_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/smithy-go"

	"github.com/rcss-labs/yumdrake/internal/ecrimage"
	"github.com/rcss-labs/yumdrake/internal/ecrimage/ecrfake"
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
	mu        sync.Mutex
	sessions  []string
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
		RetryBase: time.Millisecond,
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
	m := manifest.Manifest{RunID: 9, Environment: "prod-1", AWSAccount: runAccount, Services: []manifest.Service{{
		Name: "api", Version: version, ImageDigest: f.digest, ECRRepository: destURI, Steps: []manifest.StepPlan{f.plan},
	}}}
	raw, err := json.Marshal(m)
	if err != nil {
		f.t.Fatal(err)
	}
	f.env.Attempt = f.attempt
	task := queue.Claimed{
		Leg:  store.Leg{ID: 31, RunID: 9, Kind: "step", Service: "api", Version: version, Attempt: f.attempt, StartedAt: f.startedAt},
		Run:  store.Run{ID: 9, Environment: "prod-1", AWSAccount: runAccount, Manifest: raw},
		Step: &store.RunStep{Name: "promote", Use: "ecr-promote"},
	}
	return ecrpromote.New(f.deps).Execute(context.Background(), f.env, task)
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
		t.Errorf("layers completed = %d, want 5", got)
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
	f.world.BlobHook = func(digest string, _ int) ecrfake.BlobFault {
		mu.Lock()
		defer mu.Unlock()
		if digest == ecrfake.Digest(layerOne) && first {
			first = false
			return ecrfake.BlobFault{Corrupt: true}
		}
		return ecrfake.BlobFault{}
	}
	f.want(f.run(), "succeeded")
	if !f.world.HasLayer(runAccount, destRegion, destRepo, ecrfake.Digest(layerOne)) {
		t.Error("the layer should be there after the second try")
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
		Leg:  store.Leg{ID: 31, RunID: 9, Kind: "step", Service: "api", StartedAt: f.startedAt, Attempt: 2},
		Run:  store.Run{ID: 9, AWSAccount: runAccount, Manifest: raw},
		Step: &store.RunStep{Name: "promote", Use: "ecr-promote", Timeout: time.Minute},
	}
	out := ecrpromote.New(f.deps).Execute(context.Background(), f.env, task)
	f.want(out, "failed")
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
