// Package openai adapts the OpenAI Chat Completions streaming API to the provider interface.
package openai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"time"

	sdk "github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/option"
	"github.com/openai/openai-go/v4/packages/ssestream"
	"github.com/openai/openai-go/v4/shared"

	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
)

const (
	providerName = "openai"
	// One retry and 100 s per attempt keep a call inside the 120 s turn. Caller options come last and may override.
	maxRetries     = 1
	requestTimeout = 100 * time.Second
)

type adapter struct{ client sdk.Client }

// New returns an OpenAI provider. The model name is whatever each request carries.
func New(apiKey string, opts ...option.RequestOption) provider.Provider {
	base := []option.RequestOption{
		option.WithAPIKey(apiKey),
		option.WithMaxRetries(maxRetries),
		option.WithRequestTimeout(requestTimeout),
	}
	return &adapter{client: sdk.NewClient(append(base, opts...)...)}
}

func (a *adapter) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	params, err := buildParams(req)
	if err != nil {
		return nil, err
	}
	s := &stream{sse: a.client.Chat.Completions.NewStreaming(ctx, params), calls: map[int64]*pendingCall{}}
	// Read ahead until the first event so that open failures (auth, quota, bad model) come from Stream itself.
	for len(s.queue) == 0 && !s.done {
		if err := s.advance(); err != nil {
			_ = s.sse.Close()
			return nil, err
		}
	}
	return s, nil
}

func buildParams(req provider.Request) (sdk.ChatCompletionNewParams, error) {
	params := sdk.ChatCompletionNewParams{
		Model:         shared.ChatModel(req.Model),
		StreamOptions: sdk.ChatCompletionStreamOptionsParam{IncludeUsage: sdk.Bool(true)},
	}
	if req.MaxOutput > 0 {
		params.MaxCompletionTokens = sdk.Int(int64(req.MaxOutput))
	}
	if req.System != "" {
		params.Messages = append(params.Messages, sdk.SystemMessage(req.System))
	}
	for _, m := range req.Messages {
		params.Messages = append(params.Messages, convertMessage(m)...)
	}
	for _, t := range req.Tools {
		var schema map[string]any
		if err := json.Unmarshal(t.Schema, &schema); err != nil {
			return params, fmt.Errorf("tool %s schema: %w", t.Name, err)
		}
		fn := shared.FunctionDefinitionParam{Name: t.Name, Parameters: schema}
		if t.Description != "" {
			fn.Description = sdk.String(t.Description)
		}
		params.Tools = append(params.Tools, sdk.ChatCompletionFunctionTool(fn))
	}
	if req.ToolChoice != "" {
		params.ToolChoice = sdk.ToolChoiceOptionFunctionToolChoice(sdk.ChatCompletionNamedToolChoiceFunctionParam{Name: req.ToolChoice})
	}
	return params, nil
}

// convertMessage maps one provider message to chat messages: tool results become one "tool" message each, in order.
func convertMessage(m provider.Message) []sdk.ChatCompletionMessageParamUnion {
	if m.Role == provider.RoleAssistant {
		var text string
		var calls []sdk.ChatCompletionMessageToolCallUnionParam
		for _, p := range m.Parts {
			switch {
			case p.ToolCall != nil:
				args := string(p.ToolCall.Args)
				if args == "" {
					args = "{}"
				}
				calls = append(calls, sdk.ChatCompletionMessageToolCallUnionParam{OfFunction: &sdk.ChatCompletionMessageFunctionToolCallParam{
					ID:       p.ToolCall.ID,
					Function: sdk.ChatCompletionMessageFunctionToolCallFunctionParam{Name: p.ToolCall.Name, Arguments: args},
				}})
			case p.Text != "":
				text += p.Text
			}
		}
		var asst sdk.ChatCompletionAssistantMessageParam
		if text != "" {
			asst.Content.OfString = sdk.String(text)
		}
		asst.ToolCalls = calls
		return []sdk.ChatCompletionMessageParamUnion{{OfAssistant: &asst}}
	}
	var out []sdk.ChatCompletionMessageParamUnion
	var text string
	for _, p := range m.Parts {
		switch {
		case p.ToolResult != nil:
			out = append(out, sdk.ToolMessage(p.ToolResult.Content, p.ToolResult.CallID))
		case p.Text != "":
			text += p.Text
		}
	}
	if text != "" {
		out = append(out, sdk.UserMessage(text))
	}
	return out
}

type pendingCall struct {
	id, name, args string
}

type stream struct {
	sse      *ssestream.Stream[sdk.ChatCompletionChunk]
	calls    map[int64]*pendingCall
	queue    []provider.Event
	done     bool
	stopped  bool
	refusal  bool
	sawCalls bool
	reason   string
	err      error
}

