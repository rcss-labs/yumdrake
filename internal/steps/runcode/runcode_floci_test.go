//go:build integration && floci

package runcode

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/ecs"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/config"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/workspace"
	"github.com/rcss-labs/yumdrake/test/awstest"
)

// The image has sh, tar and curl (busybox), and Floci runs it for real.
const flociImage = "curlimages/curl:8.23.0"

// taskEndpoint is the S3 address the task container uses: the emulator as seen
// from a container that Floci started through the Docker socket. On Docker
// Desktop that is host.docker.internal; elsewhere set YUMDRAKE_TEST_TASK_S3_ENDPOINT.
func taskEndpoint(t *testing.T, emulator string) string {
	t.Helper()
	if v := os.Getenv("YUMDRAKE_TEST_TASK_S3_ENDPOINT"); v != "" {
		return v
	}
	u, err := url.Parse(emulator)
	if err != nil {
		t.Fatal(err)
	}
	return "http://host.docker.internal:" + u.Port()
}

type flociRun struct {
	t       *testing.T
	cfg     aws.Config
	bucket  string
	deps    Deps
	runID   int64
	service string
	// seeded are the steps that wrote the inputs, and their recorded results.
	seeded  []spec.Step
	results map[string][]byte
}

// seed writes a workspace file as a step the step under test needs would have left it.
func (f *flociRun) seed(path, content string) {
	f.t.Helper()
	ctx := context.Background()
	ws := f.workspace()
	if _, err := ws.WriteFile(ctx, path, strings.NewReader(content)); err != nil {
		f.t.Fatal(err)
	}
	entry, err := ws.Stat(ctx, path)
	if err != nil {
		f.t.Fatal(err)
	}
	name := "make-" + strings.ReplaceAll(path, "/", "-")
	f.seeded = append(f.seeded, spec.Step{Name: name, Use: "run-code", Keep: []string{path}})
	raw, _ := json.Marshal(map[string]any{"kept_outputs": []map[string]any{{"path": path, "kind": string(entry.Kind), "etag": entry.ETag, "size": entry.Size}}})
	if f.results == nil {
		f.results = map[string][]byte{}
	}
	f.results[name+"/"+f.service] = raw
}

func newFlociRun(t *testing.T) *flociRun {
	t.Helper()
	w := awstest.New(t)
	own := w.Account(awstest.RandomAccountID())
	region := "us-east-1"
	cfg := own.AWSConfig(region)
	suffix := awstest.RandomSuffix()
	bucket := "yd-ws-" + suffix
	own.Bucket(bucket, false)
	cluster := "yd-run-code-" + suffix
	group := "/yd/run-code-" + suffix
	ctx := context.Background()
	if _, err := ecs.NewFromConfig(cfg).CreateCluster(ctx, &ecs.CreateClusterInput{ClusterName: aws.String(cluster)}); err != nil {
		t.Fatalf("CreateCluster: %v", err)
	}
	if _, err := cloudwatchlogs.NewFromConfig(cfg).CreateLogGroup(ctx, &cloudwatchlogs.CreateLogGroupInput{LogGroupName: aws.String(group)}); err != nil {
		t.Fatalf("CreateLogGroup: %v", err)
	}
	options := awsx.Options{EndpointURL: w.Endpoint}
	f := &flociRun{t: t, cfg: cfg, bucket: bucket, runID: 8, service: "web"}
	f.deps = Deps{
		Config: config.RunCode{
			Cluster: cluster, Subnets: []string{own.Subnet(region)}, SecurityGroups: []string{own.SecurityGroup(region)},
			ExecutionRoleARN: "arn:aws:iam::" + own.ID + ":role/yd-exec", LogGroup: group,
			CapacityProvider: "FARGATE_SPOT", CPUArchitecture: "X86_64",
		},
		ECS: loudECS{NewECS(cfg), t}, Logs: NewLogs(cfg),
		Presign:   NewPresigner(cfg, options, taskEndpoint(t, w.Endpoint)),
		Store:     NewStore(cfg, options),
		Workspace: WorkspaceDeps{Bucket: bucket, Prefix: "yd/"},
		Region:    region, PollEvery: time.Second,
	}
	return f
}

