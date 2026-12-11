// Package convo defines the conversation store.
package convo

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/rcss-labs/yumdrake/assistant/internal/redact"
)

// ErrNotFound is returned when a conversation does not exist or is not the caller's.
var ErrNotFound = errors.New("conversation not found")

// Conversation is one stored conversation.
type Conversation struct {
	ID                   string
	UserID               int64
	Task, Title          string
	Context              json.RawMessage
	Provider             string
	Labels               []string // labels whose data the conversation's turns let reach the provider
	CreatedAt, UpdatedAt time.Time
}

// Message is one stored message; roles are user, assistant and tool.
type Message struct {
	Seq       int
	Role      string
	Content   json.RawMessage
	CreatedAt time.Time
}

// Store keeps conversations. Every method that takes a user id filters by it: there is no query without one.
type Store interface {
	Create(ctx context.Context, c Conversation) error
	Get(ctx context.Context, userID int64, id string) (Conversation, []Message, []redact.Entry, error) // ErrNotFound when not the owner's
	List(ctx context.Context, userID int64, limit int) ([]Conversation, error)
	Append(ctx context.Context, userID int64, id string, msgs []Message, entries []redact.Entry, labels []string, now time.Time) error
	FindPlanSummary(ctx context.Context, userID int64, runID int64, manifestID string) (string, bool, error) // conversation id
	Delete(ctx context.Context, userID int64, id string) error
	DeleteUser(ctx context.Context, userID int64) (int64, error)
	DeleteOlderThan(ctx context.Context, cutoff time.Time) (int64, error)
}
