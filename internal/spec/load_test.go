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
