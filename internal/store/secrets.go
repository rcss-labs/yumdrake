package store

import (
	"context"
	"fmt"
	"time"
)

// Secret is a reference to a secret in AWS Secrets Manager. Yumdrake never
// holds the value. Job files refer to Name, which never changes.
type Secret struct {
	ID                   int64
	Name, Label, ARN     string
	CreatedBy, UpdatedBy *int64
	CreatedAt, UpdatedAt time.Time
}

const referenceColumns = "id, name, label, arn, created_by, updated_by, created_at, updated_at"

func scanSecret(row rowScanner) (Secret, error) {
	var s Secret
	err := row.Scan(&s.ID, &s.Name, &s.Label, &s.ARN, &s.CreatedBy, &s.UpdatedBy, &s.CreatedAt, &s.UpdatedAt)
	return s, err
}

func userRef(id int64) *int64 {
	if id == 0 {
		return nil
	}
	return &id
}

// CreateSecret stores a reference made by user createdBy (0 for none) at now.
// It returns ErrDuplicate for a name already taken and ErrInvalid for a value
// the database refuses.
func CreateSecret(ctx context.Context, db DBTX, s Secret, createdBy int64, now time.Time) (Secret, error) {
	at := dbTime(now)
	out, err := scanSecret(db.QueryRow(ctx,
		`INSERT INTO secrets (name, label, arn, created_by, updated_by, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $4, $5, $5) RETURNING `+referenceColumns,
		s.Name, s.Label, s.ARN, userRef(createdBy), at))
	if err != nil {
		return Secret{}, fmt.Errorf("create secret: %w", mapError(err))
	}
	return out, nil
}

// UpdateSecret sets the label and the ARN of the secret with id; the name never
// changes. It returns ErrNotFound for an unknown id.
func UpdateSecret(ctx context.Context, db DBTX, id int64, label, arn string, updatedBy int64, now time.Time) (Secret, error) {
	out, err := scanSecret(db.QueryRow(ctx,
		`UPDATE secrets SET label = $2, arn = $3, updated_by = $4, updated_at = $5
		 WHERE id = $1 RETURNING `+referenceColumns,
		id, label, arn, userRef(updatedBy), dbTime(now)))
	if err != nil {
		return Secret{}, fmt.Errorf("update secret: %w", mapError(err))
	}
	return out, nil
}

// DeleteSecret removes the secret with id and returns what it held, or ErrNotFound.
func DeleteSecret(ctx context.Context, db DBTX, id int64) (Secret, error) {
	out, err := scanSecret(db.QueryRow(ctx, "DELETE FROM secrets WHERE id = $1 RETURNING "+referenceColumns, id))
	if err != nil {
		return Secret{}, fmt.Errorf("delete secret: %w", mapError(err))
	}
	return out, nil
}

// SecretByID returns the secret with that row id, or ErrNotFound.
func SecretByID(ctx context.Context, db DBTX, id int64) (Secret, error) {
	out, err := scanSecret(db.QueryRow(ctx, "SELECT "+referenceColumns+" FROM secrets WHERE id = $1", id))
	if err != nil {
		return Secret{}, fmt.Errorf("get secret: %w", mapError(err))
	}
	return out, nil
}

// SecretByName returns the secret job files call name, or ErrNotFound.
func SecretByName(ctx context.Context, db DBTX, name string) (Secret, error) {
	out, err := scanSecret(db.QueryRow(ctx, "SELECT "+referenceColumns+" FROM secrets WHERE name = $1", name))
	if err != nil {
		return Secret{}, fmt.Errorf("get secret: %w", mapError(err))
	}
	return out, nil
}

// ListSecrets returns every secret ordered by name.
func ListSecrets(ctx context.Context, db DBTX) ([]Secret, error) {
	rows, err := db.Query(ctx, "SELECT "+referenceColumns+" FROM secrets ORDER BY name")
	if err != nil {
		return nil, fmt.Errorf("list secrets: %w", err)
	}
	defer rows.Close()
	var out []Secret
	for rows.Next() {
		s, err := scanSecret(rows)
		if err != nil {
			return nil, fmt.Errorf("scan secret: %w", err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list secrets: %w", err)
	}
	return out, nil
}
