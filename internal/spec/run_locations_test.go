package spec

import (
	"reflect"
	"strings"
	"testing"
)

const aiUse1 = `      ai-use1:
        region: us-east-1
        cluster: yumdrake-tasks
        subnets: [subnet-aaa, subnet-bbb]
        security_groups: [sg-ccc]
        execution_role: arn:aws:iam::111111111111:role/yumdrake-task-execution
        log_group: /yumdrake/tasks
`

func accountsWithLocations(locations string) string {
	return `apiVersion: yumdrake/v1
kind: Accounts
accounts:
  - aws_account: "111111111111"
    run_locations:
` + locations + `    environments:
      - name: dev-1
        label: dev
`
}

func TestRunLocationsParsed(t *testing.T) {
	text := accountsWithLocations(aiUse1 + `      ai-euw1:
        region: eu-west-1
        cluster: other
        subnets: [subnet-111]
        security_groups: [sg-222]
        execution_role: arn:aws:iam::111111111111:role/exec
        task_role: arn:aws:iam::111111111111:role/task
        log_group: /yumdrake/other
        capacity_provider: FARGATE_SPOT
        assign_public_ip: true
`)
	list, problems := ParseAccountList("accounts.yaml", []byte(text))
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	want := map[string]RunLocation{
		"ai-use1": {
			Region: "us-east-1", Cluster: "yumdrake-tasks",
			Subnets: []string{"subnet-aaa", "subnet-bbb"}, SecurityGroups: []string{"sg-ccc"},
			ExecutionRole: "arn:aws:iam::111111111111:role/yumdrake-task-execution", LogGroup: "/yumdrake/tasks",
		},
		"ai-euw1": {
			Region: "eu-west-1", Cluster: "other",
			Subnets: []string{"subnet-111"}, SecurityGroups: []string{"sg-222"},
			ExecutionRole: "arn:aws:iam::111111111111:role/exec", TaskRole: "arn:aws:iam::111111111111:role/task",
			LogGroup: "/yumdrake/other", CapacityProvider: "FARGATE_SPOT", AssignPublicIP: true,
		},
	}
	if got := list.RunLocations["111111111111"]; !reflect.DeepEqual(got, want) {
		t.Errorf("run locations = %+v, want %+v", got, want)
	}
	inv := Inventory{RunLocations: list.RunLocations}
	if location, ok := inv.RunLocation("111111111111", "ai-use1"); !ok || location.Cluster != "yumdrake-tasks" {
		t.Errorf("RunLocation = %+v, %v", location, ok)
	}
	if _, ok := inv.RunLocation("111111111111", "nope"); ok {
		t.Error("an unknown location was found")
	}
	if _, ok := inv.RunLocation("222222222222", "ai-use1"); ok {
		t.Error("a location of another account was found")
	}
}

