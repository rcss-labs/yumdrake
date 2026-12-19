package lambdadeploy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
	lambdatypes "github.com/aws/aws-sdk-go-v2/service/lambda/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/rcss-labs/yumdrake/internal/workspace"
)

var t0 = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

// fakeClock is virtual time: Sleep moves it forward.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
	return nil
}

// refusal is an HTTP answer with a status and a code.
func refusal(status int, code string) error {
	return &awshttp.ResponseError{RequestID: "req-" + code, ResponseError: &smithyhttp.ResponseError{
		Response: &smithyhttp.Response{Response: &http.Response{StatusCode: status}},
		Err:      &smithy.GenericAPIError{Code: code, Message: "secret detail"},
	}}
}

var errDropped = errors.New("connection reset by peer")

// fakeVersion is one published version.
type fakeVersion struct{ number, description, sha string }

// fakeLambda is one function with its versions and aliases. An update takes
// settleReads reads of the function to finish.
type fakeLambda struct {
	mu          sync.Mutex
	packageType lambdatypes.PackageType
	codeSHA     string
	imageURI    string
	state       lambdatypes.State
	lastUpdate  lambdatypes.LastUpdateStatus
	aliases     map[string]string
	versions    []fakeVersion

	settleReads int // reads an update takes to settle
	reads       int // reads since the update was made
	pendingSHA  string
	pendingURI  string
	updateFails bool // the update settles as Failed

	notFoundReads int // the next n reads of the function say it does not exist
	calls         []string
	updates       []*lambda.UpdateFunctionCodeInput
	// failures to inject, per operation, popped one per call
	before map[string][]error // the call fails and nothing is applied
	after  map[string][]error // the call is applied and then fails
	onRead func(f *fakeLambda)

	// aliasRevision is what GetAlias reports as the alias's RevisionId; every
	// move of the alias changes it, and UpdateAlias refuses a stale one.
	aliasRevision map[string]int
	// routing is the additional version weights of an alias (a split of traffic).
	routing map[string]map[string]float64
	// onGetAlias runs before GetAlias answers; n counts the calls so far.
	onGetAlias func(f *fakeLambda, n int)
	// onUpdateAlias runs before UpdateAlias acts, to move the alias in between.
	onUpdateAlias func(f *fakeLambda)
	aliasInputs   []*lambda.UpdateAliasInput
	publishInputs []*lambda.PublishVersionInput
	// singleAttempt records, per operation, whether the leg asked the SDK to make the call once.
	singleAttempt map[string]bool
	// settleURI, when set, is the image the function holds once an update settles.
	settleURI string
	// settleSHA, when set, is the code the function holds once an update settles:
	// another deployer's update overtook this one.
	settleSHA string
	// onPublish runs before PublishVersion acts, to change the code in between.
	onPublish func(f *fakeLambda)
	// onList runs before ListVersionsByFunction answers.
	onList func(f *fakeLambda)
	// answerSHA, when set, is the CodeSha256 the update's answer names instead
	// of the hash later reads report; answerWithoutSHA leaves it out.
	answerSHA        string
	answerWithoutSHA bool
}

// putOtherCode is another deployer updating the function: its code (and image) change.
func (f *fakeLambda) putOtherCode(sha, imageURI string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.codeSHA, f.imageURI, f.lastUpdate, f.reads = sha, imageURI, lambdatypes.LastUpdateStatusSuccessful, 0
}

func (f *fakeLambda) called0Unlocked(op string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.called0(op)
}

// setAlias moves an alias as somebody else would: its revision changes.
func (f *fakeLambda) setAlias(name, version string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.aliases[name] = version
	f.aliasRevision[name]++
}

// singleAttemptOf says whether the call options make the SDK try once.
func singleAttemptOf(optFns []func(*lambda.Options)) bool {
	var o lambda.Options
	for _, fn := range optFns {
		fn(&o)
	}
	_, nop := o.Retryer.(aws.NopRetryer)
	return nop
}

func (f *fakeLambda) noteOptions(op string, optFns []func(*lambda.Options)) {
	if f.singleAttempt == nil {
		f.singleAttempt = map[string]bool{}
	}
	f.singleAttempt[op] = singleAttemptOf(optFns)
}

