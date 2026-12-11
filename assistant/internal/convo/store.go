package convo

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rcss-labs/yumdrake/assistant/internal/redact"
)

// PGStore keeps conversations in Postgres, in schema assistant.
type PGStore struct {
	pool *pgxpool.Pool
}

var _ Store = (*PGStore)(nil)

// NewStore returns a store on the given pool; the pool's database must be migrated.
func NewStore(pool *pgxpool.Pool) *PGStore {
	return &PGStore{pool: pool}
}

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func (s *PGStore) Create(ctx context.Context, c Conversation) error {
	if !uuidPattern.MatchString(c.ID) {
		return ErrNotFound
	}
	contextJSON := string(c.Context)
	if contextJSON == "" {
		contextJSON = "{}"
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO assistant.conversations (id, user_id, task, title, context, provider, created_at, updated_at)
		VALUES ($1::uuid, $2, $3, $4, $5::jsonb, $6, $7, $8)`,
		c.ID, c.UserID, c.Task, c.Title, contextJSON, c.Provider, c.CreatedAt, c.UpdatedAt)
	if err != nil {
		return fmt.Errorf("create conversation: %w", err)
	}
	return nil
}

func (s *PGStore) Get(ctx context.Context, userID int64, id string) (Conversation, []Message, []redact.Entry, error) {
	if !uuidPattern.MatchString(id) {
		return Conversation{}, nil, nil, ErrNotFound
	}
	var c Conversation
	var contextJSON []byte
	err := s.pool.QueryRow(ctx, `
		SELECT id::text, user_id, task, title, context::text, provider, labels, created_at, updated_at
		FROM assistant.conversations WHERE id = $1::uuid AND user_id = $2`, id, userID).
		Scan(&c.ID, &c.UserID, &c.Task, &c.Title, &contextJSON, &c.Provider, &c.Labels, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Conversation{}, nil, nil, ErrNotFound
	}
	if err != nil {
		return Conversation{}, nil, nil, fmt.Errorf("read conversation: %w", err)
	}
	c.Context = contextJSON

	rows, err := s.pool.Query(ctx, `
		SELECT seq, role, content::text, created_at FROM assistant.messages
		WHERE conversation_id = $1::uuid ORDER BY seq`, id)
	if err != nil {
		return Conversation{}, nil, nil, fmt.Errorf("read messages: %w", err)
	}
	msgs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Message, error) {
		var m Message
		var content []byte
		err := row.Scan(&m.Seq, &m.Role, &content, &m.CreatedAt)
		m.Content = content
		return m, err
	})
	if err != nil {
		return Conversation{}, nil, nil, fmt.Errorf("read messages: %w", err)
	}

	entryRows, err := s.pool.Query(ctx, `
		SELECT placeholder, kind, value FROM assistant.redaction_map
		WHERE conversation_id = $1::uuid ORDER BY placeholder`, id)
	if err != nil {
		return Conversation{}, nil, nil, fmt.Errorf("read redaction map: %w", err)
	}
	entries, err := pgx.CollectRows(entryRows, pgx.RowToStructByPos[redact.Entry])
	if err != nil {
		return Conversation{}, nil, nil, fmt.Errorf("read redaction map: %w", err)
	}
	return c, msgs, entries, nil
}

func (s *PGStore) List(ctx context.Context, userID int64, limit int) ([]Conversation, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id::text, user_id, task, title, context::text, provider, labels, created_at, updated_at
		FROM assistant.conversations WHERE user_id = $1
		ORDER BY updated_at DESC LIMIT $2`, userID, limit)
	if err != nil {
		return nil, fmt.Errorf("list conversations: %w", err)
	}
	return pgx.CollectRows(rows, scanConversation)
}

func scanConversation(row pgx.CollectableRow) (Conversation, error) {
	var c Conversation
	var contextJSON []byte
	err := row.Scan(&c.ID, &c.UserID, &c.Task, &c.Title, &contextJSON, &c.Provider, &c.Labels, &c.CreatedAt, &c.UpdatedAt)
	c.Context = contextJSON
	return c, err
}

func (s *PGStore) Append(ctx context.Context, userID int64, id string, msgs []Message, entries []redact.Entry, labels []string, now time.Time) error {
	if !uuidPattern.MatchString(id) {
		return ErrNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin append: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	// The update checks ownership and locks the row, so concurrent appends take turns.
	tag, err := tx.Exec(ctx, `
		UPDATE assistant.conversations
		SET updated_at = $3,
		    labels = ARRAY(SELECT DISTINCT l FROM unnest(labels || $4::text[]) AS l ORDER BY l)
		WHERE id = $1::uuid AND user_id = $2`, id, userID, now, nonNil(labels))
	if err != nil {
		return fmt.Errorf("touch conversation: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}

	var lastSeq int
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(MAX(seq), 0) FROM assistant.messages WHERE conversation_id = $1::uuid`, id).Scan(&lastSeq); err != nil {
		return fmt.Errorf("read last seq: %w", err)
	}
	for i, m := range msgs {
		if _, err := tx.Exec(ctx, `
			INSERT INTO assistant.messages (conversation_id, seq, role, content, created_at)
			VALUES ($1::uuid, $2, $3, $4::jsonb, $5)`,
			id, lastSeq+i+1, m.Role, string(m.Content), m.CreatedAt); err != nil {
			return fmt.Errorf("insert message: %w", err)
		}
	}
	for _, e := range entries {
		if _, err := tx.Exec(ctx, `
			INSERT INTO assistant.redaction_map (conversation_id, placeholder, kind, value)
			VALUES ($1::uuid, $2, $3, $4)
			ON CONFLICT (conversation_id, placeholder) DO NOTHING`,
			id, e.Placeholder, e.Kind, e.Value); err != nil {
			return fmt.Errorf("insert redaction entry: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit append: %w", err)
	}
	return nil
}

// nonNil keeps a nil slice from becoming a SQL NULL, which would empty the union.
func nonNil(labels []string) []string {
	if labels == nil {
		return []string{}
	}
	return labels
}

func (s *PGStore) FindPlanSummary(ctx context.Context, userID int64, runID int64, manifestID string) (string, bool, error) {
	var id string
	err := s.pool.QueryRow(ctx, `
		SELECT id::text FROM assistant.conversations
		WHERE user_id = $1 AND task = 'plan_summary'
		  AND context->>'run_id' = $2 AND context->>'manifest_id' = $3
		ORDER BY updated_at DESC LIMIT 1`,
		userID, strconv.FormatInt(runID, 10), manifestID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("find plan summary: %w", err)
	}
	return id, true, nil
}

func (s *PGStore) Delete(ctx context.Context, userID int64, id string) error {
	if !uuidPattern.MatchString(id) {
		return ErrNotFound
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM assistant.conversations WHERE id = $1::uuid AND user_id = $2`, id, userID)
	if err != nil {
		return fmt.Errorf("delete conversation: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PGStore) DeleteUser(ctx context.Context, userID int64) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM assistant.conversations WHERE user_id = $1`, userID)
	if err != nil {
		return 0, fmt.Errorf("delete user conversations: %w", err)
	}
	return tag.RowsAffected(), nil
}

func (s *PGStore) DeleteOlderThan(ctx context.Context, cutoff time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM assistant.conversations WHERE updated_at < $1`, cutoff)
	if err != nil {
		return 0, fmt.Errorf("delete old conversations: %w", err)
	}
	return tag.RowsAffected(), nil
}
