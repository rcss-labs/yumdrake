package spec

import (
	"fmt"
	"strings"
	"unicode"

	"go.yaml.in/yaml/v3"
)

// TerragruntPathProblem is "" when path is a folder inside the folder a
// Terragrunt step reads (from): relative, "/"-separated, without empty, "." or
// ".." segments (the whole value "." is the folder itself), backslashes or
// control characters, at most MaxWorkspacePath characters. Otherwise it
// finishes the sentence "path ... it": the reason. Braces are not refused here:
// the text of a job may hold placeholders, and the filled-in text is checked
// again.
func TerragruntPathProblem(path string) string {
	switch {
	case path == ".":
		return ""
	case path == "":
		return "must not be empty"
	case len(path) > MaxWorkspacePath:
		return fmt.Sprintf("is longer than %d characters", MaxWorkspacePath)
	case strings.HasPrefix(path, "/"):
		return "must be relative: no leading /"
	case strings.ContainsRune(path, '\\'):
		return "must not contain a backslash"
	case strings.IndexFunc(path, unicode.IsControl) >= 0:
		return "must not contain control characters"
	}
	for _, segment := range strings.Split(path, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return `must not have an empty, "." or ".." segment`
		}
	}
	return ""
}

// terragruntStep reads a terragrunt-plan or terragrunt-apply step: from (a
// workspace path, required), path (a folder inside from, placeholders allowed),
// all, run_in (required, written out), image, cpu and memory (the run-code
// rules), expect (terragrunt-plan), allow_destroy and outputs (terragrunt-apply).
func (p *parser) terragruntStep(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	step.From = p.workspacePath(p.require(fields, n, "from"), "from")
	if node := fields["path"]; node != nil {
		step.Path = p.template(node, "path")
		if problem := TerragruntPathProblem(step.Path); step.Path != "" && problem != "" {
			p.add(node.Line, "path %q is invalid: it %s", step.Path, problem)
		}
	}
	if node := fields["all"]; node != nil {
		step.All = p.boolean(node, "all")
	}
	if node := p.require(fields, n, "run_in"); node != nil {
		step.RunIn = p.runIn(node, step)
	}
	if node := fields["image"]; node != nil {
		step.Image = p.singleLine(node, "image")
		if problem := ImageProblem(step.Image); step.Image != "" && problem != "" {
			p.add(node.Line, "%s", problem)
		}
	}
	p.fargateSize(fields, step)
	if node := fields["expect"]; node != nil {
		step.Expect = p.text(node, "expect")
		if step.Expect != "" && step.Expect != ExpectNoChanges {
			p.add(node.Line, "expect %q is invalid: the only value is %s", step.Expect, ExpectNoChanges)
		}
	}
	if node := fields["allow_destroy"]; node != nil {
		step.AllowDestroy = p.boolean(node, "allow_destroy")
	}
	if node := fields["outputs"]; node != nil {
		step.Outputs = p.outputNames(node)
		if step.TerragruntAll() && len(step.Outputs) > 0 {
			p.add(node.Line, "outputs cannot be used together with all: true: with all, every unit has its own outputs")
		}
	}
}
