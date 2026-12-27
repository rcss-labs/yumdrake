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
//
// Actors and TargetTypes keep the entries matching any of the values (they apply together with Actor and
// TargetType). Query keeps the entries holding it, case-insensitively, in the actor, action, target type or
// target id. Oldest lists oldest first, paging with After (the id of the last entry of the previous page)
// instead of Before.
type AuditFilter struct {
	Before      int64
	After       int64
	Oldest      bool
	Limit       int
	Actor       string
	Actors      []string
	Action      string
	TargetType  string
	TargetTypes []string
	TargetID    string
	Query       string
	Since       time.Time
}

// where builds the conditions of the filter, without paging, numbering its arguments from len(args)+1.
func (f AuditFilter) where(args []any) ([]string, []any) {
	var where []string
	add := func(condition string, value any) {
		args = append(args, value)
		where = append(where, fmt.Sprintf(condition, len(args)))
	}
	if f.Actor != "" {
		add("actor = $%d", f.Actor)
	}
	if len(f.Actors) > 0 {
		add("actor = ANY($%d)", f.Actors)
	}
	if strings.HasSuffix(f.Action, ".") {
		add("action LIKE $%d", escapeLike(f.Action)+"%")
	} else if f.Action != "" {
		add("action = $%d", f.Action)
	}
	if f.TargetType != "" {
		add("target_type = $%d", f.TargetType)
	}
	if len(f.TargetTypes) > 0 {
		add("target_type = ANY($%d)", f.TargetTypes)
	}
	if f.TargetID != "" {
		add("target_id = $%d", f.TargetID)
	}
	if f.Query != "" {
		args = append(args, "%"+escapeLike(f.Query)+"%")
		where = append(where, fmt.Sprintf(
			"(actor ILIKE $%[1]d OR action ILIKE $%[1]d OR target_type ILIKE $%[1]d OR target_id ILIKE $%[1]d)", len(args)))
	}
	if !f.Since.IsZero() {
		add("at >= $%d", dbTime(f.Since))
	}
	return where, args
}

// ListAudit returns the entries matching f, newest first (oldest first when f.Oldest), up to f.Limit.
func ListAudit(ctx context.Context, db DBTX, f AuditFilter) ([]AuditEntry, error) {
	if f.Limit <= 0 {
		return nil, fmt.Errorf("list audit: %w: limit must be positive", ErrInvalid)
	}
	where, args := f.where([]any{f.Limit})
	order := "DESC"
	if f.Oldest {
		order = "ASC"
		if f.After > 0 {
			args = append(args, f.After)
			where = append(where, fmt.Sprintf("id > $%d", len(args)))
		}
	} else if f.Before > 0 {
		args = append(args, f.Before)
		where = append(where, fmt.Sprintf("id < $%d", len(args)))
	}
	query := `SELECT ` + auditEntryColumns + ` FROM audit_log`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY id " + order + " LIMIT $1"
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

// CountAudit counts the entries matching f, ignoring paging (Before, After, Limit) and the order.
func CountAudit(ctx context.Context, db DBTX, f AuditFilter) (int, error) {
	where, args := f.where(nil)
	query := "SELECT count(*) FROM audit_log"
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	var n int
	if err := db.QueryRow(ctx, query, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("count audit: %w", err)
	}
	return n, nil
}

// AuditFilterValues are the actors and target types that occur in the log, each sorted without regard to case;
// an empty target type (an entry about no object) is left out.
type AuditFilterValues struct {
	Actors, TargetTypes []string
}

// ListAuditFilterValues reads them.
func ListAuditFilterValues(ctx context.Context, db DBTX) (AuditFilterValues, error) {
	out := AuditFilterValues{Actors: []string{}, TargetTypes: []string{}}
	for _, part := range []struct {
		column string
		into   *[]string
	}{{"actor", &out.Actors}, {"target_type", &out.TargetTypes}} {
		rows, err := db.Query(ctx, `SELECT `+part.column+` FROM audit_log WHERE `+part.column+` <> '' GROUP BY `+part.column+` ORDER BY lower(`+part.column+`), `+part.column)
		if err != nil {
			return out, fmt.Errorf("audit filter values: %w", err)
		}
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				rows.Close()
				return out, fmt.Errorf("audit filter values: %w", err)
			}
			*part.into = append(*part.into, v)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return out, fmt.Errorf("audit filter values: %w", err)
		}
	}
	return out, nil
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
