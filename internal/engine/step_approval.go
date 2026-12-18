package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/notify"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// ErrStepApprovalClosed means the mid-run approval was decided, expired or
// cancelled before this decision: nothing was recorded.
var ErrStepApprovalClosed = errors.New("the approval is closed")

// StepApprovalVoteView is one person's decision on a mid-run approval.
type StepApprovalVoteView struct {
	Person   store.StepApprovalPerson `json:"person"`
	Decision string                   `json:"decision"` // approved | rejected
	Comment  string                   `json:"comment"`
	At       time.Time                `json:"at"`
}

// StepApprovalView is a mid-run approval as the API, the web and the CLI show
// it, seen by one principal.
type StepApprovalView struct {
	ID          int64      `json:"id"`
	RunID       int64      `json:"run_id"`
	Job         string     `json:"job"`
	Environment string     `json:"environment"`
	Step        string     `json:"step"`
	Key         string     `json:"key"`
	Title       string     `json:"title"`
	Summary     string     `json:"summary"`
	Link        string     `json:"link"`
	Groups      []string   `json:"groups"`
	Users       []string   `json:"users"`
	Required    int        `json:"required"`
	RequestedBy string     `json:"requested_by"`
	RequestedAt time.Time  `json:"requested_at"`
	ExpiresAt   time.Time  `json:"expires_at"`
	State       string     `json:"state"`
	DecidedAt   *time.Time `json:"decided_at"`
	// DecidedBy is who approved or who rejected; empty otherwise.
	DecidedBy []store.StepApprovalPerson `json:"decided_by"`
	Comment   string                     `json:"comment"`
	Votes     []StepApprovalVoteView     `json:"votes"`
	// MayDecide says the principal may approve or reject it now; Reason says
	// why not when false (for an open request).
	MayDecide bool   `json:"may_decide"`
	Reason    string `json:"reason"`
}

// enqueueStepApprovalFunc queues the Slack message of a mid-run approval event.
// The Engine holds it as a field so tests can stand in for it.
type enqueueStepApprovalFunc func(ctx context.Context, tx store.DBTX, n notify.StepApprovalNotice, now time.Time) error

// stepApprovalDenial says why a person may not decide a request now.
type stepApprovalDenial struct {
	// forbidden is true for a person who may not decide it at all; false for
	// one who already did.
	forbidden bool
	reason    string
}

func (d *stepApprovalDenial) err(approvalID int64) error {
	if d.forbidden {
		return fmt.Errorf("decide step approval %d: %w: %s", approvalID, ErrForbidden, d.reason)
	}
	return fmt.Errorf("decide step approval %d: %w: %s", approvalID, store.ErrAlreadyDecided, d.reason)
}

// namedBy reports whether the person is named by the groups (by name, without
// regard to case) or users (by email, without regard to case) of an approver list.
func namedBy(ctx context.Context, db store.DBTX, userID int64, email string, groups, users []string) (bool, error) {
	for _, u := range users {
		if strings.EqualFold(strings.TrimSpace(u), strings.TrimSpace(email)) && email != "" {
			return true, nil
		}
	}
	return store.UserInAnyGroup(ctx, db, userID, groups)
}

// checkStepApprover applies the rules of who may decide a request, in order:
// the approve grant on the run's target, never the person who started the run
// (administrators included), named by the request (administrators included),
// not decided by them before. nil means p may decide.
func checkStepApprover(ctx context.Context, db store.DBTX, p auth.Principal, run store.Run, ap store.StepApproval, votes []store.StepApprovalVote) (*stepApprovalDenial, error) {
	switch {
	case !p.Can(auth.Approve, targetOf(run)):
		return &stepApprovalDenial{forbidden: true, reason: "you do not have approve permission in " + run.Label}, nil
	case p.UserID == run.RequestedBy:
		return &stepApprovalDenial{forbidden: true, reason: "you started this run"}, nil
	}
	named, err := namedBy(ctx, db, p.UserID, p.Email, ap.ApproverGroups, ap.ApproverUsers)
	if err != nil {
		return nil, err
	}
	if !named {
		return &stepApprovalDenial{forbidden: true, reason: "you are not named as an approver of this request"}, nil
	}
	for _, v := range votes {
		if v.UserID == p.UserID {
			return &stepApprovalDenial{reason: "you already decided this request"}, nil
		}
	}
	return nil, nil
}

