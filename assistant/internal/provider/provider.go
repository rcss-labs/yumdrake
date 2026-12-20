// Package provider defines the model-provider interface that every adapter implements.
package provider

import (
	"context"
	"encoding/json"
	"fmt"
)

// Provider opens a streaming model call.
type Provider interface {
	Stream(ctx context.Context, req Request) (Stream, error)
}

// Stream yields events until a stop event; Next returns io.EOF after it.
type Stream interface {
	Next() (Event, error)
	Close() error
}

// Role is the author of a message.
type Role string

// Roles.
const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// Request is one model call.
type Request struct {
	Model    string
	System   string
	Messages []Message
	Tools    []ToolDef
	// ToolChoice, when set, is the name of a tool in Tools that the model must call; "" lets the model choose.
	ToolChoice string
	MaxOutput  int
}

// Message is one turn of the conversation.
type Message struct {
	Role  Role
	Parts []Part
}

// Part holds exactly one of its fields.
type Part struct {
	Text       string
	ToolCall   *ToolCall
	ToolResult *ToolResult
	Opaque     *Opaque
}

// ToolCall is a request by the model to run a tool.
type ToolCall struct {
	ID   string
	Name string
	Args json.RawMessage
}

// ToolResult answers a ToolCall.
type ToolResult struct {
	CallID  string
	Content string
	IsError bool
}

// Opaque is a provider-specific block (thinking and similar): replayed unchanged within a turn, never stored.
type Opaque struct {
	Provider string
	Data     json.RawMessage
}

// ToolDef describes a tool to the model; Schema is JSON Schema with additionalProperties false.
type ToolDef struct {
	Name        string
	Description string
	Schema      json.RawMessage
}

// EventKind tells which field of Event is set.
type EventKind int

// Event kinds.
const (
	EventTextDelta EventKind = iota + 1
	EventToolCall
	EventOpaque
	EventUsage
	EventStop
)

// StopReason says why the model stopped.
type StopReason string

// Stop reasons.
const (
	StopEnd       StopReason = "end"
	StopToolUse   StopReason = "tool_use"
	StopMaxOutput StopReason = "max_output"
	StopRefusal   StopReason = "refusal"
)

// Event is one item of a model stream.
type Event struct {
	Kind       EventKind
	Text       string
	ToolCall   *ToolCall
	Opaque     *Opaque
	Usage      Usage
	StopReason StopReason
}

// Usage counts tokens.
type Usage struct{ In, Out int64 }

// Error is a provider failure. It never carries a response body, a key or a stack.
type Error struct {
	Provider  string
	Status    int
	Retryable bool
	Err       error
	// Detail is the provider's own reason, from ErrorDetail: short, with anything key-shaped masked. It is shown to
	// the person and logged, so a failure says why. It is kept out of Err and Error() on purpose.
	Detail string
}

func (e *Error) Error() string {
	return fmt.Sprintf("provider %s: status %d: %v", e.Provider, e.Status, e.Err)
}

func (e *Error) Unwrap() error { return e.Err }
