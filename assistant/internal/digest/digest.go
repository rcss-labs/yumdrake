// Package digest runs the weekly team digest: one model call with no tools and no conversation.
package digest

import (
	"context"
	_ "embed"
	"errors"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
	"github.com/rcss-labs/yumdrake/assistant/internal/redact"
	"github.com/rcss-labs/yumdrake/assistant/internal/tools"
	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

// ErrDataPolicy means the data policy keeps a label of the request from the provider; nothing was sent.
var ErrDataPolicy = errors.New("data policy")

// Providers opens the model provider of a call; the provider registry implements it.
type Providers interface {
	For(ctx context.Context, name, model string, config map[string]string) (provider.Provider, error)
}

// Limits of one call.
const (
	callTimeout   = 2 * time.Minute
	maxOutputCap  = 1500
	errorSentence = "The provider is not available. Check its settings."
)

//go:embed prompts/weekly_digest.md
var systemPrompt string

// Runner answers digest requests.
type Runner struct {
	Providers Providers
	Log       *slog.Logger
}

// Digest runs one request. It returns ErrDataPolicy, with nothing sent, when the policy keeps a label from the
// provider; every other failure is an outcome in the result. The facts and the answer are never logged.
func (r *Runner) Digest(ctx context.Context, req wire.DigestRequest) (wire.DigestResult, error) {
	redactor := redact.New(nil)
	guard := tools.Guard{Policy: req.Policy, Provider: req.Provider, Redactor: redactor}
	for _, label := range req.Labels {
		if !guard.Allows(label) {
			return wire.DigestResult{}, ErrDataPolicy
		}
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	res := r.call(ctx, req, redactor, guard.Text(req.Facts, req.Labels...))
	r.log().Info("digest finished", "request_id", req.RequestID, "provider", req.Provider, "model", req.Model,
		"outcome", res.Outcome, "units", res.UnitsIn+res.UnitsOut)
	return res, nil
}

func (r *Runner) log() *slog.Logger {
	if r.Log != nil {
		return r.Log
	}
	return slog.New(slog.DiscardHandler)
}

func (r *Runner) call(ctx context.Context, req wire.DigestRequest, redactor redact.Redactor, facts string) wire.DigestResult {
	failed := wire.DigestResult{Outcome: wire.DigestError, Error: errorSentence}
	prov, err := r.Providers.For(ctx, req.Provider, req.Model, req.ProviderConfig)
	if err != nil {
		return failed
	}
	stream, err := prov.Stream(ctx, provider.Request{
		Model:     req.Model,
		System:    systemPrompt,
		Messages:  []provider.Message{{Role: provider.RoleUser, Parts: []provider.Part{{Text: facts}}}},
		MaxOutput: int(min(maxOutputCap, req.MaxUnits)),
	})
	if err != nil {
		return failed
	}
	defer func() { _ = stream.Close() }()

	var (
		text    strings.Builder
		usage   provider.Usage
		stopped provider.StopReason
	)
	for {
		ev, err := stream.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			failed.UnitsIn, failed.UnitsOut = usage.In, usage.Out
			return failed
		}
		switch ev.Kind {
		case provider.EventTextDelta:
			text.WriteString(ev.Text)
		case provider.EventUsage:
			usage = ev.Usage
		case provider.EventStop:
			stopped = ev.StopReason
		}
	}
	res := wire.DigestResult{UnitsIn: usage.In, UnitsOut: usage.Out}
	answer := strings.TrimSpace(redactor.Restore(text.String()))
	switch {
	case stopped == provider.StopRefusal:
		res.Outcome = wire.DigestRefusal
	case usage.In+usage.Out > req.MaxUnits:
		res.Outcome = wire.DigestLimitUnits
	case stopped == "" || answer == "":
		res.Outcome, res.Error = wire.DigestError, errorSentence
	default:
		res.Outcome, res.Text = wire.DigestDone, answer
	}
	return res
}
