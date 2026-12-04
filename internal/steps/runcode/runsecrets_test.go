package runcode

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
)

func manifestWithSecrets(t *testing.T, perService ...[]manifest.PlannedSecret) []byte {
	t.Helper()
	var m manifest.Manifest
	for i, secrets := range perService {
		m.Services = append(m.Services, manifest.Service{
			Name:  string(rune('a' + i)),
			Steps: []manifest.StepPlan{{Name: "build", Use: "run-code", Secrets: secrets}, {Name: "tell", Use: "slack-message"}},
		})
	}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestRunSecretsFindsTheValuesOfEverySecretOfTheRun(t *testing.T) {
	sm := &fakeSecrets{values: map[string]string{npmARN: "npm-token-1234", dbARN: "db-password-5678"}}
	check := RunSecretCheck(sm)
	data := manifestWithSecrets(t,
		[]manifest.PlannedSecret{{Env: "NPM_TOKEN", Name: "npm_token", ARN: npmARN}},
		[]manifest.PlannedSecret{{Env: "NPM_TOKEN", Name: "npm_token", ARN: npmARN}, {Env: "DB", Name: "db_password", ARN: dbARN}},
	)
	holds, err := check(context.Background(), data)
	if err != nil || holds == nil {
		t.Fatalf("holds = %v, err = %v", holds != nil, err)
	}
	for text, want := range map[string]bool{
		"npm-token-1234":                     true,
		`{"db": "db-password-5678", "x": 1}`: true,
		"harmless":                           false,
		"":                                   false,
	} {
		if holds(text) != want {
			t.Errorf("holds(%q) = %v, want %v", text, !want, want)
		}
	}
	if len(sm.calls) != 2 {
		t.Errorf("each secret is read once, calls = %v", sm.calls)
	}
	if sm.calls[0].Region != "eu-west-1" && sm.calls[1].Region != "eu-west-1" {
		t.Errorf("the region comes from the ARN, calls = %v", sm.calls)
	}
}

func TestRunSecretsNeedsNothingForARunWithoutSecrets(t *testing.T) {
	sm := &fakeSecrets{}
	holds, err := RunSecretCheck(sm)(context.Background(), manifestWithSecrets(t, nil))
	if err != nil || holds != nil || len(sm.calls) != 0 {
		t.Errorf("holds = %v, err = %v, calls = %v", holds != nil, err, sm.calls)
	}
}

func TestRunSecretsErrorNamesTheSecretNeverItsValue(t *testing.T) {
	sm := &fakeSecrets{values: map[string]string{npmARN: "npm-token-1234"}, errs: map[string]error{dbARN: refusal(403, "AccessDeniedException")}}
	data := manifestWithSecrets(t, []manifest.PlannedSecret{{Env: "NPM_TOKEN", Name: "npm_token", ARN: npmARN}, {Env: "DB", Name: "db_password", ARN: dbARN}})
	_, err := RunSecretCheck(sm)(context.Background(), data)
	if err == nil || !strings.Contains(err.Error(), "db_password") || !strings.Contains(err.Error(), "AccessDenied") || strings.Contains(err.Error(), "npm-token-1234") {
		t.Errorf("err = %v", err)
	}
}

func TestRunSecretMaskerMasksTheValuesAndReadsNothingForARunWithoutSecrets(t *testing.T) {
	sm := &fakeSecrets{values: map[string]string{npmARN: "npm-token-1234"}}
	mask, err := RunSecretMasker(sm)(context.Background(), manifestWithSecrets(t, []manifest.PlannedSecret{{Env: "NPM_TOKEN", Name: "npm_token", ARN: npmARN}}))
	if err != nil || mask == nil || mask(`{"t":"npm-token-1234"}`) != `{"t":"***"}` {
		t.Fatalf("mask = %v, err = %v", mask != nil, err)
	}
	none := &fakeSecrets{}
	mask, err = RunSecretMasker(none)(context.Background(), manifestWithSecrets(t, nil))
	if err != nil || mask != nil || len(none.calls) != 0 {
		t.Errorf("mask = %v, err = %v, reads = %d", mask != nil, err, len(none.calls))
	}
}