// DecideStepApproval records p's approval (approve true) or rejection of the
// mid-run approval id. p needs the approve grant on the run's target, must be
// named by the request's groups or users, must not have started the run
// (administrators included), and decides once. Errors: ErrForbidden (wrapped,
// with the reason), ErrStepApprovalClosed, store.ErrNotFound. When the last
// required approval arrives or someone rejects, the request ends and the run
// is advanced.
//
// The run row is locked first, then the request: the order Advance uses, so a
// decision and an advance of the same run take turns without a deadlock.
func (e *Engine) DecideStepApproval(ctx context.Context, p auth.Principal, id int64, approve bool, comment string) error {
	known, err := store.GetStepApproval(ctx, e.db, id)
	if err != nil {
		return fmt.Errorf("decide step approval %d: %w", id, err)
	}
	expiredNow := false
	err = e.inTx(ctx, known.RunID, func(tx pgx.Tx, o *outcome) error {
		run, err := store.LockRun(ctx, tx, known.RunID)
		if err != nil {
			return fmt.Errorf("decide step approval %d: %w", id, err)
		}
		ap, err := store.LockStepApproval(ctx, tx, id)
		if err != nil {
			return fmt.Errorf("decide step approval %d: %w", id, err)
		}
		votes, err := store.StepApprovalVotes(ctx, tx, id)
		if err != nil {
			return err
		}
		denial, err := checkStepApprover(ctx, tx, p, run, ap, votes)
		if err != nil {
			return err
		}
		if denial != nil {
			return denial.err(id)
		}
		now := e.now()
		if ap.State != store.StepApprovalOpen {
			return fmt.Errorf("decide step approval %d: %w: it is %s", id, ErrStepApprovalClosed, ap.State)
		}
		if !now.Before(ap.ExpiresAt) {
			// Too late. Expire it here, in this transaction, so the outcome does not
			// depend on the sweep having got there first.
			if err := e.expireStepApprovalLocked(ctx, tx, run, ap, o); err != nil {
				return err
			}
			expiredNow = true
			return nil
		}
		decision := "rejected"
		if approve {
			decision = "approved"
		}
		if err := store.AddStepApprovalVote(ctx, tx, store.StepApprovalVote{ApprovalID: id, UserID: p.UserID, Decision: decision, Comment: comment, At: now}); err != nil {
			if errors.Is(err, store.ErrDuplicate) {
				return (&stepApprovalDenial{reason: "you already decided this request"}).err(id)
			}
			return err
		}
		self := store.StepApprovalPerson{UserID: p.UserID, Email: p.Email, Name: p.Name}
		closeAs, by := "", []store.StepApprovalPerson(nil)
		if !approve {
			closeAs, by = store.StepApprovalRejected, []store.StepApprovalPerson{self}
		} else {
			approvers := []store.StepApprovalPerson{}
			for _, v := range votes {
				if v.Decision != "approved" {
					continue
				}
				person, err := e.personOf(ctx, tx, v.UserID)
				if err != nil {
					return err
				}
				approvers = append(approvers, person)
			}
			approvers = append(approvers, self)
			if len(approvers) >= ap.Required {
				closeAs, by = store.StepApprovalApproved, approvers
			}
		}
		action := "step_approval.approve"
		if !approve {
			action = "step_approval.reject"
		}
		if err := e.record(ctx, tx, &p, action, run.ID, map[string]any{
			"approval_id": id, "step": ap.StepName, "key": ap.Key, "comment": comment,
		}); err != nil {
			return err
		}
		o.runChanged = true
		if closeAs == "" {
			return nil // more approvals are needed
		}
		if err := store.CloseStepApproval(ctx, tx, id, closeAs, by, comment, now); err != nil {
			return fmt.Errorf("decide step approval %d: %w", id, err)
		}
		event := notify.StepApprovalApproved
		if !approve {
			event = notify.StepApprovalRejected
		}
		ap.State, ap.DecidedBy = closeAs, by
		names := make([]string, len(by))
		for i, person := range by {
			names[i] = personName(person)
		}
		if err := e.enqueueStepApprovalEvent(ctx, tx, ap, event, strings.Join(names, ", "), now); err != nil {
			return err
		}
		return e.advanceAfterAction(ctx, tx, run.ID, o)
	})
	if err == nil && expiredNow {
		return fmt.Errorf("decide step approval %d: %w: it expired", id, ErrStepApprovalClosed)
	}
	return err
}

// personOf is the stored identity of a user, for the lists of who decided.
func (e *Engine) personOf(ctx context.Context, db store.DBTX, userID int64) (store.StepApprovalPerson, error) {
	user, err := store.UserByID(ctx, db, userID)
	if errors.Is(err, store.ErrNotFound) {
		return store.StepApprovalPerson{UserID: userID}, nil
	}
	if err != nil {
		return store.StepApprovalPerson{}, err
	}
	return store.StepApprovalPerson{UserID: user.ID, Email: user.Email, Name: user.Name}, nil
}

