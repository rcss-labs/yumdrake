package lambdadeploy

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
	lambdatypes "github.com/aws/aws-sdk-go-v2/service/lambda/types"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
)

// --- F2: an earlier failed update does not block a deploy --------------------------

func TestAFunctionWhoseEarlierUpdateFailedIsDeployedTo(t *testing.T) {
	f := newFixture(t)
	f.aws.lastUpdate = lambdatypes.LastUpdateStatusFailed // somebody's update ended Failed
	out := f.run()
	f.want(out, "succeeded")
	if len(f.aws.updates) != 1 {
		t.Errorf("updates = %d, want the deploy to be sent", len(f.aws.updates))
	}
}

// Takeover: update intended, no answer, not applied, the function still Failed from before.
func TestATakeoverSendsTheUpdateAgainWhenTheFunctionStillShowsAnEarlierFailure(t *testing.T) {
	f := newFixture(t)
	f.aws.lastUpdate = lambdatypes.LastUpdateStatusFailed
	f.aws.before["lambda:UpdateFunctionCode"] = []error{errDropped}
	f.want(f.run(), "unknown")
	f.env.Attempt = 2
	f.want(f.run(), "succeeded")
	if len(f.aws.updates) != 1 {
		t.Errorf("updates = %d", len(f.aws.updates))
	}
}

// Takeover: this leg's own update is recorded and ended Failed while the runner was away.
func TestATakeoverAfterTheLegsOwnUpdateFailedEndsFailedWithoutSendingAgain(t *testing.T) {
	f := newFixture(t)
	f.aws.settleReads = 4
	f.aws.updateFails = true
	ctx, cancel := context.WithCancel(context.Background())
	f.ctx = ctx
	f.aws.onRead = func(l *fakeLambda) {
		if l.reads >= 1 {
			cancel()
		}
	}
	f.want(f.run(), "unknown")
	f.aws.onRead = nil
	f.ctx = context.Background()
	f.env.Attempt = 2
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "the update of function") || len(f.aws.updates) != 1 {
		t.Errorf("%q, updates %d", out.FailureShort, len(f.aws.updates))
	}
}

func TestAnUpdateThatKeepsCollidingIsAskedAgainUntilTheTimeoutAndNeverCountedAsApplied(t *testing.T) {
	f := newFixture(t)
	f.timeout = 20 * time.Second
	for range 30 {
		f.aws.before["lambda:UpdateFunctionCode"] = append(f.aws.before["lambda:UpdateFunctionCode"], refusal(409, "ResourceConflictException"))
	}
	out := f.run()
	f.want(out, "failed")
	if f.aws.called("lambda:UpdateFunctionCode") < 3 || f.aws.called("lambda:PublishVersion") != 0 || !strings.Contains(out.FailureShort, "ResourceConflictException") {
		t.Errorf("update calls %d, publish %d, %q", f.aws.called("lambda:UpdateFunctionCode"), f.aws.called("lambda:PublishVersion"), out.FailureShort)
	}
}

func TestAnUpdateStartedByAnotherWhileThisOneWaitsIsWaitedForNotOverwritten(t *testing.T) {
	f := newFixture(t)
	f.aws.lastUpdate = lambdatypes.LastUpdateStatusInProgress
	f.aws.pendingSHA = "theirs="
	f.aws.settleReads = 2
	f.want(f.run(), "succeeded")
	if f.aws.called("lambda:UpdateFunctionCode") != 1 {
		t.Errorf("update calls = %d", f.aws.called("lambda:UpdateFunctionCode"))
	}
}

// --- F4: weighted aliases and the alias's revision --------------------------------------

const splitMessage = `alias "live" of function "orders-handler-prod" splits traffic between versions; lambda-deploy cannot move it`

func TestAnAliasThatSplitsTrafficIsNotMovedAndNothingIsChanged(t *testing.T) {
	f := newFixture(t)
	f.aws.routing["live"] = map[string]float64{"6": 0.1}
	out := f.run()
	f.want(out, "failed")
	if out.FailureShort != splitMessage || len(f.aws.updates) != 0 {
		t.Errorf("%q, updates %d", out.FailureShort, len(f.aws.updates))
	}
}

