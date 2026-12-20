package spec

import "strings"

// slashVersionField says whether the field of the action, by its templateFields
// name, has a value that becomes an S3 key, a CloudFront path or a URL. A "/"
// in {version} would add a path segment there, so a branch version may not be
// written in them.
func slashVersionField(use, name string) bool {
	switch use {
	case "s3-action":
		return name == "from" || name == "to" || name == "target"
	case "s3-publish", "lambda-deploy", "restore-publish":
		return name == "to" || name == "from"
	case "cf-invalidation":
		return strings.HasPrefix(name, "paths[")
	case ActionHTTPRequest, "verify":
		return name == "url"
	}
	return false
}

// SlashVersionProblems lists, each as a sentence that starts with a verb, what
// stops the step from running a version that holds "/" (a branch such as
// danny/node-26-nit): it deploys or promotes an image, whose tag cannot hold
// "/", or it writes {version} into an S3 location, an invalidation path or a
// URL. It is empty for a step that is fine with such a version.
func (s Step) SlashVersionProblems() []string {
	var problems []string
	if s.DeploysImage() || s.Use == "ecr-promote" {
		problems = append(problems, `deploys an image from a version that holds "/", and image tags cannot hold "/"`)
	}
	for _, field := range s.templateFields() {
		if !slashVersionField(s.Use, field.name) {
			continue
		}
		if names, err := field.names(); err == nil && contains(names, "version") {
			problems = append(problems, `writes {version} in `+field.name+` and the version holds "/", which would add a path segment there`)
		}
	}
	return problems
}
