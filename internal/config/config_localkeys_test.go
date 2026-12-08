package config

import (
	"encoding/base64"
	"strings"
	"testing"
)

const (
	varOrchestratorKey = "YUMDRAKE_LOCAL_SECRET_KEY"
	varSharedKey       = "YUMDRAKE_LOCAL_SHARED_SECRET_KEY"
	varDeployPublicKey = "YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY"
	varRunnerKey       = "YUMDRAKE_LOCAL_RUNNER_SECRET_KEY"
)

func TestLocalKeysLoadPerService(t *testing.T) {
	orch, err := LoadOrchestrator(envFrom(requiredEnv()))
	if err != nil {
		t.Fatalf("LoadOrchestrator: %v", err)
	}
	if orch.LocalSecretKey.Reveal() != strings.Repeat("*", 32) ||
		orch.LocalSharedSecretKey.Reveal() != strings.Repeat("+", 32) ||
		len(orch.LocalDeployPublicKey.Reveal()) != 32 ||
		orch.LocalRunnerSecretKey.Reveal() != "" {
		t.Error("the orchestrator did not load exactly its own three settings")
	}
	run, err := LoadRunner(runnerEnvFrom(requiredEnv()))
	if err != nil {
		t.Fatalf("LoadRunner: %v", err)
	}
	if run.LocalSharedSecretKey.Reveal() != strings.Repeat("+", 32) ||
		run.LocalRunnerSecretKey.Reveal() != strings.Repeat(",", 32) ||
		run.LocalSecretKey.Reveal() != "" {
		t.Error("the runner did not load exactly its own two settings")
	}
}

func TestLocalKeysWrongCombinations(t *testing.T) {
	allFour := []string{varOrchestratorKey, varSharedKey, varDeployPublicKey, varRunnerKey}
	otherKey := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("o", 32)))

	type tc struct {
		name string
		set  map[string]string
		want string // variable the error names; the refusal also names all four
	}
	orchestrator := []tc{
		{"orchestrator key missing", map[string]string{varOrchestratorKey: ""}, varOrchestratorKey},
		{"shared key missing", map[string]string{varSharedKey: ""}, varSharedKey},
		{"public key missing", map[string]string{varDeployPublicKey: ""}, varDeployPublicKey},
		{"public key not a key", map[string]string{varDeployPublicKey: base64.StdEncoding.EncodeToString([]byte("short"))}, varDeployPublicKey},
		{"shared key not base64", map[string]string{varSharedKey: "not base64 !!"}, varSharedKey},
		{"runner key set on the orchestrator", map[string]string{varRunnerKey: otherKey}, varRunnerKey},
		{"orchestrator and shared keys equal", map[string]string{varSharedKey: validSecretKey}, varSharedKey},
	}
	runner := []tc{
		{"runner key missing", map[string]string{varRunnerKey: ""}, varRunnerKey},
		{"shared key missing", map[string]string{varSharedKey: ""}, varSharedKey},
		{"shared key wrong length", map[string]string{varSharedKey: "c2hvcnQ="}, varSharedKey},
		{"orchestrator key still set", map[string]string{varOrchestratorKey: validSecretKey}, varOrchestratorKey},
		{"runner and shared keys equal", map[string]string{varRunnerKey: validSharedKey}, varRunnerKey},
	}
	check := func(t *testing.T, err error, want string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %v, want one naming %s", err, want)
		}
		if strings.Contains(err.Error(), validSecretKey) || strings.Contains(err.Error(), validSharedKey) || strings.Contains(err.Error(), validRunnerKey) {
			t.Errorf("error echoes a key: %v", err)
		}
	}
	for _, c := range orchestrator {
		t.Run("orchestrator/"+c.name, func(t *testing.T) {
			env := requiredEnv()
			env[varRunnerKey] = ""
			for k, v := range c.set {
				env[k] = v
			}
			_, err := LoadOrchestrator(envFrom(env))
			check(t, err, c.want)
			if strings.Contains(c.name, "set on the") {
				for _, name := range allFour {
					if !strings.Contains(err.Error(), name) {
						t.Errorf("refusal does not name %s: %v", name, err)
					}
				}
			}
		})
	}
	for _, c := range runner {
		t.Run("runner/"+c.name, func(t *testing.T) {
			env := requiredEnv()
			for k, v := range c.set {
				env[k] = v
			}
			// runnerEnvFrom drops the orchestrator's key, so build the runner's by hand.
			run := map[string]string{}
			for k, v := range env {
				run[k] = v
			}
			delete(run, varDeployPublicKey)
			if _, set := c.set[varOrchestratorKey]; !set {
				delete(run, varOrchestratorKey)
			}
			if _, set := c.set[varRunnerKey]; !set {
				run[varRunnerKey] = validRunnerKey
			}
			_, err := LoadRunner(envFrom(run))
			check(t, err, c.want)
			if strings.Contains(c.name, "still set") {
				for _, name := range allFour {
					if !strings.Contains(err.Error(), name) {
						t.Errorf("refusal does not name %s: %v", name, err)
					}
				}
			}
		})
	}
}

