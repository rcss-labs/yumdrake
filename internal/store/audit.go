package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// AuditEntry is one append-only record of a change. Detail is a JSON document
// or empty. It must never hold secrets.
type AuditEntry struct {
	ID         int64
	At         time.Time
	ActorID    *int64
	Actor      string
	Action     string
	TargetType string
	TargetID   string
	Detail     json.RawMessage
}

// InsertAudit appends an entry. A nil or empty Detail is stored as NULL.
// Invalid JSON in Detail is ErrInvalid; the server's message is dropped
// because it can echo a fragment of Detail.
func InsertAudit(ctx context.Context, db DBTX, e AuditEntry) error {
	var detail any // nil becomes SQL NULL
	if len(e.Detail) > 0 {
		detail = string(e.Detail)
	}
	_, err := db.Exec(ctx, `INSERT INTO audit_log (at, actor_id, actor, action, target_type, target_id, detail)
VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb)`,
		dbTime(e.At), e.ActorID, e.Actor, e.Action, e.TargetType, e.TargetID, detail)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && (pgErr.Code == invalidText || pgErr.Code == invalidJSONText) {
			return fmt.Errorf("insert audit: %w: detail is not valid JSON", ErrInvalid)
		}
		return fmt.Errorf("insert audit: %w", mapError(err))
	}
	return nil
}

// AuditFilter narrows a list of the audit log. The zero value of each field
// means no restriction, except Limit, which must be positive. Before is the id
// of the last entry of the previous page (0 starts from the newest). An Action
// ending in "." matches every action with that prefix; any other Action must
// match exactly. Actor is matched exactly. Since keeps entries at or after it.
type AuditFilter struct {
	Before     int64
	Limit      int
	Actor      string
	Action     string
	TargetType string
	TargetID   string
	Since      time.Time
}

// ListAudit returns the entries matching f, newest first, up to f.Limit.
func ListAudit(ctx context.Context, db DBTX, f AuditFilter) ([]AuditEntry, error) {
	if f.Limit <= 0 {
		return nil, fmt.Errorf("list audit: %w: limit must be positive", ErrInvalid)
	}
	args := []any{f.Limit}
	var where []string
	add := func(condition string, value any) {
		args = append(args, value)
		where = append(where, fmt.Sprintf(condition, len(args)))
	}
	if f.Before > 0 {
		add("id < $%d", f.Before)
	}
	if f.Actor != "" {
		add("actor = $%d", f.Actor)
	}
	if strings.HasSuffix(f.Action, ".") {
		add("action LIKE $%d", escapeLike(f.Action)+"%")
	} else if f.Action != "" {
		add("action = $%d", f.Action)
	}
	if f.TargetType != "" {
		add("target_type = $%d", f.TargetType)
	}
	if f.TargetID != "" {
		add("target_id = $%d", f.TargetID)
	}
	if !f.Since.IsZero() {
		add("at >= $%d", dbTime(f.Since))
	}
	query := `SELECT ` + auditEntryColumns + ` FROM audit_log`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY id DESC LIMIT $1"
	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list audit: %w", err)
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		e, err := scanAuditEntry(rows)
		if err != nil {
			return nil, fmt.Errorf("scan audit: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// auditEntryColumns are the audit_log columns scanAuditEntry reads, in its
// order. Every read of an event that is hashed (sealing and verifying) uses
// them, so both see the same bytes. Prefix them with the table alias "a." by
// using auditEntryColumnsOf("a").
const auditEntryColumns = `id, at, actor_id, actor, action, target_type, target_id, detail::text`

// auditEntryColumnsOf is auditEntryColumns qualified by a table alias.
func auditEntryColumnsOf(alias string) string {
	return alias + ".id, " + alias + ".at, " + alias + ".actor_id, " + alias + ".actor, " + alias + ".action, " +
		alias + ".target_type, " + alias + ".target_id, " + alias + ".detail::text"
}

// scanAuditEntry reads the columns of auditEntryColumns.
func scanAuditEntry(r rowScanner) (AuditEntry, error) {
	var e AuditEntry
	var detail *string
	if err := r.Scan(&e.ID, &e.At, &e.ActorID, &e.Actor, &e.Action, &e.TargetType, &e.TargetID, &detail); err != nil {
		return AuditEntry{}, err
	}
	if detail != nil {
		e.Detail = []byte(*detail)
	}
	return e, nil
}

// SQLSTATEs PostgreSQL reports for text that is not valid JSON.
const (
	invalidText     = "22P02"
	invalidJSONText = "22032"
)
