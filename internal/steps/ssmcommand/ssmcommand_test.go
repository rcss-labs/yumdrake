package ssmcommand

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	runID = 1042
	legID = 5001
	// sendKey and sendComment are what the first send of the leg is named.
	sendKey     = "send-command:5001"
	sendComment = "yumdrake run 1042 leg 5001 send-command:5001"
)

// fixture runs the executor against the in-memory EC2 and Systems Manager.
type fixture struct {
	t     *testing.T
	ssm   *fakeSSM
	ec2   *fakeEC2
	env   *runnertest.Env
	clock *fakeClock

	// planned are the instance ids the plan pinned; nil means every instance of the fake.
	planned     []string
	shell       string
	planEnv     map[string]string
	concurrency int
	timeout     time.Duration
	masker      func(ctx context.Context, manifestJSON []byte) (func(string) string, error)
}

func newFixture(t *testing.T, ids ...string) *fixture {
	t.Helper()
	clock := &fakeClock{t: t0}
	f := &fixture{t: t, ssm: newFakeSSM(clock), ec2: &fakeEC2{instances: map[string]string{}}, clock: clock,
		env: &runnertest.Env{Attempt: 1}, shell: "systemctl reload nginx", concurrency: 1, timeout: 2 * time.Minute}
	for i, id := range ids {
		name := fmt.Sprintf("jump-%d", i+1)
		f.ec2.instances[id] = name
		f.ssm.add(id, name)
	}
	return f
}

func (f *fixture) run() queue.Outcome {
	f.t.Helper()
	planned := f.planned
	if planned == nil {
		for id := range f.ec2.instances {
			planned = append(planned, id)
		}
	}
	plan := manifest.StepPlan{Name: "the-step", Use: "ssm-command", Region: region, Tags: map[string]string{"Role": "jumphost"},
		Shell: f.shell, Env: f.planEnv, MaxConcurrency: f.concurrency, CommandTimeout: f.timeout}
	for _, id := range sortedIDs(planned) {
		plan.Instances = append(plan.Instances, manifest.PinnedInstance{ID: id, Name: f.ec2.instances[id], State: "running"})
	}
	raw, err := json.Marshal(manifest.Manifest{ID: "manifest-1", RunID: runID, AWSAccount: account,
		Services: []manifest.Service{{Name: "jump", Steps: []manifest.StepPlan{plan}}}})
	if err != nil {
		f.t.Fatal(err)
	}
	task := queue.Claimed{
		Leg:  store.Leg{ID: legID, RunID: runID, Kind: "step", Service: "jump", Attempt: f.env.Attempt},
		Run:  store.Run{ID: runID, AWSAccount: account, Manifest: raw},
		Step: &store.RunStep{Name: "the-step", Use: "ssm-command"},
	}
	d := Deps{
		AWS: func(_ context.Context, acct, r, session string) (aws.Config, error) {
			if acct != account || r != region || !strings.HasPrefix(session, "yumdrake-runner-run-") {
				f.t.Errorf("credentials asked for %s in %s as %s", acct, r, session)
			}
			return aws.Config{}, nil
		},
		Clients:   func(aws.Config) Clients { return Clients{EC2: f.ec2, SSM: f.ssm} },
		PollEvery: 5 * time.Second, OnlineWait: 2 * time.Minute, Masker: f.masker, Clock: f.clock,
	}
	return New(d).Execute(context.Background(), f.env, task)
}

func (f *fixture) want(out queue.Outcome, state string) {
	f.t.Helper()
	if out.State != state {
		f.t.Fatalf("outcome = %q %q (%s), want %q\nlog:\n%s", out.State, out.FailureShort, out.FailureDetail, state, f.log())
	}
}

func (f *fixture) log() string {
	var b strings.Builder
	for _, l := range f.env.Lines() {
		b.WriteString(l.Level + ": " + l.Text + "\n")
	}
	return b.String()
}

func (f *fixture) noRawAWSText(out queue.Outcome) {
	f.t.Helper()
	if all := out.FailureShort + out.FailureDetail + f.log() + string(out.Result); strings.Contains(all, "secret detail") {
		f.t.Errorf("an AWS error message leaked:\n%s %s\n%s", out.FailureShort, out.FailureDetail, f.log())
	}
}

func (f *fixture) presetOp(name, key, state, result string, at time.Time) {
	op := store.Op{ID: int64(len(f.env.PresetOps) + 1), Seq: len(f.env.PresetOps) + 1, Name: name, Key: key, State: state, At: at}
	if result != "" {
		op.Result = []byte(result)
	}
	f.env.PresetOps = append(f.env.PresetOps, op)
}

func (f *fixture) sends() int { return f.ssm.called("ssm:SendCommand") }

