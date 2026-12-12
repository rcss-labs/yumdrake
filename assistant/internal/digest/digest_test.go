package digest

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider/fake"
	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

const realAccount = "123456789012"

type providers struct {
	prov provider.Provider
	err  error
}

func (p providers) For(context.Context, string, string, map[string]string) (provider.Provider, error) {
	return p.prov, p.err
}

type failingProvider struct{}

func (failingProvider) Stream(context.Context, provider.Request) (provider.Stream, error) {
	return nil, &provider.Error{Provider: "bedrock", Status: 500, Err: errors.New("secret body sk-123")}
}

func script(events ...provider.Event) *fake.Provider {
	return fake.New(fake.Scripts{Default: [][]provider.Event{events}}, "")
}

func answer(text string, in, out int64) []provider.Event {
	return []provider.Event{
		{Kind: provider.EventTextDelta, Text: text},
		{Kind: provider.EventUsage, Usage: provider.Usage{In: in, Out: out}},
		{Kind: provider.EventStop, StopReason: provider.StopEnd},
	}
}

func policy() wire.Policy {
	return wire.Policy{
		Default: wire.LabelPolicy{Send: "bedrock_only", Redact: true},
		Labels: map[string]wire.LabelPolicy{
			"prod": {Send: "any", Redact: true},
			"dev":  {Send: "any", Redact: false},
		},
	}
}

func request(labels []string, facts string) wire.DigestRequest {
	return wire.DigestRequest{
		RequestID: "11111111-2222-4333-8444-000000000001", Provider: "bedrock", Model: "m",
		Policy: policy(), Labels: labels, Facts: facts, MaxUnits: 60000,
	}
}

func run(t *testing.T, p provider.Provider, req wire.DigestRequest) wire.DigestResult {
	t.Helper()
	res, err := (&Runner{Providers: providers{prov: p}}).Digest(context.Background(), req)
	if err != nil {
		t.Fatalf("Digest: %v", err)
	}
	return res
}

func sentText(t *testing.T, f *fake.Provider) string {
	t.Helper()
	reqs := f.Requests()
	if len(reqs) != 1 || len(reqs[0].Messages) != 1 || len(reqs[0].Messages[0].Parts) != 1 {
		t.Fatalf("want one request with one message, got %+v", reqs)
	}
	return reqs[0].Messages[0].Parts[0].Text
}

func TestDigestRedactsByLabelPolicy(t *testing.T) {
	f := script(answer("Run 7 failed in acct-1.", 100, 20)...)
	res := run(t, f, request([]string{"prod"}, "run 7 failed in account "+realAccount))
	sent := sentText(t, f)
	if strings.Contains(sent, realAccount) || !strings.Contains(sent, "acct-1") {
		t.Fatalf("the provider saw %q, want a masked account id", sent)
	}
	if res.Outcome != wire.DigestDone || res.Text != "Run 7 failed in "+realAccount+"." {
		t.Fatalf("result %+v, want the real id restored", res)
	}
}

func TestDigestDoesNotRedactAnAllowedUnredactedLabel(t *testing.T) {
	f := script(answer("ok", 1, 1)...)
	run(t, f, request([]string{"dev"}, "account "+realAccount+" key AKIAIOSFODNN7EXAMPLE"))
	sent := sentText(t, f)
	if !strings.Contains(sent, realAccount) {
		t.Fatalf("the provider saw %q, want the account id to pass", sent)
	}
	if strings.Contains(sent, "AKIAIOSFODNN7EXAMPLE") {
		t.Fatalf("the provider saw a credential: %q", sent)
	}
}

func TestDigestReportsUsage(t *testing.T) {
	res := run(t, script(answer("  A summary.\n", 700, 80)...), request([]string{"dev"}, "facts"))
	if res.Outcome != wire.DigestDone || res.Text != "A summary." || res.UnitsIn != 700 || res.UnitsOut != 80 {
		t.Fatalf("result %+v", res)
	}
}

func TestDigestRefusal(t *testing.T) {
	f := script(
		provider.Event{Kind: provider.EventTextDelta, Text: "no"},
		provider.Event{Kind: provider.EventUsage, Usage: provider.Usage{In: 5, Out: 1}},
		provider.Event{Kind: provider.EventStop, StopReason: provider.StopRefusal},
	)
	res := run(t, f, request([]string{"dev"}, "facts"))
	if res.Outcome != wire.DigestRefusal || res.Text != "" || res.UnitsIn != 5 {
		t.Fatalf("result %+v", res)
	}
}

func TestDigestOverMaxUnitsIsLimitUnits(t *testing.T) {
	req := request([]string{"dev"}, "facts")
	req.MaxUnits = 100
	res := run(t, script(answer("long", 90, 20)...), req)
	if res.Outcome != wire.DigestLimitUnits || res.Text != "" || res.UnitsIn != 90 || res.UnitsOut != 20 {
		t.Fatalf("result %+v", res)
	}
}

func TestDigestProviderErrorIsErrorOutcome(t *testing.T) {
	for name, p := range map[string]providers{
		"open":   {err: errors.New("no key sk-123")},
		"stream": {prov: failingProvider{}},
	} {
		res, err := (&Runner{Providers: p}).Digest(context.Background(), request([]string{"dev"}, "facts"))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if res.Outcome != wire.DigestError || res.Text != "" || res.Error == "" || strings.Contains(res.Error, "sk-123") {
			t.Fatalf("%s: result %+v", name, res)
		}
	}
}

func TestDigestSendsNoTools(t *testing.T) {
	f := script(answer("ok", 1, 1)...)
	req := request([]string{"dev"}, "facts")
	req.MaxUnits = 5000
	run(t, f, req)
	got := f.Requests()[0]
	if len(got.Tools) != 0 || len(got.Messages) != 1 || got.Messages[0].Role != provider.RoleUser {
		t.Fatalf("request %+v, want no tools and one user message", got)
	}
	if got.System == "" || got.MaxOutput != 1500 {
		t.Fatalf("system %d bytes, max output %d", len(got.System), got.MaxOutput)
	}
	req.MaxUnits = 900
	run(t, f, req)
	if got := f.Requests()[1].MaxOutput; got != 900 {
		t.Fatalf("max output %d, want 900", got)
	}
}

func TestDigestRefusesALabelThePolicyKeeps(t *testing.T) {
	f := script(answer("ok", 1, 1)...)
	req := request([]string{"dev", "locked"}, "facts")
	req.Policy.Labels["locked"] = wire.LabelPolicy{Send: "none"}
	_, err := (&Runner{Providers: providers{prov: f}}).Digest(context.Background(), req)
	if !errors.Is(err, ErrDataPolicy) || len(f.Requests()) != 0 {
		t.Fatalf("err %v, requests %d", err, len(f.Requests()))
	}
}
