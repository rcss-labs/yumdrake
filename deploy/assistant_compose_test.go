package deploy

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const assistantEnvExampleFile = "compose/.env.example"

type assistantComposeService struct {
	Profiles    []string        `yaml:"profiles"`
	Image       string          `yaml:"image"`
	Ports       any             `yaml:"ports"`
	ReadOnly    bool            `yaml:"read_only"`
	CapDrop     []string        `yaml:"cap_drop"`
	SecurityOpt []string        `yaml:"security_opt"`
	Healthcheck map[string]any  `yaml:"healthcheck"`
	EnvFile     any             `yaml:"env_file"`
	Environment map[string]any  `yaml:"environment"`
	Restart     string          `yaml:"restart"`
	DependsOn   map[string]any  `yaml:"depends_on"`
	Deploy      assistantDeploy `yaml:"deploy"`
}

type assistantDeploy struct {
	Resources struct {
		Limits map[string]any `yaml:"limits"`
	} `yaml:"resources"`
}

type assistantComposeDoc struct {
	Services map[string]assistantComposeService `yaml:"services"`
}

func loadAssistantCompose(t *testing.T) assistantComposeDoc {
	t.Helper()
	var doc assistantComposeDoc
	if err := yaml.Unmarshal([]byte(readFile(t, composeFile)), &doc); err != nil {
		t.Fatalf("parse %s: %v", composeFile, err)
	}
	return doc
}

func requireAssistantService(t *testing.T, doc assistantComposeDoc) assistantComposeService {
	t.Helper()
	svc, ok := doc.Services["assistant"]
	if !ok {
		t.Fatalf("compose.yaml has no assistant service")
	}
	return svc
}

func servicesHoldingVariable(doc composeDoc, variable string) []string {
	var holders []string
	for name, svc := range doc.Services {
		for _, got := range referencedVariables(svc) {
			if got == variable {
				holders = append(holders, name)
			}
		}
	}
	sort.Strings(holders)
	return holders
}

func TestAssistantServiceIsOptIn(t *testing.T) {
	doc := loadAssistantCompose(t)
	svc := requireAssistantService(t, doc)
	if fmt.Sprint(svc.Profiles) != "[assistant]" {
		t.Errorf("the assistant service has profiles %v, want [assistant]", svc.Profiles)
	}
	var defaults []string
	for name, other := range doc.Services {
		if len(other.Profiles) == 0 {
			defaults = append(defaults, name)
		}
	}
	sort.Strings(defaults)
	want := []string{"migrate", "orchestrator", "postgres", "runner", "valkey"}
	if fmt.Sprint(defaults) != fmt.Sprint(want) {
		t.Errorf("services without a profile are %v, want %v", defaults, want)
	}
}

func TestAssistantServiceIsLockedDown(t *testing.T) {
	svc := requireAssistantService(t, loadAssistantCompose(t))
	if svc.Ports != nil {
		t.Errorf("the assistant service publishes ports %v", svc.Ports)
	}
	if svc.EnvFile != nil {
		t.Errorf("the assistant service sets env_file %v", svc.EnvFile)
	}
	if !svc.ReadOnly {
		t.Error("the assistant service does not set read_only: true")
	}
	if fmt.Sprint(svc.CapDrop) != "[ALL]" {
		t.Errorf("the assistant service has cap_drop %v, want [ALL]", svc.CapDrop)
	}
	if !strings.Contains(fmt.Sprint(svc.SecurityOpt), "no-new-privileges:true") {
		t.Errorf("the assistant service has security_opt %v, want no-new-privileges:true", svc.SecurityOpt)
	}
	if cpus := fmt.Sprint(svc.Deploy.Resources.Limits["cpus"]); cpus != "0.5" {
		t.Errorf("the assistant service has cpus limit %q, want 0.5", cpus)
	}
	if memory := fmt.Sprint(svc.Deploy.Resources.Limits["memory"]); memory != "256m" {
		t.Errorf("the assistant service has memory limit %q, want 256m", memory)
	}
	if test := fmt.Sprint(svc.Healthcheck["test"]); test != "[CMD /yumdrake-assistant healthcheck]" {
		t.Errorf("the assistant service has healthcheck test %s", test)
	}
}

func TestAssistantHoldsNoOtherServicesCredentials(t *testing.T) {
	doc := loadCompose(t, composeFile)
	forbidden := []string{
		"YUMDRAKE_DATABASE_PASSWORD",
		"YUMDRAKE_ORCHESTRATOR_DATABASE_PASSWORD",
		"YUMDRAKE_RUNNER_DATABASE_PASSWORD",
		"YUMDRAKE_ORCHESTRATOR_VALKEY_PASSWORD",
		"YUMDRAKE_RUNNER_VALKEY_PASSWORD",
		"YUMDRAKE_LOCAL_SECRET_KEY",
		"YUMDRAKE_LOCAL_RUNNER_SECRET_KEY",
	}
	held := referencedVariables(requireService(t, doc, "assistant"))
	for _, variable := range forbidden {
		for _, got := range held {
			if got == variable {
				t.Errorf("the assistant service reads %s", variable)
			}
		}
	}
}

func TestOnlyAssistantAndOrchestratorHoldTheSharedKey(t *testing.T) {
	doc := loadCompose(t, composeFile)
	got := servicesHoldingVariable(doc, "YUMDRAKE_ASSISTANT_SHARED_KEY")
	if fmt.Sprint(got) != "[assistant orchestrator]" {
		t.Errorf("services reading YUMDRAKE_ASSISTANT_SHARED_KEY are %v, want [assistant orchestrator]", got)
	}
}

func TestOnlyAssistantAndMigrateHoldTheAssistantDatabasePassword(t *testing.T) {
	doc := loadCompose(t, composeFile)
	got := servicesHoldingVariable(doc, "YUMDRAKE_ASSISTANT_DATABASE_PASSWORD")
	if fmt.Sprint(got) != "[assistant migrate]" {
		t.Errorf("services reading YUMDRAKE_ASSISTANT_DATABASE_PASSWORD are %v, want [assistant migrate]", got)
	}
}

func TestOrchestratorURLIsInternal(t *testing.T) {
	svc := requireAssistantService(t, loadAssistantCompose(t))
	if got := fmt.Sprint(svc.Environment["YUMDRAKE_ORCHESTRATOR_URL"]); got != "http://orchestrator:8080" {
		t.Errorf("the assistant's YUMDRAKE_ORCHESTRATOR_URL is %q, want http://orchestrator:8080", got)
	}
}

func TestEnvExampleNamesTheAssistantVariablesWithoutValues(t *testing.T) {
	text := readFile(t, assistantEnvExampleFile)
	for _, name := range []string{
		"YUMDRAKE_ASSISTANT_DATABASE_PASSWORD",
		"YUMDRAKE_ASSISTANT_SHARED_KEY",
	} {
		if !regexp.MustCompile(`(?m)^#\s*` + name + `=\s*$`).MatchString(text) {
			t.Errorf("%s: %s is not named as a commented, empty line", assistantEnvExampleFile, name)
		}
	}
	for _, line := range []string{
		`# YUMDRAKE_ASSISTANT_URL=http://assistant:8090`,
		`# COMPOSE_PROFILES=assistant`,
	} {
		if !regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(line) + `\s*$`).MatchString(text) {
			t.Errorf("%s: missing the commented line %q", assistantEnvExampleFile, line)
		}
	}
	if regexp.MustCompile(`(?m)^[A-Z_]*ASSISTANT[A-Z_]*=`).MatchString(text) {
		t.Errorf("%s sets an assistant variable without comment", assistantEnvExampleFile)
	}
}