func (f *flociRun) workspace() *workspace.Workspace {
	return workspace.New(f.deps.Store, f.bucket, "yd/", f.runID, f.service, workspace.Limits{})
}

func (f *flociRun) run(step spec.Step, plan manifest.StepPlan) (queue.Outcome, *runnertest.Env) {
	f.t.Helper()
	return f.runWith(step, plan, &runnertest.Env{Attempt: 1})
}

func (f *flociRun) runWith(step spec.Step, plan manifest.StepPlan, env *runnertest.Env) (queue.Outcome, *runnertest.Env) {
	f.t.Helper()
	step.Name, step.Use = "build", "run-code"
	plan.Name, plan.Use = "build", "run-code"
	plan.Image, plan.Path, plan.Keep, plan.Env, plan.CPU, plan.Memory = step.Image, step.Path, step.Keep, step.Env, 256, 512
	plan.CodeSHA256 = codeSHA(step.Code)
	manifestJSON, _ := json.Marshal(manifest.Manifest{RunID: f.runID, Services: []manifest.Service{{Name: f.service, Steps: []manifest.StepPlan{plan}}}})
	for _, producer := range f.seeded {
		step.Needs = append(step.Needs, spec.Need{Step: producer.Name, Scope: "service"})
	}
	snapshot, _ := json.Marshal(spec.Job{Steps: append(append([]spec.Step(nil), f.seeded...), step)})
	env.LegResults = f.results
	task := queue.Claimed{
		Leg:  store.Leg{ID: 1, RunID: f.runID, Kind: "step", Service: f.service, Attempt: 1},
		Run:  store.Run{ID: f.runID, Manifest: manifestJSON, JobSnapshot: snapshot, Environment: "prod", Label: "production", AWSAccount: "123456789012"},
		Step: &store.RunStep{Name: "build", Use: "run-code", Timeout: 4 * time.Minute},
	}
	return New(f.deps).Execute(context.Background(), env, task), env
}

func codeSHA(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}

// TestFlociRunsACodeInARealTask runs a real container: the task downloads a
// file input through a presigned link, runs the code in the step's path, and
// uploads a kept folder and a kept file through presigned links.
func TestFlociRunsACodeInARealTask(t *testing.T) {
	f := newFlociRun(t)
	ctx := context.Background()
	ws := f.workspace()
	f.seed("in/app.json", `{"name":"app"}`)
	step := spec.Step{
		Image: flociImage, Path: "in", Keep: []string{"in/out", "in/report.txt"},
		Env:  map[string]string{"GREETING": "hello from the task"},
		Code: "cat app.json > copy.txt\nmkdir -p out/sub\necho \"$GREETING $YD_SERVICE\" > out/sub/x.txt\necho done > report.txt\n",
	}
	out, env := f.run(step, manifest.StepPlan{})
	t.Logf("log:\n%s", linesOf(env))
	if out.State != "succeeded" {
		t.Fatalf("state %s: %s / %s", out.State, out.FailureShort, out.FailureDetail)
	}
	body, err := ws.ReadFile(ctx, "in/report.txt")
	if err != nil {
		t.Fatalf("the kept file is not in the workspace: %v", err)
	}
	data, _ := io.ReadAll(body)
	_ = body.Close()
	if string(data) != "done\n" {
		t.Errorf("report.txt = %q", data)
	}
	got := map[string]string{}
	err = ws.ReadFolder(ctx, "in/out", func(name string, _ int64, r io.Reader) error {
		b, _ := io.ReadAll(r)
		got[name] = string(b)
		return nil
	})
	if err != nil {
		t.Fatalf("the kept folder cannot be read back: %v", err)
	}
	if got["sub/x.txt"] != "hello from the task web\n" {
		t.Errorf("kept folder = %v", got)
	}
}

