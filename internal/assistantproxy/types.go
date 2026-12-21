// Package assistantproxy is the orchestrator's side of the assistant service:
// the envelope it sends, the events it gets back and the client interface.
// The assistant is a separate module, so these types are mirrored there
// (assistant/internal/wire); the JSON is the contract.
package assistantproxy

import (
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// Errors a Client returns.
var (
	// ErrNotFound is returned when the assistant has no such conversation (or it is another person's).
	ErrNotFound = errors.New("assistantproxy: not found")
	// ErrUnavailable is returned when the assistant cannot be reached or answers with a server error.
	ErrUnavailable = errors.New("assistantproxy: assistant unavailable")
)

// Tasks the assistant is asked to do.
const (
	TaskExplainFailure = "explain_failure"
	TaskPlanSummary    = "plan_summary"
	TaskAsk            = "ask"
	TaskExplainJob     = "explain_job"
	TaskExplainSync    = "explain_sync"
	TaskWhatChanged    = "what_changed"
	TaskExplainStuck   = "explain_stuck"
	TaskCheckDeploy    = "check_deploy"
)

// Model slots: fast for summaries and chat, deep for root cause and jobs.
const (
	SlotFast = "fast"
	SlotDeep = "deep"
)

// Names of the SSE events of an answer.
const (
	EventMeta  = "meta"
	EventTool  = "tool"
	EventText  = "text"
	EventCite  = "cite"
	EventCard  = "card"
	EventRisk  = "risk"
	EventUsage = "usage"
	EventError = "error"
	EventDone  = "done"
)

// slotOfTask maps each task to the model slot that serves it.
var slotOfTask = map[string]string{
	TaskPlanSummary:    SlotFast,
	TaskAsk:            SlotFast,
	TaskExplainFailure: SlotDeep,
	TaskExplainJob:     SlotDeep,
	TaskExplainSync:    SlotDeep,
	TaskWhatChanged:    SlotDeep,
	TaskExplainStuck:   SlotFast,
	TaskCheckDeploy:    SlotDeep,
}

// SlotFor returns the model slot of a task; ok is false for an unknown task.
func SlotFor(task string) (slot string, ok bool) {
	slot, ok = slotOfTask[task]
	return slot, ok
}

// KnownTask reports whether task is one the assistant serves.
func KnownTask(task string) bool {
	_, ok := slotOfTask[task]
	return ok
}

// EnvelopeUser is the person the turn is for.
type EnvelopeUser struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// PageContext says where in the web the person asked from.
type PageContext struct {
	Page        string `json:"page"`
	RunID       int64  `json:"run_id,omitempty"`
	JobID       int64  `json:"job_id,omitempty"`
	Environment string `json:"environment,omitempty"`
	Service     string `json:"service,omitempty"`
}

// Limits bound one turn.
type Limits struct {
	MaxUnits     int64 `json:"max_units"`
	MaxToolCalls int   `json:"max_tool_calls"`
}

// Envelope is the body of POST {assistant}/v1/chat.
type Envelope struct {
	RequestID      string                `json:"request_id"`
	User           EnvelopeUser          `json:"user"`
	ConversationID *string               `json:"conversation_id"`
	Task           string                `json:"task"`
	Message        string                `json:"message"`
	Context        PageContext           `json:"context"`
	DelegatedToken string                `json:"delegated_token"`
	Provider       string                `json:"provider"`
	Model          string                `json:"model"`
	ProviderConfig map[string]string     `json:"provider_config"`
	Policy         store.AssistantPolicy `json:"policy"`
	Cards          bool                  `json:"cards"`
	Limits         Limits                `json:"limits"`
	// DisabledTools are the tools an administrator has turned off for everyone; the assistant offers none of them.
	DisabledTools []string `json:"disabled_tools,omitempty"`
}

// Event is one server-sent event of the answer; Data is its JSON payload.
type Event struct {
	Name string
	Data json.RawMessage
}

// Usage is the payload of a usage event: units (tokens) used by a model call.
type Usage struct {
	In  int64 `json:"in"`
	Out int64 `json:"out"`
}

// CardEvent is the payload of a card event. ID is set by the orchestrator when
// it stores the card; the assistant leaves it empty.
type CardEvent struct {
	ID     string          `json:"id,omitempty"`
	Kind   string          `json:"kind"`
	RunID  *int64          `json:"run_id,omitempty"`
	JobID  *int64          `json:"job_id,omitempty"`
	Params json.RawMessage `json:"params"`
	Reason string          `json:"reason"`
}

// Info is the answer of GET {assistant}/v1/info.
type Info struct {
	Version       string   `json:"version"`
	SecretsPrefix string   `json:"secrets_prefix"`
	EnvKeys       []string `json:"env_keys"`
	AllowFake     bool     `json:"allow_fake"`
}

// TestResult is the answer of a provider test.
type TestResult struct {
	OK    bool   `json:"ok"`
	Reply string `json:"reply"`
	Error string `json:"error"`
}

// Client is what the orchestrator needs of the assistant service. Deps.Assistant
// is nil when the assistant is not configured.
type Client interface {
	// Chat starts a turn and returns the upstream SSE body; a status other than 200 is an error.
	Chat(ctx context.Context, e Envelope) (io.ReadCloser, error)
	Conversations(ctx context.Context, userID int64) (json.RawMessage, error)
	// Conversation returns one of the person's conversations, or ErrNotFound.
	Conversation(ctx context.Context, userID int64, id string) (json.RawMessage, error)
	DeleteConversation(ctx context.Context, userID int64, id string) error
	DeleteUserConversations(ctx context.Context, userID int64) error
	// Test asks the provider for a one-line reply with the model and settings given.
	Test(ctx context.Context, provider, model string, config map[string]string) (TestResult, error)
	Info(ctx context.Context) (Info, error)
}
