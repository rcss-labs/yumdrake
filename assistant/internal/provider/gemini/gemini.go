// Package gemini adapts the Google Gen AI SDK to provider.Provider.
//
// Gemini reports cumulative usage on every streamed chunk, so the stream converts it into increments: the
// agent loop sums the usage events of one call. Tool-call ids that the API does not give are synthesised as
// call-<round>-<index>, where round is the number of assistant turns already in the request plus one.
package gemini

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"sort"
	"strings"
	"time"

	"google.golang.org/genai"

	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
)

const (
	providerName   = "gemini"
	requestTimeout = 100 * time.Second
	apiVersion     = "v1beta"
	syntheticIDTag = "call-"
)

type adapter struct {
	client *genai.Client
}

// New builds the Gemini adapter. baseURL may be empty for the public API; tests point it at an httptest server.
// The client retries at most once and gives up after 100 s so a call fits the 120 s turn.
func New(ctx context.Context, apiKey string, httpClient *http.Client, baseURL string) (provider.Provider, error) {
	attempts := int32(2)
	initialDelay := 0.5
	timeout := requestTimeout
	client, err := genai.NewClient(ctx, &genai.ClientConfig{
		APIKey:     apiKey,
		Backend:    genai.BackendGeminiAPI,
		HTTPClient: httpClient,
		HTTPOptions: genai.HTTPOptions{
			BaseURL:      baseURL,
			APIVersion:   apiVersion,
			Timeout:      &timeout,
			RetryOptions: &genai.HTTPRetryOptions{Attempts: &attempts, InitialDelay: &initialDelay},
		},
	})
	if err != nil {
		return nil, &provider.Error{Provider: providerName, Err: errors.New("cannot create the client")}
	}
	return &adapter{client: client}, nil
}

// Stream opens the call and reads its first chunk, so a failed request is returned here, before any output.
func (a *adapter) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	contents, err := buildContents(req.Messages)
	if err != nil {
		return nil, &provider.Error{Provider: providerName, Err: err}
	}
	cfg, err := buildConfig(req)
	if err != nil {
		return nil, &provider.Error{Provider: providerName, Err: err}
	}
	// Continuation would hide a MAX_TOKENS stop from the loop.
	noContinuation := false
	cfg.AutomaticContinuation = &noContinuation

	next, stop := iter.Pull2(a.client.Models.GenerateContentStream(ctx, req.Model, contents, cfg))
	s := &stream{ctx: ctx, next: next, stop: stop, round: assistantTurns(req.Messages) + 1}
	if err := s.fill(); err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

func assistantTurns(msgs []provider.Message) int {
	n := 0
	for _, m := range msgs {
		if m.Role == provider.RoleAssistant {
			n++
		}
	}
	return n
}

// opaqueSignature carries a Gemini thought signature, which must come back on the function call it belongs to.
type opaqueSignature struct {
	CallID    string `json:"call_id"`
	Signature []byte `json:"signature"`
}

func buildConfig(req provider.Request) (*genai.GenerateContentConfig, error) {
	cfg := &genai.GenerateContentConfig{}
	if req.System != "" {
		cfg.SystemInstruction = &genai.Content{Parts: []*genai.Part{{Text: req.System}}}
	}
	if req.MaxOutput > 0 {
		cfg.MaxOutputTokens = int32(req.MaxOutput) //nolint:gosec // bounded by the configured limit
	}
	if len(req.Tools) > 0 {
		decls := make([]*genai.FunctionDeclaration, 0, len(req.Tools))
		for _, t := range req.Tools {
			if !json.Valid(t.Schema) {
				return nil, fmt.Errorf("tool %s has an invalid schema", t.Name)
			}
			decls = append(decls, &genai.FunctionDeclaration{
				Name:                 t.Name,
				Description:          t.Description,
				ParametersJsonSchema: json.RawMessage(t.Schema),
			})
		}
		cfg.Tools = []*genai.Tool{{FunctionDeclarations: decls}}
	}
	if req.ToolChoice != "" {
		cfg.ToolConfig = &genai.ToolConfig{FunctionCallingConfig: &genai.FunctionCallingConfig{
			Mode:                 genai.FunctionCallingConfigModeAny,
			AllowedFunctionNames: []string{req.ToolChoice},
		}}
	}
	return cfg, nil
}

