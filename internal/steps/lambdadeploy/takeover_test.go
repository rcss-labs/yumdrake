package lambdadeploy

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	lambdatypes "github.com/aws/aws-sdk-go-v2/service/lambda/types"

	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
)

const codeReplacedMessage = `function "orders-handler-prod" no longer holds the code this run put on it; nothing was published`

const otherImage = "111122223333.dkr.ecr.eu-west-1.amazonaws.com/orders@sha256:theirs"

// sources are the three kinds of package, each set up on a fixture.
var sources = []struct {
	name string
	use  func(f *fixture)
}{
	{"workspace zip", func(*fixture) {}},
	{"s3 object", func(f *fixture) { f.useObject("zip bytes") }},
	{"image", func(f *fixture) { f.useImage() }},
}

// stopWhileWaiting runs a first attempt that is stopped while it waits for its
// own update to settle: the update is recorded done, nothing after it is.
func stopWhileWaiting(t *testing.T, f *fixture) {
	t.Helper()
	f.aws.settleReads = 4
	ctx, cancel := context.WithCancel(context.Background())
	f.ctx = ctx
	f.aws.onRead = func(l *fakeLambda) {
		if l.reads >= 1 {
			cancel()
		}
	}
	f.want(f.run(), "unknown")
	if got := strings.Join(f.opNames(), " "); got != "update-code:done" {
		t.Fatalf("ops after the first attempt = %s", got)
	}
	f.aws.onRead = nil
	f.ctx = context.Background()
	f.env.Attempt++
}

// G2: the leg's update is recorded done, the runner stops while waiting, and
// someone outside Yumdrake puts other code on the function. The takeover must
// not publish that code as this run's.
func TestATakeoverDoesNotPublishCodeSomeoneElsePutOnTheFunction(t *testing.T) {
	for _, source := range sources {
		t.Run(source.name, func(t *testing.T) {
			f := newFixture(t)
			source.use(f)
			stopWhileWaiting(t, f)
			f.aws.putOtherCode("theirs=", otherImage)
			out := f.run()
			f.want(out, "failed")
			want := codeReplacedMessage
			if source.name == "image" {
				// No hash is recorded for an image before its settling read: the
				// takeover's own comparison of the image decides.
				want = "the function holds another image than the plan pinned after the update: someone else changed it"
			}
			if out.FailureShort != want || f.aws.called("lambda:PublishVersion") != 0 || len(f.aws.updates) != 1 || f.aws.aliases["live"] != "7" {
				t.Errorf("%q, publish %d, updates %d, alias %s", out.FailureShort, f.aws.called("lambda:PublishVersion"), len(f.aws.updates), f.aws.aliases["live"])
			}
		})
	}
}

// G2: another deployer's update overtakes this leg's while it settles.
func TestCodeThatReplacesTheLegsOwnWhileItSettlesIsNotPublished(t *testing.T) {
	f := newFixture(t)
	f.useObject("zip bytes")
	f.aws.settleSHA = "theirs="
	out := f.run()
	f.want(out, "failed")
	if out.FailureShort != codeReplacedMessage || f.aws.called("lambda:PublishVersion") != 0 || f.aws.aliases["live"] != "7" {
		t.Errorf("%q, publish %d, alias %s", out.FailureShort, f.aws.called("lambda:PublishVersion"), f.aws.aliases["live"])
	}
}

// G2: the code changes between the last read and the publish: AWS refuses the
// publish pinned to this leg's code, and the leg says why.
func TestAPublishIsPinnedToTheCodeTheLegPut(t *testing.T) {
	for _, source := range sources {
		t.Run(source.name, func(t *testing.T) {
			f := newFixture(t)
			source.use(f)
			f.aws.onPublish = func(l *fakeLambda) { l.putOtherCode("theirs=", otherImage) }
			out := f.run()
			f.want(out, "failed")
			if out.FailureShort != codeReplacedMessage || len(f.published()) != 0 || f.aws.aliases["live"] != "7" {
				t.Errorf("%q, published %+v, alias %s", out.FailureShort, f.published(), f.aws.aliases["live"])
			}
			if len(f.aws.publishInputs) != 1 || aws.ToString(f.aws.publishInputs[0].CodeSha256) == "" {
				t.Errorf("PublishVersion inputs %+v, want one pinned to the leg's code", f.aws.publishInputs)
			}
		})
	}
}

