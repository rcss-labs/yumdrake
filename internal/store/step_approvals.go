package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// States of a step approval (step_approvals.state).
const (
	StepApprovalOpen      = "open"
	StepApprovalApproved  = "approved"
	StepApprovalRejected  = "rejected"
	StepApprovalExpired   = "expired"
	StepApprovalCancelled = "cancelled"
)

// StepApproval is one approval asked for in the middle of a run, by an approval
// step or by a step that pauses through internal/approval. (LegID, Key) is
// unique: a later attempt of the leg finds the request an earlier one opened.
type StepApproval struct {
	ID, RunID, LegID int64
	Key, StepName    string
	Title, Summary   string
	Link             string
	// ApproverGroups and ApproverUsers are who may approve (spec.Approvers).
	ApproverGroups, ApproverUsers []string
	Required                      int
	// RequestedBy started the run and never counts as an approver.
	RequestedBy            int64
	RequestedAt, ExpiresAt time.Time
	State                  string // one of the StepApproval* states
	DecidedAt              *time.Time
	// DecidedBy is who approved (in order) or who rejected; empty otherwise.
	DecidedBy []StepApprovalPerson
	// Comment is the rejecter's or last approver's comment, or why it was cancelled.
	Comment     string
	AnnouncedAt *time.Time
}

// StepApprovalPerson is someone who decided, as stored on the request.
type StepApprovalPerson struct {
	UserID int64  `json:"user_id"`
	Email  string `json:"email"`
	Name   string `json:"name"`
}

// StepApprovalVote is one person's decision on a step approval.
type StepApprovalVote struct {
	ApprovalID, UserID int64
	Decision           string // approved | rejected
	Comment            string
	At                 time.Time
}

const stepApprovalColumns = `id, run_id, leg_id, key, step_name, title, summary, link, approver_groups, approver_users,
	required, requested_by, requested_at, expires_at, state, decided_at, decided_by, comment, announced_at`

func scanStepApproval(r rowScanner) (StepApproval, error) {
	var a StepApproval
	var decided []byte
	err := r.Scan(&a.ID, &a.RunID, &a.LegID, &a.Key, &a.StepName, &a.Title, &a.Summary, &a.Link, &a.ApproverGroups, &a.ApproverUsers,
		&a.Required, &a.RequestedBy, &a.RequestedAt, &a.ExpiresAt, &a.State, &a.DecidedAt, &decided, &a.Comment, &a.AnnouncedAt)
	if err != nil {
		return StepApproval{}, err
	}
	if len(decided) > 0 {
		if err := json.Unmarshal(decided, &a.DecidedBy); err != nil {
			return StepApproval{}, fmt.Errorf("decoding decided_by: %w", err)
		}
	}
	return a, nil
}

func nonNil(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}

// OpenStepApproval opens the request of a leg, or returns the one the leg
// opened earlier under the same key whatever its state: the first call decides
// the words, who may approve and the expiry. A zero RequestedAt means now.
// ErrInvalid for an empty key or a Required outside 1 to 10, ErrInvalidReference
// for an unknown run, leg or user.
func OpenStepApproval(ctx context.Context, db DBTX, a StepApproval) (StepApproval, error) {
	var requested any // NULL makes the default apply
	if !a.RequestedAt.IsZero() {
		requested = dbTime(a.RequestedAt)
	}
	if a.Required == 0 {
		a.Required = 1
	}
	_, err := db.Exec(ctx,
		`INSERT INTO step_approvals (run_id, leg_id, key, step_name, title, summary, link, approver_groups, approver_users,
			required, requested_by, requested_at, expires_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, coalesce($12::timestamptz, now()), $13)
		 ON CONFLICT (leg_id, key) DO NOTHING`,
		a.RunID, a.LegID, a.Key, a.StepName, a.Title, a.Summary, a.Link, nonNil(a.ApproverGroups), nonNil(a.ApproverUsers),
		a.Required, a.RequestedBy, requested, dbTime(a.ExpiresAt))
	if err != nil {
		return StepApproval{}, fmt.Errorf("open step approval: %w", mapError(err))
	}
	got, err := scanStepApproval(db.QueryRow(ctx,
		"SELECT "+stepApprovalColumns+" FROM step_approvals WHERE leg_id = $1 AND key = $2", a.LegID, a.Key))
	if err != nil {
		return StepApproval{}, fmt.Errorf("open step approval: %w", mapError(err))
	}
	return got, nil
}