func newFakeLambda() *fakeLambda {
	return &fakeLambda{
		packageType: lambdatypes.PackageTypeZip, codeSHA: "oldsha=", state: lambdatypes.StateActive, lastUpdate: lambdatypes.LastUpdateStatusSuccessful,
		aliases: map[string]string{"live": "7"}, versions: []fakeVersion{{"$LATEST", "", "oldsha="}, {"6", "", "olderSha="}, {"7", "", "oldsha="}},
		before: map[string][]error{}, after: map[string][]error{},
		aliasRevision: map[string]int{}, routing: map[string]map[string]float64{},
	}
}

func (f *fakeLambda) called(op string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == op {
			n++
		}
	}
	return n
}

// inject pops the next failure of the list for op.
func (f *fakeLambda) inject(list map[string][]error, op string) error {
	if len(list[op]) == 0 {
		return nil
	}
	err := list[op][0]
	list[op] = list[op][1:]
	return err
}

func (f *fakeLambda) GetFunction(_ context.Context, in *lambda.GetFunctionInput, _ ...func(*lambda.Options)) (*lambda.GetFunctionOutput, error) {
	f.mu.Lock()
	f.calls = append(f.calls, "lambda:GetFunction")
	hook := f.onRead
	f.mu.Unlock()
	if hook != nil {
		hook(f)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.notFoundReads > 0 {
		f.notFoundReads--
		return nil, &lambdatypes.ResourceNotFoundException{Message: aws.String("secret detail")}
	}
	if f.lastUpdate == lambdatypes.LastUpdateStatusInProgress {
		f.reads++
		if f.reads >= f.settleReads && f.settleReads >= 0 {
			if f.updateFails {
				f.lastUpdate = lambdatypes.LastUpdateStatusFailed
			} else {
				f.lastUpdate, f.codeSHA, f.imageURI = lambdatypes.LastUpdateStatusSuccessful, f.pendingSHA, f.pendingURI
				if f.settleURI != "" {
					f.imageURI = f.settleURI
				}
				if f.settleSHA != "" {
					f.codeSHA = f.settleSHA
				}
			}
		}
	}
	config := &lambdatypes.FunctionConfiguration{
		FunctionName: in.FunctionName, PackageType: f.packageType, CodeSha256: aws.String(f.codeSHA),
		State: f.state, LastUpdateStatus: f.lastUpdate,
	}
	if f.lastUpdate == lambdatypes.LastUpdateStatusFailed {
		config.LastUpdateStatusReasonCode = lambdatypes.LastUpdateStatusReasonCodeInvalidImage
		config.LastUpdateStatusReason = aws.String("secret detail")
	}
	return &lambda.GetFunctionOutput{Configuration: config, Code: &lambdatypes.FunctionCodeLocation{ResolvedImageUri: aws.String(f.imageURI)}}, nil
}

func (f *fakeLambda) UpdateFunctionCode(_ context.Context, in *lambda.UpdateFunctionCodeInput, optFns ...func(*lambda.Options)) (*lambda.UpdateFunctionCodeOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "lambda:UpdateFunctionCode")
	f.noteOptions("lambda:UpdateFunctionCode", optFns)
	if err := f.inject(f.before, "lambda:UpdateFunctionCode"); err != nil {
		return nil, err
	}
	if f.lastUpdate == lambdatypes.LastUpdateStatusInProgress {
		return nil, refusal(409, "ResourceConflictException") // an update is under way
	}
	f.updates = append(f.updates, in)
	f.lastUpdate, f.reads = lambdatypes.LastUpdateStatusInProgress, 0
	switch {
	case in.ZipFile != nil:
		f.pendingSHA, f.pendingURI = codeSHA256(in.ZipFile), ""
	case in.ImageUri != nil:
		f.pendingSHA, f.pendingURI = "imagesha=", aws.ToString(in.ImageUri)
	default:
		f.pendingSHA, f.pendingURI = "s3sha="+aws.ToString(in.S3Key), ""
	}
	if err := f.inject(f.after, "lambda:UpdateFunctionCode"); err != nil {
		return nil, err
	}
	// The answer names the hash of the code sent, unless a test says otherwise.
	answer := &lambda.UpdateFunctionCodeOutput{CodeSha256: aws.String(f.pendingSHA), LastUpdateStatus: lambdatypes.LastUpdateStatusInProgress}
	switch {
	case f.answerWithoutSHA:
		answer.CodeSha256 = nil
	case f.answerSHA != "":
		answer.CodeSha256 = aws.String(f.answerSHA)
	}
	return answer, nil
}

