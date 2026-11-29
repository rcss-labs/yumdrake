// Package deploy checks the shipped deployment files (Compose and the
// Terraform example) against the application's own rules, so a copy of a rule
// or a credential in the wrong service is caught without starting anything.
package deploy

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/rcss-labs/yumdrake/internal/cache"
)

const (
	composeFile    = "compose/compose.yaml"
	composeTLSFile = "compose/compose.tls.yaml"
	cacheTerraform = "terraform/example/cache.tf"
	ecsTerraform   = "terraform/example/ecs.tf"
	iamTerraform   = "terraform/example/iam.tf"
)

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.FromSlash(path))
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

type composeService struct {
	Environment map[string]any            `yaml:"environment"`
	EnvFile     any                       `yaml:"env_file"`
	Networks    map[string]map[string]any `yaml:"networks"`
}

type composeDoc struct {
	Services map[string]composeService `yaml:"services"`
}

func loadCompose(t *testing.T, path string) composeDoc {
	t.Helper()
	var doc composeDoc
	if err := yaml.Unmarshal([]byte(readFile(t, path)), &doc); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return doc
}

var variableReference = regexp.MustCompile(`\$\{?([A-Z0-9_]+)`)

// referencedVariables lists the .env variables a service's environment reads.
func referencedVariables(svc composeService) []string {
	seen := map[string]bool{}
	for _, value := range svc.Environment {
		for _, match := range variableReference.FindAllStringSubmatch(fmt.Sprint(value), -1) {
			seen[match[1]] = true
		}
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func requireService(t *testing.T, doc composeDoc, name string) composeService {
	t.Helper()
	svc, ok := doc.Services[name]
	if !ok {
		t.Fatalf("compose.yaml has no %s service", name)
	}
	return svc
}

func TestComposeValkeyUsersCarryTheApplicationsACLRules(t *testing.T) {
	text := readFile(t, composeFile)
	for name, rules := range map[string][]string{
		"orchestrator": cache.OrchestratorACLRules(""),
		"runner":       cache.RunnerACLRules(""),
	} {
		if want := strings.Join(rules, " "); !strings.Contains(text, want) {
			t.Errorf("%s: compose.yaml does not contain the %s rules %q", composeFile, name, want)
		}
	}
	if !strings.Contains(text, "--user default off") {
		t.Errorf("%s does not switch the default Valkey user off", composeFile)
	}
}

func TestTerraformCacheUsersCarryTheApplicationsACLRules(t *testing.T) {
	text := readFile(t, cacheTerraform)
	// ElastiCache does not list resetkeys and resetchannels, and a new user
	// starts without keys, channels or commands, so only those two words are
	// left out of the Terraform copy; every other rule must be there.
	withoutResets := func(rules []string) []string {
		var kept []string
		for _, rule := range rules {
			if rule != "resetkeys" && rule != "resetchannels" {
				kept = append(kept, rule)
			}
		}
		return kept
	}
	for name, rules := range map[string][]string{
		"orchestrator": cache.OrchestratorACLRules(""),
		"runner":       cache.RunnerACLRules(""),
	} {
		if want := "on " + strings.Join(withoutResets(rules), " "); !strings.Contains(text, want) {
			t.Errorf("%s does not contain the %s access string %q", cacheTerraform, name, want)
		}
	}
	if !strings.Contains(text, "off ~* &* -@all") {
		t.Errorf("%s does not switch the default user off", cacheTerraform)
	}
}

func TestComposeServicesDoNotHoldEachOthersCredentials(t *testing.T) {
	doc := loadCompose(t, composeFile)
	forbidden := map[string][]string{
		"runner": {
			"YUMDRAKE_DATABASE_PASSWORD",
			"YUMDRAKE_ORCHESTRATOR_DATABASE_PASSWORD",
			"YUMDRAKE_ORCHESTRATOR_VALKEY_PASSWORD",
			"YUMDRAKE_LOCAL_SECRET_KEY",
			"YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY",
		},
		"orchestrator": {
			"YUMDRAKE_DATABASE_PASSWORD",
			"YUMDRAKE_RUNNER_DATABASE_PASSWORD",
			"YUMDRAKE_RUNNER_VALKEY_PASSWORD",
			"YUMDRAKE_LOCAL_RUNNER_SECRET_KEY",
		},
	}
	for name, names := range forbidden {
		held := referencedVariables(requireService(t, doc, name))
		for _, variable := range names {
			for _, got := range held {
				if got == variable {
					t.Errorf("the %s service reads %s", name, variable)
				}
			}
		}
	}
}

// An env_file would hand a service every variable in .env, owner password and
// the other service's credentials included.
func TestComposeServicesDoNotLoadAnEnvFile(t *testing.T) {
	doc := loadCompose(t, composeFile)
	for _, name := range []string{"orchestrator", "runner", "migrate"} {
		if svc := requireService(t, doc, name); svc.EnvFile != nil {
			t.Errorf("the %s service sets env_file %v", name, svc.EnvFile)
		}
	}
}

func TestOnlyPostgresAndMigrateReadTheOwnerPassword(t *testing.T) {
	doc := loadCompose(t, composeFile)
	allowed := map[string]bool{"postgres": true, "migrate": true}
	for name, svc := range doc.Services {
		for _, variable := range referencedVariables(svc) {
			if variable == "YUMDRAKE_DATABASE_PASSWORD" && !allowed[name] {
				t.Errorf("the %s service reads the database owner password", name)
			}
		}
	}
	if !strings.Contains(readFile(t, composeFile), "POSTGRES_PASSWORD: ${YUMDRAKE_DATABASE_PASSWORD") {
		t.Error("postgres no longer takes the owner password; the control assertion is stale")
	}
}

func TestEachComposeServiceGetsItsOwnValkeyUser(t *testing.T) {
	doc := loadCompose(t, composeFile)
	want := map[string]string{"orchestrator": "orchestrator", "runner": "runner"}
	for name, user := range want {
		got := fmt.Sprint(requireService(t, doc, name).Environment["YUMDRAKE_VALKEY_USERNAME"])
		if got != user {
			t.Errorf("the %s service has YUMDRAKE_VALKEY_USERNAME %q, want %q", name, got, user)
		}
	}
}

func TestComposeTLSTrustsOnlyTheFixedCaddyAddress(t *testing.T) {
	text := readFile(t, composeTLSFile)
	for _, want := range []string{"subnet:", "ipv4_address:", "YUMDRAKE_TRUSTED_PROXIES"} {
		if !strings.Contains(text, want) {
			t.Errorf("%s does not contain %q", composeTLSFile, want)
		}
	}
	doc := loadCompose(t, composeTLSFile)
	trusted := fmt.Sprint(requireService(t, doc, "orchestrator").Environment["YUMDRAKE_TRUSTED_PROXIES"])
	caddy := fmt.Sprint(requireService(t, doc, "caddy").Networks["default"]["ipv4_address"])
	if trusted != caddy {
		t.Errorf("the orchestrator trusts %q, want exactly Caddy's address %q", trusted, caddy)
	}
	if caddy == "" || caddy == "<nil>" || strings.Contains(trusted, "/") || strings.Contains(trusted, ",") {
		t.Errorf("the trusted proxy %q must be a single address, not a range or a list", trusted)
	}
}

// The RDS master secret is read by the migrate task alone: it appears once in
// ecs.tf, in the migrate task's secrets.
func TestTerraformOnlyTheMigrateTaskReadsTheMasterSecret(t *testing.T) {
	text := readFile(t, ecsTerraform)
	if n := strings.Count(text, "master_user_secret"); n != 1 {
		t.Fatalf("%s references the master secret %d times, want once", ecsTerraform, n)
	}
	index := strings.Index(text, "master_user_secret")
	line := text[strings.LastIndex(text[:index], "\n")+1:]
	if !strings.HasPrefix(strings.TrimSpace(line), "{ name = \"PGPASSWORD\"") {
		t.Errorf("the master secret is not the migrate task's PGPASSWORD: %q", strings.TrimSpace(line))
	}
	// The execution roles: only the migrate entry may name the master secret.
	iam := readFile(t, iamTerraform)
	if n := strings.Count(iam, "master_user_secret"); n != 1 {
		t.Fatalf("%s references the master secret %d times, want once", iamTerraform, n)
	}
	if strings.Index(iam, "master_user_secret") < strings.Index(iam, "migrate = {") ||
		strings.Index(iam, "migrate = {") < strings.Index(iam, "execution_roles = {") {
		t.Errorf("%s names the master secret outside the migrate entry of execution_roles", iamTerraform)
	}
	if !strings.Contains(text, "migrate_secrets") || !strings.Contains(text, `"${local.name}-migrate"`) {
		t.Errorf("%s has no yumdrake-migrate task definition", ecsTerraform)
	}
}
