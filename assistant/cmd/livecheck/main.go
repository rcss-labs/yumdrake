// Command livecheck calls each named model provider once with a streamed echo tool call and reports whether
// the call streamed a tool call and usage. It is a manual check against real providers and never runs in CI.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider/bedrock"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider/keys"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider/registry"
)

const usage = `usage: livecheck   (manual only; never run in CI; calls real providers and costs tokens)
Calls each named provider once with a streamed echo tool call.
Environment:
  LIVECHECK_PROVIDERS                    comma list: bedrock, anthropic, openai, gemini
  LIVECHECK_<PROVIDER>_MODEL             model id for each named provider
  LIVECHECK_BEDROCK_REGION               region for bedrock (default AWS credential chain)
  YUMDRAKE_ASSISTANT_<PROVIDER>_API_KEY  key for anthropic, openai, gemini
Prints one line per provider: provider model ok|failed units_in units_out
Exit: 0 all ok, 1 any failed, 2 usage error.`

const (
	callTimeout = 90 * time.Second
	keyPrefix   = "yumdrake-assistant/"
	echoTool    = "echo"
	echoPrompt  = "Call the echo tool once with the text \"livecheck\". Do not answer in plain text."
	echoSystem  = "You are a connectivity check. Use the tool you are given."
)

var echoSchema = json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}},"required":["text"],"additionalProperties":false}`)

type target struct {
	name   string
	model  string
	config map[string]string
}

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Getenv, os.Stdout, os.Stderr, registry.Builders{}))
}

func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer, build registry.Builders) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		_, _ = fmt.Fprintln(stdout, usage)
		return 0
	}
	if len(args) != 0 {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	targets, err := parseTargets(getenv)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "livecheck: %v\n\n%s\n", err, usage)
		return 2
	}

	var awsCfg aws.Config
	if hasProvider(targets, bedrock.Name) {
		awsCfg, err = config.LoadDefaultConfig(ctx, config.WithRegion(getenv("LIVECHECK_BEDROCK_REGION")))
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "livecheck: could not load the AWS configuration")
			return 1
		}
	}
	reg := registry.New(registry.Deps{
		Keys:  keys.New(nil, keyPrefix, keyEnv(getenv), time.Now),
		AWS:   awsCfg,
		Build: build,
	})

	failed := false
	for _, t := range targets {
		usage, reason := callOnce(ctx, reg, t)
		status := "ok"
		if reason != "" {
			status = "failed"
			failed = true
			_, _ = fmt.Fprintf(stderr, "livecheck: %s: %s\n", t.name, reason)
		}
		_, _ = fmt.Fprintf(stdout, "%s %s %s %d %d\n", t.name, t.model, status, usage.In, usage.Out)
	}
	if failed {
		return 1
	}
	return 0
}

func parseTargets(getenv func(string) string) ([]target, error) {
	var names []string
	for _, raw := range strings.Split(getenv("LIVECHECK_PROVIDERS"), ",") {
		if name := strings.TrimSpace(raw); name != "" {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil, errors.New("LIVECHECK_PROVIDERS names no provider")
	}

	var targets []target
	for _, name := range names {
		upper := strings.ToUpper(name)
		model := getenv("LIVECHECK_" + upper + "_MODEL")
		if model == "" {
			return nil, fmt.Errorf("LIVECHECK_%s_MODEL is not set", upper)
		}
		t := target{name: name, model: model, config: map[string]string{}}
		switch name {
		case bedrock.Name:
			region := getenv("LIVECHECK_BEDROCK_REGION")
			if region == "" {
				return nil, errors.New("LIVECHECK_BEDROCK_REGION is not set")
			}
			if err := bedrock.ValidateModelID(model); err != nil {
				return nil, fmt.Errorf("LIVECHECK_%s_MODEL: %w", upper, err)
			}
			t.config["region"] = region
		case "anthropic", "openai", "gemini":
			if getenv("YUMDRAKE_ASSISTANT_"+upper+"_API_KEY") == "" {
				return nil, fmt.Errorf("YUMDRAKE_ASSISTANT_%s_API_KEY is not set", upper)
			}
		default:
			return nil, fmt.Errorf("unknown provider %q (want bedrock, anthropic, openai or gemini)", name)
		}
		targets = append(targets, t)
	}
	return targets, nil
}

func keyEnv(getenv func(string) string) map[string]string {
	env := map[string]string{}
	for _, name := range []string{"anthropic", "openai", "gemini"} {
		if key := getenv("YUMDRAKE_ASSISTANT_" + strings.ToUpper(name) + "_API_KEY"); key != "" {
			env[name] = key
		}
	}
	return env
}

func hasProvider(targets []target, name string) bool {
	for _, t := range targets {
		if t.name == name {
			return true
		}
	}
	return false
}

// callOnce streams one echo tool call. It returns the usage seen and a fixed reason when the check failed;
// reasons never carry a response body or a key.
func callOnce(ctx context.Context, reg *registry.Registry, t target) (provider.Usage, string) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	p, err := reg.For(ctx, t.name, t.model, t.config)
	if err != nil {
		return provider.Usage{}, "setup failed"
	}
	s, err := p.Stream(ctx, provider.Request{
		Model:     t.model,
		System:    echoSystem,
		Messages:  []provider.Message{{Role: provider.RoleUser, Parts: []provider.Part{{Text: echoPrompt}}}},
		Tools:     []provider.ToolDef{{Name: echoTool, Description: "Returns the text it is given.", Schema: echoSchema}},
		MaxOutput: 256,
	})
	if err != nil {
		return provider.Usage{}, callFailure(err)
	}
	defer func() { _ = s.Close() }()

	var usage provider.Usage
	calledEcho := false
	for {
		ev, err := s.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return usage, callFailure(err)
		}
		switch ev.Kind {
		case provider.EventUsage:
			usage.In += ev.Usage.In
			usage.Out += ev.Usage.Out
		case provider.EventToolCall:
			calledEcho = calledEcho || isEchoCall(ev.ToolCall)
		}
	}
	if !calledEcho {
		return usage, "no echo tool call streamed"
	}
	if usage.In+usage.Out == 0 {
		return usage, "no usage reported"
	}
	return usage, ""
}

func isEchoCall(call *provider.ToolCall) bool {
	if call == nil || call.Name != echoTool {
		return false
	}
	var args struct {
		Text string `json:"text"`
	}
	return json.Unmarshal(call.Args, &args) == nil && args.Text != ""
}

func callFailure(err error) string {
	var pe *provider.Error
	if errors.As(err, &pe) && pe.Status > 0 {
		return fmt.Sprintf("call failed (HTTP %d)", pe.Status)
	}
	return "call failed"
}
