package spec

import (
	"strings"
	"testing"
)

// An account marked read_only has no environments. It can be read from (versions.account,
// source_account, from_account) and never changed.
const readOnlyAccounts = `apiVersion: yumdrake/v1
kind: Accounts
accounts:
  - aws_account: "111111111111"
    environments:
      - name: dev-1
        label: dev
  - aws_account: "999999999999"
    read_only: true
`

func TestParseAccountListReturnsReadOnlyAccounts(t *testing.T) {
	list, problems := ParseAccountList("accounts.yaml", []byte(readOnlyAccounts))
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	if len(list.Environments) != 1 || list.Environments[0].Name != "dev-1" {
		t.Errorf("environments = %+v, want dev-1 only", list.Environments)
	}
	if len(list.ReadOnly) != 1 || list.ReadOnly[0] != "999999999999" {
		t.Errorf("read-only accounts = %v, want [999999999999]", list.ReadOnly)
	}
	// The older entry point still parses the file and returns only the environments.
	envs, problems := ParseAccounts("accounts.yaml", []byte(readOnlyAccounts))
	if len(problems) > 0 || len(envs) != 1 {
		t.Errorf("ParseAccounts = %v, %v", envs, problems)
	}
}

func TestReadOnlyAccountRules(t *testing.T) {
	for name, tc := range map[string]struct{ account, want string }{
		"with environments": {"  - aws_account: \"999999999999\"\n    read_only: true\n    environments:\n      - name: prod-1\n        label: prod\n",
			`account "999999999999" is read_only, so it has no environments`},
		"read_only false still needs environments": {"  - aws_account: \"999999999999\"\n    read_only: false\n",
			`missing required field "environments"`},
		"not a boolean": {"  - aws_account: \"999999999999\"\n    read_only: yes please\n",
			"read_only must be a boolean"},
	} {
		t.Run(name, func(t *testing.T) {
			text := "apiVersion: yumdrake/v1\nkind: Accounts\naccounts:\n  - aws_account: \"111111111111\"\n    environments:\n      - name: dev-1\n        label: dev\n" + tc.account
			_, problems := ParseAccountList("accounts.yaml", []byte(text))
			if !strings.Contains(problemsText(problems), tc.want) {
				t.Errorf("problems %v, want one with %q", problems, tc.want)
			}
		})
	}
}

func TestOnlyReadOnlyAccountsStillNeedAnEnvironment(t *testing.T) {
	text := "apiVersion: yumdrake/v1\nkind: Accounts\naccounts:\n  - aws_account: \"999999999999\"\n    read_only: true\n"
	list, problems := ParseAccountList("accounts.yaml", []byte(text))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	_, problems = BuildInventory("accounts.yaml", list.Environments, nil, list.ReadOnly...)
	expectProblem(t, problems, "no environments defined")
}

const readOnlySite = `apiVersion: yumdrake/v1
kind: Service
name: site
versions:
  pattern: '^(dev|v\d+\.\d+\.\d+)$'
  from: s3://builds/{version}/site.zip
  account: "999999999999"
environments:
  dev-1:
    vars:
      bucket: b-1
    tomls:
      - name: app
        source_toml_path: s3://configs/dev-1/app.toml
        destination_toml_path: s3://b-1/app.toml
        source_account: "999999999999"
`

func readOnlyInventory(t *testing.T) Inventory {
	t.Helper()
	list, problems := ParseAccountList("accounts.yaml", []byte(readOnlyAccounts))
	if len(problems) > 0 {
		t.Fatalf("accounts: %v", problems)
	}
	service, problems := ParseService("services/site.yaml", []byte(readOnlySite))
	if len(problems) > 0 {
		t.Fatalf("service: %v", problems)
	}
	inv, problems := BuildInventory("accounts.yaml", list.Environments, []Service{service}, list.ReadOnly...)
	if len(problems) > 0 {
		t.Fatalf("a read-only account may be versions.account and source_account, got %v", problems)
	}
	return inv
}

func TestReadOnlyAccountIsKeptInTheInventory(t *testing.T) {
	inv := readOnlyInventory(t)
	if len(inv.ReadOnlyAccounts) != 1 || inv.ReadOnlyAccounts[0] != "999999999999" {
		t.Errorf("ReadOnlyAccounts = %v", inv.ReadOnlyAccounts)
	}
}

func TestAJobMayReadFromAReadOnlyAccountButNotChangeIt(t *testing.T) {
	inv := readOnlyInventory(t)
	job := func(steps string) Job {
		t.Helper()
		text := "apiVersion: yumdrake/v1\nkind: Job\njob: pages\ntitle: Pages\nfolder: Web\nenvironment:\n  labels: [dev]\ngroups:\n  g:\n    services: [site]\nsteps:\n" + steps
		parsed, problems := ParseJob("jobs/pages.yaml", []byte(text))
		if len(problems) > 0 {
			t.Fatalf("parse: %v", problems)
		}
		return parsed
	}
	get := "  - {name: fetch, use: s3-action, do: get, group: g, from: \"s3://builds/{version}/site.zip\", to: site.zip, from_account: \"999999999999\"}\n"
	if problems := ValidateJob(job(get), inv); len(problems) > 0 {
		t.Errorf("a get from a read-only account is valid, got %v", problems)
	}
	put := get + "  - {name: push, use: s3-action, do: put, group: g, from: site.zip, to: \"s3://builds/x/site.zip\", to_account: \"999999999999\", needs: [fetch]}\n"
	expectProblem(t, ValidateJob(job(put), inv), `step "push" changes AWS account 999999999999`)
}

func TestAJobCannotActOnAReadOnlyAccountWithRDSActionLikeEC2Action(t *testing.T) {
	inv := readOnlyInventory(t)
	for _, step := range []struct{ use, do, block string }{
		{"ec2-action", "stop", "ec2"},
		{"rds-action", "snapshot", "rds"},
	} {
		text := "apiVersion: yumdrake/v1\nkind: Job\njob: pages\ntitle: Pages\nfolder: Web\nenvironment:\n  labels: [dev]\ngroups:\n  g:\n    services: [site]\nsteps:\n" +
			"  - {name: x, use: " + step.use + ", group: g, do: " + step.do + "}\n"
		job, problems := ParseJob("jobs/pages.yaml", []byte(text))
		if len(problems) > 0 {
			t.Fatalf("parse: %v", problems)
		}
		expectProblem(t, ValidateJob(job, inv), `step "x" uses `+step.use+`, but no service of group "g" has an `+step.block+` block in an environment the job may run in`)
	}
}
