// Package fake provides a scripted provider for tests and the demo. It makes no network call.
package fake

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
)

// Script is the events to replay for requests whose last user text contains Match.
type Script struct {
	Match string             `json:"match"`
	Calls [][]provider.Event `json:"calls"`
}

// Scripts holds the named scripts and the fallback used when none matches.
type Scripts struct {
	Scripts []Script           `json:"scripts"`
	Default [][]provider.Event `json:"default"`
}

// Provider replays scripted events and records every request it receives.
type Provider struct {
	scripts    Scripts
	recordPath string

	mu       sync.Mutex
	requests []provider.Request
}

// New returns a provider that replays scripts. When recordPath is set, every request is also appended to it as one JSON line.
func New(s Scripts, recordPath string) *Provider {
	return &Provider{scripts: s, recordPath: recordPath}
}

// LoadScripts reads a Scripts document from a JSON file.
func LoadScripts(path string) (Scripts, error) {
	data, err := os.ReadFile(path) //nolint:gosec // the operator's own scripts file
	if err != nil {
		return Scripts{}, fmt.Errorf("read fake scripts: %w", err)
	}
	var s Scripts
	if err := json.Unmarshal(data, &s); err != nil {
		return Scripts{}, fmt.Errorf("parse fake scripts %s: %w", path, err)
	}
	return s, nil
}

// Requests returns every request received so far, in order.
func (p *Provider) Requests() []provider.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]provider.Request(nil), p.requests...)
}

// Stream replays the events of the next scripted call for the request.
func (p *Provider) Stream(_ context.Context, req provider.Request) (provider.Stream, error) {
	if err := p.record(req); err != nil {
		return nil, err
	}
	calls := p.scripts.Default
	text := lastUserText(req)
	for _, s := range p.scripts.Scripts {
		if strings.Contains(text, s.Match) {
			calls = s.Calls
			break
		}
	}
	index := assistantTurns(req)
	if index >= len(calls) {
		return &stream{events: missingCall()}, nil
	}
	return &stream{events: calls[index]}, nil
}

func (p *Provider) record(req provider.Request) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests = append(p.requests, req)
	if p.recordPath == "" {
		return nil
	}
	line, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("encode fake request: %w", err)
	}
	f, err := os.OpenFile(p.recordPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open fake record file: %w", err)
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		_ = f.Close()
		return fmt.Errorf("write fake record file: %w", err)
	}
	return f.Close()
}

func lastUserText(req provider.Request) string {
	for i := len(req.Messages) - 1; i >= 0; i-- {
		msg := req.Messages[i]
		if msg.Role != provider.RoleUser {
			continue
		}
		for _, part := range msg.Parts {
			if part.Text != "" {
				return part.Text
			}
		}
	}
	return ""
}

func assistantTurns(req provider.Request) int {
	n := 0
	for _, msg := range req.Messages {
		if msg.Role == provider.RoleAssistant {
			n++
		}
	}
	return n
}

func missingCall() []provider.Event {
	return []provider.Event{
		{Kind: provider.EventTextDelta, Text: "(fake provider: no script for this call)"},
		{Kind: provider.EventUsage, Usage: provider.Usage{In: 1, Out: 1}},
		{Kind: provider.EventStop, StopReason: provider.StopEnd},
	}
}

type stream struct {
	events []provider.Event
	next   int
}

func (s *stream) Next() (provider.Event, error) {
	if s.next >= len(s.events) {
		return provider.Event{}, io.EOF
	}
	ev := s.events[s.next]
	s.next++
	return ev, nil
}

func (s *stream) Close() error { return nil }