func TestLocalKeysPublicDemoValuesRefusedOutsideDev(t *testing.T) {
	// The orchestrator's variable also refuses the dev-compose key, and a
	// private key in it is allowed outside dev.
	values := []struct {
		label, variable, value string
		public                 bool
	}{
		{"demo", varOrchestratorKey, DemoSecretKey, true},
		{"dev compose", varOrchestratorKey, DevComposeSecretKey, true},
		{"private", varOrchestratorKey, validSecretKey, false},
		{"demo", varSharedKey, DemoSharedSecretKey, true},
		{"demo", varDeployPublicKey, DemoDeployPublicKey, true},
		{"demo", varRunnerKey, DemoRunnerSecretKey, true},
	}
	for _, service := range []string{"orchestrator", "runner"} {
		for _, v := range values {
			if (service == "runner" && (v.variable == varOrchestratorKey || v.variable == varDeployPublicKey)) ||
				(service == "orchestrator" && v.variable == varRunnerKey) {
				continue
			}
			for _, tc := range []struct {
				env     string
				wantErr bool
			}{{"prod", v.public}, {"", v.public}, {"dev", false}} {
				t.Run(service+"/"+v.label+" "+v.variable+"/env="+tc.env, func(t *testing.T) {
					env := requiredEnv()
					env["YUMDRAKE_PUBLIC_URL"] = "http://localhost:18280"
					if tc.env != "" {
						env["YUMDRAKE_ENV"] = tc.env
					}
					env[v.variable] = v.value
					var err error
					if service == "orchestrator" {
						_, err = LoadOrchestrator(envFrom(env))
					} else {
						_, err = LoadRunner(runnerEnvFrom(env))
					}
					if !tc.wantErr {
						if err != nil {
							t.Fatalf("error = %v, want none", err)
						}
						return
					}
					if err == nil || !strings.Contains(err.Error(), v.variable) {
						t.Fatalf("error = %v, want one naming %s", err, v.variable)
					}
					if strings.Contains(err.Error(), v.value) {
						t.Errorf("error echoes the value: %v", err)
					}
				})
			}
		}
	}
}

func TestLocalKeysIgnoredInKMSMode(t *testing.T) {
	env := requiredEnv()
	env["YUMDRAKE_SECRETS_MODE"] = "kms"
	env["YUMDRAKE_KMS_KEY_ID"] = "alias/yumdrake"
	for _, name := range []string{varOrchestratorKey, varSharedKey, varDeployPublicKey} {
		delete(env, name)
	}
	if _, err := LoadOrchestrator(envFrom(env)); err != nil {
		t.Errorf("orchestrator in kms mode without the local keys: %v", err)
	}
	if _, err := LoadRunner(envFrom(env)); err != nil {
		t.Errorf("runner in kms mode without the local keys: %v", err)
	}
}

func TestLocalKeysRefuseALowOrderDeployPublicKey(t *testing.T) {
	one := make([]byte, 32)
	one[0] = 1 // the point of order 4
	for name, key := range map[string][]byte{"all zero": make([]byte, 32), "low order": one} {
		t.Run(name, func(t *testing.T) {
			env := requiredEnv()
			env[varDeployPublicKey] = base64.StdEncoding.EncodeToString(key)
			_, err := LoadOrchestrator(envFrom(env))
			if err == nil || !strings.Contains(err.Error(), varDeployPublicKey) {
				t.Fatalf("error = %v, want one naming %s", err, varDeployPublicKey)
			}
		})
	}
}

func TestLocalKeysRefuseADemoValueInAnyVariableOutsideDev(t *testing.T) {
	// A public value pasted into the wrong variable is still public.
	env := requiredEnv()
	env[varSharedKey] = DemoRunnerSecretKey
	if _, err := LoadOrchestrator(envFrom(env)); err == nil || !strings.Contains(err.Error(), varSharedKey) {
		t.Fatalf("a demo runner key in the shared variable: error = %v, want one naming %s", err, varSharedKey)
	}
	env = requiredEnv()
	env[varSharedKey] = DevComposeSecretKey
	if _, err := LoadOrchestrator(envFrom(env)); err == nil || !strings.Contains(err.Error(), varSharedKey) {
		t.Fatalf("a dev key in the shared variable: error = %v, want one naming %s", err, varSharedKey)
	}
	env = requiredEnv()
	env[varOrchestratorKey] = DemoSharedSecretKey
	if _, err := LoadOrchestrator(envFrom(env)); err == nil || !strings.Contains(err.Error(), varOrchestratorKey) {
		t.Fatalf("a demo shared key in the orchestrator variable: error = %v, want one naming %s", err, varOrchestratorKey)
	}
	// In dev it is allowed.
	env = requiredEnv()
	env["YUMDRAKE_ENV"] = "dev"
	env["YUMDRAKE_PUBLIC_URL"] = "http://localhost:8080"
	env[varSharedKey] = DemoRunnerSecretKey
	if _, err := LoadOrchestrator(envFrom(env)); err != nil {
		t.Errorf("dev with a demo value: %v", err)
	}
}