func (f *fakeLambda) PublishVersion(_ context.Context, in *lambda.PublishVersionInput, optFns ...func(*lambda.Options)) (*lambda.PublishVersionOutput, error) {
	f.mu.Lock()
	f.calls = append(f.calls, "lambda:PublishVersion")
	f.noteOptions("lambda:PublishVersion", optFns)
	f.publishInputs = append(f.publishInputs, in)
	hook := f.onPublish
	f.mu.Unlock()
	if hook != nil {
		hook(f)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.inject(f.before, "lambda:PublishVersion"); err != nil {
		return nil, err
	}
	if in.CodeSha256 != nil && aws.ToString(in.CodeSha256) != f.codeSHA {
		// Lambda refuses a publish whose CodeSha256 is not the code of $LATEST.
		return nil, refusal(400, "InvalidParameterValueException")
	}
	// As the real service does: code and configuration unchanged since the last
	// published version give that version back, with its own description.
	if last := f.versions[len(f.versions)-1]; len(f.versions) > 1 && last.number != "$LATEST" && last.sha == f.codeSHA {
		if err := f.inject(f.after, "lambda:PublishVersion"); err != nil {
			return nil, err
		}
		return &lambda.PublishVersionOutput{Version: aws.String(last.number)}, nil
	}
	number := fmt.Sprint(len(f.versions) - 1 + 6)
	f.versions = append(f.versions, fakeVersion{number, aws.ToString(in.Description), f.codeSHA})
	if err := f.inject(f.after, "lambda:PublishVersion"); err != nil {
		return nil, err
	}
	return &lambda.PublishVersionOutput{Version: aws.String(number)}, nil
}

func (f *fakeLambda) ListVersionsByFunction(_ context.Context, _ *lambda.ListVersionsByFunctionInput, _ ...func(*lambda.Options)) (*lambda.ListVersionsByFunctionOutput, error) {
	f.mu.Lock()
	hook := f.onList
	f.mu.Unlock()
	if hook != nil {
		hook(f)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "lambda:ListVersionsByFunction")
	out := &lambda.ListVersionsByFunctionOutput{}
	for _, v := range f.versions {
		out.Versions = append(out.Versions, lambdatypes.FunctionConfiguration{Version: aws.String(v.number), Description: aws.String(v.description), CodeSha256: aws.String(v.sha)})
	}
	return out, nil
}

func (f *fakeLambda) GetAlias(_ context.Context, in *lambda.GetAliasInput, _ ...func(*lambda.Options)) (*lambda.GetAliasOutput, error) {
	f.mu.Lock()
	f.calls = append(f.calls, "lambda:GetAlias")
	n := f.called0("lambda:GetAlias")
	hook := f.onGetAlias
	f.mu.Unlock()
	if hook != nil {
		hook(f, n)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.inject(f.before, "lambda:GetAlias"); err != nil {
		return nil, err
	}
	version, ok := f.aliases[aws.ToString(in.Name)]
	if !ok {
		return nil, &lambdatypes.ResourceNotFoundException{Message: aws.String("secret detail")}
	}
	out := &lambda.GetAliasOutput{Name: in.Name, FunctionVersion: aws.String(version), RevisionId: aws.String(fmt.Sprint("rev-", f.aliasRevision[aws.ToString(in.Name)]))}
	if weights := f.routing[aws.ToString(in.Name)]; len(weights) > 0 {
		out.RoutingConfig = &lambdatypes.AliasRoutingConfiguration{AdditionalVersionWeights: weights}
	}
	return out, nil
}

// called0 counts calls of op without taking the lock.
func (f *fakeLambda) called0(op string) int {
	n := 0
	for _, c := range f.calls {
		if c == op {
			n++
		}
	}
	return n
}

func (f *fakeLambda) UpdateAlias(_ context.Context, in *lambda.UpdateAliasInput, optFns ...func(*lambda.Options)) (*lambda.UpdateAliasOutput, error) {
	f.mu.Lock()
	f.calls = append(f.calls, "lambda:UpdateAlias")
	f.noteOptions("lambda:UpdateAlias", optFns)
	f.aliasInputs = append(f.aliasInputs, in)
	hook := f.onUpdateAlias
	f.mu.Unlock()
	if hook != nil {
		hook(f)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.inject(f.before, "lambda:UpdateAlias"); err != nil {
		return nil, err
	}
	name := aws.ToString(in.Name)
	if in.RevisionId != nil && aws.ToString(in.RevisionId) != fmt.Sprint("rev-", f.aliasRevision[name]) {
		return nil, refusal(412, "PreconditionFailedException") // the alias changed since it was read
	}
	f.aliasRevision[name]++
	if in.FunctionVersion != nil {
		f.aliases[name] = aws.ToString(in.FunctionVersion)
	}
	if in.RoutingConfig != nil { // an empty map clears the split, as in AWS
		if len(in.RoutingConfig.AdditionalVersionWeights) == 0 {
			delete(f.routing, name)
		} else {
			f.routing[name] = maps.Clone(in.RoutingConfig.AdditionalVersionWeights)
		}
	}
	if err := f.inject(f.after, "lambda:UpdateAlias"); err != nil {
		return nil, err
	}
	return &lambda.UpdateAliasOutput{}, nil
}

func (f *fakeLambda) GetFunctionConfiguration(context.Context, *lambda.GetFunctionConfigurationInput, ...func(*lambda.Options)) (*lambda.GetFunctionConfigurationOutput, error) {
	return nil, errors.New("not used")
}

func (f *fakeLambda) Invoke(context.Context, *lambda.InvokeInput, ...func(*lambda.Options)) (*lambda.InvokeOutput, error) {
	return nil, errors.New("not used")
}

// fakeS3 is an S3 of objects held in memory: the workspace's and the package's.
type fakeS3 struct {
	workspace.S3 // the calls a test does not use panic
	mu           sync.Mutex
	objects      map[string][]byte
	versions     map[string]string // "bucket/key" -> version id
}

func newFakeS3() *fakeS3 { return &fakeS3{objects: map[string][]byte{}, versions: map[string]string{}} }

func etagOf(data []byte) string {
	sum := sha256.Sum256(data)
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

func (s *fakeS3) put(bucket, key string, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.objects[bucket+"/"+key] = data
}

func (s *fakeS3) PutObject(_ context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	data, err := io.ReadAll(in.Body)
	if err != nil {
		return nil, err
	}
	s.put(aws.ToString(in.Bucket), aws.ToString(in.Key), data)
	return &s3.PutObjectOutput{ETag: aws.String(etagOf(data))}, nil
}

func (s *fakeS3) DeleteObjects(_ context.Context, in *s3.DeleteObjectsInput, _ ...func(*s3.Options)) (*s3.DeleteObjectsOutput, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range in.Delete.Objects {
		delete(s.objects, aws.ToString(in.Bucket)+"/"+aws.ToString(id.Key))
	}
	return &s3.DeleteObjectsOutput{}, nil
}

func (s *fakeS3) HeadObject(_ context.Context, in *s3.HeadObjectInput, _ ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, ok := s.objects[aws.ToString(in.Bucket)+"/"+aws.ToString(in.Key)]
	if !ok {
		return nil, &s3types.NotFound{}
	}
	return &s3.HeadObjectOutput{ETag: aws.String(etagOf(data)), ContentLength: aws.Int64(int64(len(data))), VersionId: aws.String(s.versions[aws.ToString(in.Bucket)+"/"+aws.ToString(in.Key)])}, nil
}

func (s *fakeS3) GetObject(_ context.Context, in *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, ok := s.objects[aws.ToString(in.Bucket)+"/"+aws.ToString(in.Key)]
	if !ok {
		return nil, &s3types.NoSuchKey{}
	}
	if in.IfMatch != nil && aws.ToString(in.IfMatch) != etagOf(data) {
		return nil, refusal(412, "PreconditionFailed")
	}
	return &s3.GetObjectOutput{Body: io.NopCloser(bytes.NewReader(data)), ContentLength: aws.Int64(int64(len(data)))}, nil
}
