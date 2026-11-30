package spec

import (
	"strings"
	"testing"
)

func TestMaxObjectsCannotExceedWhatAListingCanHandle(t *testing.T) {
	step := func(n string) string {
		return "  - {name: a, use: s3-action, group: site, do: delete, target: \"s3://bucket/x/\", max_objects: " + n + "}\n"
	}
	_, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, step("100001"))))
	expectProblem(t, problems, "max_objects is 100001, but a plan lists at most 100000 objects under a target")
	if _, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, step("100000")))); len(problems) > 0 {
		t.Errorf("the largest listable limit was refused: %v", problems)
	}
	if _, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, step("0")))); len(problems) == 0 {
		t.Error("max_objects 0 was accepted")
	}
}

func TestAnImageDigestMustBe64HexCharacters(t *testing.T) {
	hex64 := strings.Repeat("ab12", 16)
	for image, wantProblem := range map[string]bool{
		"node@sha256:" + hex64:                   false,
		"repo/node:20@sha256:" + hex64:           false,
		"node@sha256:abc":                        true,
		"node@sha256:" + hex64 + "0":             true,
		"node@sha256:" + strings.ToUpper(hex64):  true,
		"node@sha256:" + strings.Repeat("g", 64): true,
		"node@sha512:" + hex64:                   true,
	} {
		got := ImageProblem(image)
		if (got != "") != wantProblem {
			t.Errorf("ImageProblem(%q) = %q, want a problem: %v", image, got, wantProblem)
		}
		if wantProblem && !strings.Contains(got, "sha256:<64 hex characters>") {
			t.Errorf("ImageProblem(%q) = %q", image, got)
		}
	}
}
