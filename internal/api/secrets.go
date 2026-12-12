package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

func (s *server) secretRoutes() []routeDef {
	return []routeDef{
		{"GET /api/v1/admin/secrets", auth.ViewSecrets, s.listSecrets},
		{"POST /api/v1/admin/secrets", auth.ManageSecrets, s.createSecret},
		{"PATCH /api/v1/admin/secrets/{id}", auth.ManageSecrets, s.updateSecret},
		{"DELETE /api/v1/admin/secrets/{id}", auth.ManageSecrets, s.deleteSecret},
	}
}

// secretResponse is a reference to a secret: never a value, which Yumdrake
// does not hold.
type secretResponse struct {
	ID            int64     `json:"id"`
	Name          string    `json:"name"`
	Label         string    `json:"label"`
	ARN           string    `json:"arn"`
	CreatedBy     *int64    `json:"created_by"`
	CreatedByName string    `json:"created_by_name"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedBy     *int64    `json:"updated_by"`
	UpdatedByName string    `json:"updated_by_name"`
	UpdatedAt     time.Time `json:"updated_at"`
	// ValueChangedAt is when the value last changed as far as Yumdrake knows;
	// null means unknown (made before this was recorded).
	ValueChangedAt *time.Time `json:"value_changed_at"`
	// RotateBy is "YYYY-MM-DD" or null.
	RotateBy *string `json:"rotate_by"`
	// Owner is the Slack channel or member ID reminded, or "".
	Owner string `json:"owner"`
	// Overdue is true when the rotate-by date has passed (UTC).
	Overdue bool `json:"overdue"`
}

// secretsResponse also says which account and prefix a reference must be in, so
// that the page can tell people where to put the value. Account is "" while
// YUMDRAKE_SECRETS_ACCOUNT is not set.
type secretsResponse struct {
	Secrets []secretResponse `json:"secrets"`
	Account string           `json:"account"`
	Prefix  string           `json:"prefix"`
}

const secretsAccountUnsetMessage = "secret references cannot be created yet: set YUMDRAKE_SECRETS_ACCOUNT to the AWS account Yumdrake runs in"

func (s *server) secretsPrefix() string {
	if s.SecretsPrefix == "" {
		return store.DefaultJobValuePrefix
	}
	return s.SecretsPrefix
}

func (s *server) secretView(ctx context.Context, names map[int64]string, sec store.Secret) (secretResponse, error) {
	out := secretResponse{ID: sec.ID, Name: sec.Name, Label: sec.Label, ARN: sec.ARN,
		CreatedBy: sec.CreatedBy, CreatedAt: sec.CreatedAt.UTC(), UpdatedBy: sec.UpdatedBy, UpdatedAt: sec.UpdatedAt.UTC()}
	if sec.ValueChangedAt != nil {
		at := sec.ValueChangedAt.UTC()
		out.ValueChangedAt = &at
	}
	if sec.RotateBy != nil {
		day := sec.RotateBy.Format(time.DateOnly)
		out.RotateBy = &day
	}
	out.Owner = sec.Owner
	out.Overdue = store.SecretOverdue(sec, s.Now())
	var err error
	if sec.CreatedBy != nil {
		if out.CreatedByName, err = s.personName(ctx, names, *sec.CreatedBy); err != nil {
			return secretResponse{}, err
		}
	}
	if sec.UpdatedBy != nil {
		if out.UpdatedByName, err = s.personName(ctx, names, *sec.UpdatedBy); err != nil {
			return secretResponse{}, err
		}
	}
	return out, nil
}

func (s *server) listSecrets(w http.ResponseWriter, r *http.Request) {
	secrets, err := store.ListSecrets(r.Context(), s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := secretsResponse{Secrets: make([]secretResponse, 0, len(secrets)), Account: s.SecretsAccount, Prefix: s.secretsPrefix()}
	names := map[int64]string{}
	for _, sec := range secrets {
		view, err := s.secretView(r.Context(), names, sec)
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		out.Secrets = append(out.Secrets, view)
	}
	writeJSON(w, http.StatusOK, out)
}

type createSecretRequest struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	ARN   string `json:"arn"`
	// RotateBy is "YYYY-MM-DD" or "" for none; Owner a Slack channel or member ID, or "".
	RotateBy string `json:"rotate_by"`
	Owner    string `json:"owner"`
}

func (s *server) createSecret(w http.ResponseWriter, r *http.Request) {
	var req createSecretRequest
	if !decodeBody(w, r, &req) {
		return
	}
	req.Label, req.ARN = strings.TrimSpace(req.Label), strings.TrimSpace(req.ARN)
	req.RotateBy, req.Owner = strings.TrimSpace(req.RotateBy), strings.TrimSpace(req.Owner)
	if s.SecretsAccount == "" {
		writeError(w, http.StatusUnprocessableEntity, codeInvalid, secretsAccountUnsetMessage)
		return
	}
	inventory, err := s.activeInventory(r.Context(), s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	rotateBy, rotateProblem := store.ParseRotateBy(req.RotateBy, s.Now())
	switch {
	case !store.ValidSecretName(req.Name):
		invalid(w, "name is invalid: "+store.SecretNameRule)
		return
	case store.SecretLabelProblem(req.Label) != "":
		invalid(w, store.SecretLabelProblem(req.Label))
		return
	case store.SecretARNProblemInInventory(req.ARN, s.SecretsAccount, s.secretsPrefix(), inventory) != "":
		invalid(w, store.SecretARNProblemInInventory(req.ARN, s.SecretsAccount, s.secretsPrefix(), inventory))
		return
	case store.SecretOwnerProblem(req.Owner) != "":
		invalid(w, store.SecretOwnerProblem(req.Owner))
		return
	case rotateProblem != "":
		invalid(w, rotateProblem)
		return
	}
	principal, _ := PrincipalFrom(r.Context())
	var created store.Secret
	err = s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		var err error
		created, err = store.CreateSecret(ctx, tx, store.Secret{Name: req.Name, Label: req.Label, ARN: req.ARN,
			RotateBy: rotateBy, Owner: req.Owner}, principal.UserID, s.Now())
		return secretEvent("secret.create", created), err
	})
	switch {
	case errors.Is(err, store.ErrDuplicate):
		writeError(w, http.StatusConflict, codeConflict, "a secret with that name already exists")
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	}
	s.writeSecret(w, r, http.StatusCreated, created)
}

// secretEvent is the audit entry of a change to sec. An ARN names a secret and
// is not its value, so it is recorded; a value is never in the entry.
func secretEvent(action string, sec store.Secret) audit.Event {
	rotateBy := ""
	if sec.RotateBy != nil {
		rotateBy = sec.RotateBy.Format(time.DateOnly)
	}
	return audit.Event{Action: action, TargetType: "secret", TargetID: idString(sec.ID),
		Detail: map[string]any{"name": sec.Name, "label": sec.Label, "arn": sec.ARN, "rotate_by": rotateBy, "owner": sec.Owner}}
}

// activeInventory is the inventory a secret's account is checked against. With
// none active it is empty, so only Yumdrake's own account is allowed.
func (s *server) activeInventory(ctx context.Context, db store.DBTX) (spec.Inventory, error) {
	snapshot, active, err := store.ActiveSnapshot(ctx, db)
	if err != nil || !active {
		return spec.Inventory{}, err
	}
	var inventory spec.Inventory
	if err := json.Unmarshal(snapshot.Inventory, &inventory); err != nil {
		return spec.Inventory{}, fmt.Errorf("decode active inventory: %w", err)
	}
	return inventory, nil
}

func (s *server) writeSecret(w http.ResponseWriter, r *http.Request, status int, sec store.Secret) {
	view, err := s.secretView(r.Context(), map[int64]string{}, sec)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, status, view)
}

// updateSecretRequest has no name: job files refer to it, so it cannot change,
// and a body that sends one is refused as an unknown field.
type updateSecretRequest struct {
	Label *string `json:"label"`
	ARN   *string `json:"arn"`
	// RotateBy "YYYY-MM-DD" sets the date and "" clears it; Owner "" clears it.
	RotateBy *string `json:"rotate_by"`
	Owner    *string `json:"owner"`
	// Rotated true records now as the time the value last changed.
	Rotated bool `json:"rotated"`
}

func (s *server) updateSecret(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		notFound(w, "secret")
		return
	}
	var req updateSecretRequest
	if !decodeBody(w, r, &req) {
		return
	}
	if req.Label == nil && req.ARN == nil && req.RotateBy == nil && req.Owner == nil && !req.Rotated {
		invalid(w, "send a label, an arn, rotate_by, owner or rotated to change; the name cannot be changed")
		return
	}
	principal, _ := PrincipalFrom(r.Context())
	var updated store.Secret
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		current, err := store.SecretByID(ctx, tx, id)
		if err != nil {
			return audit.Event{}, err
		}
		label, arn := current.Label, current.ARN
		if req.Label != nil {
			label = strings.TrimSpace(*req.Label)
			if problem := store.SecretLabelProblem(label); problem != "" {
				return audit.Event{}, errInvalidSecret(problem)
			}
		}
		if req.ARN != nil {
			arn = strings.TrimSpace(*req.ARN)
			if s.SecretsAccount == "" {
				return audit.Event{}, errInvalidSecret(secretsAccountUnsetMessage)
			}
			inventory, err := s.activeInventory(ctx, tx)
			if err != nil {
				return audit.Event{}, err
			}
			if problem := store.SecretARNProblemInInventory(arn, s.SecretsAccount, s.secretsPrefix(), inventory); problem != "" {
				return audit.Event{}, errInvalidSecret(problem)
			}
		}
		rotateBy, owner := current.RotateBy, current.Owner
		if req.Owner != nil {
			owner = strings.TrimSpace(*req.Owner)
			if problem := store.SecretOwnerProblem(owner); problem != "" {
				return audit.Event{}, errInvalidSecret(problem)
			}
		}
		if req.RotateBy != nil {
			// The page sends back the date it showed, so an unchanged date (even a past one) is kept.
			value := strings.TrimSpace(*req.RotateBy)
			currentValue := ""
			if current.RotateBy != nil {
				currentValue = current.RotateBy.Format(time.DateOnly)
			}
			if value != currentValue {
				parsed, problem := store.ParseRotateBy(value, s.Now())
				if problem != "" {
					return audit.Event{}, errInvalidSecret(problem)
				}
				rotateBy = parsed
			}
		}
		if req.Rotated && req.RotateBy == nil && current.RotateBy != nil &&
			current.RotateBy.Format(time.DateOnly) <= s.Now().UTC().Format(time.DateOnly) {
			// The new value makes a passed date meaningless; a future date still applies.
			rotateBy = nil
		}
		valueChanged := req.Rotated || arn != current.ARN
		updated, err = store.UpdateSecret(ctx, tx, id, store.SecretUpdate{Label: label, ARN: arn,
			RotateBy: rotateBy, Owner: owner, ValueChanged: valueChanged}, principal.UserID, s.Now())
		event := secretEvent("secret.update", updated)
		if req.Rotated {
			event.Detail["rotated"] = true
		}
		return event, err
	})
	var problem errInvalidSecret
	switch {
	case errors.Is(err, store.ErrNotFound):
		notFound(w, "secret")
		return
	case errors.As(err, &problem):
		invalid(w, string(problem))
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	}
	s.writeSecret(w, r, http.StatusOK, updated)
}

// errInvalidSecret carries a validation message out of a transaction.
type errInvalidSecret string

func (e errInvalidSecret) Error() string { return string(e) }

func (s *server) deleteSecret(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		notFound(w, "secret")
		return
	}
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		deleted, err := store.DeleteSecret(ctx, tx, id)
		if err != nil {
			return audit.Event{}, err
		}
		return secretEvent("secret.delete", deleted), nil
	})
	switch {
	case errors.Is(err, store.ErrNotFound):
		notFound(w, "secret")
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
