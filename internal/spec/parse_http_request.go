package spec

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// httpRequestStep reads method, headers, secrets, url, body, expect_status and
// expect_text of an http-request step. Secrets come before the address: a step
// that sends secrets takes https only.
func (p *parser) httpRequestStep(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	if node := p.require(fields, n, "method"); node != nil {
		step.Method = p.httpRequestMethod(node)
	}
	var headerNames map[string]string // lower case -> as written
	if node := fields["headers"]; node != nil {
		step.Headers, headerNames = p.httpRequestHeaders(node)
	}
	if node := fields["secrets"]; node != nil {
		step.Secrets = p.httpRequestSecrets(node, headerNames)
	}
	if node := p.require(fields, n, "url"); node != nil {
		step.URL = p.httpRequestURL(node, len(step.Secrets) > 0)
	}
	if node := fields["body"]; node != nil {
		step.Body = p.text(node, "body")
		if len(JSONTemplateNames(step.Body)) == 0 {
			// Nothing to fill in: it is what is sent, so it must be JSON now.
			for _, problem := range step.checkBody(false) {
				p.add(node.Line, "%s", problem)
			}
		} else if length := utf8.RuneCountInString(step.Body); length > MaxHTTPRequestBodyChars {
			p.add(node.Line, "body is %d characters, at most %d are allowed", length, MaxHTTPRequestBodyChars)
		}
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

// httpRequestHeaders reads headers: at most MaxHTTPRequestHeaders, each a name
// the step may set and a one-line value that may use placeholders. It returns
// the headers and their names in lower case, for the check against secrets.
func (p *parser) httpRequestHeaders(n *yaml.Node) (map[string]string, map[string]string) {
	headers := map[string]string{}
	names := map[string]string{}
	mapping := p.fields(n, "headers")
	if mapping == nil {
		return headers, names
	}
	p.limitEntries(n, len(mapping), "headers", MaxHTTPRequestHeaders)
	for _, key := range p.orderedKeys(n) {
		name := key.Value
		p.httpRequestHeaderName(key, name, names, false)
		headers[name] = p.httpRequestHeaderValue(mapping[name], name)
	}
	return headers, names
}

// httpRequestHeaderName checks the name of a header, in headers or in secrets
// (a secret may carry a credential header, a plain header may not), and notes
// it in seen (lower case -> as written) to refuse the same name in another case.
func (p *parser) httpRequestHeaderName(key *yaml.Node, name string, seen map[string]string, isSecret bool) bool {
	switch {
	case !httpRequestHeaderName.MatchString(name):
		p.add(key.Line, "header name %s is invalid: use letters, digits and - (at most 64 characters)", excerpt(name))
		return false
	case httpRequestHeaderSetByYumdrake(name):
		p.add(key.Line, "header %q is set by Yumdrake", name)
		return false
	case !isSecret && httpRequestHeaderCarriesCredential(name):
		p.add(key.Line, "header %q carries a credential: put it under secrets", name)
		return false
	}
	lower := strings.ToLower(name)
	if first, repeated := seen[lower]; repeated {
		p.add(key.Line, "header %q repeats header %q: header names are not case sensitive", name, first)
		return false
	}
	seen[lower] = name
	return true
}

// httpRequestHeaderValue reads the value of a header: one line, at most
// MaxHTTPRequestHeaderValue characters once filled in (checked again by
// Step.CheckExpanded), placeholders of the files and {input.x} allowed.
func (p *parser) httpRequestHeaderValue(node *yaml.Node, name string) string {
	value := p.template(node, "header "+name)
	if strings.IndexFunc(value, unicode.IsControl) >= 0 {
		p.add(node.Line, "header %s must not contain control characters", name)
		return value
	}
	if names, err := TemplateNames(value); err == nil && len(names) == 0 {
		if length := utf8.RuneCountInString(value); length > MaxHTTPRequestHeaderValue {
			p.add(node.Line, "header %q is %d characters, at most %d are allowed", name, length, MaxHTTPRequestHeaderValue)
		}
	}
	return value
}

// httpRequestSecrets reads secrets: the name of a secret for each header it is
// sent in, at most MaxHTTPRequestSecrets. Neither side takes placeholders, and
// a header may not also be in headers (headerNames, lower case).
func (p *parser) httpRequestSecrets(n *yaml.Node, headerNames map[string]string) map[string]string {
	secrets := map[string]string{}
	mapping := p.fields(n, "secrets")
	if mapping == nil {
		return secrets
	}
	p.limitEntries(n, len(mapping), "secrets", MaxHTTPRequestSecrets)
	seen := map[string]string{}
	for _, key := range p.orderedKeys(n) {
		name := key.Value
		if p.httpRequestHeaderName(key, name, seen, true) {
			if _, both := headerNames[strings.ToLower(name)]; both {
				p.add(key.Line, "%q is set by both headers and secrets", name)
			}
		}
		node := mapping[name]
		value := p.plainString(node, "secret name for "+name)
		if !secretNamePattern.MatchString(value) {
			p.add(node.Line, "secret name %s is invalid: use lower-case letters, digits and underscores, starting with a letter (placeholders are not filled in here)", excerpt(value))
			continue
		}
		secrets[name] = value
	}
	return secrets
}