func TestRunLocationRules(t *testing.T) {
	replace := func(old, new string) string { return strings.Replace(aiUse1, old, new, 1) }
	var eleven strings.Builder
	for i := 0; i < 11; i++ {
		eleven.WriteString(strings.Replace(aiUse1, "ai-use1", "loc-"+string(rune('a'+i)), 1))
	}
	cases := []struct{ name, locations, fragments string }{
		{"eleven locations", eleven.String(), `account "111111111111" has 11 run locations, at most 10 are allowed`},
		{"missing region", replace("        region: us-east-1\n", ""), `account "111111111111", run location "ai-use1": missing required field "region"`},
		{"missing cluster", replace("        cluster: yumdrake-tasks\n", ""), `run location "ai-use1": missing required field "cluster"`},
		{"missing execution_role", replace("        execution_role: arn:aws:iam::111111111111:role/yumdrake-task-execution\n", ""), `run location "ai-use1": missing required field "execution_role"`},
		{"missing log_group", replace("        log_group: /yumdrake/tasks\n", ""), `run location "ai-use1": missing required field "log_group"`},
		{"no subnets", replace("[subnet-aaa, subnet-bbb]", "[]"), `run location "ai-use1": subnets`},
		{"seventeen subnets", replace("[subnet-aaa, subnet-bbb]", "["+strings.TrimSuffix(strings.Repeat("subnet-a,", 17), ",")+"]"), `run location "ai-use1": subnets has 17 entries, at most 16 are allowed`},
		{"no security groups", replace("[sg-ccc]", "[]"), `run location "ai-use1": security_groups`},
		{"six security groups", replace("[sg-ccc]", "["+strings.TrimSuffix(strings.Repeat("sg-a,", 6), ",")+"]"), `run location "ai-use1": security_groups has 6 entries, at most 5 are allowed`},
		{"execution role of another account", replace("111111111111:role", "222222222222:role"), `run location "ai-use1": execution_role is in account "222222222222", but the location is in account "111111111111"`},
		{"execution role is not a role", replace("arn:aws:iam::111111111111:role/yumdrake-task-execution", "arn:aws:iam::111111111111:user/bob"), `run location "ai-use1": execution_role`},
		{"task role of another account", replace("        log_group", "        task_role: arn:aws:iam::222222222222:role/t\n        log_group"), `run location "ai-use1": task_role is in account "222222222222"`},
		{"capacity provider", replace("        log_group", "        capacity_provider: EC2\n        log_group"), `run location "ai-use1": capacity_provider`},
		{"cluster ARN", replace("cluster: yumdrake-tasks", "cluster: arn:aws:ecs:us-east-1:222222222222:cluster/yumdrake-tasks"), `run location "ai-use1": cluster "arn:aws:ecs:us-east-1:222222222222:cluster/yumdrake-tasks" is not an ECS cluster name`},
		{"log group ARN", replace("log_group: /yumdrake/tasks", "log_group: arn:aws:logs:us-east-1:222222222222:log-group:/yumdrake/tasks"), `run location "ai-use1": log_group "arn:aws:logs:us-east-1:222222222222:log-group:/yumdrake/task..." is not a CloudWatch Logs group name`},
		{"cluster too long", replace("cluster: yumdrake-tasks", "cluster: "+strings.Repeat("a", 256)), `run location "ai-use1": cluster`},
		{"bad location name", strings.Replace(aiUse1, "ai-use1", "Not_A_Name", 1), `account "111111111111": run location "Not_A_Name" is invalid`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseAccountList("accounts.yaml", []byte(accountsWithLocations(tc.locations)))
			if len(problems) != 1 {
				t.Fatalf("want one problem, got %d:\n%s", len(problems), problemsText(problems))
			}
			expectProblem(t, problems, tc.fragments)
		})
	}
}

func TestRunLocationsRefusedOnReadOnlyAccount(t *testing.T) {
	text := `apiVersion: yumdrake/v1
kind: Accounts
accounts:
  - aws_account: "111111111111"
    read_only: true
    run_locations:
` + aiUse1
	_, problems := ParseAccountList("accounts.yaml", []byte(text))
	if len(problems) != 1 {
		t.Fatalf("want one problem, got:\n%s", problemsText(problems))
	}
	expectProblem(t, problems, `account "111111111111" is read_only, so it cannot have run location "ai-use1"`)
}

func TestRunLocationNamesAcceptedShapes(t *testing.T) {
	for _, tc := range []struct{ cluster, group string }{
		{"yumdrake-tasks", "/yumdrake/tasks"},
		{"Tasks_1", "yumdrake.tasks#a-b_c"},
		{strings.Repeat("a", 255), "/" + strings.Repeat("g", 511)},
	} {
		text := strings.NewReplacer("yumdrake-tasks", tc.cluster, "/yumdrake/tasks", tc.group).Replace(aiUse1)
		if _, problems := ParseAccountList("accounts.yaml", []byte(accountsWithLocations(text))); len(problems) > 0 {
			t.Errorf("cluster %.20q, log group %.20q refused:\n%s", tc.cluster, tc.group, problemsText(problems))
		}
	}
}

