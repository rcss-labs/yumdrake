package terraducktel

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
	tdt "github.com/rcss-labs/yumdrake/internal/terraducktel"
	"github.com/rcss-labs/yumdrake/internal/terraducktel/tdtfake"
)

const (
	driftConnection    = "prod-tdt"
	driftWorkspaceID   = "ws-drift-1"
	driftWorkspaceName = "prod-network"
	driftStepName      = "drift"
	driftLegID         = 901
	driftRunID         = 88
	driftKey           = "tdt_drift-test-key-7f3a9c"
	driftWrongKey      = "tdt_drift-wrong-key-0000"
)

var driftNowTime = time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)

type driftClock struct{ now time.Time }

func (c driftClock) Now() time.Time                                   { return c.now }
func (c driftClock) Sleep(ctx context.Context, _ time.Duration) error { return ctx.Err() }

type driftFixture struct {
	t    *testing.T
	srv  *tdtfake.Server
	key  string
	env  *runnertest.Env
	plan manifest.TerraDuckTelPlan
}

func newDriftFixture(t *testing.T) *driftFixture {
	t.Helper()
	return &driftFixture{
		t:   t,
		srv: tdtfake.New(t, driftKey),
		key: driftKey,
		env: &runnertest.Env{Attempt: 1},
		plan: manifest.TerraDuckTelPlan{
			Connection:    driftConnection,
			WorkspaceID:   driftWorkspaceID,
			WorkspaceName: driftWorkspaceName,
		},
	}
}

