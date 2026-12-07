package spec

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// copyValidInventory copies the valid fixtures into a temp directory and
// returns it, so a test can break one file.
func copyValidInventory(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "services"), 0o750); err != nil {
		t.Fatal(err)
	}
	write := func(name string) {
		if err := os.WriteFile(filepath.Join(dir, name), readFixture(t, "valid/"+name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("accounts.yaml")
	write("services/backend-api.yaml")
	write("services/orders.yaml")
	return dir
}

func TestLoadDirSyntaxErrorGivesOnlyProblemsWithAFile(t *testing.T) {
	dir := copyValidInventory(t)
	broken := filepath.Join(dir, "services", "broken.yaml")
	if err := os.WriteFile(broken, []byte("name: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, problems := LoadDir(dir, nil)
	if len(problems) != 1 {
		t.Fatalf("problems = %v, want exactly the syntax error", problems)
	}
	if problems[0].File != broken {
		t.Errorf("problem file = %q, want %q (%v)", problems[0].File, broken, problems[0])
	}
}

func TestLoadDirReportsYmlServiceFiles(t *testing.T) {
	dir := copyValidInventory(t)
	renamed := filepath.Join(dir, "services", "payments.yml")
	if err := os.WriteFile(renamed, readFixture(t, "valid/services/orders.yaml"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, problems := LoadDir(dir, nil)
	if len(problems) != 1 || problems[0].File != renamed || !strings.Contains(problems[0].Message, ".yaml extension") {
		t.Fatalf("problems = %v, want one problem naming %s about the .yaml extension", problems, renamed)
	}
}

func TestLoadDirReadsServicesInNestedFolders(t *testing.T) {
	dir := copyValidInventory(t)
	nested := filepath.Join(dir, "services", "shop", "payments", "eu")
	if err := os.MkdirAll(nested, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "services", "orders.yaml"), filepath.Join(nested, "orders.yaml")); err != nil {
		t.Fatal(err)
	}
	inv, _, problems := LoadDir(dir, nil)
	if len(problems) != 0 {
		t.Fatalf("problems = %v, want none", problems)
	}
	for _, name := range []string{"orders", "backend-api"} {
		if _, ok := inv.Services[name]; !ok {
			t.Errorf("service %q not loaded; have %v", name, inv.Services)
		}
	}
}

func TestLoadDirReportsYmlServiceFilesInNestedFolders(t *testing.T) {
	dir := copyValidInventory(t)
	nested := filepath.Join(dir, "services", "shop", "eu")
	if err := os.MkdirAll(nested, 0o750); err != nil {
		t.Fatal(err)
	}
	renamed := filepath.Join(nested, "payments.yml")
	if err := os.WriteFile(renamed, readFixture(t, "valid/services/orders.yaml"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, problems := LoadDir(dir, nil)
	if len(problems) != 1 || problems[0].File != renamed || !strings.Contains(problems[0].Message, ".yaml extension") {
		t.Fatalf("problems = %v, want one problem naming %s about the .yaml extension", problems, renamed)
	}
}

func TestLoadDirReportsReplacedEnvironmentsFile(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "environments.yaml")
	if err := os.WriteFile(old, []byte("apiVersion: yumdrake/v1\nkind: Environments\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, problems := LoadDir(dir, nil)
	const wantMessage = "environments.yaml was replaced by accounts.yaml: list each environment under its AWS account"
	var replaced, missing bool
	for _, problem := range problems {
		if problem.File == old && problem.Line == 0 && problem.Message == wantMessage {
			replaced = true
		}
		if problem.File == filepath.Join(dir, "accounts.yaml") && problem.Message == "file does not exist" {
			missing = true
		}
	}
	if !replaced || !missing {
		t.Fatalf("problems = %v, want the replaced-file problem on environments.yaml and the missing accounts.yaml", problems)
	}
}

func TestLoadDirKeepsReadOnlyAccounts(t *testing.T) {
	dir := copyValidInventory(t)
	accounts := string(readFixture(t, "valid/accounts.yaml")) + "  - aws_account: \"999999999999\"\n    read_only: true\n"
	if err := os.WriteFile(filepath.Join(dir, "accounts.yaml"), []byte(accounts), 0o600); err != nil {
		t.Fatal(err)
	}
	site := "apiVersion: yumdrake/v1\nkind: Service\nname: site\nversions:\n  from: s3://builds/{version}/site.zip\n  account: \"999999999999\"\nenvironments:\n  hetzner-01:\n    vars:\n      bucket: b-1\n"
	if err := os.WriteFile(filepath.Join(dir, "services", "site.yaml"), []byte(site), 0o600); err != nil {
		t.Fatal(err)
	}
	inv, _, problems := LoadDir(dir, nil)
	if len(problems) != 0 {
		t.Fatalf("problems = %v, want none (a read-only account may be versions.account)", problems)
	}
	if len(inv.ReadOnlyAccounts) != 1 || inv.ReadOnlyAccounts[0] != "999999999999" {
		t.Errorf("ReadOnlyAccounts = %v", inv.ReadOnlyAccounts)
	}
}

// writeJobIncluding writes a copy of the valid fixture job, with its steps
// replaced by one include of include (a path as the job file writes it), into
// <dir>/jobs/deploy.yaml and returns that path.
func writeJobIncluding(t *testing.T, dir, include string) string {
	t.Helper()
	head, _, _ := strings.Cut(string(readFixture(t, "valid/jobs/deploy-backend.yaml")), "\nsteps:\n")
	jobFile := filepath.Join(dir, "jobs", "deploy.yaml")
	if err := os.MkdirAll(filepath.Dir(jobFile), 0o750); err != nil {
		t.Fatal(err)
	}
	text := head + "\nsteps:\n  - include: " + include + "\n    as: backend\n    with: { group: backends }\n"
	if err := os.WriteFile(jobFile, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return jobFile
}

const localStepsFile = `apiVersion: yumdrake/v1
kind: Steps
params: [group]
steps:
  - name: config
    use: copy-config
    group: "{param.group}"
  - name: deploy
    use: ecs-deploy
    group: "{param.group}"
    needs: [config]
`

func TestLoadDirFollowsIncludesInTheJobsFolder(t *testing.T) {
	dir := copyValidInventory(t)
	jobFile := writeJobIncluding(t, dir, "shared/steps.yaml")
	if err := os.MkdirAll(filepath.Join(dir, "jobs", "shared"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "jobs", "shared", "steps.yaml"), []byte(localStepsFile), 0o600); err != nil {
		t.Fatal(err)
	}
	_, jobs, problems := LoadDir(dir, []string{jobFile})
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	if len(jobs) != 1 || len(jobs[0].Steps) != 2 || jobs[0].Steps[1].Name != "backend-deploy" {
		t.Fatalf("job not expanded: %+v", jobs)
	}
}

func TestLoadDirReportsAMissingStepsFileAsAProblemOfTheJob(t *testing.T) {
	dir := copyValidInventory(t)
	jobFile := writeJobIncluding(t, dir, "shared/missing.yaml")
	_, _, problems := LoadDir(dir, []string{jobFile})
	if len(problems) != 1 || problems[0].File != jobFile || !strings.Contains(problems[0].Message, `include "shared/missing.yaml": the file does not exist`) {
		t.Fatalf("problems = %v", problems)
	}
}

func TestLoadDirRefusesAnIncludeOutsideTheJobsFolder(t *testing.T) {
	dir := copyValidInventory(t)
	// A real steps file one folder above the job's: reachable with .. but not allowed.
	if err := os.WriteFile(filepath.Join(dir, "steps.yaml"), []byte(localStepsFile), 0o600); err != nil {
		t.Fatal(err)
	}
	jobFile := writeJobIncluding(t, dir, "../steps.yaml")
	_, _, problems := LoadDir(dir, []string{jobFile})
	if len(problems) != 1 || !strings.Contains(problems[0].Message, "must not contain a .. part") {
		t.Fatalf("problems = %v", problems)
	}
}

func TestLoadDirDoesNotFollowASymlinkOutOfTheJobsFolder(t *testing.T) {
	dir := copyValidInventory(t)
	outside := filepath.Join(dir, "outside.yaml")
	if err := os.WriteFile(outside, []byte(localStepsFile), 0o600); err != nil {
		t.Fatal(err)
	}
	jobFile := writeJobIncluding(t, dir, "shared.yaml")
	if err := os.Symlink(outside, filepath.Join(dir, "jobs", "shared.yaml")); err != nil {
		t.Skipf("symlinks are not available here: %v", err)
	}
	_, _, problems := LoadDir(dir, []string{jobFile})
	if len(problems) != 1 || !strings.Contains(problems[0].Message, `include "shared.yaml"`) {
		t.Fatalf("problems = %v, want the include refused", problems)
	}
}

func TestLoadDirReportsAFolderAtTheIncludePathAsAProblemOfTheJob(t *testing.T) {
	dir := copyValidInventory(t)
	jobFile := writeJobIncluding(t, dir, "shared.yaml")
	if err := os.MkdirAll(filepath.Join(dir, "jobs", "shared.yaml"), 0o750); err != nil {
		t.Fatal(err)
	}
	_, _, problems := LoadDir(dir, []string{jobFile})
	if len(problems) != 1 || !strings.Contains(problems[0].Message, `include "shared.yaml": not a file that can be read`) {
		t.Fatalf("problems = %v", problems)
	}
}

func TestLoadDirKeepsRunLocationsInTheInventory(t *testing.T) {
	dir := copyValidInventory(t)
	accounts := string(readFixture(t, "valid/accounts.yaml"))
	accounts = strings.Replace(accounts, `  - aws_account: "111111111111"
`, `  - aws_account: "111111111111"
    run_locations:
`+aiUse1, 1)
	if err := os.WriteFile(filepath.Join(dir, "accounts.yaml"), []byte(accounts), 0o600); err != nil {
		t.Fatal(err)
	}
	inv, _, problems := LoadDir(dir, nil)
	if len(problems) > 0 {
		t.Fatalf("problems = %v", problems)
	}
	if location, ok := inv.RunLocation("111111111111", "ai-use1"); !ok || location.Cluster != "yumdrake-tasks" {
		t.Errorf("RunLocation = %+v, %v", location, ok)
	}
}
