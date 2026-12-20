package prices

import (
	"context"

	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

// Service answers POST /v1/prices.
type Service struct {
	Bedrock    Bedrock
	OpenRouter OpenRouter
}

// Prices returns one row per requested model, in the order asked. The fake provider is free; Bedrock is read from
// the AWS Price List and every other provider from the OpenRouter list.
func (s *Service) Prices(ctx context.Context, req wire.PricesRequest) wire.PricesResult {
	switch req.Provider {
	case "fake":
		rows := make([]wire.PriceRow, len(req.Models))
		for i, model := range req.Models {
			rows[i] = wire.PriceRow{Model: model, Source: wire.PriceSourceNone, Found: true}
		}
		return wire.PricesResult{Prices: rows}
	case "bedrock":
		return wire.PricesResult{Prices: s.Bedrock.Lookup(ctx, req.ProviderConfig["region"], req.Models)}
	default:
		return wire.PricesResult{Prices: s.OpenRouter.Lookup(ctx, req.Provider, req.Models)}
	}
}
