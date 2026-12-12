package store

import (
	"context"
	"fmt"
	"sort"
	"time"
)

// Secret is a reference to a secret in AWS Secrets Manager. Yumdrake never
// holds the value. Job files refer to Name, which never changes.
type Secret struct {
	ID                   int64
	Name, Label, ARN     string
	CreatedBy, UpdatedBy *int64
	CreatedAt, UpdatedAt time.Time
	// ValueChangedAt is when the value last changed as far as Yumdrake knows:
	// the reference was created, its ARN changed or a person marked it rotated.
	// Nil means unknown (a reference made before this was recorded).
	ValueChangedAt *time.Time
	// RotateBy is the day (midnight UTC) the value should be rotated by; nil for none.
	RotateBy *time.Time
	// Owner is the Slack channel ("#name") or member ID that is reminded; "" for none.
	Owner string
}

const referenceColumns = "id, name, label, arn, created_by, updated_by, created_at, updated_at, value_changed_at, rotate_by, owner"

func scanSecret(row rowScanner) (Secret, error) {
	var s Secret
	err := row.Scan(&s.ID, &s.Name, &s.Label, &s.ARN, &s.CreatedBy, &s.UpdatedBy, &s.CreatedAt, &s.UpdatedAt,
		&s.ValueChangedAt, &s.RotateBy, &s.Owner)
	if s.ValueChangedAt != nil {
		at := s.ValueChangedAt.UTC()
		s.ValueChangedAt = &at
	}
	if s.RotateBy != nil {
		day := time.Date(s.RotateBy.Year(), s.RotateBy.Month(), s.RotateBy.Day(), 0, 0, 0, 0, time.UTC)
		s.RotateBy = &day
	}
	return s, err
}

func userRef(id int64) *int64 {
	if id == 0 {
		return nil
	}
	return &id
}

// CreateSecret stores a reference made by user createdBy (0 for none) at now,
// with s.RotateBy and s.Owner. Its value counts as changed at now. It returns
// ErrDuplicate for a name already taken and ErrInvalid for a value the
// database refuses.
func CreateSecret(ctx context.Context, db DBTX, s Secret, createdBy int64, now time.Time) (Secret, error) {
	at := dbTime(now)
	out, err := scanSecret(db.QueryRow(ctx,
		`INSERT INTO secrets (name, label, arn, created_by, updated_by, created_at, updated_at, value_changed_at, rotate_by, owner)
		 VALUES ($1, $2, $3, $4, $4, $5, $5, $5, $6::date, $7) RETURNING `+referenceColumns,
		s.Name, s.Label, s.ARN, userRef(createdBy), at, s.RotateBy, s.Owner))
	if err != nil {
		return Secret{}, fmt.Errorf("create secret: %w", mapError(err))
	}
	return out, nil
}

// SecretUpdate is the whole new state of the fields a person may change. The
// caller reads the current secret and fills in what the request leaves alone.
type SecretUpdate struct {
	Label, ARN string
	// RotateBy is the day (midnight UTC) to rotate by; nil clears it.
	RotateBy *time.Time
	// Owner is the Slack channel or member ID to remind; "" clears it.
	Owner string
	// ValueChanged records now as the time the value last changed: the ARN
	// changed or a person marked the secret rotated.
	ValueChanged bool
}

// UpdateSecret sets the fields of u on the secret with id; the name never
// changes. It returns ErrNotFound for an unknown id and ErrInvalid for a value
// the database refuses.
func UpdateSecret(ctx context.Context, db DBTX, id int64, u SecretUpdate, updatedBy int64, now time.Time) (Secret, error) {
	out, err := scanSecret(db.QueryRow(ctx,
		`UPDATE secrets SET label = $2, arn = $3, updated_by = $4, updated_at = $5,
		        rotate_by = $6::date, owner = $7,
		        value_changed_at = CASE WHEN $8::boolean THEN $5 ELSE value_changed_at END
		 WHERE id = $1 RETURNING `+referenceColumns,
		id, u.Label, u.ARN, userRef(updatedBy), dbTime(now), u.RotateBy, u.Owner, u.ValueChanged))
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

// SecretReminder is one rotation reminder to send: names, owner and dates
// only, never the ARN or a value.
type SecretReminder struct {
	ID          int64
	Name, Label string
	Owner       string
	// RotateBy is the day (midnight UTC) the secret should be rotated by.
	RotateBy time.Time
	// Days is which reminder this is: 14 or 3 (the 3-day one is also sent,
	// once, for a secret already overdue).
	Days int
}

// ClaimSecretReminders marks and returns the reminders due at now. A secret
// with an owner and a rotate_by date is due the 14-day reminder from 14 days
// before that date and the 3-day one from 3 days before (and after it); each
// is returned once per rotate_by date, and a secret first seen within 3 days
// gets only the 3-day one. Claiming is one UPDATE, so two orchestrators never
// both claim the same reminder. Call it in the transaction that queues the
// messages.
func ClaimSecretReminders(ctx context.Context, db DBTX, now time.Time) ([]SecretReminder, error) {
	nowUTC := now.UTC()
	today := time.Date(nowUTC.Year(), nowUTC.Month(), nowUTC.Day(), 0, 0, 0, 0, time.UTC)
	// The stage is 3 within 3 days of the date (or past it), else 14. Under
	// READ COMMITTED a concurrent claimer waits on the row lock and then
	// re-checks the WHERE against the claimed row, which no longer matches.
	rows, err := db.Query(ctx,
		`UPDATE secrets SET reminded_for = rotate_by,
		        reminded_days = CASE WHEN rotate_by - $1::date <= 3 THEN 3 ELSE 14 END
		 WHERE owner <> '' AND rotate_by IS NOT NULL AND rotate_by - $1::date <= 14
		   AND (reminded_for IS DISTINCT FROM rotate_by
		        OR reminded_days > CASE WHEN rotate_by - $1::date <= 3 THEN 3 ELSE 14 END)
		 RETURNING id, name, label, owner, rotate_by, reminded_days`, today)
	if err != nil {
		return nil, fmt.Errorf("claim secret reminders: %w", err)
	}
	defer rows.Close()
	var out []SecretReminder
	for rows.Next() {
		var r SecretReminder
		if err := rows.Scan(&r.ID, &r.Name, &r.Label, &r.Owner, &r.RotateBy, &r.Days); err != nil {
			return nil, fmt.Errorf("scan secret reminder: %w", err)
		}
		r.RotateBy = time.Date(r.RotateBy.Year(), r.RotateBy.Month(), r.RotateBy.Day(), 0, 0, 0, 0, time.UTC)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("claim secret reminders: %w", err)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}