// resultOf decodes the leg result.
func resultOf(t *testing.T, out queue.Outcome) (res struct {
	CommandID  string `json:"command_id"`
	NotStarted int    `json:"not_started"`
	Instances  []struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Status   string `json:"status"`
		ExitCode *int   `json:"exit_code"`
	} `json:"instances"`
}) {
	t.Helper()
	if err := json.Unmarshal(out.Result, &res); err != nil {
		t.Fatalf("result %q: %v", out.Result, err)
	}
	return res
}

func throttled() error { return apiError(400, "ThrottlingException") }

// --- before the send -------------------------------------------------------------------

func TestSendsOnceToPinnedIDs(t *testing.T) {
	f := newFixture(t, "i-2", "i-1")
	f.planEnv = map[string]string{"RELEASE": "1.2.3", "Q": "it's"}
	f.concurrency = 2
	out := f.run()
	f.want(out, "succeeded")
	inputs := f.ssm.sent()
	if len(inputs) != 1 || f.sends() != 1 {
		t.Fatalf("sends = %d, commands = %d", f.sends(), len(inputs))
	}
	in := inputs[0]
	if len(in.Targets) != 0 {
		t.Errorf("tag targets were sent: %v", in.Targets)
	}
	if got := strings.Join(in.InstanceIds, ","); got != "i-1,i-2" {
		t.Errorf("InstanceIds = %s", got)
	}
	if aws.ToString(in.DocumentName) != "AWS-RunShellScript" || aws.ToString(in.MaxErrors) != "0" || aws.ToString(in.MaxConcurrency) != "2" ||
		aws.ToInt32(in.TimeoutSeconds) != 60 || aws.ToString(in.Comment) != sendComment {
		t.Errorf("input = %+v", in)
	}
	if got := in.Parameters["commands"]; len(got) != 1 || got[0] != spec.SSMScript("systemctl reload nginx", f.planEnv) {
		t.Errorf("commands = %q", got)
	}
	if got := in.Parameters["executionTimeout"]; len(got) != 1 || got[0] != "120" {
		t.Errorf("executionTimeout = %q", got)
	}
	if keys := f.env.DoKeys(); len(keys) != 1 || keys[0] != sendKey {
		t.Errorf("Do keys = %v", keys)
	}
	if ops := f.env.OpsSnapshot(); len(ops) != 1 || ops[0].Name != "send-command" {
		t.Errorf("ops = %+v", ops)
	}
}

