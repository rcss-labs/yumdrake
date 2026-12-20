package prices

import (
	"context"
	"testing"

	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

func TestFakeProviderIsFreeAndFound(t *testing.T) {
	res := (&Service{}).Prices(context.Background(), wire.PricesRequest{Provider: "fake", Models: []string{"scripted"}})
	want := wire.PriceRow{Model: "scripted", Source: wire.PriceSourceNone, Found: true}
	if len(res.Prices) != 1 || res.Prices[0] != want {
		t.Fatalf("prices = %+v, want [%+v]", res.Prices, want)
	}
}

func TestServiceRoutesBedrockAndTheOthers(t *testing.T) {
	srv := openRouterServer(t)
	s := &Service{
		Bedrock:    Bedrock{API: &fakeProducts{list: recordedList(t), pageSize: 100}},
		OpenRouter: OpenRouter{URL: srv.URL},
	}
	bedrock := s.Prices(context.Background(), wire.PricesRequest{Provider: "bedrock", Models: []string{"global.anthropic.claude-sonnet-5-5"}, ProviderConfig: map[string]string{"region": "us-east-1"}})
	if len(bedrock.Prices) != 1 || bedrock.Prices[0].Source != wire.PriceSourceAWS || bedrock.Prices[0].In != 2 {
		t.Errorf("bedrock = %+v", bedrock)
	}
	anthropic := s.Prices(context.Background(), wire.PricesRequest{Provider: "anthropic", Models: []string{"claude-sonnet-5-5", "claude-haiku-5-5"}})
	if len(anthropic.Prices) != 2 || anthropic.Prices[0].Out != 10 || anthropic.Prices[1].In != 0.5 {
		t.Errorf("anthropic = %+v", anthropic)
	}
}
