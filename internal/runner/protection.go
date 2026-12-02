package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// Scale-in protection keeps ECS service autoscaling from stopping a runner
// while it has legs in flight: a deploy leg runs for minutes, far longer than
// the stop timeout a stopped task gets. It does not stop a Fargate Spot
// reclaim; a leg cut short that way is released by its lease and resumed.
const (
	protectionCheck   = 5 * time.Second
	protectionExpires = 60 * time.Minute
	// protectionRefresh renews the protection well before it expires.
	protectionRefresh = 20 * time.Minute
	protectionTimeout = 5 * time.Second
)

// Protector turns the task's scale-in protection on (for expires) or off.
type Protector interface {
	SetProtection(ctx context.Context, enabled bool, expires time.Duration) error
}

// ECSProtector uses the ECS agent's task protection endpoint
// ($ECS_AGENT_URI/task-protection/v1/state).
type ECSProtector struct {
	AgentURI string
	Client   *http.Client
}

func (p ECSProtector) SetProtection(ctx context.Context, enabled bool, expires time.Duration) error {
	body := map[string]any{"ProtectionEnabled": enabled}
	if enabled {
		body["ExpiresInMinutes"] = int(expires.Minutes())
	}
	data, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("task protection: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, strings.TrimRight(p.AgentURI, "/")+"/task-protection/v1/state", bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("task protection: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	client := p.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("task protection: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("task protection: agent answered %s: %s", resp.Status, strings.TrimSpace(string(answer)))
	}
	var parsed struct {
		Failure *struct{ Reason, Detail string } `json:"failure"`
	}
	if err := json.Unmarshal(answer, &parsed); err == nil && parsed.Failure != nil {
		return fmt.Errorf("task protection: %s: %s", parsed.Failure.Reason, parsed.Failure.Detail)
	}
	return nil
}

// protection keeps the task protected while the runner is busy.
type protection struct {
	p       Protector
	check   time.Duration
	refresh time.Duration
	expires time.Duration
	log     *slog.Logger
}

// WithScaleInProtection makes the runner protect its task from scale-in while
// any leg is in flight, through p. Call it before Run.
func (r *Runner) WithScaleInProtection(p Protector) *Runner {
	r.protect = &protection{p: p, check: protectionCheck, refresh: protectionRefresh, expires: protectionExpires, log: r.log}
	r.protectNudge = make(chan struct{}, 1)
	return r
}

// nudgeProtection asks the protection loop to look at the busy count now.
func (r *Runner) nudgeProtection() {
	if r.protectNudge == nil {
		return
	}
	select {
	case r.protectNudge <- struct{}{}:
	default:
	}
}

// loop sets the protection whenever busy() changes between zero and non-zero,
// renews it every refresh while busy, and retries a failed call on the next
// check. It starts unprotected (the ECS default) and returns when ctx ends.
func (pr *protection) loop(ctx context.Context, busy func() int, nudge <-chan struct{}) {
	ticker := time.NewTicker(pr.check)
	defer ticker.Stop()
	protected := false
	var setAt time.Time
	for {
		want := busy() > 0
		if want != protected || (want && time.Since(setAt) >= pr.refresh) {
			callCtx, cancel := context.WithTimeout(ctx, protectionTimeout)
			err := pr.p.SetProtection(callCtx, want, pr.expires)
			cancel()
			if err != nil {
				if ctx.Err() == nil {
					pr.log.Warn("could not set scale-in protection", "enabled", want, "error", err.Error())
				}
			} else {
				protected, setAt = want, time.Now()
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-nudge:
		case <-ticker.C:
		}
	}
}