func TestLiveSetChangedSendsNothing(t *testing.T) {
	f := newFixture(t, "i-1", "i-2")
	f.planned = []string{"i-1", "i-2", "i-3"}
	out := f.run()
	f.want(out, "failed")
	if out.FailureShort != "the instances changed since planning: 2 found, 3 planned" {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
	if f.sends() != 0 {
		t.Errorf("a command was sent")
	}
}

func TestOfflineSendsNothing(t *testing.T) {
	f := newFixture(t, "i-1", "i-2")
	f.ssm.ping["i-2"] = "ConnectionLost"
	out := f.run()
	f.want(out, "failed")
	if out.FailureShort != "i-2 is not reachable through Systems Manager (ConnectionLost); nothing was sent" {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
	if f.sends() != 0 {
		t.Errorf("a command was sent")
	}
	if waited := f.clock.Now().Sub(t0); waited < 2*time.Minute {
		t.Errorf("waited only %s for the instance", waited)
	}
}

func TestAnInstanceThatComesOnlineInTimeIsSentTo(t *testing.T) {
	f := newFixture(t, "i-1")
	f.ssm.ping["i-1"] = "ConnectionLost"
	reads := 0
	f.ssm.onCall = func(api string) {
		if api == "ssm:DescribeInstanceInformation" {
			if reads++; reads == 3 {
				f.ssm.ping["i-1"] = "Online"
			}
		}
	}
	f.want(f.run(), "succeeded")
	if f.sends() != 1 {
		t.Errorf("sends = %d", f.sends())
	}
}

func TestMaskerErrorSendsNothing(t *testing.T) {
	f := newFixture(t, "i-1")
	f.masker = func(context.Context, []byte) (func(string) string, error) {
		return nil, errors.New("secrets unreadable")
	}
	out := f.run()
	f.want(out, "failed")
	if want := "the run's secrets could not be read; nothing was sent"; out.FailureShort != want {
		t.Errorf("FailureShort = %q, want %q", out.FailureShort, want)
	}
	if f.sends() != 0 || len(f.ssm.calls) != 0 {
		t.Errorf("SSM was called: %v", f.ssm.calls)
	}
}

func TestScriptTooLargeAfterFill(t *testing.T) {
	f := newFixture(t, "i-1")
	f.planEnv = map[string]string{}
	for i := 0; i < 16; i++ {
		f.planEnv[fmt.Sprintf("BIG_%d", i)] = strings.Repeat("x", 4096)
	}
	size := len(spec.SSMScript(f.shell, f.planEnv))
	out := f.run()
	f.want(out, "failed")
	if want := fmt.Sprintf("the command with its env is %d bytes once filled in, at most 61440 are allowed", size); out.FailureShort != want {
		t.Errorf("FailureShort = %q, want %q", out.FailureShort, want)
	}
	if f.sends() != 0 {
		t.Errorf("a command was sent")
	}
}

func TestCancelBeforeSend(t *testing.T) {
	f := newFixture(t, "i-1")
	f.env.Cancel = true
	out := f.run()
	f.want(out, "cancelled")
	if f.sends() != 0 {
		t.Errorf("a command was sent")
	}
}

// --- never twice -----------------------------------------------------------------------

func TestRecordedCommandIsOnlyWaitedOn(t *testing.T) {
	f := newFixture(t, "i-1", "i-2")
	f.ssm.preload(sendComment, t0, "i-1", "i-2")
	f.presetOp("send-command", sendKey, "done", `{"command_id":"cmd-1"}`, t0)
	out := f.run()
	f.want(out, "succeeded")
	if f.sends() != 0 {
		t.Errorf("a recorded command was sent again")
	}
	if got := resultOf(t, out).CommandID; got != "cmd-1" {
		t.Errorf("command id = %q", got)
	}
}

func TestAmbiguousSendAdoptsByComment(t *testing.T) {
	t.Run("the reply was lost", func(t *testing.T) {
		f := newFixture(t, "i-1")
		f.ssm.applyThenErr["ssm:SendCommand"] = errDropped
		out := f.run()
		f.want(out, "succeeded")
		if f.sends() != 1 || len(f.ssm.sent()) != 1 {
			t.Errorf("sends = %d, commands = %d", f.sends(), len(f.ssm.sent()))
		}
		if got := resultOf(t, out).CommandID; got != "cmd-1" {
			t.Errorf("adopted %q", got)
		}
	})
	t.Run("the runner died between intent and result", func(t *testing.T) {
		f := newFixture(t, "i-1")
		f.ssm.preload(sendComment, t0, "i-1")
		f.presetOp("send-command", sendKey, "intended", "", t0)
		out := f.run()
		f.want(out, "succeeded")
		if f.sends() != 0 {
			t.Errorf("sent again")
		}
	})
}

func TestAmbiguousSendNotFoundEndsUnknown(t *testing.T) {
	t.Run("restart", func(t *testing.T) {
		f := newFixture(t, "i-1")
		f.presetOp("send-command", sendKey, "intended", "", t0)
		out := f.run()
		f.want(out, "unknown")
		if out.FailureShort != "could not confirm that the command was sent" {
			t.Errorf("FailureShort = %q", out.FailureShort)
		}
		if f.sends() != 0 {
			t.Errorf("sent after not finding it")
		}
		if got := f.ssm.called("ssm:ListCommands"); got != 2 {
			t.Errorf("searched %d times, want 2", got)
		}
		if waited := f.clock.Now().Sub(t0); waited < 30*time.Second {
			t.Errorf("searched again after %s, want 30s", waited)
		}
	})
	t.Run("the answer was lost and nothing was made", func(t *testing.T) {
		f := newFixture(t, "i-1")
		f.ssm.failNext["ssm:SendCommand"] = []error{errDropped}
		out := f.run()
		f.want(out, "unknown")
		if f.sends() != 1 {
			t.Errorf("sends = %d, want the one that was lost", f.sends())
		}
	})
}

func TestAmbiguousSearchIgnoresOtherComments(t *testing.T) {
	t.Run("only look-alikes", func(t *testing.T) {
		f := newFixture(t, "i-1")
		f.ssm.preload("yumdrake run 1042 leg 50011 send-command:50011", t0, "i-1")
		f.ssm.preload("yumdrake run 1042 leg 5001 send-command:5001 ", t0, "i-1")
		f.ssm.preload("yumdrake run 1043 leg 5001 send-command:5001", t0, "i-1")
		f.presetOp("send-command", sendKey, "intended", "", t0)
		out := f.run()
		f.want(out, "unknown")
	})
	t.Run("the right one among them, on a later page", func(t *testing.T) {
		f := newFixture(t, "i-1")
		f.ssm.listPageSize = 1
		f.ssm.preload("something else", t0, "i-1")
		f.ssm.preload("yumdrake run 1043 leg 5001 send-command:5001", t0, "i-1")
		mine := f.ssm.preload(sendComment, t0, "i-1")
		f.presetOp("send-command", sendKey, "intended", "", t0)
		out := f.run()
		f.want(out, "succeeded")
		if got := resultOf(t, out).CommandID; got != mine.id {
			t.Errorf("adopted %q, want %q", got, mine.id)
		}
	})
}

func TestThrottledSendRetriesUnderNewKey(t *testing.T) {
	f := newFixture(t, "i-1")
	f.ssm.failNext["ssm:SendCommand"] = []error{throttled()}
	out := f.run()
	f.want(out, "succeeded")
	if keys := f.env.DoKeys(); len(keys) != 2 || keys[0] != sendKey || keys[1] != sendKey+":throttle-2" {
		t.Errorf("Do keys = %v", keys)
	}
	if len(f.ssm.sent()) != 1 {
		t.Errorf("commands made = %d", len(f.ssm.sent()))
	}
	if got := f.ssm.sent()[0].Comment; aws.ToString(got) != sendComment+":throttle-2" {
		t.Errorf("comment = %q", aws.ToString(got))
	}
}

func TestAThrottleFromAnEarlierAttemptIsAskedAgainUnderTheNextKey(t *testing.T) {
	f := newFixture(t, "i-1")
	f.presetOp("send-command", sendKey, "failed", `{"error":"yumdrake-throttled: ThrottlingException"}`, t0)
	f.want(f.run(), "succeeded")
	if keys := f.env.DoKeys(); len(keys) != 2 || keys[1] != sendKey+":throttle-2" {
		t.Errorf("Do keys = %v", keys)
	}
}

func TestRefusedSendFails(t *testing.T) {
	for _, code := range []struct {
		status int
		name   string
	}{{403, "AccessDeniedException"}, {400, "MaxDocumentSizeExceeded"}} {
		t.Run(code.name, func(t *testing.T) {
			f := newFixture(t, "i-1")
			f.ssm.failNext["ssm:SendCommand"] = []error{apiError(code.status, code.name)}
			out := f.run()
			f.want(out, "failed")
			if f.sends() != 1 {
				t.Errorf("sends = %d", f.sends())
			}
			if !strings.Contains(out.FailureShort+out.FailureDetail, code.name) {
				t.Errorf("the error code is missing: %q %q", out.FailureShort, out.FailureDetail)
			}
			f.noRawAWSText(out)
		})
	}
}

func TestARefusalOfAnEarlierAttemptIsNotRepeated(t *testing.T) {
	f := newFixture(t, "i-1")
	f.presetOp("send-command", sendKey, "failed", `{"error":"AccessDeniedException"}`, t0)
	out := f.run()
	f.want(out, "failed")
	if want := "an earlier attempt's send was refused"; out.FailureShort != want {
		t.Errorf("FailureShort = %q, want %q", out.FailureShort, want)
	}
	if f.sends() != 0 {
		t.Errorf("sent again after a refusal")
	}
}

// --- waiting ---------------------------------------------------------------------------

func TestFailureCountsNotStarted(t *testing.T) {
	t.Run("one at a time", func(t *testing.T) {
		f := newFixture(t, "i-1", "i-2", "i-3")
		f.ssm.behaviours["i-1"] = behaviour{exit: 3}
		f.ssm.behaviours["i-2"] = behaviour{later: true}
		f.ssm.behaviours["i-3"] = behaviour{later: true}
		out := f.run()
		f.want(out, "failed")
		if want := "the command failed on 1 of 3 instances (i-1: exit 3); 2 instances were not started"; out.FailureShort != want {
			t.Errorf("FailureShort = %q, want %q", out.FailureShort, want)
		}
		res := resultOf(t, out)
		if res.NotStarted != 2 || len(res.Instances) != 3 {
			t.Errorf("result = %+v", res)
		}
	})
	t.Run("running instances finish", func(t *testing.T) {
		f := newFixture(t, "i-1", "i-2", "i-3")
		f.concurrency = 2
		f.ssm.behaviours["i-1"] = behaviour{exit: 3}
		f.ssm.behaviours["i-2"] = behaviour{takes: 3}
		f.ssm.behaviours["i-3"] = behaviour{later: true}
		out := f.run()
		f.want(out, "failed")
		if want := "the command failed on 1 of 3 instances (i-1: exit 3); 1 instance was not started"; out.FailureShort != want {
			t.Errorf("FailureShort = %q, want %q", out.FailureShort, want)
		}
		for _, inst := range resultOf(t, out).Instances {
			if inst.ID == "i-2" && inst.Status != "Success" {
				t.Errorf("the running instance was not waited for: %+v", inst)
			}
			if inst.ID == "i-3" && (inst.Status != "NotStarted" || inst.ExitCode != nil) {
				t.Errorf("i-3 = %+v", inst)
			}
		}
	})
}

func TestTimeoutCancelsOnce(t *testing.T) {
	t.Run("every invocation ends: failed", func(t *testing.T) {
		f := newFixture(t, "i-1", "i-2")
		f.timeout = 30 * time.Second
		f.ssm.behaviours["i-1"] = behaviour{hang: true}
		f.ssm.behaviours["i-2"] = behaviour{hang: true}
		out := f.run()
		f.want(out, "failed")
		// 2 instances, 1 at a time, 30s + 1m each.
		if want := "2 instances had not finished after 3m"; out.FailureShort != want {
			t.Errorf("FailureShort = %q, want %q", out.FailureShort, want)
		}
		if got := f.ssm.called("ssm:CancelCommand"); got != 1 {
			t.Errorf("CancelCommand called %d times", got)
		}
		if waited := f.clock.Now().Sub(t0); waited < 3*time.Minute {
			t.Errorf("gave up after %s", waited)
		}
	})
	t.Run("one may still run: unknown", func(t *testing.T) {
		f := newFixture(t, "i-1", "i-2")
		f.timeout = 30 * time.Second
		f.ssm.behaviours["i-1"] = behaviour{hang: true, ignoreCancel: true}
		f.ssm.behaviours["i-2"] = behaviour{}
		out := f.run()
		f.want(out, "unknown")
		if out.FailureShort != "the command may still be running on i-1" {
			t.Errorf("FailureShort = %q", out.FailureShort)
		}
		if got := f.ssm.called("ssm:CancelCommand"); got != 1 {
			t.Errorf("CancelCommand called %d times", got)
		}
		if res := resultOf(t, out); res.CommandID == "" {
			t.Errorf("no result after the send")
		}
	})
}

func TestCancelAfterSendAllFinal(t *testing.T) {
	f := newFixture(t, "i-1", "i-2")
	f.ssm.behaviours["i-1"] = behaviour{hang: true}
	f.ssm.behaviours["i-2"] = behaviour{hang: true}
	f.env.AfterDo = func(e *runnertest.Env) { e.SetCancel(true) }
	out := f.run()
	f.want(out, "cancelled")
	if got := f.ssm.called("ssm:CancelCommand"); got != 1 {
		t.Errorf("CancelCommand called %d times", got)
	}
	if keys := f.env.DoKeys(); len(keys) != 2 || keys[1] != "cancel-command:5001" {
		t.Errorf("Do keys = %v", keys)
	}
}

func TestACancelAfterTheWorkIsDoneStillSucceeds(t *testing.T) {
	f := newFixture(t, "i-1")
	f.env.AfterDo = func(e *runnertest.Env) { e.SetCancel(true) }
	f.want(f.run(), "succeeded")
	if f.ssm.called("ssm:CancelCommand") != 0 {
		t.Errorf("a finished command was cancelled")
	}
}

func TestACancelOfAnEarlierAttemptIsNotRepeated(t *testing.T) {
	f := newFixture(t, "i-1")
	f.ssm.behaviours["i-1"] = behaviour{hang: true}
	cmd := f.ssm.preload(sendComment, t0, "i-1")
	cmd.cancelled = true
	f.presetOp("send-command", sendKey, "done", `{"command_id":"`+cmd.id+`"}`, t0)
	f.presetOp("cancel-command", "cancel-command:5001", "intended", "", t0)
	f.env.Cancel = true
	f.want(f.run(), "cancelled")
	if f.ssm.called("ssm:CancelCommand") != 0 {
		t.Errorf("CancelCommand was called again")
	}
}

func TestReadsFailingTwoMinutesUnknown(t *testing.T) {
	f := newFixture(t, "i-1")
	f.ssm.failAlways["ssm:ListCommands"] = apiError(500, "InternalServerError")
	f.ssm.behaviours["i-1"] = behaviour{hang: true}
	// The send is made; the reads after it then fail.
	out := f.run()
	f.want(out, "unknown")
	if waited := f.clock.Now().Sub(t0); waited < 2*time.Minute {
		t.Errorf("gave up after %s", waited)
	}
	if resultOf(t, out).CommandID == "" {
		t.Errorf("the result does not name the command")
	}
	f.noRawAWSText(out)
}

func TestLongestTimeCountsFromRecordedSend(t *testing.T) {
	f := newFixture(t, "i-1")
	f.timeout = 30 * time.Second
	f.ssm.behaviours["i-1"] = behaviour{hang: true}
	cmd := f.ssm.preload(sendComment, t0.Add(-time.Hour), "i-1")
	f.presetOp("send-command", sendKey, "done", `{"command_id":"`+cmd.id+`"}`, t0.Add(-time.Hour))
	out := f.run()
	f.want(out, "failed")
	if got := f.ssm.called("ssm:CancelCommand"); got != 1 {
		t.Errorf("CancelCommand called %d times", got)
	}
	if waited := f.clock.Now().Sub(t0); waited > 2*time.Minute {
		t.Errorf("waited %s again from the takeover instead of counting from the send", waited)
	}
}

// --- output ----------------------------------------------------------------------------

func TestOutputCutMaskedAndCapped(t *testing.T) {
	t.Run("one instance", func(t *testing.T) {
		f := newFixture(t, "i-1")
		f.masker = func(context.Context, []byte) (func(string) string, error) {
			return func(s string) string { return strings.ReplaceAll(s, "hunter2", "***") }, nil
		}
		var lines []string
		for i := 1; i <= 60; i++ {
			lines = append(lines, fmt.Sprintf("line %d", i))
		}
		lines = append(lines, "pass=hunter2", "esc\x1b[31mred\x00\rend", strings.Repeat("a", 1500))
		f.ssm.behaviours["i-1"] = behaviour{stdout: strings.Join(lines, "\n") + "\n", stderr: "bad\nhunter2 leaked"}
		out := f.run()
		f.want(out, "succeeded")
		log := f.log()
		if !strings.Contains(log, "i-1 (jump-1): Success, exit 0") {
			t.Errorf("no header:\n%s", log)
		}
		if strings.Contains(log, "hunter2") {
			t.Errorf("a secret reached the log:\n%s", log)
		}
		if !strings.Contains(log, "pass=***") {
			t.Errorf("the secret was not masked:\n%s", log)
		}
		if strings.Contains(log, "line 13\n") || !strings.Contains(log, "line 14\n") {
			t.Errorf("not the last 50 lines of stdout:\n%s", log)
		}
		if strings.ContainsAny(log, "\x1b\x00\r") {
			t.Errorf("control characters in the log")
		}
		if !strings.Contains(log, "esc[31mredend") {
			t.Errorf("control characters not removed:\n%s", log)
		}
		for _, l := range f.env.Lines() {
			if len(l.Text) > 1000 && strings.Contains(l.Text, "aaaa") {
				t.Errorf("a line of %d bytes", len(l.Text))
			}
		}
		if !strings.Contains(log, "bad") || strings.Index(log, "line 60") > strings.Index(log, "bad") {
			t.Errorf("stderr should follow stdout:\n%s", log)
		}
	})
	t.Run("a secret is masked before a line is cut", func(t *testing.T) {
		f := newFixture(t, "i-1")
		secret := "s3cr3t-value-0123456789"
		f.masker = func(context.Context, []byte) (func(string) string, error) {
			return func(s string) string { return strings.ReplaceAll(s, secret, "***") }, nil
		}
		f.ssm.behaviours["i-1"] = behaviour{stdout: strings.Repeat("b", 995) + secret + "\n"}
		f.want(f.run(), "succeeded")
		if strings.Contains(f.log(), "s3cr3") {
			t.Errorf("part of a secret reached the log")
		}
	})
	t.Run("the line cap", func(t *testing.T) {
		ids := make([]string, 40)
		for i := range ids {
			ids[i] = fmt.Sprintf("i-%02d", i)
		}
		f := newFixture(t, ids...)
		f.concurrency = 50
		var out50 []string
		for i := 0; i < 50; i++ {
			out50 = append(out50, "x")
		}
		for _, id := range ids {
			f.ssm.behaviours[id] = behaviour{stdout: strings.Join(out50, "\n"), stderr: strings.Join(out50, "\n")}
		}
		out := f.run()
		f.want(out, "succeeded")
		// 101 lines for an instance: 19 fit in 2000 lines, 21 are left out.
		if want := "output of 21 more instances is left out; see command cmd-1 in Systems Manager"; !strings.Contains(f.log(), want) {
			t.Errorf("no cap line %q:\n%s", want, f.log())
		}
		if got := len(f.env.Lines()); got > 2100 {
			t.Errorf("%d lines logged", got)
		}
	})
	t.Run("the byte cap", func(t *testing.T) {
		f := newFixture(t, "i-1", "i-2", "i-3", "i-4")
		f.concurrency = 4
		var big []string
		for i := 0; i < 50; i++ {
			big = append(big, strings.Repeat("y", 1200))
		}
		for _, id := range []string{"i-1", "i-2", "i-3", "i-4"} {
			f.ssm.behaviours[id] = behaviour{stdout: strings.Join(big, "\n"), stderr: strings.Join(big, "\n")}
		}
		out := f.run()
		f.want(out, "succeeded")
		// 100 lines of 1000 bytes: two instances fit in 256 KiB, the third does not.
		if want := "output of 2 more instances is left out; see command cmd-1 in Systems Manager"; !strings.Contains(f.log(), want) {
			t.Errorf("no cap line %q:\n%s", want, f.log())
		}
	})
}

func TestOutputsAndResult(t *testing.T) {
	f := newFixture(t, "i-1", "i-2")
	f.concurrency = 2
	f.ssm.behaviours["i-1"] = behaviour{stdout: "ok"}
	out := f.run()
	f.want(out, "succeeded")
	if out.Outputs["command_id"] != "cmd-1" || out.Outputs["instances"] != "2" || len(out.Outputs) != 2 {
		t.Errorf("outputs = %v", out.Outputs)
	}
	raw := string(out.Result)
	if !strings.Contains(raw, `"command_id":"cmd-1"`) || strings.Contains(raw, "not_started") || strings.Contains(raw, "ok") {
		t.Errorf("result = %s", raw)
	}
	res := resultOf(t, out)
	if len(res.Instances) != 2 || res.Instances[0].ID != "i-1" || res.Instances[0].Name != "jump-1" ||
		res.Instances[0].Status != "Success" || res.Instances[0].ExitCode == nil || *res.Instances[0].ExitCode != 0 {
		t.Errorf("instances = %+v", res.Instances)
	}
	var plain struct {
		Instances []map[string]any `json:"instances"`
	}
	_ = json.Unmarshal(out.Result, &plain)
	if _, has := plain.Instances[0]["exit_code"]; !has {
		t.Errorf("exit_code missing")
	}
}

func TestFailedLegHasNoOutputs(t *testing.T) {
	f := newFixture(t, "i-1")
	f.ssm.behaviours["i-1"] = behaviour{exit: 1}
	out := f.run()
	f.want(out, "failed")
	if want := "the command failed on 1 of 1 instances (i-1: exit 1)"; out.FailureShort != want {
		t.Errorf("FailureShort = %q, want %q", out.FailureShort, want)
	}
	if len(out.Outputs) != 0 {
		t.Errorf("outputs = %v", out.Outputs)
	}
}

func TestNoAWSMessageInFailure(t *testing.T) {
	for name, set := range map[string]func(f *fixture){
		"send refused": func(f *fixture) { f.ssm.failNext["ssm:SendCommand"] = []error{apiError(403, "AccessDeniedException")} },
		"online read": func(f *fixture) {
			f.ssm.failAlways["ssm:DescribeInstanceInformation"] = apiError(403, "AccessDeniedException")
		},
		"invocations": func(f *fixture) {
			f.ssm.failAlways["ssm:ListCommandInvocations"] = apiError(403, "AccessDeniedException")
		},
		"output read": func(f *fixture) {
			f.ssm.failAlways["ssm:GetCommandInvocation"] = apiError(403, "AccessDeniedException")
		},
		"cancel refused": func(f *fixture) { f.ssm.failAlways["ssm:CancelCommand"] = apiError(403, "AccessDeniedException") },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, "i-1")
			f.timeout = 30 * time.Second
			f.ssm.behaviours["i-1"] = behaviour{hang: name == "cancel refused"}
			set(f)
			out := f.run()
			f.noRawAWSText(out)
			if out.State == "succeeded" && name != "output read" {
				t.Errorf("%s: succeeded", name)
			}
		})
	}
}

