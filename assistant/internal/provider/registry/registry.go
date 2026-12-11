// Package registry chooses the model provider a turn names and answers the admin's Test call.
package registry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider/anthropic"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider/bedrock"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider/gemini"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider/keys"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider/openai"
	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

const (
	fakeName       = "fake"
	openaiName     = "openai"
	geminiName     = "gemini"
	cacheTTL       = 5 * time.Minute
	testTimeout    = 20 * time.Second
	testMaxOutput  = 32
	testReplyLimit = 80
	testSystem     = "Reply with the single word: ready"
	testUser       = "ready?"
)

// Builders make the real provider for each name; tests replace them.
type Builders struct {
	Bedrock   func(ctx context.Context, region string, cfg aws.Config) (provider.Provider, error)
	Anthropic func(key string) provider.Provider
	OpenAI    func(key string) provider.Provider
	Gemini    func(ctx context.Context, key string) (provider.Provider, error)
}

// Deps is what the registry needs.
type Deps struct {
	Keys      *keys.Keys
	AWS       aws.Config
	AllowFake bool
	Fake      provider.Provider
	Build     Builders
}

// Registry picks providers by name and caches them for five minutes.
type Registry struct {
	deps Deps

	mu    sync.Mutex
	cache map[string]cachedProvider
}

type cachedProvider struct {
	p       provider.Provider
	expires time.Time
}

// New returns a Registry; nil builders get the real constructors.
func New(d Deps) *Registry {
	if d.Build.Bedrock == nil {
		d.Build.Bedrock = bedrock.New
	}
	if d.Build.Anthropic == nil {
		d.Build.Anthropic = func(key string) provider.Provider { return anthropic.New(key) }
	}
	if d.Build.OpenAI == nil {
		d.Build.OpenAI = func(key string) provider.Provider { return openai.New(key) }
	}
	if d.Build.Gemini == nil {
		d.Build.Gemini = func(ctx context.Context, key string) (provider.Provider, error) {
			return gemini.New(ctx, key, nil, "")
		}
	}
	return &Registry{deps: d, cache: map[string]cachedProvider{}}
}

// For returns the provider called name, configured for model. It implements turn.Providers.
func (r *Registry) For(ctx context.Context, name, model string, config map[string]string) (provider.Provider, error) {
	switch name {
	case bedrock.Name:
		region := config["region"]
		if region == "" {
			return nil, errors.New("bedrock needs a region in the provider configuration")
		}
		if err := bedrock.ValidateModelID(model); err != nil {
			return nil, err
		}
		return r.cached("bedrock|"+region, func() (provider.Provider, error) {
			return r.deps.Build.Bedrock(context.WithoutCancel(ctx), region, r.deps.AWS)
		})
	case anthropic.Name, openaiName, geminiName:
		secret := config["key_secret"]
		return r.cached(name+"|"+secret, func() (provider.Provider, error) {
			key, err := r.deps.Keys.Get(ctx, name, secret)
			if err != nil {
				return nil, err
			}
			switch name {
			case anthropic.Name:
				return r.deps.Build.Anthropic(key), nil
			case openaiName:
				return r.deps.Build.OpenAI(key), nil
			default:
				return r.deps.Build.Gemini(context.WithoutCancel(ctx), key)
			}
		})
	case fakeName:
		if !r.deps.AllowFake || r.deps.Fake == nil {
			return nil, errors.New("the test provider is not enabled")
		}
		return r.deps.Fake, nil
	default:
		return nil, fmt.Errorf("unknown provider %q", name)
	}
}

func (r *Registry) cached(key string, build func() (provider.Provider, error)) (provider.Provider, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	if hit, ok := r.cache[key]; ok && now.Before(hit.expires) {
		return hit.p, nil
	}
	p, err := build()
	if err != nil {
		return nil, err
	}
	r.cache[key] = cachedProvider{p: p, expires: now.Add(cacheTTL)}
	return p, nil
}

// Test asks the named provider for one word and reports whether it answered. It implements server.Tester.
func (r *Registry) Test(ctx context.Context, req wire.TestRequest) wire.TestResult {
	ctx, cancel := context.WithTimeout(ctx, testTimeout)
	defer cancel()
	word := providerWord(req.Provider)
	fail := func(status int) wire.TestResult {
		msg := word + " did not answer"
		if status > 0 {
			msg += fmt.Sprintf(" (HTTP %d)", status)
		}
		return wire.TestResult{Error: msg}
	}

	p, err := r.For(ctx, req.Provider, req.Model, req.Config)
	if err != nil {
		return fail(statusOf(err))
	}
	s, err := p.Stream(ctx, provider.Request{
		Model:     req.Model,
		System:    testSystem,
		Messages:  []provider.Message{{Role: provider.RoleUser, Parts: []provider.Part{{Text: testUser}}}},
		MaxOutput: testMaxOutput,
	})
	if err != nil {
		return fail(statusOf(err))
	}
	defer func() { _ = s.Close() }()

	var text strings.Builder
	var stop provider.StopReason
	for {
		ev, err := s.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fail(statusOf(err))
		}
		switch ev.Kind {
		case provider.EventTextDelta:
			text.WriteString(ev.Text)
		case provider.EventStop:
			stop = ev.StopReason
		}
	}
	if text.Len() == 0 || stop == provider.StopRefusal {
		return fail(0)
	}
	reply := []rune(text.String())
	if len(reply) > testReplyLimit {
		reply = reply[:testReplyLimit]
	}
	return wire.TestResult{OK: true, Reply: string(reply)}
}

func statusOf(err error) int {
	var pe *provider.Error
	if errors.As(err, &pe) {
		return pe.Status
	}
	return 0
}

func providerWord(name string) string {
	switch name {
	case anthropic.Name:
		return "Anthropic"
	case openaiName:
		return "OpenAI"
	case geminiName:
		return "Gemini"
	case bedrock.Name:
		return "Bedrock"
	case fakeName:
		return "Fake"
	default:
		return "Provider"
	}
}
