package spec

import (
	"strings"
	"time"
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
