package spec

import (
	"regexp"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// Severities of a scan finding that a scan gate can name, lowest first. ECR's
// own names are upper case (and include INFORMATIONAL, UNDEFINED and, for
// enhanced scanning, UNTRIAGED); a gate names one of these four in lower case.
const (
	SeverityLow      = "low"
	SeverityMedium   = "medium"
	SeverityHigh     = "high"
	SeverityCritical = "critical"
)

// ScanSeverities lists the severities a gate may name, lowest first.
var ScanSeverities = []string{SeverityLow, SeverityMedium, SeverityHigh, SeverityCritical}

// Limits of scan.wait.
const (
	DefaultScanWait = 10 * time.Minute
	MaxScanWait     = 2 * time.Hour
)

// scanFields are the fields of an ecr-promote step's scan mapping.
var scanFields = []string{"sources", "fail_on", "approve_on", "approve", "required", "wait", "allow_unscanned"}

// maxToRegions is the most regions an ecr-promote step's to_regions names.
const maxToRegions = 10

// ScanGate is an ecr-promote step's scan: what the ECR scan findings of the
// exact source digest must be for the copy to go on.
//
//   - FailOn: any finding of this severity or higher fails the leg ("" none).
//   - ApproveOn: any finding of this severity or higher (and below FailOn)
//     asks Approve for an approval before the copy ("" none). Approve is set
//     exactly when ApproveOn is.
//   - Required: how many distinct people must approve (0 means 1).
//   - Wait: how long the leg waits for a scan that has not finished; then the
//     image counts as unscanned, which fails unless AllowUnscanned.
type ScanGate struct {
	FailOn         string        `json:"fail_on,omitempty"`
	ApproveOn      string        `json:"approve_on,omitempty"`
	Approve        *Approvers    `json:"approve,omitempty"`
	Required       int           `json:"required,omitempty"`
	Wait           time.Duration `json:"wait,omitempty"`
	AllowUnscanned bool          `json:"allow_unscanned,omitempty"`
	// Sources (ecr-promote scan.sources) are where findings are read, in the
	// order written, without duplicates; nil means [ScanSourceECR]. A
	// snyk-check step's gate is always [ScanSourceSnyk].
	Sources []string `json:"sources,omitempty"`
}

// Scan sources a gate may name (the same values as manifest.ScanSource*).
const (
	ScanSourceECR  = "ecr"
	ScanSourceSnyk = "snyk"
)

// ScanSources lists the sources scan.sources may name.
var ScanSources = []string{ScanSourceECR, ScanSourceSnyk}

// SeverityRank orders severities: 0 for one a gate cannot name (informational,
// undefined, untriaged, ""), then 1 (low) to 4 (critical). Case is ignored.
func SeverityRank(severity string) int {
	switch strings.ToLower(severity) {
	case SeverityLow:
		return 1
	case SeverityMedium:
		return 2
	case SeverityHigh:
		return 3
	case SeverityCritical:
		return 4
	}
	return 0
}

// scanGate reads an ecr-promote step's scan mapping: sources, fail_on or
// approve_on (at least one; approve_on needs approve, and sits below fail_on),
// wait (1s to 2h, 10m when left out) and allow_unscanned.
func (p *parser) scanGate(n *yaml.Node) *ScanGate {
	fields := p.fields(n, "scan", scanFields...)
	if fields == nil {
		return nil
	}
	gate := p.readScanGate(n, fields, scanGateWording{prefix: "scan ", subject: "scan", approveContext: "scan.approve"})
	if node := fields["sources"]; node != nil {
		gate.Sources = p.scanSources(node)
	}
	return gate
}

// scanGateWording is how the problems of a scan gate name it: ecr-promote's
// gate is the scan mapping, snyk-check's fields sit on the step itself.
type scanGateWording struct {
	prefix         string // in front of a field's name: "scan " or ""
	subject        string // what needs fail_on or approve_on
	approveContext string // the name approve's problems start with
}

// readScanGate reads the gate fields found in fields (fail_on, approve_on,
// approve, required, wait, allow_unscanned); n is where a missing field is
// reported. ecr-promote and snyk-check share it, so they judge a gate alike.
func (p *parser) readScanGate(n *yaml.Node, fields map[string]*yaml.Node, w scanGateWording) *ScanGate {
	gate := &ScanGate{Wait: DefaultScanWait}
	failOn, approveOn, approve := fields["fail_on"], fields["approve_on"], fields["approve"]
	gate.FailOn = p.scanSeverity(failOn, w.prefix+"fail_on")
	gate.ApproveOn = p.scanSeverity(approveOn, w.prefix+"approve_on")
	if failOn == nil && approveOn == nil {
		p.add(n.Line, "%s needs fail_on or approve_on", w.subject)
	}
	if approveOn != nil && approve == nil {
		p.add(approveOn.Line, "%sapprove_on needs approve: who may approve", w.prefix)
	}
	if approve != nil && approveOn == nil {
		p.add(approve.Line, "%sapprove is only used with approve_on", w.prefix)
	}
	if gate.FailOn != "" && gate.ApproveOn != "" && SeverityRank(gate.ApproveOn) >= SeverityRank(gate.FailOn) {
		p.add(approveOn.Line, "%sapprove_on (%s) must be below fail_on (%s): a finding at fail_on fails the leg", w.prefix, gate.ApproveOn, gate.FailOn)
	}
	if approve != nil {
		gate.Approve = p.approvers(approve, w.approveContext)
	}
	if node := fields["required"]; node != nil {
		if approve == nil {
			p.add(node.Line, "%srequired is only used with approve", w.prefix)
		}
		gate.Required = p.integer(node, w.prefix+"required", 1, MaxApprovalRequired)
		if a := gate.Approve; a != nil && len(a.Groups) == 0 && len(a.Users) > 0 && gate.Required > len(a.Users) {
			p.add(node.Line, "%srequired (%d) is more than the %d users named", w.prefix, gate.Required, len(a.Users))
		}
	}
	if node := fields["wait"]; node != nil {
		text := p.text(node, w.prefix+"wait")
		wait, err := time.ParseDuration(text)
		switch {
		case text == "":
		case err != nil:
			p.add(node.Line, "%swait %q is not a duration such as 30s or 10m", w.prefix, text)
		case wait < time.Second || wait > MaxScanWait:
			p.add(node.Line, "%swait %q must be between 1s and 2h", w.prefix, text)
		default:
			gate.Wait = wait
		}
	}
	if flag := p.boolean(fields["allow_unscanned"], w.prefix+"allow_unscanned"); flag != nil {
		gate.AllowUnscanned = *flag
	}
	return gate
}

// scanSources reads scan.sources: a non-empty list of ScanSources, each once,
// in the order written, written out.
func (p *parser) scanSources(n *yaml.Node) []string {
	var sources []string
	for _, item := range p.sequence(n, "scan sources") {
		source := p.text(item, "scan sources")
		switch {
		case source == "":
		case strings.Contains(source, "{"):
			p.add(item.Line, "scan sources cannot use placeholders: where findings are read is fixed when the job is read")
		case !contains(ScanSources, source):
			p.add(item.Line, "scan sources %q is not one of %s", source, strings.Join(ScanSources, ", "))
		case contains(sources, source):
			p.add(item.Line, "scan sources lists %s twice", source)
		default:
			sources = append(sources, source)
		}
	}
	return sources
}

// scanSeverity reads a severity a gate names, "" when it is left out or not one
// of ScanSeverities (the problem is reported).
func (p *parser) scanSeverity(n *yaml.Node, context string) string {
	if n == nil {
		return ""
	}
	value := p.text(n, context)
	if value == "" {
		return ""
	}
	if !contains(ScanSeverities, value) {
		p.add(n.Line, "%s %q is not one of %s", context, value, strings.Join(ScanSeverities, ", "))
		return ""
	}
	return value
}

// Limits of signed_by.wait.
const (
	DefaultSigningWait = 10 * time.Minute
	MaxSigningWait     = 2 * time.Hour
)

// signedByFields are the fields of an ecr-promote step's signed_by mapping.
var signedByFields = []string{"profile", "wait"}

// SignedBy is an ecr-promote step's signed_by: the source digest must have a
// COMPLETE ECR managed-signing record for Profile (an AWS Signer signing
// profile ARN). It reads ECR's own signing record; it is not a cryptographic
// verification, and an image signed by hand with notation has no record. A
// record still IN_PROGRESS is waited for up to Wait (default
// DefaultSigningWait). Off unless written.
type SignedBy struct {
	Profile string        `json:"profile"`
	Wait    time.Duration `json:"wait,omitempty"`
}

// signingProfilePattern matches an AWS Signer signing profile ARN, with the
// optional version suffix that ECR records.
var signingProfilePattern = regexp.MustCompile(`^arn:aws[a-z-]*:signer:[a-z0-9-]+:\d{12}:/signing-profiles/[A-Za-z0-9_]{2,64}(/[A-Za-z0-9]{10})?$`)

// signedBy reads an ecr-promote step's signed_by mapping: profile (required, a
// literal AWS Signer signing profile ARN) and wait (1s to 2h, DefaultSigningWait
// when left out).
func (p *parser) signedBy(n *yaml.Node) *SignedBy {
	fields := p.fields(n, "signed_by", signedByFields...)
	if fields == nil {
		return nil
	}
	signed := &SignedBy{Wait: DefaultSigningWait}
	if node := fields["profile"]; node == nil {
		p.add(n.Line, "signed_by needs profile: the ARN of an AWS Signer signing profile")
	} else {
		profile := p.text(node, "signed_by profile")
		switch {
		case strings.Contains(profile, "{"):
			p.add(node.Line, "signed_by profile cannot use placeholders: the profile an approver reads is fixed when the job is read")
		case !signingProfilePattern.MatchString(profile):
			p.add(node.Line, "signed_by profile %q is not an AWS Signer signing profile ARN such as arn:aws:signer:eu-central-1:123456789012:/signing-profiles/release", profile)
		default:
			signed.Profile = profile
		}
	}
	if node := fields["wait"]; node != nil {
		text := p.text(node, "signed_by wait")
		wait, err := time.ParseDuration(text)
		switch {
		case text == "":
		case err != nil:
			p.add(node.Line, "signed_by wait %q is not a duration such as 30s or 10m", text)
		case wait < time.Second || wait > MaxSigningWait:
			p.add(node.Line, "signed_by wait %q must be between 1s and 2h", text)
		default:
			signed.Wait = wait
		}
	}
	return signed
}