func buildContents(msgs []provider.Message) ([]*genai.Content, error) {
	names := map[string]string{}
	position := map[string]int{} // call id -> order of the call in the conversation
	signatures := map[string][]byte{}
	for _, m := range msgs {
		for _, p := range m.Parts {
			if p.ToolCall != nil {
				names[p.ToolCall.ID] = p.ToolCall.Name
				position[p.ToolCall.ID] = len(position)
			}
			if p.Opaque != nil && p.Opaque.Provider == providerName {
				var sig opaqueSignature
				if err := json.Unmarshal(p.Opaque.Data, &sig); err == nil && sig.CallID != "" {
					signatures[sig.CallID] = sig.Signature
				}
			}
		}
	}

	var out []*genai.Content
	for _, m := range msgs {
		role := genai.RoleUser
		if m.Role == provider.RoleAssistant {
			role = genai.RoleModel
		}
		c := &genai.Content{Role: role}
		var results []*genai.Part
		resultPos := map[*genai.Part]int{}
		for _, p := range m.Parts {
			switch {
			case p.Text != "":
				c.Parts = append(c.Parts, &genai.Part{Text: p.Text})
			case p.ToolCall != nil:
				args := map[string]any{}
				if len(p.ToolCall.Args) > 0 {
					if err := json.Unmarshal(p.ToolCall.Args, &args); err != nil {
						return nil, fmt.Errorf("tool call %s has invalid arguments", p.ToolCall.Name)
					}
				}
				fc := &genai.FunctionCall{Name: p.ToolCall.Name, Args: args}
				if !isSynthetic(p.ToolCall.ID) {
					fc.ID = p.ToolCall.ID
				}
				c.Parts = append(c.Parts, &genai.Part{FunctionCall: fc, ThoughtSignature: signatures[p.ToolCall.ID]})
			case p.ToolResult != nil:
				name, ok := names[p.ToolResult.CallID]
				if !ok {
					return nil, errors.New("a tool result answers an unknown call")
				}
				key := "output"
				if p.ToolResult.IsError {
					key = "error"
				}
				fr := &genai.FunctionResponse{Name: name, Response: map[string]any{key: p.ToolResult.Content}}
				if !isSynthetic(p.ToolResult.CallID) {
					fr.ID = p.ToolResult.CallID
				}
				part := &genai.Part{FunctionResponse: fr}
				resultPos[part] = position[p.ToolResult.CallID]
				results = append(results, part)
			}
		}
		// Gemini pairs parallel responses with calls by position, so answer in the order of the calls.
		sort.SliceStable(results, func(i, j int) bool { return resultPos[results[i]] < resultPos[results[j]] })
		c.Parts = append(c.Parts, results...)
		if len(c.Parts) > 0 {
			out = append(out, c)
		}
	}
	return out, nil
}

func isSynthetic(id string) bool { return strings.HasPrefix(id, syntheticIDTag) }

type stream struct {
	ctx   context.Context
	next  func() (*genai.GenerateContentResponse, error, bool)
	stop  func()
	round int

	queue     []provider.Event
	callCount int
	sawCalls  bool
	finish    genai.FinishReason
	blocked   bool
	sentIn    int64
	sentOut   int64
	done      bool
	closed    bool
}

func (s *stream) Next() (provider.Event, error) {
	for len(s.queue) == 0 {
		if s.done {
			return provider.Event{}, io.EOF
		}
		if err := s.fill(); err != nil {
			s.done = true
			return provider.Event{}, err
		}
	}
	ev := s.queue[0]
	s.queue = s.queue[1:]
	return ev, nil
}

func (s *stream) Close() error {
	if !s.closed {
		s.closed = true
		s.stop()
	}
	return nil
}

// fill reads one chunk and queues its events; at the end of the stream it queues the final stop event.
func (s *stream) fill() error {
	resp, err, ok := s.next()
	if !ok {
		s.done = true
		return s.finishStream()
	}
	if err != nil {
		return s.convertError(err)
	}
	s.consume(resp)
	return nil
}