func TestFlociANonZeroExitFailsTheStepAndKeepsNothing(t *testing.T) {
	f := newFlociRun(t)
	step := spec.Step{Image: flociImage, Keep: []string{"out"}, Code: "mkdir out\necho x > out/a\nexit 4\n"}
	out, env := f.run(step, manifest.StepPlan{})
	t.Logf("log:\n%s", linesOf(env))
	if out.State != "failed" || out.FailureShort != "the code exited with status 4" {
		t.Fatalf("outcome %+v", out)
	}
	if _, err := f.workspace().Stat(context.Background(), "out"); err == nil {
		t.Error("a failed step kept its output")
	}
}

func linesOf(env *runnertest.Env) string {
	var b strings.Builder
	for _, l := range env.Lines() {
		b.WriteString(l.Level + ": " + l.Text + "\n")
	}
	return b.String()
}

// loudECS reports the full error of a failed RunTask, which the executor keeps out of the leg log.
type loudECS struct {
	ECSAPI
	t *testing.T
}

func (l loudECS) RunTask(ctx context.Context, in *ecs.RunTaskInput, opts ...func(*ecs.Options)) (*ecs.RunTaskOutput, error) {
	out, err := l.ECSAPI.RunTask(ctx, in, opts...)
	if err != nil {
		l.t.Logf("RunTask error (full): %v", err)
	}
	return out, err
}

// TestFlociATakeoverFindsTheStoppedTaskByItsTag runs a step to the end, then
// runs it again as an attempt that took over with nothing but the recorded
// operation: ECS must list the stopped task by its startedBy value, and no
// second task may be started.
func TestFlociATakeoverFindsTheStoppedTaskByItsTag(t *testing.T) {
	f := newFlociRun(t)
	step := spec.Step{Image: flociImage, Keep: []string{"report.txt"}, Code: "echo done > report.txt\n"}
	out, first := f.run(step, manifest.StepPlan{})
	if out.State != "succeeded" {
		t.Fatalf("first run: %s / %s", out.State, out.FailureShort)
	}
	var ops []store.Op
	for _, op := range first.OpsSnapshot() {
		if op.Name == "run-task" {
			op.State, op.Result = "intended", nil // the attempt that died before it recorded the answer
			ops = append(ops, op)
		}
	}
	if len(ops) != 1 {
		t.Fatalf("operations = %+v", first.OpsSnapshot())
	}
	out, second := f.runWith(step, manifest.StepPlan{}, &runnertest.Env{Attempt: 2, PresetOps: ops})
	t.Logf("log:\n%s", linesOf(second))
	if out.State != "succeeded" || !strings.Contains(linesOf(second), "Found the task") {
		t.Fatalf("takeover: %s / %s\n%s", out.State, out.FailureShort, linesOf(second))
	}
	listed, err := f.deps.ECS.ListTasks(context.Background(), &ecs.ListTasksInput{Cluster: aws.String(f.deps.Config.Cluster), DesiredStatus: "STOPPED"})
	if err != nil || len(listed.TaskArns) != 1 {
		t.Errorf("tasks in the cluster = %v (%v), want exactly the first", listed, err)
	}
}

func TestFlociAKeptFolderWithALinkInsideIsPublishable(t *testing.T) {
	f := newFlociRun(t)
	ctx := context.Background()
	step := spec.Step{
		Image: flociImage, Keep: []string{"dist"},
		Code: "mkdir dist\necho page > dist/index.html\nln -s index.html dist/latest.html\n",
	}
	out, env := f.run(step, manifest.StepPlan{})
	t.Logf("log:\n%s", linesOf(env))
	if out.State != "succeeded" {
		t.Fatalf("state %s: %s / %s", out.State, out.FailureShort, out.FailureDetail)
	}
	got := map[string]string{}
	err := f.workspace().ReadFolder(ctx, "dist", func(name string, _ int64, r io.Reader) error {
		b, _ := io.ReadAll(r)
		got[name] = string(b)
		return nil
	})
	if err != nil {
		t.Fatalf("the kept folder cannot be read back: %v", err)
	}
	if len(got) != 2 || got["index.html"] != "page\n" || got["latest.html"] != "page\n" {
		t.Errorf("kept folder = %v", got)
	}
}