var _ = runner.ErrAmbiguous

// --- review fixes ----------------------------------------------------------------------

// A takeover after an earlier attempt's timeout cancel, with the invocations
// still Cancelling: no cancel was requested, so the end is the timeout's.
func TestTakeoverAfterATimeoutCancelEndsFailedNotCancelled(t *testing.T) {
	f := newFixture(t, "i-1")
	f.timeout = 30 * time.Second
	f.ssm.behaviours["i-1"] = behaviour{hang: true, cancelReads: 3}
	cmd := f.ssm.preload(sendComment, t0.Add(-time.Hour), "i-1")
	cmd.cancelled = true
	f.presetOp("send-command", sendKey, "done", `{"command_id":"`+cmd.id+`"}`, t0.Add(-time.Hour))
	f.presetOp("cancel-command", "cancel-command:5001", "done", `{"command_id":"`+cmd.id+`"}`, t0.Add(-time.Hour+time.Minute))
	out := f.run()
	f.want(out, "failed")
	if want := "1 instance had not finished after 1m30s"; out.FailureShort != want {
		t.Errorf("FailureShort = %q, want %q", out.FailureShort, want)
	}
	if strings.Contains(f.log(), "A cancel was requested") || f.ssm.called("ssm:CancelCommand") != 0 {
		t.Errorf("the takeover took the timeout for a cancel:\n%s", f.log())
	}
}