func personName(p store.StepApprovalPerson) string {
	if p.Name != "" {
		return p.Name
	}
	return p.Email
}

// expireStepApprovalLocked ends an open request as expired by nobody, queues
// the message, audits it and advances the run so its approval leg settles. The
// caller holds the run row lock and the request's.
func (e *Engine) expireStepApprovalLocked(ctx context.Context, tx pgx.Tx, run store.Run, ap store.StepApproval, o *outcome) error {
	now := e.now()
	if err := store.CloseStepApproval(ctx, tx, ap.ID, store.StepApprovalExpired, nil, "", now); err != nil {
		if errors.Is(err, store.ErrAlreadyDecided) {
			return nil
		}
		return err
	}
	ap.State = store.StepApprovalExpired
	if err := e.enqueueStepApprovalEvent(ctx, tx, ap, notify.StepApprovalExpired, "", now); err != nil {
		return err
	}
	if err := e.record(ctx, tx, nil, "step_approval.expire", run.ID, map[string]any{
		"approval_id": ap.ID, "step": ap.StepName, "key": ap.Key,
	}); err != nil {
		return err
	}
	o.runChanged = true
	return e.advanceAfterAction(ctx, tx, run.ID, o)
}

// ExpireStepApproval expires the request when it is open and its time is up. It
// is the system's doing: the loop calls it for each request due.
func (e *Engine) ExpireStepApproval(ctx context.Context, id int64) error {
	known, err := store.GetStepApproval(ctx, e.db, id)
	if err != nil {
		return fmt.Errorf("expire step approval %d: %w", id, err)
	}
	return e.inTx(ctx, known.RunID, func(tx pgx.Tx, o *outcome) error {
		run, err := store.LockRun(ctx, tx, known.RunID)
		if err != nil {
			return fmt.Errorf("expire step approval %d: %w", id, err)
		}
		ap, err := store.LockStepApproval(ctx, tx, id)
		if err != nil {
			return fmt.Errorf("expire step approval %d: %w", id, err)
		}
		if ap.State != store.StepApprovalOpen || e.now().Before(ap.ExpiresAt) {
			return nil
		}
		return e.expireStepApprovalLocked(ctx, tx, run, ap, o)
	})
}

// AnnounceStepApproval queues the "requested" message of a request a runner
// opened, once: the runner may not write the outbox.
func (e *Engine) AnnounceStepApproval(ctx context.Context, id int64) error {
	known, err := store.GetStepApproval(ctx, e.db, id)
	if err != nil {
		return fmt.Errorf("announce step approval %d: %w", id, err)
	}
	return e.inTx(ctx, known.RunID, func(tx pgx.Tx, o *outcome) error {
		ap, err := store.LockStepApproval(ctx, tx, id)
		if err != nil {
			return fmt.Errorf("announce step approval %d: %w", id, err)
		}
		if ap.State != store.StepApprovalOpen || ap.AnnouncedAt != nil {
			return nil
		}
		return e.announceStepApproval(ctx, tx, ap, e.now())
	})
}

// announceStepApproval queues the "requested" message and marks it queued.
func (e *Engine) announceStepApproval(ctx context.Context, tx pgx.Tx, ap store.StepApproval, now time.Time) error {
	if err := e.enqueueStepApprovalEvent(ctx, tx, ap, notify.StepApprovalRequested, "", now); err != nil {
		return err
	}
	return store.MarkStepApprovalAnnounced(ctx, tx, ap.ID, now)
}