func (s *stream) finishStream() error {
	reason, ok := s.stopReason()
	if !ok {
		return &provider.Error{Provider: providerName, Retryable: true, Err: errors.New("the stream ended before the model finished")}
	}
	s.queue = append(s.queue, provider.Event{Kind: provider.EventStop, StopReason: reason})
	return nil
}

func (s *stream) stopReason() (provider.StopReason, bool) {
	if s.blocked {
		return provider.StopRefusal, true
	}
	switch s.finish {
	case "":
		return "", false
	case genai.FinishReasonSafety, genai.FinishReasonProhibitedContent, genai.FinishReasonBlocklist:
		return provider.StopRefusal, true
	case genai.FinishReasonMaxTokens:
		return provider.StopMaxOutput, true
	}
	if s.sawCalls {
		return provider.StopToolUse, true
	}
	return provider.StopEnd, true
}

func (s *stream) consume(resp *genai.GenerateContentResponse) {
	if resp.PromptFeedback != nil && resp.PromptFeedback.BlockReason != "" {
		s.blocked = true
	}
	for _, cand := range resp.Candidates {
		if cand == nil {
			continue
		}
		if cand.Content != nil {
			for _, part := range cand.Content.Parts {
				s.consumePart(part)
			}
		}
		if cand.FinishReason != "" && cand.FinishReason != genai.FinishReasonUnspecified {
			s.finish = cand.FinishReason
		}
	}
	if u := resp.UsageMetadata; u != nil {
		in := int64(u.PromptTokenCount) + int64(u.ToolUsePromptTokenCount)
		out := int64(u.CandidatesTokenCount) + int64(u.ThoughtsTokenCount)
		if in != s.sentIn || out != s.sentOut {
			s.queue = append(s.queue, provider.Event{Kind: provider.EventUsage, Usage: provider.Usage{In: in - s.sentIn, Out: out - s.sentOut}})
			s.sentIn, s.sentOut = in, out
		}
	}
}

func (s *stream) consumePart(part *genai.Part) {
	if part == nil {
		return
	}
	switch {
	case part.FunctionCall != nil:
		fc := part.FunctionCall
		id := fc.ID
		if id == "" {
			id = fmt.Sprintf("%s%d-%d", syntheticIDTag, s.round, s.callCount)
		}
		s.callCount++
		s.sawCalls = true
		args, err := json.Marshal(fc.Args)
		if err != nil || fc.Args == nil {
			args = []byte("{}")
		}
		if len(part.ThoughtSignature) > 0 {
			data, _ := json.Marshal(opaqueSignature{CallID: id, Signature: part.ThoughtSignature})
			s.queue = append(s.queue, provider.Event{Kind: provider.EventOpaque, Opaque: &provider.Opaque{Provider: providerName, Data: data}})
		}
		s.queue = append(s.queue, provider.Event{Kind: provider.EventToolCall, ToolCall: &provider.ToolCall{ID: id, Name: fc.Name, Args: args}})
	case part.Text != "" && !part.Thought:
		s.queue = append(s.queue, provider.Event{Kind: provider.EventTextDelta, Text: part.Text})
	}
}

// convertError keeps the status in the error text and the provider's masked reason in Detail.
func (s *stream) convertError(err error) error {
	if ctxErr := s.ctx.Err(); ctxErr != nil {
		return &provider.Error{Provider: providerName, Err: ctxErr}
	}
	var apiErr genai.APIError
	var apiErrPtr *genai.APIError
	status, message := 0, ""
	switch {
	case errors.As(err, &apiErr):
		status, message = apiErr.Code, apiErr.Message
	case errors.As(err, &apiErrPtr) && apiErrPtr != nil:
		status, message = apiErrPtr.Code, apiErrPtr.Message
	}
	if status != 0 {
		return &provider.Error{
			Provider:  providerName,
			Status:    status,
			Retryable: status == http.StatusTooManyRequests || status == http.StatusRequestTimeout || status >= 500,
			Err:       fmt.Errorf("the API answered %d %s", status, http.StatusText(status)),
			Detail:    provider.ErrorDetail(message),
		}
	}
	return &provider.Error{Provider: providerName, Retryable: true, Err: errors.New("the request or stream failed")}
}
