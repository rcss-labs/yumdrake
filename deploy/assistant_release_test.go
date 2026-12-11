package deploy

import (
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const releaseWorkflow = "../.github/workflows/release.yml"

type releaseDoc struct {
	Jobs map[string]struct {
		Strategy struct {
			Matrix struct {
				Service []string `yaml:"service"`
			} `yaml:"matrix"`
		} `yaml:"strategy"`
	} `yaml:"jobs"`
}

func TestReleaseBuildsTheAssistantImage(t *testing.T) {
	text := readFile(t, releaseWorkflow)
	var doc releaseDoc
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		t.Fatalf("parse %s: %v", releaseWorkflow, err)
	}

	services := doc.Jobs["images"].Strategy.Matrix.Service
	for _, want := range []string{"orchestrator", "runner", "assistant"} {
		if !slices.Contains(services, want) {
			t.Errorf("images matrix %v does not hold %q", services, want)
		}
	}

	const dockerfileTemplate = "deploy/docker/${{ matrix.service }}.Dockerfile"
	if !strings.Contains(text, dockerfileTemplate) {
		t.Fatalf("release workflow no longer builds %s", dockerfileTemplate)
	}
	built := strings.ReplaceAll(dockerfileTemplate, "${{ matrix.service }}", "assistant")
	if built != "deploy/docker/assistant.Dockerfile" {
		t.Fatalf("the job would build %q for assistant, want deploy/docker/assistant.Dockerfile", built)
	}
}