// enqueueStepApprovalEvent queues the message of one event of a request. The
// channel is the job's approval.slack, else its notify.slack, as for job approvals.
func (e *Engine) enqueueStepApprovalEvent(ctx context.Context, tx pgx.Tx, ap store.StepApproval, event, by string, now time.Time) error {
	run, err := store.GetRun(ctx, tx, ap.RunID)
	if err != nil {
		return err
	}
	var job spec.Job
	if err := json.Unmarshal(run.JobSnapshot, &job); err != nil {
		return nil // a snapshot that cannot be read has no channel to send to
	}
	kind := map[string]string{
		notify.StepApprovalRequested: notify.KindApprovalRequested, notify.StepApprovalApproved: notify.KindApproved,
		notify.StepApprovalRejected: notify.KindRejected, notify.StepApprovalExpired: notify.KindApprovalExpired,
	}[event]
	requester := ""
	if user, err := store.UserByID(ctx, tx, run.RequestedBy); err == nil {
		requester = user.Name
		if requester == "" {
			requester = user.Email
		}
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	return e.enqueueStepApproval(ctx, tx, notify.StepApprovalNotice{
		Approval: ap, Event: event, Job: jobDisplayName(job), Environment: run.Environment, RequestedBy: requester, By: by,
		Channel: slackChannelFor(job, kind, kind), PublicURL: e.publicURL,
	}, now)
}

// jobDisplayName is the job's title, else its id.
func jobDisplayName(job spec.Job) string {
	if job.Title != "" {
		return job.Title
	}
	return job.ID
}

// StepApprovalsOfRun lists every mid-run approval of the run, oldest first,
// as p sees it. The caller has checked p may view the run.
func (e *Engine) StepApprovalsOfRun(ctx context.Context, p auth.Principal, runID int64) ([]StepApprovalView, error) {
	run, err := store.GetRun(ctx, e.db, runID)
	if err != nil {
		return nil, fmt.Errorf("step approvals of run %d: %w", runID, err)
	}
	list, err := store.StepApprovalsOfRun(ctx, e.db, runID)
	if err != nil {
		return nil, err
	}
	return e.stepApprovalViews(ctx, p, map[int64]store.Run{run.ID: run}, list)
}

// OpenStepApprovals lists the open mid-run approvals of runs p may view,
// soonest to expire first.
func (e *Engine) OpenStepApprovals(ctx context.Context, p auth.Principal) ([]StepApprovalView, error) {
	open, err := store.OpenStepApprovals(ctx, e.db)
	if err != nil {
		return nil, err
	}
	runs := map[int64]store.Run{}
	visible := make([]store.StepApproval, 0, len(open))
	for _, ap := range open {
		run, known := runs[ap.RunID]
		if !known {
			if run, err = store.GetRun(ctx, e.db, ap.RunID); err != nil {
				return nil, err
			}
			runs[run.ID] = run
		}
		if p.Can(auth.View, targetOf(run)) {
			visible = append(visible, ap)
		}
	}
	return e.stepApprovalViews(ctx, p, runs, visible)
}

func (e *Engine) stepApprovalViews(ctx context.Context, p auth.Principal, runs map[int64]store.Run, list []store.StepApproval) ([]StepApprovalView, error) {
	views := make([]StepApprovalView, 0, len(list))
	names := map[int64]store.StepApprovalPerson{}
	person := func(id int64) (store.StepApprovalPerson, error) {
		if known, ok := names[id]; ok {
			return known, nil
		}
		who, err := e.personOf(ctx, e.db, id)
		names[id] = who
		return who, err
	}
	for _, ap := range list {
		run := runs[ap.RunID]
		var job spec.Job
		_ = json.Unmarshal(run.JobSnapshot, &job) // a snapshot that cannot be read just has no name
		requester, err := person(ap.RequestedBy)
		if err != nil {
			return nil, err
		}
		votes, err := store.StepApprovalVotes(ctx, e.db, ap.ID)
		if err != nil {
			return nil, err
		}
		view := StepApprovalView{
			ID: ap.ID, RunID: ap.RunID, Job: jobDisplayName(job), Environment: run.Environment, Step: ap.StepName, Key: ap.Key,
			Title: ap.Title, Summary: ap.Summary, Link: ap.Link, Groups: nonNilStrings(ap.ApproverGroups), Users: nonNilStrings(ap.ApproverUsers),
			Required: ap.Required, RequestedBy: personName(requester), RequestedAt: ap.RequestedAt, ExpiresAt: ap.ExpiresAt, State: ap.State,
			DecidedAt: ap.DecidedAt, DecidedBy: ap.DecidedBy, Comment: ap.Comment, Votes: []StepApprovalVoteView{},
		}
		if view.DecidedBy == nil {
			view.DecidedBy = []store.StepApprovalPerson{}
		}
		for _, v := range votes {
			who, err := person(v.UserID)
			if err != nil {
				return nil, err
			}
			view.Votes = append(view.Votes, StepApprovalVoteView{Person: who, Decision: v.Decision, Comment: v.Comment, At: v.At})
		}
		if ap.State == store.StepApprovalOpen {
			denial, err := checkStepApprover(ctx, e.db, p, run, ap, votes)
			switch {
			case err != nil:
				return nil, err
			case p.Token != nil && p.Token.ReadOnly:
				view.Reason = "This token is read-only."
			case denial != nil:
				view.Reason = capitalized(denial.reason) + "."
			case !e.now().Before(ap.ExpiresAt):
				view.Reason = "The request has expired."
			default:
				view.MayDecide = true
			}
		}
		views = append(views, view)
	}
	return views, nil
}

func nonNilStrings(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}

func capitalized(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