func TestRunLocationsRefusedOnReadOnlyAccountInAnyForm(t *testing.T) {
	for name, form := range map[string]string{"scalar": "nope", "empty mapping": "{}", "list": "[a]"} {
		text := "apiVersion: yumdrake/v1\nkind: Accounts\naccounts:\n  - aws_account: \"111111111111\"\n    read_only: true\n    run_locations: " + form + "\n"
		_, problems := ParseAccountList("accounts.yaml", []byte(text))
		if len(problems) != 1 {
			t.Errorf("%s: want one problem, got:\n%s", name, problemsText(problems))
			continue
		}
		expectProblem(t, problems, `account "111111111111" is read_only, so it cannot have run_locations`)
	}
}

func runInStep(extra string) string {
	return "  - {name: dump, use: run-code, group: site, image: \"alpine:3.20\", code: \"true\", run_in: ai-use1" + extra + "}\n"
}

func TestRunInParsed(t *testing.T) {
	job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, runInStep(""))))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if step, _ := job.Step("dump"); step.RunIn != "ai-use1" {
		t.Errorf("RunIn = %q", step.RunIn)
	}
}

func TestRunInOnlyOnRunCode(t *testing.T) {
	step := `  - {name: x, use: s3-action, do: delete, group: site, target: "s3://b/k/", account: "111111111111", run_in: ai-use1}` + "\n"
	_, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, step)))
	expectProblem(t, problems, `run_in is only allowed on run-code steps, but step "x" uses "s3-action"`)
}

func TestRunInTakesNoPlaceholders(t *testing.T) {
	step := strings.Replace(runInStep(""), "run_in: ai-use1", `run_in: "{env}"`, 1)
	_, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, step)))
	expectProblem(t, problems, `step "dump": run_in is written out: it takes no placeholders`)
}

func TestRunInMustBeAName(t *testing.T) {
	step := strings.Replace(runInStep(""), "run_in: ai-use1", "run_in: Not_A_Name", 1)
	_, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, step)))
	expectProblem(t, problems, `run_in "Not_A_Name" is invalid`)
}

func TestRunInWithCacheRefused(t *testing.T) {
	_, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, runInStep(", cache: true"))))
	expectProblem(t, problems, "run_in cannot be used together with cache: true")
}

const runInAccounts = `apiVersion: yumdrake/v1
kind: Accounts
accounts:
  - aws_account: "111111111111"
    run_locations:
` + aiUse1 + `    environments:
      - name: e1
        label: dev
  - aws_account: "222222222222"
    environments:
      - name: e2
        label: dev
`

func runInInventory(t *testing.T, serviceEnvironments string) Inventory {
	t.Helper()
	list, problems := ParseAccountList("accounts.yaml", []byte(runInAccounts))
	if len(problems) > 0 {
		t.Fatalf("accounts: %v", problems)
	}
	service, problems := ParseService("services/site.yaml", []byte("apiVersion: yumdrake/v1\nkind: Service\nname: site\nenvironments:\n"+serviceEnvironments))
	if len(problems) > 0 {
		t.Fatalf("service: %v", problems)
	}
	inv, problems := list.BuildInventory("accounts.yaml", []Service{service})
	if len(problems) > 0 {
		t.Fatalf("inventory: %v", problems)
	}
	return inv
}

const bothEnvironments = "  e1:\n    vars: {a: b}\n  e2:\n    vars: {a: b}\n"

func TestRunInLocationMustExist(t *testing.T) {
	cases := []struct {
		name, serviceEnvironments, extra, want string
	}{
		{"account without the location", bothEnvironments, "",
			`step "dump" runs in "ai-use1", but account 222222222222 (environment "e2") has no run location "ai-use1"`},
		{"when is false there", bothEnvironments, `, when: '{env} == "e1"'`, ""},
		{"no service of the group there", "  e1:\n    vars: {a: b}\n", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inv := runInInventory(t, tc.serviceEnvironments)
			job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, runInStep(tc.extra))))
			if len(problems) > 0 {
				t.Fatalf("parse: %v", problems)
			}
			problems = ValidateJob(job, inv)
			if tc.want == "" {
				if len(problems) > 0 {
					t.Fatalf("want valid, got %v", problems)
				}
				return
			}
			expectProblem(t, problems, tc.want)
		})
	}
}
