package resolve_test

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// withSecretRefs makes the plan know the named secrets as full references,
// so their rotate-by dates reach the plan.
func withSecretRefs(h *frontendHarness, known map[string]store.Secret) {
	h.deps.SecretsAccount = refsAccount
	h.deps.SecretsPrefix = "yumdrake-jobs/"
	h.deps.SecretByName = func(_ context.Context, name string) (store.Secret, error) {
		sec, ok := known[name]
		if !ok {
			return store.Secret{}, store.ErrNotFound
		}
		sec.Name = name
		return sec, nil
	}
}

func rotationNow() time.Time {
	return time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
}

func dayOf(t time.Time) *time.Time {
	day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	return &day
}

func TestAPlanWarnsAboutAnOverdueSecretAndStillSucceeds(t *testing.T) {
	now := rotationNow()
	h, task := newFrontendHarness(t, []spec.Step{runCodeStepWithSecrets()})
	h.deps.Now = func() time.Time { return now }
	withSecretRefs(h, map[string]store.Secret{"npm_token": {ARN: npmRefARN, RotateBy: dayOf(now.AddDate(0, 0, -1))}})
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	c, ok := check(m, "site", "secrets rotated build")
	want := `secret "npm_token" was due for rotation on 2026-12-11`
	if !ok || c.Status != "warning" || !strings.Contains(c.Detail, want) || strings.Contains(c.Detail, "arn:") {
		t.Errorf("check = %+v (%v), want warning containing %q and no ARN", c, ok, want)
	}
	plan := serviceOf(t, m, "site").Steps[0]
	if wantPins := []manifest.PlannedSecret{{Env: "NPM_TOKEN", Name: "npm_token", ARN: npmRefARN}}; !reflect.DeepEqual(plan.Secrets, wantPins) {
		t.Errorf("plan secrets = %+v, want %+v", plan.Secrets, wantPins)
	}
	loggedAsWarning := false
	for _, line := range strings.Split(h.env.text(), "\n") {
		if strings.HasPrefix(line, "warn: ") && strings.Contains(line, "secrets rotated build") {
			loggedAsWarning = true
		}
	}
	if !loggedAsWarning {
		t.Errorf("the log does not show the rotation check at warn level:\n%s", h.env.text())
	}
}

func TestAPlanHasNoRotationCheckForASecretDueToday(t *testing.T) {
	now := rotationNow()
	h, task := newFrontendHarness(t, []spec.Step{runCodeStepWithSecrets()})
	h.deps.Now = func() time.Time { return now }
	withSecretRefs(h, map[string]store.Secret{"npm_token": {ARN: npmRefARN, RotateBy: dayOf(now)}})
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	if c, ok := check(m, "site", "secrets rotated build"); ok {
		t.Errorf("a secret due today got a rotation check: %+v", c)
	}
}

func TestAPlanHasNoRotationCheckWithoutADate(t *testing.T) {
	now := rotationNow()
	h, task := newFrontendHarness(t, []spec.Step{runCodeStepWithSecrets()})
	h.deps.Now = func() time.Time { return now }
	withSecretRefs(h, map[string]store.Secret{"npm_token": {ARN: npmRefARN}})
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	if c, ok := check(m, "site", "secrets rotated build"); ok {
		t.Errorf("a secret without a rotate-by date got a rotation check: %+v", c)
	}
}
