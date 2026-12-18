package spec

import (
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
var scanFields = []string{"fail_on", "approve_on", "approve", "wait", "allow_unscanned"}

// scanApproveFields are the fields of a scan's approve mapping.
var scanApproveFields = []string{"groups", "users", "required"}

// Limits of a scan's approve.
const (
	maxScanApprovers       = 20 // groups, and users, each
	maxScanApproveRequired = 10
)

// maxToRegions is the most regions an ecr-promote step's to_regions names.
const maxToRegions = 10

// ScanGate is an ecr-promote step's scan: what the ECR scan findings of the
// exact source digest must be for the copy to go on.
//
//   - FailOn: any finding of this severity or higher fails the leg ("" none).
//   - ApproveOn: any finding of this severity or higher (and below FailOn)
//     asks Approve for an approval before the copy ("" none). Approve is set
//     exactly when ApproveOn is.
//   - Wait: how long the leg waits for a scan that has not finished; then the
//     image counts as unscanned, which fails unless AllowUnscanned.
type ScanGate struct {
	FailOn         string         `json:"fail_on,omitempty"`
	ApproveOn      string         `json:"approve_on,omitempty"`
	Approve        *ScanApprovers `json:"approve,omitempty"`
	Wait           time.Duration  `json:"wait,omitempty"`
	AllowUnscanned bool           `json:"allow_unscanned,omitempty"`
}

// ScanApprovers is who may approve an image the gate asks about.
//
// TEMPORARY: it stands in for the approval engine's `approve:`/`from:` type
// until that contract is on main; then it is replaced by the engine's type and
// parse rules, and this type goes.
type ScanApprovers struct {
	Groups   []string `json:"groups,omitempty"`
	Users    []string `json:"users,omitempty"`
	Required int      `json:"required,omitempty"` // 0 means 1
}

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

// scanGate reads an ecr-promote step's scan mapping: fail_on or approve_on (at
// least one; approve_on needs approve, and sits below fail_on), wait (1s to 2h,
// 10m when left out) and allow_unscanned.
func (p *parser) scanGate(n *yaml.Node) *ScanGate {
	fields := p.fields(n, "scan", scanFields...)
	if fields == nil {
		return nil
	}
	gate := &ScanGate{Wait: DefaultScanWait}
	failOn, approveOn, approve := fields["fail_on"], fields["approve_on"], fields["approve"]
	gate.FailOn = p.scanSeverity(failOn, "scan fail_on")
	gate.ApproveOn = p.scanSeverity(approveOn, "scan approve_on")
	if failOn == nil && approveOn == nil {
		p.add(n.Line, "scan needs fail_on or approve_on")
	}
	if approveOn != nil && approve == nil {
		p.add(approveOn.Line, "scan approve_on needs approve: who may approve")
	}
	if approve != nil && approveOn == nil {
		p.add(approve.Line, "scan approve is only used with approve_on")
	}
	if gate.FailOn != "" && gate.ApproveOn != "" && SeverityRank(gate.ApproveOn) >= SeverityRank(gate.FailOn) {
		p.add(approveOn.Line, "scan approve_on (%s) must be below fail_on (%s): a finding at fail_on fails the leg", gate.ApproveOn, gate.FailOn)
	}
	if approve != nil {
		gate.Approve = p.scanApprovers(approve)
	}
	if node := fields["wait"]; node != nil {
		text := p.text(node, "scan wait")
		wait, err := time.ParseDuration(text)
		switch {
		case text == "":
		case err != nil:
			p.add(node.Line, "scan wait %q is not a duration such as 30s or 10m", text)
		case wait < time.Second || wait > MaxScanWait:
			p.add(node.Line, "scan wait %q must be between 1s and 2h", text)
		default:
			gate.Wait = wait
		}
	}
	if flag := p.boolean(fields["allow_unscanned"], "scan allow_unscanned"); flag != nil {
		gate.AllowUnscanned = *flag
	}
	return gate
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

// scanApprovers reads a scan's approve mapping: groups and users (literal, at
// most 20 each, at least one of them) and required (1 to 10, 0 meaning 1, and at
// most the users named when there are no groups).
//
// TEMPORARY: the approval engine's parser replaces this when its contract is on
// main; then this function and ScanApprovers go.
func (p *parser) scanApprovers(n *yaml.Node) *ScanApprovers {
	fields := p.fields(n, "scan approve", scanApproveFields...)
	if fields == nil {
		return nil
	}
	approvers := &ScanApprovers{
		Groups: p.scanNames(fields["groups"], "scan approve groups"),
		Users:  p.scanNames(fields["users"], "scan approve users"),
	}
	if len(approvers.Groups) == 0 && len(approvers.Users) == 0 {
		p.add(n.Line, "scan approve needs groups or users")
	}
	if node := fields["required"]; node != nil {
		approvers.Required = p.integer(node, "scan approve required", 1, maxScanApproveRequired)
		if len(approvers.Groups) == 0 && len(approvers.Users) > 0 && approvers.Required > len(approvers.Users) {
			p.add(node.Line, "scan approve required (%d) is more than the %d users named", approvers.Required, len(approvers.Users))
		}
	}
	return approvers
}

// scanNames reads a list of literal names for a scan's approve: no placeholders,
// no empty names, at most maxScanApprovers.
func (p *parser) scanNames(n *yaml.Node, context string) []string {
	items := p.sequenceOrEmpty(n, context)
	p.limitEntries(n, len(items), context, maxScanApprovers)
	var names []string
	for _, item := range items {
		name := p.text(item, context)
		if strings.Contains(name, "{") {
			p.add(item.Line, "%s cannot use placeholders: a scan's approvers are literal", context)
			continue
		}
		if name != "" {
			names = append(names, name)
		}
	}
	return names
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