func (f *driftFixture) run() queue.Outcome {
	f.t.Helper()
	cl, err := tdt.New(f.srv.URL, f.key, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	raw, err := json.Marshal(manifest.Manifest{ID: "m1", RunID: driftRunID,
		Services: []manifest.Service{{Name: "site", Steps: []manifest.StepPlan{{
			Name: driftStepName, Use: spec.UseTerraDuckTelDrift, TerraDuckTel: &f.plan,
		}}}}})
	if err != nil {
		f.t.Fatal(err)
	}
	task := queue.Claimed{
		Leg:  store.Leg{ID: driftLegID, RunID: driftRunID, Kind: "step", Service: "site", Attempt: 1},
		Run:  store.Run{ID: driftRunID, Manifest: raw},
		Step: &store.RunStep{Name: driftStepName, Use: spec.UseTerraDuckTelDrift},
	}
	deps := Deps{
		Client: func(context.Context, string) (tdt.API, error) { return cl, nil },
		Clock:  driftClock{now: driftNowTime},
	}
	return NewDrift(deps).Execute(context.Background(), f.env, task)
}

func driftWant(t *testing.T, out queue.Outcome, state string, logs string) {
	t.Helper()
	if out.State != state {
		t.Fatalf("outcome = %q %q (%s), want %q\nlog:\n%s", out.State, out.FailureShort, out.FailureDetail, state, logs)
	}
}

func driftLog(f *driftFixture) string {
	var b strings.Builder
	for _, l := range f.env.Lines() {
		b.WriteString(l.Level + ": " + l.Text + "\n")
	}
	return b.String()
}

func driftReport(hasDrift bool, detectedAt *time.Time) tdt.DriftReport {
	return tdt.DriftReport{
		WorkspaceID:    driftWorkspaceID,
		HasDrift:       hasDrift,
		DetectedAt:     detectedAt,
		ModifiedCount:  2,
		UntrackedCount: 1,
		DeletedCount:   0,
		MismatchCount:  0,
		Resources: []tdt.DriftResource{
			{Address: "aws_instance.web", Type: "aws_instance", DriftType: "modified"},
			{Address: "aws_s3_bucket.logs", Type: "aws_s3_bucket", DriftType: "modified"},
			{Address: "aws_security_group.extra", Type: "aws_security_group", DriftType: "untracked"},
		},
	}
}

func driftAt(d time.Duration) *time.Time {
	t := driftNowTime.Add(d)
	return &t
}

func TestDriftCleanReportSucceeds(t *testing.T) {
	f := newDriftFixture(t)
	f.srv.SetDrift(driftWorkspaceID, driftReport(false, driftAt(-10*time.Minute)))
	f.plan.MaxAge = time.Hour

	out := f.run()
	driftWant(t, out, "succeeded", driftLog(f))
	if out.Outputs["drifted"] != "false" {
		t.Errorf("drifted output = %q, want false", out.Outputs["drifted"])
	}
	if out.Outputs["workspace_id"] != driftWorkspaceID {
		t.Errorf("workspace_id output = %q", out.Outputs["workspace_id"])
	}
	if want := driftAt(-10 * time.Minute).UTC().Format(time.RFC3339); out.Outputs["detected_at"] != want {
		t.Errorf("detected_at output = %q, want %q", out.Outputs["detected_at"], want)
	}
}

func TestDriftDriftedWithFailOnDriftedFailsAndListsCountsAndAddresses(t *testing.T) {
	f := newDriftFixture(t)
	f.srv.SetDrift(driftWorkspaceID, driftReport(true, driftAt(-time.Minute)))
	f.plan.FailOn = spec.TerraDuckTelFailOnDrifted

	out := f.run()
	driftWant(t, out, "failed", driftLog(f))
	for _, want := range []string{"modified 2", "untracked 1", "deleted 0", "mismatch 0"} {
		if !strings.Contains(out.FailureShort, want) {
			t.Errorf("failure %q does not name %q", out.FailureShort, want)
		}
	}
	for _, addr := range []string{"aws_instance.web", "aws_s3_bucket.logs", "aws_security_group.extra"} {
		if !strings.Contains(out.FailureDetail, addr) {
			t.Errorf("failure detail %q does not list %s", out.FailureDetail, addr)
		}
	}
}

func TestDriftDriftedWithoutFailOnSucceedsWithDriftedTrue(t *testing.T) {
	f := newDriftFixture(t)
	f.srv.SetDrift(driftWorkspaceID, driftReport(true, driftAt(-time.Minute)))

	out := f.run()
	driftWant(t, out, "succeeded", driftLog(f))
	if out.Outputs["drifted"] != "true" {
		t.Errorf("drifted output = %q, want true", out.Outputs["drifted"])
	}
}

func TestDriftReportOlderThanMaxAgeFails(t *testing.T) {
	f := newDriftFixture(t)
	f.srv.SetDrift(driftWorkspaceID, driftReport(false, driftAt(-2*time.Hour)))
	f.plan.MaxAge = time.Hour

	out := f.run()
	driftWant(t, out, "failed", driftLog(f))
	if !strings.Contains(out.FailureShort, "max_age") {
		t.Errorf("failure %q does not name max_age", out.FailureShort)
	}
}

func TestDriftReportWithoutDetectedAtFailsWhenMaxAgeIsSet(t *testing.T) {
	f := newDriftFixture(t)
	f.srv.SetDrift(driftWorkspaceID, driftReport(false, nil))
	f.plan.MaxAge = time.Hour

	out := f.run()
	driftWant(t, out, "failed", driftLog(f))
}

func TestDriftNoReportYetFails(t *testing.T) {
	f := newDriftFixture(t)

	out := f.run()
	driftWant(t, out, "failed", driftLog(f))
	if !strings.Contains(out.FailureShort, "no drift report") {
		t.Errorf("failure %q does not say there is no drift report", out.FailureShort)
	}
}

func TestDriftRefusedKeyFails(t *testing.T) {
	f := newDriftFixture(t)
	f.srv.SetDrift(driftWorkspaceID, driftReport(false, driftAt(-time.Minute)))
	f.key = driftWrongKey

	out := f.run()
	driftWant(t, out, "failed", driftLog(f))
	if !strings.Contains(out.FailureShort, "was refused") {
		t.Errorf("failure %q does not say the key was refused", out.FailureShort)
	}
}

func TestDriftKeyNeverAppearsInLogsOrOutcome(t *testing.T) {
	cases := map[string]func(f *driftFixture){
		"clean report": func(f *driftFixture) {
			f.srv.SetDrift(driftWorkspaceID, driftReport(false, driftAt(-time.Minute)))
		},
		"refused key": func(f *driftFixture) {
			f.srv.SetDrift(driftWorkspaceID, driftReport(false, driftAt(-time.Minute)))
			f.key = driftWrongKey
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			f := newDriftFixture(t)
			setup(f)
			out := f.run()
			secret := f.key
			if strings.Contains(driftLog(f), secret) || strings.Contains(out.FailureShort, secret) ||
				strings.Contains(out.FailureDetail, secret) || strings.Contains(string(out.Result), secret) {
				t.Fatalf("the key appeared in a log line or in the outcome")
			}
			if out.Result != nil && !json.Valid(out.Result) {
				t.Fatalf("result is not JSON: %s", out.Result)
			}
		})
	}
}
