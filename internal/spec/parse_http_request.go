package spec

import (
	"go.yaml.in/yaml/v3"
)

// httpRequestStep reads method, url, headers, secrets and body of an
// http-request step (expect_status and expect_text are read with them).
func (p *parser) httpRequestStep(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	if node := p.require(fields, n, "method"); node != nil {
		step.Method = p.text(node, "method")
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
		step.URL = p.template(node, "url")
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
