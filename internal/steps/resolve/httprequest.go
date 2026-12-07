package resolve

import (
	"context"
	"fmt"
	"net/netip"
	"net/url"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/safenet"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// Check names of an http-request step; each is followed by " <step name>".
const (
	checkHTTPRequest    = "http request"
	checkRequestAddress = "request address"
)

// Wording of the address check, as the spec gives it.
const (
	addressForbiddenProblem = "the URL resolves to an address http-request may not call"
	addressPrivateProblem   = "the URL resolves to a private address; the operator can allow it with YUMDRAKE_HTTP_REQUEST_ALLOW"
)

// fillHTTPRequest fills in the url, the plain headers and the body of an
// http-request step from the step as written, so that what the plan pins does
// not depend on how far Step.Expand knows the action. The url and the headers
// take every placeholder but the outputs of steps; the body keeps its outputs as
// written, to be filled in when the leg starts. A header value that holds a line
// break or another control character, or is too long, once filled in is refused:
// a value a run starter typed must not be able to add a header.
func fillHTTPRequest(step, expanded spec.Step, values map[string]string) (spec.Step, error) {
	var problems []string
	if filled, err := spec.Substitute(step.URL, values); err != nil {
		problems = append(problems, fmt.Sprintf("url: %v", err))
	} else {
		expanded.URL = filled
	}
	expanded.Headers = make(map[string]string, len(step.Headers))
	for name, value := range step.Headers {
		filled, err := spec.Substitute(value, values)
		switch {
		case err != nil:
			problems = append(problems, fmt.Sprintf("headers %s: %v", name, err))
			continue
		case strings.IndexFunc(filled, unicode.IsControl) >= 0:
			problems = append(problems, fmt.Sprintf("headers %s: the value has a line break or a control character once the placeholders are filled in", name))
			continue
		case utf8.RuneCountInString(filled) > spec.MaxHTTPRequestHeaderValue:
			problems = append(problems, fmt.Sprintf("headers %s: the value is more than %d characters once the placeholders are filled in", name, spec.MaxHTTPRequestHeaderValue))
			continue
		}
		expanded.Headers[name] = filled
	}
	if step.Body != "" {
		if filled, err := spec.SubstituteJSONText(step.Body, values); err != nil {
			problems = append(problems, fmt.Sprintf("body: %v", err))
		} else {
			expanded.Body = filled
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return spec.Step{}, fmt.Errorf("%s", strings.Join(problems, "; "))
	}
	return expanded, nil
}

// bodyReadsOutputs says whether the body, as written, reads an output of
// another step: then the plan marks it "filled in during the run".
func bodyReadsOutputs(body string) bool {
	for _, name := range spec.JSONTemplateNames(body) {
		if spec.IsOutputRef(name) {
			return true
		}
	}
	return false
}

// planHTTPRequest shows what the step will send, apart from the values of its
// secrets, and checks where it will send it. The host is resolved once, here;
// no connection is made and nothing is sent. Secrets are planned by planSecrets.
func (s *serviceRun) planHTTPRequest(ctx context.Context, step spec.Step, written spec.Step, plan *manifest.StepPlan) {
	plan.FillIn = nil
	if bodyReadsOutputs(written.Body) {
		plan.FillIn = []string{"body"}
	}
	s.add(&s.core, checkHTTPRequest+" "+step.Name, "passed", httpRequestSummary(step))
	s.checkRequestAddress(ctx, step, plan)
}

// httpRequestSummary is the request in plain words: the method and address
// (without the query, which may carry a token; the plan pins the whole URL),
// the plain headers, the secret headers by name, the body, what is expected
// and what cannot be done. Secret values are never read at plan time.
func httpRequestSummary(step spec.Step) string {
	parts := []string{step.Method + " " + spec.ShownURL(step.URL)}
	for _, name := range sortedKeys(step.Headers) {
		parts = append(parts, name+": "+step.Headers[name])
	}
	for _, name := range sortedKeys(step.Secrets) {
		parts = append(parts, name+" ← secret "+step.Secrets[name])
	}
	if step.Body != "" {
		parts = append(parts, "body "+step.Body)
	} else {
		parts = append(parts, "no body")
	}
	expected := fmt.Sprintf("expects status %d", step.EffectiveExpectStatus())
	if step.ExpectText != "" {
		expected += " and the text " + step.ExpectText
	}
	parts = append(parts, expected,
		"sent once; an unanswered request is never repeated",
		"cannot be restored")
	return strings.Join(parts, "; ")
}

// checkRequestAddress resolves the host of the filled-in URL once and judges
// every address as the runner's dialer will at send time: what
// safenet.ForbiddenAddress refuses is never allowed, and a private address
// only when the operator's YUMDRAKE_HTTP_REQUEST_ALLOW names the address or
// the host. The send judges the addresses again.
func (s *serviceRun) checkRequestAddress(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	name := checkRequestAddress + " " + step.Name
	fail := func(detail string) {
		plan.Unreadable = true
		s.add(&s.core, name, "failed", detail)
	}
	parsed, err := url.Parse(step.URL)
	if err != nil || parsed.Hostname() == "" {
		fail("the URL has no host name once the placeholders are filled in")
		return
	}
	host := parsed.Hostname()
	d := s.r.x.d
	network := safenet.Network{RefusePrivate: true, PrivateAllow: d.HTTPRequestAllow, Lookup: d.HTTPRequestLookup}
	lookupCtx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	addrs, err := network.Resolve(lookupCtx, host)
	if err != nil || len(addrs) == 0 {
		fail("could not resolve " + host)
		return
	}
	hostAllowed := d.HTTPRequestAllow.MatchHost(host)
	for _, addr := range addrs {
		switch {
		case safenet.ForbiddenAddress(addr, false) != "":
			fail(addressForbiddenProblem)
			return
		case safenet.PrivateAddress(addr) && !hostAllowed && !d.HTTPRequestAllow.MatchAddr(addr):
			fail(addressPrivateProblem)
			return
		}
	}
	s.add(&s.core, name, "passed", host+" resolves to "+joinAddrs(addrs))
}

func joinAddrs(addrs []netip.Addr) string {
	texts := make([]string, len(addrs))
	for i, addr := range addrs {
		texts[i] = addr.WithZone("").String()
	}
	return strings.Join(texts, ", ")
}