func TestTimeoutTextUsesThePlansDurationAndCountsOnATakeoverRead(t *testing.T) {
	t.Run("whole minutes", func(t *testing.T) {
		f := newFixture(t, "i-1", "i-2")
		f.timeout = 10 * time.Minute
		f.ssm.behaviours["i-1"] = behaviour{hang: true}
		f.ssm.behaviours["i-2"] = behaviour{hang: true}
		out := f.run()
		f.want(out, "failed")
		if want := "2 instances had not finished after 22m"; out.FailureShort != want {
			t.Errorf("FailureShort = %q, want %q", out.FailureShort, want)
		}
	})
	t.Run("the first read is already final", func(t *testing.T) {
		f := newFixture(t, "i-1", "i-2")
		f.timeout = 10 * time.Minute
		f.ssm.behaviours["i-1"] = behaviour{hang: true}
		f.ssm.behaviours["i-2"] = behaviour{hang: true}
		cmd := f.ssm.preload(sendComment, t0.Add(-time.Hour), "i-1", "i-2")
		cmd.cancelled = true
		f.presetOp("send-command", sendKey, "done", `{"command_id":"`+cmd.id+`"}`, t0.Add(-time.Hour))
		f.presetOp("cancel-command", "cancel-command:5001", "done", `{"command_id":"`+cmd.id+`"}`, t0.Add(-time.Hour))
		out := f.run()
		f.want(out, "failed")
		if want := "2 instances had not finished after 22m"; out.FailureShort != want {
			t.Errorf("FailureShort = %q, want %q", out.FailureShort, want)
		}
	})
}

