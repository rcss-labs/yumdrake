package runcode

import (
	"bytes"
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
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	cwtypes "github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/rcss-labs/yumdrake/internal/config"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/workspace"
)

// ---- clock ----

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
	return nil
}

// ---- S3 ----

type object struct {
	data []byte
	kms  bool
	mod  int // when it was written: later writes have higher numbers
}

type memStore struct {
	mu      sync.Mutex
	objects map[string]object
	copies  int
	writes  int
	// written keeps every object that was ever stored, deleted or not.
	written map[string][]byte
	deleted []string
	// onCopy, when set, runs before every CopyObject, with the source key.
	onCopy func(m *memStore, fromKey string)
	// afterCopy, when set, runs after a CopyObject has written its destination.
	afterCopy func(m *memStore, toKey string)
	// failDelete, when set, is asked before each DeleteObjects; an error fails it.
	failDelete func() error
}

func newMemStore() *memStore { return &memStore{objects: map[string]object{}} }

func (m *memStore) set(key string, data []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.writes++
	if m.written == nil {
		m.written = map[string][]byte{}
	}
	m.written[key] = data
	m.objects[key] = object{data: data, mod: m.writes}
}

func (m *memStore) get(key string) ([]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.objects[key]
	return o.data, ok
}

// etagOf is a stand-in for S3's content hash: equal content, equal ETag.
func etagOf(data []byte) string {
	sum := sha256.Sum256(data)
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

func (m *memStore) GetObject(_ context.Context, in *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	o, ok := m.get(aws.ToString(in.Key))
	if !ok {
		return nil, &s3types.NoSuchKey{}
	}
	return &s3.GetObjectOutput{Body: io.NopCloser(bytes.NewReader(o)), ContentLength: aws.Int64(int64(len(o)))}, nil
}

func (m *memStore) PutObject(_ context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	data, _ := io.ReadAll(in.Body)
	m.set(aws.ToString(in.Key), data)
	return &s3.PutObjectOutput{}, nil
}

func (m *memStore) HeadObject(_ context.Context, in *s3.HeadObjectInput, _ ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.objects[aws.ToString(in.Key)]
	if !ok {
		return nil, &s3types.NotFound{}
	}
	out := &s3.HeadObjectOutput{
		ContentLength: aws.Int64(int64(len(o.data))), ETag: aws.String(etagOf(o.data)),
		LastModified: aws.Time(time.Unix(1_700_000_000+int64(o.mod), 0)),
	}
	if o.kms {
		out.ServerSideEncryption = s3types.ServerSideEncryptionAwsKms
	}
	return out, nil
}

func (m *memStore) ListObjectsV2(_ context.Context, in *s3.ListObjectsV2Input, _ ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var keys []string
	for k := range m.objects {
		if strings.HasPrefix(k, aws.ToString(in.Prefix)) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	out := &s3.ListObjectsV2Output{}
	for _, k := range keys {
		out.Contents = append(out.Contents, s3types.Object{Key: aws.String(k), Size: aws.Int64(int64(len(m.objects[k].data)))})
	}
	return out, nil
}

func (m *memStore) DeleteObjects(_ context.Context, in *s3.DeleteObjectsInput, _ ...func(*s3.Options)) (*s3.DeleteObjectsOutput, error) {
	if m.failDelete != nil {
		if err := m.failDelete(); err != nil {
			return nil, err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, id := range in.Delete.Objects {
		delete(m.objects, aws.ToString(id.Key))
		m.deleted = append(m.deleted, aws.ToString(id.Key))
	}
	return &s3.DeleteObjectsOutput{}, nil
}

func (m *memStore) CopyObject(_ context.Context, in *s3.CopyObjectInput, _ ...func(*s3.Options)) (*s3.CopyObjectOutput, error) {
	source := aws.ToString(in.CopySource)
	_, key, _ := strings.Cut(source, "/")
	key, _, _ = strings.Cut(key, "?versionId=")
	key, _ = url.PathUnescape(key)
	if m.onCopy != nil {
		m.onCopy(m, key)
	}
	data, ok := m.get(key)
	if !ok {
		return nil, &s3types.NoSuchKey{}
	}
	if match := aws.ToString(in.CopySourceIfMatch); match != "" && match != etagOf(data) {
		return nil, refusal(412, "PreconditionFailed")
	}
	m.mu.Lock()
	m.copies++
	m.mu.Unlock()
	m.set(aws.ToString(in.Key), data)
	if m.afterCopy != nil {
		m.afterCopy(m, aws.ToString(in.Key))
	}
	return &s3.CopyObjectOutput{}, nil
}

var errNoMultipart = errors.New("the fake store has no multipart upload")

func (m *memStore) CreateMultipartUpload(context.Context, *s3.CreateMultipartUploadInput, ...func(*s3.Options)) (*s3.CreateMultipartUploadOutput, error) {
	return nil, errNoMultipart
}

func (m *memStore) UploadPart(context.Context, *s3.UploadPartInput, ...func(*s3.Options)) (*s3.UploadPartOutput, error) {
	return nil, errNoMultipart
}

func (m *memStore) CompleteMultipartUpload(context.Context, *s3.CompleteMultipartUploadInput, ...func(*s3.Options)) (*s3.CompleteMultipartUploadOutput, error) {
	return nil, errNoMultipart
}

func (m *memStore) AbortMultipartUpload(context.Context, *s3.AbortMultipartUploadInput, ...func(*s3.Options)) (*s3.AbortMultipartUploadOutput, error) {
	return nil, errNoMultipart
}

// ---- presigner ----

type fakePresign struct {
	mu      sync.Mutex
	n       int
	issued  []string
	life    time.Duration
	limited bool
	gets    []string
	// pinned is the identity each pinned link was signed for, by key.
	pinned  map[string]workspace.At
	puts    []string
	lastTTL time.Duration
	// refreshLife is the life of the credentials after RefreshCredentials; 0
	// means refreshing changes nothing. refreshes counts the calls.
	refreshLife time.Duration
	refreshes   int
	// ttls is the life each link was signed for, by key.
	ttls map[string]time.Duration
}

func (p *fakePresign) link(kind, bucket, key string, ttl time.Duration) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.n++
	p.lastTTL = ttl
	if p.ttls == nil {
		p.ttls = map[string]time.Duration{}
	}
	p.ttls[key] = ttl
	link := fmt.Sprintf("https://%s.s3.example.com/%s?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Expires=%d&X-Amz-Signature=sig%d", bucket, key, int(ttl.Seconds()), p.n)
	p.issued = append(p.issued, link)
	if kind == "get" {
		p.gets = append(p.gets, key)
	} else {
		p.puts = append(p.puts, key)
	}
	return link
}

func (p *fakePresign) Get(_ context.Context, bucket, key string, ttl time.Duration) (string, error) {
	return p.link("get", bucket, key, ttl), nil
}

// GetAt is a link for the object at the pinned identity: the version when there
// is one, else the ETag as a header the client must send.
func (p *fakePresign) GetAt(_ context.Context, bucket, key string, at workspace.At, ttl time.Duration) (Link, error) {
	link := p.link("get", bucket, key, ttl)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pinned == nil {
		p.pinned = map[string]workspace.At{}
	}
	p.pinned[key] = at
	if at.VersionID != "" {
		return Link{URL: link + "&versionId=" + at.VersionID}, nil
	}
	return Link{URL: link, Headers: map[string]string{"If-Match": at.ETag}}, nil
}

func (p *fakePresign) Put(_ context.Context, bucket, key string, ttl time.Duration) (string, error) {
	return p.link("put", bucket, key, ttl), nil
}

func (p *fakePresign) RefreshCredentials(context.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.refreshes++
	if p.refreshLife > 0 {
		p.life = p.refreshLife
	}
}

func (p *fakePresign) CredentialLife(context.Context) (time.Duration, bool, error) {
	return p.life, p.limited, nil
}

// ---- logs ----

type fakeLogs struct {
	mu     sync.Mutex
	events map[string][]string
	err    error
	calls  int
}

func (f *fakeLogs) add(stream string, lines ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.events == nil {
		f.events = map[string][]string{}
	}
	f.events[stream] = append(f.events[stream], lines...)
}

func (f *fakeLogs) GetLogEvents(_ context.Context, in *cloudwatchlogs.GetLogEventsInput, _ ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.GetLogEventsOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	lines, ok := f.events[aws.ToString(in.LogStreamName)]
	if !ok {
		return nil, &cwtypes.ResourceNotFoundException{}
	}
	start := 0
	if in.NextToken != nil {
		start, _ = strconv.Atoi(strings.TrimPrefix(*in.NextToken, "f/"))
	}
	limit := int(aws.ToInt32(in.Limit))
	end := min(start+limit, len(lines))
	out := &cloudwatchlogs.GetLogEventsOutput{NextForwardToken: aws.String("f/" + strconv.Itoa(end))}
	for _, line := range lines[start:end] {
		out.Events = append(out.Events, cwtypes.OutputLogEvent{Message: aws.String(line)})
	}
	return out, nil
}

// ---- ECS ----

// refusal is an HTTP answer with a status: 4xx is a definite refusal.
func refusal(status int, code string) error {
	return &awshttp.ResponseError{RequestID: "req-" + code, ResponseError: &smithyhttp.ResponseError{
		Response: &smithyhttp.Response{Response: &http.Response{StatusCode: status}},
		Err:      &smithy.GenericAPIError{Code: code, Message: "secret detail arn:aws:iam::1:role/x"},
	}}
}

var errDropped = errors.New("connection reset by peer")

// script says what one task does once it runs.
type script struct {
	polls           int // DescribeTasks calls until it stops; 0 means 2
	stopCode        ecstypes.TaskStopCode
	reason          string
	containerReason string
	exit            *int32
	produce         bool // an exit of 0 puts the kept entries in the workspace
	logs            []string
	// startFailure is ECS answering the RunTask with a failure and no task.
	startFailure string
	// dropReply makes RunTask start the task and then fail to answer.
	dropReply bool
	// refuse makes RunTask answer with an access error.
	refuse bool
	// lost makes RunTask fail to answer without having started anything.
	lost bool
}

func exitOf(n int32) *int32 { return &n }

type fakeTask struct {
	arn, startedBy string
	family         string
	describes      int
	polls          int
	script         script
	stopped        bool
	stopCode       ecstypes.TaskStopCode
	exit           *int32
}

type fakeECS struct {
	mu          sync.Mutex
	h           *harness
	scripts     []script
	tasks       []*fakeTask
	runCalls    []*ecs.RunTaskInput
	stopCalls   int
	defs        map[string]*ecstypes.TaskDefinition
	registered  int
	lastCommand string
	listErr     error
	ignoreStop  bool
	leakLinks   bool
	// onDescribe, when set, runs on every DescribeTasks of a known task.
	onDescribe func(t *fakeTask)
	// onRun, when set, runs at the start of every RunTask.
	onRun func()
	// listCalls are the ListTasks inputs, as they were when called.
	listCalls []ecs.ListTasksInput
	// forget makes DescribeTasks and ListTasks know no task at all.
	forget bool
	// logs is where the tasks of this ECS write their log; nil means the harness's.
	logs *fakeLogs
}

func (f *fakeECS) next() script {
	if len(f.scripts) == 0 {
		return script{produce: true, exit: exitOf(0), stopCode: ecstypes.TaskStopCodeEssentialContainerExited}
	}
	s := f.scripts[0]
	f.scripts = f.scripts[1:]
	return s
}

func (f *fakeECS) addTask(startedBy string, s script) *fakeTask {
	if f.leakLinks && len(f.h.presign.issued) > 0 {
		s.logs = append(s.logs, "fetching "+f.h.presign.issued[0]+" now", "X-Amz-Signature=abcdef trailing")
	}
	t := &fakeTask{arn: fmt.Sprintf("arn:aws:ecs:eu-west-1:111111111111:task/yd-builds/%032d", len(f.tasks)+1), startedBy: startedBy, script: s, polls: max(s.polls, 2)}
	f.tasks = append(f.tasks, t)
	logs := f.logs
	if logs == nil {
		logs = f.h.logs
	}
	logs.add("yumdrake/code/"+t.arn[strings.LastIndex(t.arn, "/")+1:], s.logs...)
	return t
}

func (f *fakeECS) RunTask(_ context.Context, in *ecs.RunTaskInput, _ ...func(*ecs.Options)) (*ecs.RunTaskOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runCalls = append(f.runCalls, in)
	if f.onRun != nil {
		f.onRun()
	}
	f.lastCommand = in.Overrides.ContainerOverrides[0].Command[0]
	s := f.next()
	if s.refuse {
		return nil, refusal(403, "AccessDeniedException")
	}
	if s.startFailure != "" {
		return &ecs.RunTaskOutput{Failures: []ecstypes.Failure{{Reason: aws.String(s.startFailure), Arn: aws.String("arn:aws:ecs:::container-instance/secret")}}}, nil
	}
	if s.lost {
		return nil, errDropped
	}
	t := f.addTask(aws.ToString(in.StartedBy), s)
	if arn := aws.ToString(in.TaskDefinition); strings.Contains(arn, "task-definition/") {
		t.family, _, _ = strings.Cut(arn[strings.Index(arn, "task-definition/")+len("task-definition/"):], ":")
	}
	if s.dropReply {
		return nil, errDropped
	}
	return &ecs.RunTaskOutput{Tasks: []ecstypes.Task{{TaskArn: aws.String(t.arn), StartedBy: in.StartedBy}}}, nil
}

func (f *fakeECS) view(t *fakeTask) ecstypes.Task {
	out := ecstypes.Task{TaskArn: aws.String(t.arn), StartedBy: aws.String(t.startedBy), LastStatus: aws.String("RUNNING"), CreatedAt: aws.Time(time.Unix(1000, 0))}
	if t.stopped || t.describes >= t.polls {
		code, exit := t.script.stopCode, t.script.exit
		if t.stopped {
			code, exit = t.stopCode, t.exit
		}
		out.LastStatus = aws.String("STOPPED")
		out.StopCode = code
		out.StoppedReason = aws.String(t.script.reason)
		out.Containers = []ecstypes.Container{{Name: aws.String("code"), ExitCode: exit, Reason: aws.String(t.script.containerReason)}}
	}
	return out
}

func (f *fakeECS) DescribeTasks(_ context.Context, in *ecs.DescribeTasksInput, _ ...func(*ecs.Options)) (*ecs.DescribeTasksOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := &ecs.DescribeTasksOutput{}
	if f.forget {
		return out, nil
	}
	for _, arn := range in.Tasks {
		for _, t := range f.tasks {
			if t.arn != arn {
				continue
			}
			t.describes++
			if f.onDescribe != nil {
				f.onDescribe(t)
			}
			view := f.view(t)
			if aws.ToString(view.LastStatus) == "STOPPED" && !t.stopped && t.script.produce && t.script.exit != nil && *t.script.exit == 0 {
				f.h.produce()
				f.h.writeOutputs(t.startedBy)
				t.script.produce = false
			}
			out.Tasks = append(out.Tasks, view)
		}
	}
	return out, nil
}

func (f *fakeECS) ListTasks(_ context.Context, in *ecs.ListTasksInput, _ ...func(*ecs.Options)) (*ecs.ListTasksOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listCalls = append(f.listCalls, *in)
	if f.listErr != nil {
		return nil, f.listErr
	}
	if f.forget {
		return &ecs.ListTasksOutput{}, nil
	}
	if in.StartedBy != nil && (in.DesiredStatus != "" || in.Family != nil) {
		return nil, refusal(400, "InvalidParameterException") // as ECS: startedBy must be the only filter
	}
	out := &ecs.ListTasksOutput{}
	for _, t := range f.tasks {
		stopped := aws.ToString(f.view(t).LastStatus) == "STOPPED"
		wantStopped := in.DesiredStatus == ecstypes.DesiredStatusStopped
		if stopped != wantStopped {
			continue
		}
		if in.StartedBy != nil && t.startedBy != aws.ToString(in.StartedBy) {
			continue
		}
		if in.Family != nil && t.family != "" && t.family != aws.ToString(in.Family) {
			continue
		}
		out.TaskArns = append(out.TaskArns, t.arn)
	}
	return out, nil
}

func (f *fakeECS) StopTask(_ context.Context, in *ecs.StopTaskInput, _ ...func(*ecs.Options)) (*ecs.StopTaskOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopCalls++
	for _, t := range f.tasks {
		if t.arn == aws.ToString(in.Task) {
			if f.ignoreStop {
				continue
			}
			t.stopped, t.stopCode, t.exit = true, ecstypes.TaskStopCodeUserInitiated, exitOf(137)
		}
	}
	return &ecs.StopTaskOutput{}, nil
}

func (f *fakeECS) DescribeTaskDefinition(_ context.Context, in *ecs.DescribeTaskDefinitionInput, _ ...func(*ecs.Options)) (*ecs.DescribeTaskDefinitionOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	def, ok := f.defs[aws.ToString(in.TaskDefinition)]
	if !ok {
		return nil, refusal(400, "ClientException")
	}
	return &ecs.DescribeTaskDefinitionOutput{TaskDefinition: def}, nil
}

func (f *fakeECS) RegisterTaskDefinition(_ context.Context, in *ecs.RegisterTaskDefinitionInput, _ ...func(*ecs.Options)) (*ecs.RegisterTaskDefinitionOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.registered++
	if f.defs == nil {
		f.defs = map[string]*ecstypes.TaskDefinition{}
	}
	family := aws.ToString(in.Family)
	def := &ecstypes.TaskDefinition{
		TaskDefinitionArn: aws.String(fmt.Sprintf("arn:aws:ecs:eu-west-1:111111111111:task-definition/%s:%d", family, f.registered)),
		Family:            in.Family, Status: ecstypes.TaskDefinitionStatusActive, Cpu: in.Cpu, Memory: in.Memory,
		ExecutionRoleArn: in.ExecutionRoleArn, TaskRoleArn: in.TaskRoleArn, ContainerDefinitions: in.ContainerDefinitions,
		RuntimePlatform: in.RuntimePlatform, NetworkMode: in.NetworkMode,
	}
	f.defs[family] = def
	return &ecs.RegisterTaskDefinitionOutput{TaskDefinition: def}, nil
}

// ---- harness ----

type harness struct {
	t       *testing.T
	store   *memStore
	ecs     *fakeECS
	logs    *fakeLogs
	presign *fakePresign
	clock   *fakeClock
	env     *runnertest.Env
	cfg     config.RunCode
	step    spec.Step
	// secretsAccount is Yumdrake's own account on the runner (the account of the test ARNs).
	secretsAccount string
	plan           manifest.StepPlan
	others         []manifest.StepPlan
	jobStep        []spec.Step
	// producers are the names of the seeded steps the step under test needs.
	producers []string
	vars      map[string]string
	leg       store.Leg
	timeout   time.Duration
	pre       []store.Op
	runID     int64
	tamper    func(code string) string
	region    string
	// produceFiles makes the finished task put files, not folders.
	produceFiles bool
	// secrets are what the plan pinned for the step; sm is Secrets Manager.
	secrets []manifest.PlannedSecret
	sm      *fakeSecrets
	// outputsBySpot is what the task of each Spot attempt left in the outputs
	// file, as the start-up script uploaded it; an attempt with no entry
	// uploaded nothing.
	outputsBySpot map[int]string
	// locations are the run locations of the run's account in the inventory
	// snapshot; remote is that account's side (set by withRunLocation).
	locations map[string]spec.RunLocation
	remote    *remoteAccount
	// ctx is the leg's context; nil means context.Background().
	ctx context.Context
	// ifMatch makes the store honour If-Match on HeadObject (task_test.go).
	ifMatch bool
}

func newHarness(t *testing.T, modify ...func(*harness)) *harness {
	t.Helper()
	h := &harness{
		t: t, store: newMemStore(), logs: &fakeLogs{}, presign: &fakePresign{}, clock: &fakeClock{now: time.Unix(2_000_000, 0)},
		env: &runnertest.Env{Attempt: 1},
		cfg: config.RunCode{
			Cluster: "yd-builds", Subnets: []string{"subnet-a"}, SecurityGroups: []string{"sg-1"},
			ExecutionRoleARN: "arn:aws:iam::111111111111:role/exec", LogGroup: "/yd/run-code", CapacityProvider: "FARGATE_SPOT", CPUArchitecture: "X86_64",
		},
		step:           spec.Step{Name: "build", Use: "run-code", Image: "node:20.11-alpine", Code: "npm ci && npm run build\n", Keep: []string{"dist"}, Path: "src"},
		runID:          5,
		secretsAccount: "123456789012",
		region:         "eu-west-1",
		leg:            store.Leg{ID: 77, RunID: 5, Kind: "step", Service: "web", Attempt: 1, Version: "1.2.3"},
		vars:           map[string]string{"api_url": "https://api.example.com"},
	}
	h.ecs = &fakeECS{h: h}
	h.sm = &fakeSecrets{}
	h.step.Env = map[string]string{"API": "https://api"}
	for _, m := range modify {
		m(h)
	}
	return h
}

func (h *harness) ws() *workspace.Workspace {
	return workspace.New(h.store, "yd-ws", "yd/", h.runID, "web", workspace.Limits{})
}

// produce is what a finished task did: the kept paths are in the workspace,
// as folders unless produceFiles says files.
func (h *harness) produce() {
	for _, keep := range h.step.Keep {
		if h.produceFiles {
			h.store.set(h.ws().FileKey(keep), []byte("contents of "+keep))
			continue
		}
		h.store.set(h.ws().FolderKey(keep), []byte("archive of "+keep))
	}
}

// outputsKeyOf is where the script of the task of one Spot attempt of leg 77
// uploads the outputs file.
func (h *harness) outputsKeyOf(spot int) string {
	return fmt.Sprintf("%ssteps/%d-outputs-%d", h.ws().Prefix(), h.leg.ID, spot)
}

// writeOutputs is what a finished task did with its outputs file.
func (h *harness) writeOutputs(startedBy string) {
	spot, err := strconv.Atoi(startedBy[strings.LastIndex(startedBy, "-")+1:])
	if err != nil {
		return
	}
	if content, ok := h.outputsBySpot[spot]; ok {
		h.store.set(h.outputsKeyOf(spot), []byte(content))
	}
}

// withOutputs makes the step declare names and its first task write content.
func withOutputs(content string, names ...string) func(*harness) {
	return func(h *harness) {
		h.step.Outputs = names
		h.outputsBySpot = map[int]string{0: content}
	}
}

// seedFile and seedFolder put a workspace entry as a step the run-code step needs
// would have left it: the producing step is in the job, and its leg result records
// what the entry was when it finished (kept_outputs), as the real one does.
func (h *harness) seedFile(path, content string) {
	h.store.set(h.ws().FileKey(path), []byte(content))
	h.recordProducer(path, workspace.File, h.ws().FileKey(path), true)
}

func (h *harness) seedFolder(path, content string) {
	h.store.set(h.ws().FolderKey(path), []byte(content))
	h.recordProducer(path, workspace.Folder, h.ws().FolderKey(path), true)
}

// recordProducer adds the step that wrote path to the job and its result to
// the leg results; needed says whether the step under test waits for it.
func (h *harness) recordProducer(path string, kind workspace.Kind, key string, needed bool) string {
	name := "make-" + strings.ReplaceAll(path, "/", "-")
	h.jobStep = append(h.jobStep, spec.Step{Name: name, Use: "run-code", Keep: []string{path}})
	if needed {
		h.producers = append(h.producers, name)
	}
	data, _ := h.store.get(key)
	raw, _ := json.Marshal(map[string]any{"kept_outputs": []map[string]any{{"path": path, "kind": string(kind), "etag": etagOf(data), "size": len(data)}}})
	if h.env.LegResults == nil {
		h.env.LegResults = map[string][]byte{}
	}
	h.env.LegResults[name+"/web"] = raw
	return name
}

// writersOfOneFolder adds git-checkout steps that all write path and that the
// step under test needs, each needing the one before it when chained. Only
// those in ran have a result, all for the content now in the workspace.
func (h *harness) writersOfOneFolder(path string, writers []string, chained bool, ran ...string) {
	const content = "a zip"
	h.store.set(h.ws().FolderKey(path), []byte(content))
	h.env.LegResults = map[string][]byte{}
	previous := ""
	for _, name := range writers {
		step := spec.Step{Name: name, Use: "git-checkout", To: path}
		if chained && previous != "" {
			step.Needs = []spec.Need{{Step: previous, Scope: "service"}}
		}
		previous = name
		h.jobStep = append(h.jobStep, step)
		h.producers = append(h.producers, name)
	}
	for _, name := range ran {
		h.env.LegResults[name+"/web"], _ = json.Marshal(map[string]any{"kept_outputs": []map[string]any{
			{"path": path, "kind": "folder", "etag": etagOf([]byte(content)), "size": len(content)}}})
	}
}

func (h *harness) execute() queue.Outcome { return h.executeAs(5) }

// executeAs runs the leg as part of run runID; the workspace is that run's.
func (h *harness) executeAs(runID int64) queue.Outcome {
	h.t.Helper()
	h.runID = runID
	h.leg.RunID = runID
	sum := sha256.Sum256([]byte(h.step.Code))
	h.plan = manifest.StepPlan{
		Name: h.step.Name, Use: "run-code", Image: h.step.Image, CodeSHA256: hex.EncodeToString(sum[:]), Path: h.step.Path,
		Keep: h.step.Keep, Env: h.step.Env, CPU: 2048, Memory: 4096, Cache: h.step.Cache != nil && *h.step.Cache,
		Secrets: h.secrets,
	}
	steps := append(append([]manifest.StepPlan(nil), h.others...), h.plan)
	raw, _ := json.Marshal(manifest.Manifest{RunID: runID, Services: []manifest.Service{{Name: "web", Steps: steps}}})
	own := h.step
	for _, name := range h.producers {
		own.Needs = append(own.Needs, spec.Need{Step: name, Scope: "service"})
	}
	jobSteps := append(append([]spec.Step(nil), h.jobStep...), own)
	if h.tamper != nil {
		jobSteps[len(jobSteps)-1].Code = h.tamper(h.step.Code)
	}
	snapshot, _ := json.Marshal(spec.Job{Steps: jobSteps})
	claimed := queue.Claimed{
		Leg: h.leg,
		Run: store.Run{
			ID: runID, Manifest: raw, JobSnapshot: snapshot, Environment: "prod", Label: "production", AWSAccount: "222222222222",
			InventorySnapshotID: 9,
		},
		Step: &store.RunStep{Name: h.step.Name, Use: "run-code", Timeout: h.timeout},
	}
	h.env.PresetOps = append(h.env.PresetOps, h.pre...)
	h.pre = nil
	deps := Deps{
		Config: h.cfg, ECS: h.ecs, Logs: h.logs, Presign: h.presign, Store: h.store, Secrets: h.sm, SecretsAccount: h.secretsAccount,
		Workspace: WorkspaceDeps{Bucket: "yd-ws", Prefix: "yd/"},
		Inventory: func(context.Context, int64) (spec.Inventory, error) {
			inv := spec.Inventory{Services: map[string]spec.Service{"web": {Environments: map[string]spec.ServiceEnv{"prod": {Vars: h.vars}}}}}
			if h.locations != nil {
				inv.RunLocations = map[string]map[string]spec.RunLocation{"222222222222": h.locations}
			}
			return inv, nil
		},
		Region: h.region, PollEvery: 5 * time.Second, Clock: h.clock,
	}
	if h.remote != nil {
		deps.AWS, deps.LocationClients = h.remote.credentials, h.remote.clients
	}
	ctx := h.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return New(deps).Execute(ctx, h.env, claimed)
}

func (h *harness) lines() string {
	var b strings.Builder
	for _, l := range h.env.Lines() {
		b.WriteString(l.Level + ": " + l.Text + "\n")
	}
	return b.String()
}

// bootstraps are the start-up scripts that lie in the workspace.
func (m *memStore) bootstraps() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var keys []string
	for key := range m.objects {
		if strings.HasSuffix(key, "/bootstrap.sh") {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return keys
}

// remove deletes an object, as another party with access to the bucket could.
func (m *memStore) remove(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objects, key)
}

// uploadTTL is the life of the upload link of the default kept folder.
func (h *harness) uploadTTL() time.Duration {
	return h.presign.ttls["yd/runs/5/web/dirs/dist.tgz"]
}