func (s *stream) Next() (provider.Event, error) {
	for len(s.queue) == 0 {
		if s.stopped {
			return provider.Event{}, io.EOF
		}
		if s.err != nil {
			return provider.Event{}, s.err
		}
		if err := s.advance(); err != nil {
			s.err = err
			return provider.Event{}, err
		}
	}
	ev := s.queue[0]
	s.queue = s.queue[1:]
	if ev.Kind == provider.EventStop {
		s.stopped = true
	}
	return ev, nil
}

func (s *stream) Close() error { return s.sse.Close() }

// advance reads one chunk and queues the events it completes. At the end of the stream it queues the stop event.
func (s *stream) advance() error {
	if s.done {
		return nil
	}
	if !s.sse.Next() {
		if err := s.sse.Err(); err != nil {
			return convertError(err)
		}
		s.done = true
		if s.reason == "" {
			return &provider.Error{Provider: providerName, Retryable: true, Err: errors.New("stream ended before a finish reason")}
		}
		s.queue = append(s.queue, provider.Event{Kind: provider.EventStop, StopReason: s.stopReason()})
		return nil
	}
	chunk := s.sse.Current()
	for _, choice := range chunk.Choices {
		if choice.Delta.Content != "" {
			s.queue = append(s.queue, provider.Event{Kind: provider.EventTextDelta, Text: choice.Delta.Content})
		}
		if choice.Delta.Refusal != "" {
			s.refusal = true
		}
		for _, tc := range choice.Delta.ToolCalls {
			c := s.calls[tc.Index]
			if c == nil {
				c = &pendingCall{}
				s.calls[tc.Index] = c
			}
			if tc.ID != "" {
				c.id = tc.ID
			}
			if tc.Function.Name != "" {
				c.name = tc.Function.Name
			}
			c.args += tc.Function.Arguments
		}
		if choice.FinishReason != "" {
			s.reason = choice.FinishReason
			s.flushCalls()
		}
	}
	// Usage arrives once, in the last chunk (no choices) when include_usage is set: absolute equals increment.
	if chunk.JSON.Usage.Valid() && (chunk.Usage.PromptTokens > 0 || chunk.Usage.CompletionTokens > 0) {
		s.queue = append(s.queue, provider.Event{Kind: provider.EventUsage, Usage: provider.Usage{
			In: chunk.Usage.PromptTokens, Out: chunk.Usage.CompletionTokens,
		}})
	}
	return nil
}

func (s *stream) flushCalls() {
	indexes := make([]int64, 0, len(s.calls))
	for i := range s.calls {
		indexes = append(indexes, i)
	}
	sort.Slice(indexes, func(a, b int) bool { return indexes[a] < indexes[b] })
	for _, i := range indexes {
		c := s.calls[i]
		args := c.args
		if args == "" {
			args = "{}"
		}
		s.queue = append(s.queue, provider.Event{Kind: provider.EventToolCall, ToolCall: &provider.ToolCall{
			ID: c.id, Name: c.name, Args: json.RawMessage(args),
		}})
	}
	if len(indexes) > 0 {
		s.calls = map[int64]*pendingCall{}
		s.sawCalls = true
	}
}

func (s *stream) stopReason() provider.StopReason {
	switch {
	case s.refusal || s.reason == "content_filter":
		return provider.StopRefusal
	case s.sawCalls || s.reason == "tool_calls" || s.reason == "function_call":
		return provider.StopToolUse
	case s.reason == "length":
		return provider.StopMaxOutput
	default:
		return provider.StopEnd
	}
}

// convertError keeps the status in the error text and the provider's masked reason in Detail; neither the raw
// response body nor the SDK's request dump.
func convertError(err error) error {
	var apiErr *sdk.Error
	if errors.As(err, &apiErr) {
		return &provider.Error{
			Provider:  providerName,
			Status:    apiErr.StatusCode,
			Retryable: apiErr.StatusCode == http.StatusTooManyRequests || apiErr.StatusCode >= http.StatusInternalServerError,
			Err:       errors.New(http.StatusText(apiErr.StatusCode)),
			Detail:    provider.ErrorDetail(firstReason(apiErr.Message, apiErr.RawJSON())),
		}
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return &provider.Error{Provider: providerName, Err: errors.New("request ended: " + err.Error())}
	}
	var streamErr *ssestream.StreamError
	if errors.As(err, &streamErr) {
		return &provider.Error{Provider: providerName, Retryable: true, Err: errors.New("the model stream reported an error")}
	}
	return &provider.Error{Provider: providerName, Retryable: true, Err: errors.New("the request or stream failed")}
}

func firstReason(message, raw string) string {
	if message != "" {
		return message
	}
	return raw
}