// A command can be final while an instance still runs it (MaxErrors 0 stops new
// starts, not running ones): the leg waits for that invocation.
func TestFinalCommandWithARunningInvocationIsWaitedOn(t *testing.T) {
	t.Run("it ends", func(t *testing.T) {
		f := newFixture(t, "i-1", "i-2", "i-3")
		f.concurrency = 2
		f.ssm.earlyFinal = true
		f.ssm.behaviours["i-1"] = behaviour{exit: 3}
		f.ssm.behaviours["i-2"] = behaviour{takes: 4}
		f.ssm.behaviours["i-3"] = behaviour{later: true}
		out := f.run()
		f.want(out, "failed")
		for _, inst := range resultOf(t, out).Instances {
			if inst.ID == "i-2" && inst.Status != "Success" {
				t.Errorf("the leg ended while i-2 was %s", inst.Status)
			}
			if inst.ID == "i-3" && inst.Status != "NotStarted" {
				t.Errorf("i-3 = %s", inst.Status)
			}
		}
	})
	t.Run("it never ends", func(t *testing.T) {
		f := newFixture(t, "i-1", "i-2")
		f.concurrency = 2
		f.timeout = 30 * time.Second
		f.ssm.earlyFinal = true
		f.ssm.behaviours["i-1"] = behaviour{exit: 3}
		f.ssm.behaviours["i-2"] = behaviour{hang: true, ignoreCancel: true}
		out := f.run()
		f.want(out, "unknown")
		if out.FailureShort != "the command may still be running on i-2" {
			t.Errorf("FailureShort = %q", out.FailureShort)
		}
	})
}

