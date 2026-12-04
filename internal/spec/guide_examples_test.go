package spec

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// recipeHeader makes a recipe fragment (just groups and steps) into a whole job file.
const recipeHeader = "apiVersion: yumdrake/v1\nkind: Job\njob: recipe\ntitle: \"Recipe\"\nfolder: Shop\nenvironment: {labels: [dev, prod]}\n"

var (
	yamlFence   = regexp.MustCompile("(?s)```yaml\n(.*?)```")
	kindLine    = regexp.MustCompile(`(?m)^kind: (\w+)`)
	serviceName = regexp.MustCompile(`(?m)^name: (\S+)`)
	// stepsFilePath is the comment on the first line of a steps file example: where the file lives.
	stepsFilePath = regexp.MustCompile(`\A# (\S+\.yaml)\n`)
)

// TestHowToGuideExamplesStayValid keeps the beginner's guide honest: its YAML examples are loaded as an inventory and
// as jobs, so a change to the format that makes an example wrong fails here.
func TestHowToGuideExamplesStayValid(t *testing.T) {
	guide, err := os.ReadFile(filepath.Join("..", "..", "Yumdrake Docs", "how-to", "write-the-yaml-files.md"))
	if err != nil {
		t.Fatal(err)
	}

	var accounts string
	services := map[string]string{} // by name; the longest block of a name is the complete one
	var jobs []string
	stepsFiles := map[string]string{} // by path, as the jobs include them
	for _, match := range yamlFence.FindAllStringSubmatch(string(guide), -1) {
		block := match[1]
		if kind := kindLine.FindStringSubmatch(block); kind != nil {
			switch kind[1] {
			case "Accounts":
				accounts = block
			case "Service":
				if name := serviceName.FindStringSubmatch(block); name != nil && len(block) > len(services[name[1]]) {
					services[name[1]] = block
				}
			case "Job":
				jobs = append(jobs, block)
			case "Steps":
				path := stepsFilePath.FindStringSubmatch(block)
				if path == nil {
					t.Fatalf("a kind: Steps example has no first line like \"# jobs/shared/steps.yaml\":\n%s", block)
				}
				stepsFiles[path[1]] = block
			}
		} else if regexp.MustCompile(`(?m)\Agroups:`).MatchString(block) && regexp.MustCompile(`(?m)^steps:`).MatchString(block) {
			jobs = append(jobs, recipeHeader+block)
		}
	}
	if accounts == "" {
		t.Fatal("no kind: Accounts example found in the guide")
	}
	if len(services) < 2 {
		t.Fatalf("found %d service examples, want at least 2", len(services))
	}
	if len(jobs) < 6 {
		t.Fatalf("found %d job examples, want at least 6", len(jobs))
	}
	// The frontend part of the guide is checked too: a service without ECS fields that has vars and lists its
	// versions from S3, and recipes that use each of the file actions.
	frontend := services["site"]
	if frontend == "" || regexp.MustCompile(`(?m)^\s+ecs_service:`).MatchString(frontend) ||
		!regexp.MustCompile(`(?m)^\s+vars:`).MatchString(frontend) || !regexp.MustCompile(`(?m)^\s+from: s3://`).MatchString(frontend) {
		t.Fatal("the guide has no complete example of a service without ECS fields, with vars and versions.from")
	}
	for _, action := range []string{"s3-action", "run-code", "s3-publish", "cf-invalidation"} {
		found := false
		for _, job := range jobs {
			found = found || regexp.MustCompile(`(?m)^\s+use: `+action+`$`).MatchString(job)
		}
		if !found {
			t.Errorf("no job or recipe of the guide uses %s", action)
		}
	}

	envs, problems := ParseAccounts(testAccountsFile, []byte(accounts))
	if len(problems) > 0 {
		t.Fatalf("accounts example: %v", problems)
	}
	var parsed []Service
	for name, block := range services {
		file := "services/" + name + ".yaml"
		service, problems := ParseService(file, []byte(block))
		if len(problems) > 0 {
			t.Fatalf("%s example: %v", file, problems)
		}
		parsed = append(parsed, service)
	}
	inv, problems := BuildInventory(testAccountsFile, envs, parsed)
	if len(problems) > 0 {
		t.Fatalf("inventory from the examples: %v", problems)
	}

	if len(stepsFiles) == 0 {
		t.Fatal("no kind: Steps example found in the guide")
	}
	for path, block := range stepsFiles {
		if _, problems := ParseSteps(path, []byte(block)); len(problems) > 0 {
			t.Fatalf("steps file example %s: %v", path, problems)
		}
	}
	resolve := func(path string) ([]byte, error) {
		if block, ok := stepsFiles[path]; ok {
			return []byte(block), nil
		}
		return nil, ErrIncludeNotFound
	}
	included := 0
	for i, block := range jobs {
		file := fmt.Sprintf("jobs/example-%d.yaml", i+1)
		job, problems := ParseJobWith(file, []byte(block), resolve)
		included += len(job.Includes)
		if len(problems) == 0 {
			problems = ValidateJob(job, inv)
		}
		if len(problems) > 0 {
			t.Errorf("job example %d: %v\n%s", i+1, problems, block)
		}
	}
	if included == 0 {
		t.Error("no job or recipe of the guide includes a steps file")
	}
}