// Takeover or straight path: the split appears after the code was updated.
func TestAnAliasThatBecomesSplitBeforeTheMoveIsNotMoved(t *testing.T) {
	f := newFixture(t)
	f.aws.onGetAlias = func(l *fakeLambda, n int) {
		if n == 2 { // the read that moveAlias makes
			l.mu.Lock()
			l.routing["live"] = map[string]float64{"6": 0.5}
			l.mu.Unlock()
		}
	}
	out := f.run()
	f.want(out, "failed")
	if out.FailureShort != splitMessage || f.aws.called("lambda:UpdateAlias") != 0 || f.aws.aliases["live"] != "7" {
		t.Errorf("%q, UpdateAlias %d, alias %s", out.FailureShort, f.aws.called("lambda:UpdateAlias"), f.aws.aliases["live"])
	}
}

func TestTheAliasIsMovedWithTheRevisionItWasReadAt(t *testing.T) {
	f := newFixture(t)
	f.aws.aliasRevision["live"] = 3
	f.want(f.run(), "succeeded")
	if len(f.aws.aliasInputs) != 1 || aws.ToString(f.aws.aliasInputs[0].RevisionId) != "rev-3" {
		t.Errorf("UpdateAlias inputs = %+v", f.aws.aliasInputs)
	}
}

func TestAnAliasMovedBySomeoneBetweenTheReadAndTheCallIsRefusedAndTheLegEndsFailed(t *testing.T) {
	f := newFixture(t)
	f.aws.onUpdateAlias = func(l *fakeLambda) { l.setAlias("live", "99") }
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, `alias "live"`) || !strings.Contains(out.FailureShort, "left as it is") || f.aws.aliases["live"] != "99" {
		t.Errorf("%q, alias %s", out.FailureShort, f.aws.aliases["live"])
	}
}

// Takeover: the first attempt's call was not applied; the revision changed meanwhile without the version changing.
func TestATakeoverMovesTheAliasWithAFreshRevision(t *testing.T) {
	f := newFixture(t)
	f.aws.before["lambda:UpdateAlias"] = []error{errDropped}
	f.want(f.run(), "unknown")
	f.aws.mu.Lock()
	f.aws.aliasRevision["live"] += 5 // somebody edited the alias's description
	f.aws.mu.Unlock()
	f.env.Attempt = 2
	f.want(f.run(), "succeeded")
	last := f.aws.aliasInputs[len(f.aws.aliasInputs)-1]
	if aws.ToString(last.RevisionId) != "rev-5" {
		t.Errorf("revision sent = %s, want rev-5", aws.ToString(last.RevisionId))
	}
}

// --- F5: a cancel stops every later change ---------------------------------------------

func cancelAfter(f *fixture, op string) {
	f.env.AfterDo = func(e *runnertest.Env) {
		for _, o := range e.OpsSnapshot() {
			if o.Name == op && o.State == "done" {
				e.SetCancel(true)
			}
		}
	}
}

func TestACancelAfterTheCodeUpdateStopsBeforeThePublish(t *testing.T) {
	f := newFixture(t)
	cancelAfter(f, OpUpdateCode)
	out := f.run()
	f.want(out, "cancelled")
	const want = "the function's code was updated; no version was published and the alias was not moved"
	if out.FailureShort != want || f.aws.called("lambda:PublishVersion") != 0 || f.aws.called("lambda:UpdateAlias") != 0 || !strings.Contains(f.log(), want) {
		t.Errorf("%q, publish %d, alias %d\n%s", out.FailureShort, f.aws.called("lambda:PublishVersion"), f.aws.called("lambda:UpdateAlias"), f.log())
	}
}

func TestACancelAfterThePublishStopsBeforeTheAliasMove(t *testing.T) {
	f := newFixture(t)
	cancelAfter(f, OpPublishVersion)
	out := f.run()
	f.want(out, "cancelled")
	if !strings.Contains(out.FailureShort, "was published; the alias was not moved") || f.aws.called("lambda:UpdateAlias") != 0 || f.aws.aliases["live"] != "7" {
		t.Errorf("%q, alias %s", out.FailureShort, f.aws.aliases["live"])
	}
}

// Takeover: the update was applied and unanswered, and the cancel comes with the second attempt.
func TestATakeoverThatIsCancelledStopsBeforeThePublish(t *testing.T) {
	f := newFixture(t)
	f.aws.after["lambda:UpdateFunctionCode"] = []error{errDropped}
	f.want(f.run(), "unknown")
	f.env.Cancel = true
	f.env.Attempt = 2
	out := f.run()
	f.want(out, "cancelled")
	if !strings.Contains(out.FailureShort, "code was updated") || f.aws.called("lambda:PublishVersion") != 0 || len(f.aws.updates) != 1 {
		t.Errorf("%q, publish %d, updates %d", out.FailureShort, f.aws.called("lambda:PublishVersion"), len(f.aws.updates))
	}
}

