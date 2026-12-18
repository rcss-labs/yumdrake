package spec

import (
	"fmt"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"
)

// UseSnykCheck is the snyk-check step: it reads Snyk Container's findings of
// an ECR image (Step.Image, a repository URI with a tag or a digest) and
// judges them with the scan gate in Step.Scan, whose Sources is always
// [ScanSourceSnyk]. It copies nothing and changes nothing.
const UseSnykCheck = "snyk-check"

// snykRepoModeRefused is why repo and branch are not fields of snyk-check.
const snykRepoModeRefused = "snyk-check takes image only: Snyk's API does not say which commit a project was tested at, so a repository cannot be checked against the commit being deployed"

// refuseSnykRepoMode reports repo or branch on a snyk-check step (once) and
// drops them, so the generic "only allowed on" refusal does not follow.
func (p *parser) refuseSnykRepoMode(fields map[string]*yaml.Node, step *Step) {
	if step.Use != UseSnykCheck {
		return
	}
	reported := false
	for _, key := range []string{"repo", "branch"} {
		if node := fields[key]; node != nil {
			if !reported {
				p.add(node.Line, "%s", snykRepoModeRefused)
				reported = true
			}
			delete(fields, key)
		}
	}
}

// snykCheckStep reads a snyk-check step: image (required, placeholders
// allowed) and the scan gate fields, which sit on the step and are stored in
// step.Scan with the Snyk source. approve here is the gate's, asked only when
// findings reach approve_on: it is never step.Approvers, which makes a step
// pause for an approval before its leg.
func (p *parser) snykCheckStep(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	if node := p.require(fields, n, "image"); node != nil {
		step.Image = p.template(node, "image")
		if step.Image != "" && !strings.Contains(step.Image, "{") {
			if problem := SnykImageProblem(step.Image); problem != "" {
				p.add(node.Line, "%s", problem)
			}
		}
	}
	step.Scan = p.readScanGate(n, fields, scanGateWording{subject: "snyk-check", approveContext: "approve"})
	step.Scan.Sources = []string{ScanSourceSnyk}
}

var snykImageRepositoryPattern = regexp.MustCompile(`^\d{12}\.dkr\.ecr\.[a-z0-9-]+\.amazonaws\.com(?:\.cn)?/`)

// SnykImageProblem is "" when image is <12 digits>.dkr.ecr.<region>.amazonaws.com[.cn]/<repository>
// followed by :<tag> or @sha256:<64 hex>, exactly one of them.
func SnykImageProblem(image string) string {
	notECR := fmt.Sprintf("image %q is not an ECR image: write <12 digits>.dkr.ecr.<region>.amazonaws.com/<repository> followed by :<tag> or @sha256:<64 hex characters>", image)
	ref, digest, hasDigest := strings.Cut(image, "@")
	slash := strings.LastIndex(ref, "/")
	if slash < 0 {
		return notECR
	}
	name, tag, hasTag := strings.Cut(ref[slash+1:], ":")
	repository := ref[:slash+1] + name
	prefix := snykImageRepositoryPattern.FindString(repository)
	if prefix == "" || !repositoryNamePattern.MatchString(repository[len(prefix):]) {
		return notECR
	}
	switch {
	case hasTag && hasDigest:
		return fmt.Sprintf("image %q names both a tag and a digest: write one of them", image)
	case !hasTag && !hasDigest:
		return fmt.Sprintf("image %q needs a tag or a digest", image)
	case hasTag && tag == "":
		return fmt.Sprintf("image %q has an empty tag", image)
	case hasTag && !imageTagPattern.MatchString(tag):
		return fmt.Sprintf("image %q has an invalid tag: use letters, digits, '_', '.' and '-' (at most 128 characters, not starting with '.' or '-')", image)
	case hasDigest && !digestPattern.MatchString(digest):
		return fmt.Sprintf("image %q: a digest must look like sha256:<64 hex characters>", image)
	}
	return ""
}