// G2: a version that carries this leg's description but not the code this leg
// put is not this leg's.
func TestAVersionWithTheLegsDescriptionButOtherCodeIsNotTheLegs(t *testing.T) {
	f := newFixture(t)
	f.aws.versions = append(f.aws.versions, fakeVersion{"20", "yumdrake run 77 leg 901, no version", "theirs="})
	out := f.run()
	f.want(out, "succeeded")
	if res := f.result(out); res.Version == "20" || f.aws.aliases["live"] == "20" || f.aws.called("lambda:PublishVersion") != 1 {
		t.Errorf("result %+v, alias %s, publish %d", res, f.aws.aliases["live"], f.aws.called("lambda:PublishVersion"))
	}
}

// G2: an S3 update recorded done whose hash was never recorded (the answer was
// lost to the record) is sent again under the next key, and the hash of that
// answer is what is published; a hash merely read from the function is not adopted.
func TestAnS3UpdateDoneWithoutARecordedHashIsSentAgainAndItsAnswerDecides(t *testing.T) {
	f := newFixture(t)
	f.useObject("zip bytes")
	stopWhileWaiting(t, f)
	forgetRecordedHash(t, f.env)
	f.aws.putOtherCode("theirs=", "")
	out := f.run()
	f.want(out, "succeeded")
	keys := f.env.DoKeys()
	if len(f.aws.updates) != 2 || !contains(keys, "update-code:901:t2") {
		t.Fatalf("updates %d, keys %v", len(f.aws.updates), keys)
	}
	if got := f.published(); len(got) != 1 || got[0].sha != "s3sha=orders/1.zip" {
		t.Errorf("published %+v", got)
	}
}

// forgetRecordedHash makes the leg's records look as if the update's answer
// had not been recorded: no hash in the checkpoint or the operation's result.
func forgetRecordedHash(t *testing.T, env *runnertest.Env) {
	t.Helper()
	var cp map[string]any
	if err := json.Unmarshal(env.Resumed, &cp); err != nil {
		t.Fatal(err)
	}
	delete(cp, "code_sha256")
	env.Resumed, _ = json.Marshal(cp)
	for i, op := range env.PresetOps {
		if op.Name == OpUpdateCode {
			env.PresetOps[i].Result = []byte(`{"package":"old"}`)
		}
	}
}

func contains(list []string, s string) bool {
	for _, item := range list {
		if item == s {
			return true
		}
	}
	return false
}

// G4: an S3 update left unanswered may be in place; a cancel that arrives
// after the takeover found the call ambiguous and before it sends again does
// not say the function was not changed.
func TestACancelBeforeAnS3UpdateIsSentAgainIsUnknown(t *testing.T) {
	f := newFixture(t)
	f.useObject("zip bytes")
	f.aws.after["lambda:UpdateFunctionCode"] = []error{errDropped}
	f.want(f.run(), "unknown")
	f.env.Attempt = 2
	f.env.AfterDo = func(e *runnertest.Env) { e.SetCancel(true) } // after the ambiguous Do, before the next try
	out := f.run()
	f.want(out, "unknown")
	if len(f.aws.updates) != 1 || strings.Contains(out.FailureShort, "before the function was changed") {
		t.Errorf("%q, updates %d", out.FailureShort, len(f.aws.updates))
	}
}

// A cancel before an S3 update recorded done (hash lost) is sent again: the
// leg's update was made, and the outcome says so.
func TestACancelBeforeADoneS3UpdateIsSentAgainSaysTheCodeWasUpdated(t *testing.T) {
	f := newFixture(t)
	f.useObject("zip bytes")
	stopWhileWaiting(t, f)
	forgetRecordedHash(t, f.env)
	f.env.Cancel = true
	out := f.run()
	f.want(out, "cancelled")
	if out.FailureShort != "the function's code was updated; no version was published and the alias was not moved" || len(f.aws.updates) != 1 {
		t.Errorf("%q, updates %d", out.FailureShort, len(f.aws.updates))
	}
}