// Takeover: an alias move that did go through is not undone or ignored by a cancel; nothing new is begun.
func TestATakeoverThatIsCancelledStillRecognisesAnAliasMoveThatWentThrough(t *testing.T) {
	f := newFixture(t)
	f.aws.after["lambda:UpdateAlias"] = []error{errDropped}
	f.want(f.run(), "unknown")
	f.env.Cancel = true
	f.env.Attempt = 2
	f.want(f.run(), "succeeded")
	if f.aws.called("lambda:UpdateAlias") != 1 {
		t.Errorf("UpdateAlias calls = %d", f.aws.called("lambda:UpdateAlias"))
	}
}

// Takeover: an alias move that did not go through is not made after a cancel.
func TestATakeoverThatIsCancelledDoesNotMakeAnAliasMoveThatDidNotGoThrough(t *testing.T) {
	f := newFixture(t)
	f.aws.before["lambda:UpdateAlias"] = []error{errDropped}
	f.want(f.run(), "unknown")
	f.env.Cancel = true
	f.env.Attempt = 2
	out := f.run()
	f.want(out, "cancelled")
	if f.aws.called("lambda:UpdateAlias") != 1 || f.aws.aliases["live"] != "7" || !strings.Contains(out.FailureShort, "the alias was not moved") {
		t.Errorf("%q, UpdateAlias %d, alias %s", out.FailureShort, f.aws.called("lambda:UpdateAlias"), f.aws.aliases["live"])
	}
}

// --- F6: a package AWS rejects ends failed, and nothing is sent twice ---------------------

func TestAPackageAWSDefinitelyRejectsEndsFailedWhateverTheStatus(t *testing.T) {
	cases := []struct {
		status int
		code   string
	}{
		{502, "InvalidZipFileException"}, {400, "InvalidParameterValueException"}, {400, "CodeStorageExceededException"},
		{413, "RequestTooLargeException"}, {404, "CodeSigningConfigNotFoundException"}, {500, "InvalidParameterValueException"},
	}
	for _, c := range cases {
		t.Run(c.code, func(t *testing.T) {
			f := newFixture(t)
			f.aws.before["lambda:UpdateFunctionCode"] = []error{refusal(c.status, c.code)}
			out := f.run()
			f.want(out, "failed")
			f.noRawAWSText(out)
			if !strings.Contains(out.FailureShort, c.code+" on lambda:UpdateFunctionCode") || f.aws.called("lambda:UpdateFunctionCode") != 1 {
				t.Errorf("%q, calls %d", out.FailureShort, f.aws.called("lambda:UpdateFunctionCode"))
			}
		})
	}
}

func TestAServerErrorWithoutAKnownRejectionCodeStaysUnknown(t *testing.T) {
	f := newFixture(t)
	f.aws.before["lambda:UpdateFunctionCode"] = []error{refusal(502, "ServiceException")}
	f.want(f.run(), "unknown")
}

func TestEveryChangeAsksTheSDKToMakeTheCallOnce(t *testing.T) {
	f := newFixture(t)
	f.want(f.run(), "succeeded")
	for _, op := range []string{"lambda:UpdateFunctionCode", "lambda:PublishVersion", "lambda:UpdateAlias"} {
		if !f.aws.singleAttempt[op] {
			t.Errorf("%s may be sent again by the SDK", op)
		}
	}
}

type countingHTTP struct{ requests atomic.Int32 }

func (c *countingHTTP) Do(req *http.Request) (*http.Response, error) {
	c.requests.Add(1)
	if req.Body != nil {
		_, _ = io.Copy(io.Discard, req.Body)
	}
	return &http.Response{StatusCode: 502, Header: http.Header{"X-Amzn-Errortype": {"InvalidZipFileException"}}, Body: io.NopCloser(strings.NewReader(`{"Message":"x"}`)), Request: req}, nil
}