// GetStepApproval returns ErrNotFound for an unknown id.
func GetStepApproval(ctx context.Context, db DBTX, id int64) (StepApproval, error) {
	a, err := scanStepApproval(db.QueryRow(ctx, "SELECT "+stepApprovalColumns+" FROM step_approvals WHERE id = $1", id))
	if err != nil {
		return StepApproval{}, fmt.Errorf("get step approval: %w", mapError(err))
	}
	return a, nil
}

// LockStepApproval is GetStepApproval that also locks the row until the
// transaction ends, so two deciders take turns.
func LockStepApproval(ctx context.Context, tx DBTX, id int64) (StepApproval, error) {
	a, err := scanStepApproval(tx.QueryRow(ctx, "SELECT "+stepApprovalColumns+" FROM step_approvals WHERE id = $1 FOR UPDATE", id))
	if err != nil {
		return StepApproval{}, fmt.Errorf("lock step approval: %w", mapError(err))
	}
	return a, nil
}

// StepApprovalOfLeg returns the request a leg opened under key; found is false
// when it opened none.
func StepApprovalOfLeg(ctx context.Context, db DBTX, legID int64, key string) (StepApproval, bool, error) {
	a, err := scanStepApproval(db.QueryRow(ctx,
		"SELECT "+stepApprovalColumns+" FROM step_approvals WHERE leg_id = $1 AND key = $2", legID, key))
	if errors.Is(mapError(err), ErrNotFound) {
		return StepApproval{}, false, nil
	}
	if err != nil {
		return StepApproval{}, false, fmt.Errorf("step approval of leg: %w", mapError(err))
	}
	return a, true, nil
}

func queryStepApprovals(ctx context.Context, db DBTX, query string, args ...any) ([]StepApproval, error) {
	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list step approvals: %w", mapError(err))
	}
	defer rows.Close()
	list := []StepApproval{}
	for rows.Next() {
		a, err := scanStepApproval(rows)
		if err != nil {
			return nil, fmt.Errorf("list step approvals: %w", mapError(err))
		}
		list = append(list, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list step approvals: %w", mapError(err))
	}
	return list, nil
}

// StepApprovalsOfRun lists every request of the run, oldest first.
func StepApprovalsOfRun(ctx context.Context, db DBTX, runID int64) ([]StepApproval, error) {
	return queryStepApprovals(ctx, db, "SELECT "+stepApprovalColumns+" FROM step_approvals WHERE run_id = $1 ORDER BY id", runID)
}

// OpenStepApprovals lists the open requests of every run, soonest to expire first.
func OpenStepApprovals(ctx context.Context, db DBTX) ([]StepApproval, error) {
	return queryStepApprovals(ctx, db, "SELECT "+stepApprovalColumns+" FROM step_approvals WHERE state = 'open' ORDER BY expires_at, id")
}

// DueStepApprovals lists the open requests whose expiry is not after now.
func DueStepApprovals(ctx context.Context, db DBTX, now time.Time) ([]StepApproval, error) {
	return queryStepApprovals(ctx, db,
		"SELECT "+stepApprovalColumns+" FROM step_approvals WHERE state = 'open' AND expires_at <= $1 ORDER BY id", dbTime(now))
}

// UnannouncedStepApprovals lists the open requests whose "requested" message
// was not queued yet (a runner opened them).
func UnannouncedStepApprovals(ctx context.Context, db DBTX) ([]StepApproval, error) {
	return queryStepApprovals(ctx, db,
		"SELECT "+stepApprovalColumns+" FROM step_approvals WHERE state = 'open' AND announced_at IS NULL ORDER BY id")
}

