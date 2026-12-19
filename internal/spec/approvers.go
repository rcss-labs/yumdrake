package spec

import (
	"strings"
	"time"
	"unicode"

	"go.yaml.in/yaml/v3"
)

// Approvers names the people who may decide an approval: groups by name and
// single people by email. It only narrows who may approve: an approver also
// needs the approve grant for the run's environment, and the person who
// started the run never counts. The same shape is the approval step's from,
// the approve field of steps that pause for an approval (ApproveSteps), and
// each entry of a job's approval.from.
type Approvers struct {
	// Groups are Yumdrake group names, compared without regard to case.
	Groups []string `json:"groups,omitempty"`
	// Users are email addresses, lower-cased.
	Users []string `json:"users,omitempty"`
	Line  int      `json:"line,omitempty"`
}

// Empty reports whether no group and no person is named.
func (a *Approvers) Empty() bool { return a == nil || len(a.Groups)+len(a.Users) == 0 }

// ApprovalFrom is one entry of a job's approval.from: the approvers for runs
// in environments carrying any of Labels; empty Labels means every label of
// approval.when.
type ApprovalFrom struct {
	Labels []string `json:"labels,omitempty"`
	Approvers
}

// Limits and defaults of an approval request.
const (
	// DefaultApprovalExpires is how long a request waits when nothing says otherwise.
	DefaultApprovalExpires = 24 * time.Hour
	// MaxApprovalExpires is the longest a request may wait.
	MaxApprovalExpires = 7 * 24 * time.Hour
	// MaxApprovalRequired is the most distinct approvers a request may need.
	MaxApprovalRequired = 10
)

// ApproveSteps are the actions that pause between their plan and their
// change for an approval: each must carry an approve field, or the job file
// is refused.
var ApproveSteps = []string{"terraducktel-apply", "terragrunt-apply", ActionHelmUninstall}

// OptionalApproveSteps are the actions that pause for an approval only when
// they carry an approve field: helm-upgrade, helm-rollback, every k8s-* step
// but k8s-wait, the eks-* steps, lambda-alias and lambda-shift go ahead without.
var OptionalApproveSteps = []string{
	ActionHelmUpgrade, ActionHelmRollback,
	ActionK8sJob, ActionK8sRestart, ActionK8sScale, ActionK8sShutdown, ActionK8sResume, ActionK8sApply, ActionK8sCronJob,
	ActionEKSNodegroup, ActionEKSAddon,
	ActionLambdaAlias, ActionLambdaShift,
}

// NeedsApprove reports whether steps of the action must carry approve.
func NeedsApprove(use string) bool { return contains(ApproveSteps, use) }

var approverFields = []string{"groups", "users"}

// approvers reads a {groups: [...], users: [...]} mapping. At least one group
// or person must be named; names are plain text without placeholders, since
// who may approve is fixed when the job is read.
func (p *parser) approvers(n *yaml.Node, context string) *Approvers {
	fields := p.fields(n, context, approverFields...)
	if fields == nil {
		return nil
	}
	return p.approverNames(n, fields, context)
}

// approverNames reads the groups and users of fields, a mapping the caller has
// already split, so an entry of approval.from can keep its labels key apart.
func (p *parser) approverNames(n *yaml.Node, fields map[string]*yaml.Node, context string) *Approvers {
	a := &Approvers{Line: n.Line}
	seen := map[string]bool{}
	for _, item := range p.optionalSequence(fields["groups"], context+".groups") {
		group := strings.TrimSpace(p.singleLine(item, context+".groups"))
		switch {
		case group == "":
			p.add(item.Line, "%s.groups has an empty group name", context)
		case strings.ContainsAny(group, "{}"):
			p.add(item.Line, "%s.groups %q must be a group name, not a placeholder", context, group)
		case seen["g:"+strings.ToLower(group)]:
			p.add(item.Line, "%s.groups names %q twice", context, group)
		default:
			seen["g:"+strings.ToLower(group)] = true
			a.Groups = append(a.Groups, group)
		}
	}
	for _, item := range p.optionalSequence(fields["users"], context+".users") {
		user := strings.ToLower(strings.TrimSpace(p.singleLine(item, context+".users")))
		switch {
		case !plausibleEmail(user):
			p.add(item.Line, "%s.users %q must be an email address", context, user)
		case seen["u:"+user]:
			p.add(item.Line, "%s.users names %q twice", context, user)
		default:
			seen["u:"+user] = true
			a.Users = append(a.Users, user)
		}
	}
	p.limitEntries(fields["groups"], len(a.Groups), context+".groups", maxListEntries)
	p.limitEntries(fields["users"], len(a.Users), context+".users", maxListEntries)
	if fields["groups"] == nil && fields["users"] == nil {
		p.add(n.Line, "%s must name groups or users", context)
	}
	return a
}

// plausibleEmail is a light check: one @ with text on both sides, no spaces
// and no placeholder braces. Whether the person exists is checked against the
// users when the job is registered.
func plausibleEmail(s string) bool {
	local, domain, ok := strings.Cut(s, "@")
	return ok && local != "" && domain != "" && !strings.Contains(domain, "@") &&
		!strings.ContainsAny(s, "{}") && !strings.ContainsFunc(s, unicode.IsSpace)
}