func TestASecretWithAControlCharacterIsMasked(t *testing.T) {
	f := newFixture(t, "i-1")
	secret := "ab\rcd-secret"
	f.masker = func(context.Context, []byte) (func(string) string, error) {
		return func(s string) string { return strings.ReplaceAll(s, secret, "***") }, nil
	}
	f.ssm.behaviours["i-1"] = behaviour{stdout: "token=" + secret + "\n"}
	f.want(f.run(), "succeeded")
	if log := f.log(); strings.Contains(log, "cd-secret") || !strings.Contains(log, "token=***") {
		t.Errorf("the secret was not masked:\n%s", log)
	}
}

// A leftover cancel op before the longest time is up is a cancel, even when the
// cancel flag cannot be read now (CancelRequested answers false on a failed read).
func TestLeftoverCancelBeforeTheDeadlineIsNotATimeout(t *testing.T) {
	for name, reads := range map[string]int{"final on the first read": 0, "still cancelling": 3} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, "i-1")
			f.timeout = 10 * time.Minute
			f.ssm.behaviours["i-1"] = behaviour{hang: true, cancelReads: reads}
			cmd := f.ssm.preload(sendComment, t0.Add(-time.Minute), "i-1")
			cmd.cancelled = true
			f.presetOp("send-command", sendKey, "done", `{"command_id":"`+cmd.id+`"}`, t0.Add(-time.Minute))
			f.presetOp("cancel-command", "cancel-command:5001", "done", `{"command_id":"`+cmd.id+`"}`, t0)
			out := f.run() // env.Cancel stays false
			f.want(out, "cancelled")
			if strings.Contains(out.FailureShort, "had not finished") {
				t.Errorf("FailureShort = %q", out.FailureShort)
			}
		})
	}
}