// MarkStepApprovalAnnounced records that the "requested" message was queued.
// Marking a request twice keeps the first time.
func MarkStepApprovalAnnounced(ctx context.Context, db DBTX, id int64, at time.Time) error {
	if _, err := db.Exec(ctx, "UPDATE step_approvals SET announced_at = $2 WHERE id = $1 AND announced_at IS NULL", id, dbTime(at)); err != nil {
		return fmt.Errorf("mark step approval announced: %w", mapError(err))
	}
	return nil
}

// CloseStepApproval ends an open request as approved, rejected, expired or
// cancelled (ErrInvalid otherwise). It is one conditional UPDATE: of two
// concurrent closers the second finds the request ended and gets
// ErrAlreadyDecided; ErrNotFound for an unknown id.
func CloseStepApproval(ctx context.Context, db DBTX, id int64, state string, decidedBy []StepApprovalPerson, comment string, at time.Time) error {
	switch state {
	case StepApprovalApproved, StepApprovalRejected, StepApprovalExpired, StepApprovalCancelled:
	default:
		return fmt.Errorf("close step approval: %w: state %q", ErrInvalid, state)
	}
	// Nobody decided (expired, cancelled): leave decided_by alone, so the runner,
	// which may not write that column, can withdraw its own request.
	query, args := `UPDATE step_approvals SET state = $2, comment = $3, decided_at = $4 WHERE id = $1 AND state = 'open'`,
		[]any{id, state, comment, dbTime(at)}
	if len(decidedBy) > 0 {
		encoded, err := json.Marshal(decidedBy)
		if err != nil { // plain structs cannot fail to encode
			return fmt.Errorf("close step approval: %w", err)
		}
		query = `UPDATE step_approvals SET state = $2, comment = $3, decided_at = $4, decided_by = $5 WHERE id = $1 AND state = 'open'`
		args = append(args, encoded)
	}
	tag, err := db.Exec(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("close step approval: %w", mapError(err))
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	var exists bool
	if err := db.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM step_approvals WHERE id = $1)", id).Scan(&exists); err != nil {
		return fmt.Errorf("close step approval: %w", mapError(err))
	}
	if !exists {
		return fmt.Errorf("close step approval: %w", ErrNotFound)
	}
	return fmt.Errorf("close step approval: %w", ErrAlreadyDecided)
}

// CancelOpenStepApprovalsOfRun ends every open request of the run as
// cancelled with the reason, and returns them as they were closed.
func CancelOpenStepApprovalsOfRun(ctx context.Context, db DBTX, runID int64, reason string, at time.Time) ([]StepApproval, error) {
	return queryStepApprovals(ctx, db,
		`UPDATE step_approvals SET state = 'cancelled', comment = $2, decided_at = $3
		 WHERE run_id = $1 AND state = 'open' RETURNING `+stepApprovalColumns, runID, reason, dbTime(at))
}

// AddStepApprovalVote records a person's decision. ErrDuplicate when they
// decided already.
func AddStepApprovalVote(ctx context.Context, db DBTX, v StepApprovalVote) error {
	if _, err := db.Exec(ctx,
		`INSERT INTO step_approval_votes (approval_id, user_id, decision, comment, at) VALUES ($1, $2, $3, $4, $5)`,
		v.ApprovalID, v.UserID, v.Decision, v.Comment, dbTime(v.At)); err != nil {
		return fmt.Errorf("add step approval vote: %w", mapError(err))
	}
	return nil
}

// StepApprovalVotes lists the votes of a request in the order they were cast.
func StepApprovalVotes(ctx context.Context, db DBTX, approvalID int64) ([]StepApprovalVote, error) {
	rows, err := db.Query(ctx,
		`SELECT approval_id, user_id, decision, comment, at FROM step_approval_votes WHERE approval_id = $1 ORDER BY at, user_id`, approvalID)
	if err != nil {
		return nil, fmt.Errorf("step approval votes: %w", mapError(err))
	}
	defer rows.Close()
	votes := []StepApprovalVote{}
	for rows.Next() {
		var v StepApprovalVote
		if err := rows.Scan(&v.ApprovalID, &v.UserID, &v.Decision, &v.Comment, &v.At); err != nil {
			return nil, fmt.Errorf("step approval votes: %w", mapError(err))
		}
		votes = append(votes, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("step approval votes: %w", mapError(err))
	}
	return votes, nil
}