// Takeover: a publish went unanswered and was not made, and other code was
// put on the function meanwhile: the earlier publish is settled by the list of
// versions, so the leg ends failed (not unknown) and publishes nothing.
func TestATakeoverAfterAnUnansweredPublishDoesNotPublishOtherCode(t *testing.T) {
	for _, source := range sources {
		t.Run(source.name, func(t *testing.T) {
			f := newFixture(t)
			source.use(f)
			f.aws.before["lambda:PublishVersion"] = []error{errDropped}
			f.want(f.run(), "unknown")
			f.aws.putOtherCode("theirs=", otherImage)
			f.env.Attempt = 2
			out := f.run()
			f.want(out, "failed")
			if out.FailureShort != codeReplacedMessage || len(f.published()) != 0 || f.aws.aliases["live"] != "7" {
				t.Errorf("%q, published %+v, alias %s", out.FailureShort, f.published(), f.aws.aliases["live"])
			}
		})
	}
}

// H1: for an image the update's answer may name another hash than the function
// reports once the image is in place; the read that confirmed the image decides.
func TestAnImageDeploySucceedsWhenTheUpdateAnswerNamesAnotherHash(t *testing.T) {
	f := newFixture(t)
	f.useImage()
	f.aws.answerSHA = "answer-hash="
	out := f.run()
	f.want(out, "succeeded")
	if got := f.published(); len(got) != 1 || got[0].sha != "imagesha=" || f.result(out).CodeSHA256 != "imagesha=" {
		t.Errorf("published %+v, result %+v", got, f.result(out))
	}
}

// H1, takeover: the image update is done and the runner stopped before the
// settling read; the takeover's own comparison decides.
func TestAnImageTakeoverAfterTheUpdateUsesItsOwnComparison(t *testing.T) {
	f := newFixture(t)
	f.useImage()
	f.aws.answerSHA = "answer-hash="
	stopWhileWaiting(t, f)
	out := f.run()
	f.want(out, "succeeded")
	if got := f.published(); len(got) != 1 || got[0].sha != "imagesha=" || len(f.aws.updates) != 1 {
		t.Errorf("published %+v, updates %d", got, len(f.aws.updates))
	}
}

// H2: an earlier attempt found the function holding the package and sent
// nothing; when the code is changed meanwhile, the takeover sends the package
// as a fresh attempt would.
func TestATakeoverSendsThePackageWhenTheCodeItFoundInPlaceWasReplaced(t *testing.T) {
	cases := map[string]func(f *fixture){
		"workspace zip": func(f *fixture) { f.aws.codeSHA = zipHash(t, folderFiles) },
		"image": func(f *fixture) {
			f.useImage()
			f.aws.codeSHA, f.aws.imageURI = "imagesha=", f.plan.Lambda.Image
		},
	}
	for name, setUp := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			setUp(f)
			f.aws.before["lambda:PublishVersion"] = []error{errDropped}
			f.want(f.run(), "unknown")
			if len(f.aws.updates) != 0 {
				t.Fatalf("the first attempt sent %d updates", len(f.aws.updates))
			}
			f.aws.putOtherCode("theirs=", otherImage)
			f.env.Attempt = 2
			out := f.run()
			f.want(out, "succeeded")
			if got := f.published(); len(f.aws.updates) != 1 || len(got) != 1 || got[0].sha == "theirs=" {
				t.Errorf("updates %d, published %+v", len(f.aws.updates), got)
			}
		})
	}
}

// H3: this leg's update settled; somebody else's later update failed. The leg
// does not blame its own update.
func TestAnotherDeployersFailedUpdateAfterThisOneIsNotBlamedOnThisRun(t *testing.T) {
	f := newFixture(t)
	f.aws.onList = func(l *fakeLambda) {
		l.mu.Lock()
		l.lastUpdate = lambdatypes.LastUpdateStatusFailed
		l.mu.Unlock()
	}
	out := f.run()
	f.want(out, "failed")
	const want = `function "orders-handler-prod" was updated by someone else after this run's update, and that update failed; nothing was published`
	if out.FailureShort != want || f.aws.called("lambda:PublishVersion") != 0 {
		t.Errorf("%q, publish %d", out.FailureShort, f.aws.called("lambda:PublishVersion"))
	}
}

