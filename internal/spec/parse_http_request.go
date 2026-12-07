package spec

import (
	"slices"
	"strings"
	"unicode"

	"go.yaml.in/yaml/v3"
)

// httpRequestStep reads method, headers, secrets, url, body, expect_status and
// expect_text of an http-request step. Secrets come before the address: a step
// that sends secrets takes https only.
func (p *parser) httpRequestStep(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	if node := p.require(fields, n, "method"); node != nil {
		step.Method = p.httpRequestMethod(node)
	}
	if node := fields["headers"]; node != nil {
		step.Headers = map[string]string{}
		if mapping := p.fields(node, "headers"); mapping != nil {
			for _, key := range p.orderedKeys(node) {
				step.Headers[key.Value] = p.template(mapping[key.Value], "header "+key.Value)
			}
		}
	}
	if node := fields["secrets"]; node != nil {
		step.Secrets = map[string]string{}
		if mapping := p.fields(node, "secrets"); mapping != nil {
			for _, key := range p.orderedKeys(node) {
				step.Secrets[key.Value] = p.plainString(mapping[key.Value], "secret name for "+key.Value)
			}
		}
	}
	if node := p.require(fields, n, "url"); node != nil {
		step.URL = p.httpRequestURL(node, len(step.Secrets) > 0)
	}
	if node := fields["body"]; node != nil {
		step.Body = p.text(node, "body")
	}
	if node := fields["expect_status"]; node != nil {
		step.ExpectStatus = p.integer(node, "expect_status", 100, 599)
	}
	if node := fields["expect_text"]; node != nil {
		step.ExpectText = p.expectText(node, "expect_text")
	}
}

// httpRequestMethod reads method: one of HTTPRequestMethods, in capitals.
func (p *parser) httpRequestMethod(node *yaml.Node) string {
	method := p.text(node, "method")
	if method != "" && !slices.Contains(HTTPRequestMethods(), method) {
		p.add(node.Line, "method %s is not allowed on an http-request step: use POST, PUT, PATCH or DELETE (verify is the step that only reads)", excerpt(method))
	}
	return method
}

// httpRequestURL reads url. The address is fixed by the files: placeholders of
// the files work in it, {input.x} and {steps.x.y} do not. An address written
// out is judged as a whole; one with placeholders is judged as far as it can be
// and again once filled in (Step.CheckExpanded).
func (p *parser) httpRequestURL(node *yaml.Node, sendsSecrets bool) string {
	value := p.template(node, "url")
	if value == "" {
		return ""
	}
	if strings.IndexFunc(value, unicode.IsControl) >= 0 {
		p.add(node.Line, "url must not contain control characters")
		return value
	}
	names, err := TemplateNames(value)
	if err != nil {
		return value // reported by template
	}
	reported := map[string]bool{}
	for _, name := range names {
		if _, isInput := InputNameOf(name); isInput && !reported[name] {
			reported[name] = true
			p.add(node.Line, "url cannot use {%s}: the address is fixed by the files; put the value in the body", name)
		}
	}
	if len(reported) > 0 {
		return value
	}
	switch {
	case !strings.HasPrefix(value, "http://") && !strings.HasPrefix(value, "https://") && !strings.HasPrefix(value, "{"):
		p.add(node.Line, "url %s is invalid: expected an http:// or https:// address", excerpt(value))
	case len(names) > 0:
		if sendsSecrets && strings.HasPrefix(value, "http://") {
			p.add(node.Line, "url %s", httpRequestHTTPSWithSecrets)
		}
	default:
		if problem := HTTPRequestURLProblem(value, sendsSecrets); problem != "" {
			p.add(node.Line, "url %s", problem)
		}
	}
	return value
}
