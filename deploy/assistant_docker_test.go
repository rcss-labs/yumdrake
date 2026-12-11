package deploy

import (
	"regexp"
	"strings"
	"testing"
)

const (
	assistantDockerfile     = "docker/assistant.Dockerfile"
	orchestratorDockerfile  = "docker/orchestrator.Dockerfile"
	assistantModuleMakefile = "../assistant/Makefile"
	rootMakefile            = "../Makefile"
)

var (
	dockerFromLine = regexp.MustCompile(`(?m)^FROM\s+(\S+)`)
	docsPageLoop   = regexp.MustCompile(`for page in ([^;]+); do`)
	makeImagesLoop = regexp.MustCompile(`for svc in ([^;]+); do`)
)

func dockerFromRefs(t *testing.T, path string) []string {
	t.Helper()
	var refs []string
	for _, m := range dockerFromLine.FindAllStringSubmatch(readFile(t, path), -1) {
		refs = append(refs, m[1])
	}
	return refs
}

func TestAssistantDockerfileIsMultiStageAndPinned(t *testing.T) {
	refs := dockerFromRefs(t, assistantDockerfile)
	if len(refs) != 2 {
		t.Fatalf("want 2 FROM lines (build and final), got %d: %v", len(refs), refs)
	}
	for _, ref := range refs {
		if strings.HasSuffix(ref, ":latest") {
			t.Errorf("FROM %s uses the latest tag", ref)
		}
		pinned := strings.Contains(ref, "@") || strings.Contains(ref, ":")
		if !pinned {
			t.Errorf("FROM %s has neither a tag nor a digest", ref)
		}
	}
	orchestratorRefs := dockerFromRefs(t, orchestratorDockerfile)
	if got, want := refs[len(refs)-1], orchestratorRefs[len(orchestratorRefs)-1]; got != want {
		t.Errorf("final FROM = %s, want the orchestrator's final FROM %s", got, want)
	}
}

func TestAssistantDockerfileHasAHealthcheckAndANonRootUser(t *testing.T) {
	content := readFile(t, assistantDockerfile)
	checks := map[string]*regexp.Regexp{
		"HEALTHCHECK running the healthcheck subcommand": regexp.MustCompile(`(?m)^HEALTHCHECK .*CMD \["/yumdrake-assistant", ?"healthcheck"\]`),
		"USER 65532":  regexp.MustCompile(`(?m)^USER 65532(:65532)?$`),
		"EXPOSE 8090": regexp.MustCompile(`(?m)^EXPOSE 8090$`),
	}
	for name, pattern := range checks {
		if !pattern.MatchString(content) {
			t.Errorf("Dockerfile lacks %s", name)
		}
	}
}

func TestAssistantImageEmbedsTheSameDocsAsTheMakefile(t *testing.T) {
	makefilePages := docsPageLoop.FindStringSubmatch(readFile(t, assistantModuleMakefile))
	dockerfilePages := docsPageLoop.FindStringSubmatch(readFile(t, assistantDockerfile))
	if makefilePages == nil || dockerfilePages == nil {
		t.Fatalf("docs page loop not found (Makefile %v, Dockerfile %v)", makefilePages != nil, dockerfilePages != nil)
	}
	if got, want := strings.Fields(dockerfilePages[1]), strings.Fields(makefilePages[1]); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("Dockerfile copies pages %v, Makefile docs target copies %v", got, want)
	}
	for name, content := range map[string]string{
		"Makefile":   readFile(t, assistantModuleMakefile),
		"Dockerfile": readFile(t, assistantDockerfile),
	} {
		if !strings.Contains(content, "how-to/*.md") {
			t.Errorf("%s does not copy the how-to guides with how-to/*.md", name)
		}
	}
}

func TestMakeImagesBuildsThreeImages(t *testing.T) {
	loop := makeImagesLoop.FindStringSubmatch(readFile(t, rootMakefile))
	if loop == nil {
		t.Fatal("images target loop (for svc in ...) not found in Makefile")
	}
	if got, want := strings.Join(strings.Fields(loop[1]), " "), "orchestrator runner assistant"; got != want {
		t.Errorf("images loop builds %q, want %q", got, want)
	}
}