// H4: an S3 update whose answer names no hash leaves the leg unknown: a hash
// read from the function is never taken as the one this leg put.
func TestAnS3UpdateAnsweredWithoutAHashIsNotPublished(t *testing.T) {
	f := newFixture(t)
	f.useObject("zip bytes")
	f.aws.answerWithoutSHA = true
	out := f.run()
	f.want(out, "unknown")
	if f.aws.called("lambda:PublishVersion") != 0 || out.FailureShort != "could not tell which code the update put on the function" {
		t.Errorf("%q, publish %d", out.FailureShort, f.aws.called("lambda:PublishVersion"))
	}
}

// foundInPlace are the sources a function can be found holding already, each
// set up so that it does.
var foundInPlace = map[string]func(t *testing.T, f *fixture){
	"workspace zip": func(t *testing.T, f *fixture) { f.aws.codeSHA = zipHash(t, folderFiles) },
	"image": func(_ *testing.T, f *fixture) {
		f.useImage()
		f.aws.codeSHA, f.aws.imageURI = "imagesha=", f.plan.Lambda.Image
	},
}

// firstAttemptFindsThePackageInPlace runs an attempt that finds the package on
// the function, saves its hash and that it settled, and stops at the publish;
// then somebody else changes the code.
func firstAttemptFindsThePackageInPlace(t *testing.T, f *fixture) {
	t.Helper()
	f.aws.before["lambda:PublishVersion"] = []error{errDropped}
	f.want(f.run(), "unknown")
	if len(f.aws.updates) != 0 {
		t.Fatalf("the first attempt sent %d updates", len(f.aws.updates))
	}
	f.aws.putOtherCode("theirs=", otherImage)
	f.env.Attempt++
}

// J2: found in place, code replaced, the second attempt's update unanswered
// and not applied: the third attempt does not trust the hash saved by the
// first, compares again and sends the package.
func TestAHashSavedFromAPackageFoundInPlaceDoesNotOutliveAnUpdateSentAfterIt(t *testing.T) {
	for name, setUp := range foundInPlace {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			setUp(t, f)
			firstAttemptFindsThePackageInPlace(t, f)
			f.aws.before["lambda:UpdateFunctionCode"] = []error{errDropped}
			f.want(f.run(), "unknown")
			f.env.Attempt++
			out := f.run()
			f.want(out, "succeeded")
			if got := f.published(); len(f.aws.updates) != 1 || len(got) != 1 || got[0].sha == "theirs=" {
				t.Errorf("updates %d, published %+v", len(f.aws.updates), got)
			}
		})
	}
}

// J1: found in place (settled saved), code replaced, the second attempt sends
// the package and its own update fails: the leg says its own update failed.
func TestSettledSavedFromAPackageFoundInPlaceDoesNotHideTheLegsOwnFailedUpdate(t *testing.T) {
	for name, setUp := range foundInPlace {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			setUp(t, f)
			firstAttemptFindsThePackageInPlace(t, f)
			f.aws.updateFails = true
			out := f.run()
			f.want(out, "unknown") // the first attempt's unanswered publish is still unresolved
			if !strings.HasPrefix(out.FailureShort, `the update of function "orders-handler-prod" failed`) || len(f.aws.updates) != 1 {
				t.Errorf("%q, updates %d", out.FailureShort, len(f.aws.updates))
			}
		})
	}
}

// J1, S3: the update was answered and settled, its hash was lost to the
// records, so the takeover sends it again; that update fails, and the leg says
// its own update failed.
func TestSettledSavedBeforeAnS3UpdateIsSentAgainDoesNotHideItsFailure(t *testing.T) {
	f := newFixture(t)
	f.useObject("zip bytes")
	f.aws.before["lambda:PublishVersion"] = []error{errDropped}
	f.want(f.run(), "unknown")
	forgetRecordedHash(t, f.env)
	f.aws.updateFails = true
	f.env.Attempt = 2
	out := f.run()
	f.want(out, "unknown") // the first attempt's unanswered publish is still unresolved
	if !strings.HasPrefix(out.FailureShort, `the update of function "orders-handler-prod" failed`) || len(f.aws.updates) != 2 {
		t.Errorf("%q, updates %d", out.FailureShort, len(f.aws.updates))
	}
}
