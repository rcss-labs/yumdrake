package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	anthropicsdk "github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/packages/ssestream"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
)

// NewProvider returns a provider that calls the model through client. name is "anthropic" or "bedrock".
func NewProvider(name string, client anthropicsdk.Client) provider.Provider {
	return &claudeProvider{name: name, client: client}
}

type claudeProvider struct {
	name   string
	client anthropicsdk.Client
}

// Stream opens the call. The SDK reports a failed request on the first Next, so errors surface there.
func (p *claudeProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	return NewStream(p.name, p.client.Messages.NewStreaming(ctx, Params(req))), nil
}

// NewStream adapts an SDK event stream. name is "anthropic" or "bedrock".
func NewStream(name string, s *ssestream.Stream[anthropicsdk.MessageStreamEventUnion]) provider.Stream {
	return &stream{name: name, src: s, blocks: map[int64]*blockState{}}
}

type blockState struct {
	kind      string
	id, name  string
	thinking  string
	signature string
	partial   []byte
}

type stream struct {
	name    string
	src     *ssestream.Stream[anthropicsdk.MessageStreamEventUnion]
	blocks  map[int64]*blockState
	pending []provider.Event
	usage   provider.Usage
	stop    provider.StopReason
	done    bool
	err     error
}

func (s *stream) Close() error { return s.src.Close() }

func (s *stream) Next() (provider.Event, error) {
	for len(s.pending) == 0 {
		if s.err != nil {
			return provider.Event{}, s.err
		}
		if s.done {
			return provider.Event{}, io.EOF
		}
		if !s.src.Next() {
			s.err = s.sourceError(s.src.Err())
			continue
		}
		if err := s.handle(s.src.Current()); err != nil {
			s.err = &provider.Error{Provider: s.name, Err: err}
		}
	}
	ev := s.pending[0]
	s.pending = s.pending[1:]
	return ev, nil
}

func (s *stream) push(ev provider.Event) { s.pending = append(s.pending, ev) }

// sourceError turns the SDK's failure into a provider.Error: the status in the error text, the provider's masked
// reason in Detail.
func (s *stream) sourceError(err error) error {
	var apiErr *anthropicsdk.Error
	if errors.As(err, &apiErr) {
		status := apiErr.StatusCode
		return &provider.Error{
			Provider:  s.name,
			Status:    status,
			Retryable: status == http.StatusTooManyRequests || status >= 500,
			Err:       fmt.Errorf("the API answered %d %s", status, http.StatusText(status)),
			Detail:    provider.ErrorDetail(apiErr.RawJSON()),
		}
	}
	if err == nil {
		return &provider.Error{Provider: s.name, Err: errors.New("the stream ended before the message was complete")}
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return &provider.Error{Provider: s.name, Err: err}
	}
	return &provider.Error{Provider: s.name, Err: errors.New("the stream broke")}
}

func (s *stream) handle(ev anthropicsdk.MessageStreamEventUnion) error {
	switch ev.Type {
	case "message_start":
		u := ev.Message.Usage
		s.usage = provider.Usage{In: u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens, Out: u.OutputTokens}
	case "content_block_start":
		cb := ev.ContentBlock
		state := &blockState{kind: cb.Type, id: cb.ID, name: cb.Name}
		s.blocks[ev.Index] = state
		if cb.Type == "redacted_thinking" {
			data, err := opaqueRedacted(cb.Data)
			if err != nil {
				return err
			}
			s.push(provider.Event{Kind: provider.EventOpaque, Opaque: &provider.Opaque{Provider: s.name, Data: data}})
		}
	case "content_block_delta":
		state := s.blocks[ev.Index]
		if state == nil {
			return nil
		}
		switch ev.Delta.Type {
		case "text_delta":
			if ev.Delta.Text != "" {
				s.push(provider.Event{Kind: provider.EventTextDelta, Text: ev.Delta.Text})
			}
		case "input_json_delta":
			state.partial = append(state.partial, ev.Delta.PartialJSON...)
		case "thinking_delta":
			state.thinking += ev.Delta.Thinking
		case "signature_delta":
			state.signature += ev.Delta.Signature
		}
	case "content_block_stop":
		return s.finishBlock(ev.Index)
	case "message_delta":
		s.stop = stopReason(string(ev.Delta.StopReason))
		u := ev.Usage
		// The final usage replaces what message_start reported; only non-zero fields are trusted.
		if in := u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens; in > 0 {
			s.usage.In = in
		}
		if u.OutputTokens > 0 {
			s.usage.Out = u.OutputTokens
		}
	case "message_stop":
		s.push(provider.Event{Kind: provider.EventUsage, Usage: s.usage})
		s.push(provider.Event{Kind: provider.EventStop, StopReason: s.stopOrEnd()})
		s.done = true
	}
	return nil
}

func (s *stream) stopOrEnd() provider.StopReason {
	if s.stop == "" {
		return provider.StopEnd
	}
	return s.stop
}

func (s *stream) finishBlock(index int64) error {
	state := s.blocks[index]
	delete(s.blocks, index)
	if state == nil {
		return nil
	}
	switch state.kind {
	case "thinking":
		data, err := opaqueThinking(state.thinking, state.signature)
		if err != nil {
			return err
		}
		s.push(provider.Event{Kind: provider.EventOpaque, Opaque: &provider.Opaque{Provider: s.name, Data: data}})
	case "tool_use":
		args := state.partial
		if len(args) == 0 {
			args = []byte(`{}`)
		}
		if !json.Valid(args) {
			return fmt.Errorf("tool %s sent arguments that are not JSON", state.name)
		}
		s.push(provider.Event{Kind: provider.EventToolCall, ToolCall: &provider.ToolCall{
			ID: state.id, Name: state.name, Args: json.RawMessage(args),
		}})
	}
	return nil
}

func stopReason(reason string) provider.StopReason {
	switch reason {
	case "refusal":
		return provider.StopRefusal
	case "tool_use":
		return provider.StopToolUse
	case "max_tokens":
		return provider.StopMaxOutput
	default:
		return provider.StopEnd
	}
}