func TestTheSingleAttemptOptionStopsTheSDKFromResendingAnUpload(t *testing.T) {
	transport := &countingHTTP{}
	cfg, err := awsx.Config(context.Background(), "eu-west-1", credentials.NewStaticCredentialsProvider("AKIATEST", "secret", ""), awsx.Options{})
	if err != nil {
		t.Fatal(err)
	}
	cfg.HTTPClient = transport
	client := NewClients(cfg, awsx.Options{}).Lambda
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	_, err = client.UpdateFunctionCode(ctx, &lambda.UpdateFunctionCodeInput{FunctionName: aws.String("f"), ZipFile: []byte("x")}, singleAttempt)
	if err == nil || transport.requests.Load() != 1 {
		t.Fatalf("err %v, requests %d, want one request", err, transport.requests.Load())
	}
}

func TestAWorkspaceFileThatIsNotAZipIsRefusedBeforeAnyCall(t *testing.T) {
	f := newFixture(t)
	if _, err := f.workspace().WriteFile(context.Background(), "src/handler.js", strings.NewReader("exports.handler = 1")); err != nil {
		t.Fatal(err)
	}
	f.path = "src/handler.js"
	f.pinWorkspace("src/handler.js")
	f.plan.From = "src/handler.js"
	out := f.run()
	f.want(out, "failed")
	if out.FailureShort != `from "src/handler.js" is a file, not a folder or a .zip` || len(f.aws.calls) != 0 {
		t.Errorf("%q, calls %v", out.FailureShort, f.aws.calls)
	}
}

// --- F7: the version's description -----------------------------------------------------

func TestTheVersionDescriptionNamesTheRunTheLegAndTheVersion(t *testing.T) {
	f := newFixture(t)
	f.version = "1.4.2"
	f.want(f.run(), "succeeded")
	if got := f.published(); len(got) != 1 || got[0].description != "yumdrake run 77 leg 901, 1.4.2" {
		t.Errorf("published = %+v", got)
	}
}

func TestAnUnansweredPublishIsNotConfusedWithAnotherLegWhoseNumberStartsTheSame(t *testing.T) {
	f := newFixture(t)
	f.version = "1.4.2"
	f.aws.versions = append(f.aws.versions, fakeVersion{"20", "yumdrake run 77 leg 9010, 1.4.2", "oldsha="})
	f.aws.after["lambda:PublishVersion"] = []error{errDropped}
	f.want(f.run(), "unknown")
	f.env.Attempt = 2
	out := f.run()
	f.want(out, "succeeded")
	if f.aws.called("lambda:PublishVersion") != 1 || f.result(out).Version == "20" {
		t.Errorf("PublishVersion %d, result %+v", f.aws.called("lambda:PublishVersion"), f.result(out))
	}
}

// --- F10: the function holds what was planned --------------------------------------------

func TestAFunctionThatHoldsAnotherImageThanPlannedAfterTheUpdateStopsBeforePublishing(t *testing.T) {
	f := newFixture(t)
	f.useImage()
	f.aws.settleURI = "111122223333.dkr.ecr.eu-west-1.amazonaws.com/orders@sha256:other"
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "another image") || f.aws.called("lambda:PublishVersion") != 0 {
		t.Errorf("%q, publish %d", out.FailureShort, f.aws.called("lambda:PublishVersion"))
	}
}

func TestAnUnversionedS3ObjectThatChangesBeforeTheUpdateIsNotUploaded(t *testing.T) {
	f := newFixture(t)
	f.useObject("zip bytes")
	f.aws.onRead = func(l *fakeLambda) {
		if l.called0Unlocked("lambda:GetFunction") == 1 { // after the first read, before the update
			f.s3.put("builds", "orders/1.zip", []byte("replaced meanwhile"))
		}
	}
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "changed since planning") || len(f.aws.updates) != 0 {
		t.Errorf("%q, updates %d", out.FailureShort, len(f.aws.updates))
	}
}

// --- F12: the version a publish returns when nothing changed -------------------------------

func TestAPublishThatGivesBackTheExistingVersionIsHandled(t *testing.T) {
	f := newFixture(t)
	f.aws.codeSHA = zipHash(t, folderFiles) // the function holds the package already
	f.aws.versions[2].sha = f.aws.codeSHA   // and version 7 is that code
	out := f.run()
	f.want(out, "succeeded")
	if res := f.result(out); res.Version != "7" || len(f.published()) != 0 || f.aws.aliases["live"] != "7" || f.aws.called("lambda:UpdateAlias") != 0 {
		t.Errorf("result %+v, published %+v, alias %s", res, f.published(), f.aws.aliases["live"])
	}
}
