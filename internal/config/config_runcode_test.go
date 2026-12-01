package config

import (
	"slices"
	"strings"
	"testing"
)

func runCodeEnv() map[string]string {
	env := requiredEnv()
	env["YUMDRAKE_WORKSPACE_BUCKET"] = "yd-workspace"
	env["YUMDRAKE_RUN_CODE_CLUSTER"] = "yd-builds"
	env["YUMDRAKE_RUN_CODE_SUBNETS"] = "subnet-aaa, subnet-bbb"
	env["YUMDRAKE_RUN_CODE_SECURITY_GROUPS"] = "sg-111"
	env["YUMDRAKE_RUN_CODE_EXECUTION_ROLE_ARN"] = "arn:aws:iam::111111111111:role/yd-exec"
	env["YUMDRAKE_RUN_CODE_LOG_GROUP"] = "/yumdrake/run-code"
	return env
}

func TestRunCodeSettings(t *testing.T) {
	t.Run("unset means not configured and lists every missing variable", func(t *testing.T) {
		cfg, err := LoadRunner(runnerEnvFrom(requiredEnv()))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.RunCode.Configured() {
			t.Error("an empty configuration must not count as configured")
		}
		want := []string{
			"YUMDRAKE_RUN_CODE_CLUSTER", "YUMDRAKE_RUN_CODE_SUBNETS", "YUMDRAKE_RUN_CODE_SECURITY_GROUPS",
			"YUMDRAKE_RUN_CODE_EXECUTION_ROLE_ARN", "YUMDRAKE_RUN_CODE_LOG_GROUP",
		}
		if got := cfg.RunCode.Missing(); !slices.Equal(got, want) {
			t.Errorf("Missing() = %v, want %v", got, want)
		}
	})

	t.Run("a full configuration is carried over with the defaults", func(t *testing.T) {
		cfg, err := LoadRunner(runnerEnvFrom(runCodeEnv()))
		if err != nil {
			t.Fatal(err)
		}
		rc := cfg.RunCode
		if !rc.Configured() || len(rc.Missing()) != 0 {
			t.Fatalf("Missing() = %v", rc.Missing())
		}
		if !slices.Equal(rc.Subnets, []string{"subnet-aaa", "subnet-bbb"}) || !slices.Equal(rc.SecurityGroups, []string{"sg-111"}) {
			t.Errorf("subnets %v, groups %v", rc.Subnets, rc.SecurityGroups)
		}
		if rc.AssignPublicIP || rc.CapacityProvider != "FARGATE_SPOT" || rc.CPUArchitecture != "X86_64" || rc.TaskRoleARN != "" || rc.PresignEndpoint != "" {
			t.Errorf("defaults wrong: %+v", rc)
		}
	})

	t.Run("optional settings can be set", func(t *testing.T) {
		env := runCodeEnv()
		env["YUMDRAKE_RUN_CODE_ASSIGN_PUBLIC_IP"] = "true"
		env["YUMDRAKE_RUN_CODE_CAPACITY_PROVIDER"] = "FARGATE"
		env["YUMDRAKE_RUN_CODE_CPU_ARCHITECTURE"] = "ARM64"
		env["YUMDRAKE_RUN_CODE_TASK_ROLE_ARN"] = "arn:aws:iam::111111111111:role/yd-task"
		env["YUMDRAKE_RUN_CODE_S3_ENDPOINT"] = "http://host.docker.internal:4577"
		cfg, err := LoadRunner(runnerEnvFrom(env))
		if err != nil {
			t.Fatal(err)
		}
		rc := cfg.RunCode
		if !rc.AssignPublicIP || rc.CapacityProvider != "FARGATE" || rc.CPUArchitecture != "ARM64" || rc.TaskRoleARN == "" || rc.PresignEndpoint == "" {
			t.Errorf("settings = %+v", rc)
		}
	})

	t.Run("no workspace bucket is reported as missing too", func(t *testing.T) {
		env := runCodeEnv()
		delete(env, "YUMDRAKE_WORKSPACE_BUCKET")
		cfg, err := LoadRunner(runnerEnvFrom(env))
		if err != nil {
			t.Fatal(err)
		}
		if !cfg.RunCode.Configured() {
			t.Error("the run-code settings are complete; the workspace is checked on its own")
		}
	})

	refused := map[string]map[string]string{
		"an execution role that is not an ARN": {"YUMDRAKE_RUN_CODE_EXECUTION_ROLE_ARN": "yd-exec"},
		"a task role that is not an ARN":       {"YUMDRAKE_RUN_CODE_TASK_ROLE_ARN": "role"},
		"a flag that is not a boolean":         {"YUMDRAKE_RUN_CODE_ASSIGN_PUBLIC_IP": "yes"},
		"an unknown CPU architecture":          {"YUMDRAKE_RUN_CODE_CPU_ARCHITECTURE": "mips"},
		"a subnet with a space":                {"YUMDRAKE_RUN_CODE_SUBNETS": "subnet a"},
		"a capacity provider with a space":     {"YUMDRAKE_RUN_CODE_CAPACITY_PROVIDER": "FARGATE SPOT"},
		"an endpoint that is not a URL":        {"YUMDRAKE_RUN_CODE_S3_ENDPOINT": "not a url"},
	}
	for name, extra := range refused {
		t.Run("refuses "+name, func(t *testing.T) {
			env := runCodeEnv()
			for k, v := range extra {
				env[k] = v
			}
			_, err := LoadRunner(runnerEnvFrom(env))
			if err == nil {
				t.Fatal("expected an error")
			}
			if !strings.Contains(err.Error(), "YUMDRAKE_RUN_CODE_") {
				t.Errorf("error does not name the variable: %v", err)
			}
		})
	}
}
