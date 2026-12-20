package assistantproxy

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// pricesCallTimeout bounds one price lookup. The assistant reads two public lists; the orchestrator waits for it
// inline when an administrator saves, so it stays short.
const pricesCallTimeout = 20 * time.Second

// Sources of a price (PriceRow.Source).
const (
	PriceSourceAWS        = "aws_price_list"
	PriceSourceOpenRouter = "openrouter"
	PriceSourceNone       = "none"   // the fake provider: nothing to pay
	PriceSourceManual     = "manual" // a price an administrator typed before prices were looked up
)

// Rates of a Bedrock price (PriceRow.Rate).
const (
	PriceRateGlobal   = "global"
	PriceRateRegional = "regional"
)

// PricesRequest is the body of POST {assistant}/v1/prices.
type PricesRequest struct {
	Provider       string            `json:"provider"`
	Models         []string          `json:"models"`
	ProviderConfig map[string]string `json:"provider_config,omitempty"`
}

// PriceRow is the price of one requested model, in US dollars per million tokens. When Found is false, In and Out
// are 0 and Error says why.
type PriceRow struct {
	Model  string  `json:"model"`
	In     float64 `json:"in"`
	Out    float64 `json:"out"`
	Source string  `json:"source"`
	Rate   string  `json:"rate"`
	Found  bool    `json:"found"`
	Error  string  `json:"error"`
}

// PricesResult is the answer of POST {assistant}/v1/prices: one row per requested model, in the order asked.
type PricesResult struct {
	Prices []PriceRow `json:"prices"`
}

// PriceLister is what the price refresh needs of the assistant service. HTTPClient implements it; callers find it
// by a type assertion, so the chat Client interface and its fakes are unchanged. An assistant that is too old to
// have the route answers ErrNotFound.
type PriceLister interface {
	Prices(ctx context.Context, req PricesRequest) (PricesResult, error)
}

var _ PriceLister = (*HTTPClient)(nil)

// Prices asks the assistant what the models cost. A status other than 200 is an error; 404 means the assistant is
// too old to know the route.
func (c *HTTPClient) Prices(ctx context.Context, req PricesRequest) (PricesResult, error) {
	out, err := c.callWithin(ctx, pricesCallTimeout, http.MethodPost, "/v1/prices", nil, req)
	if err != nil {
		return PricesResult{}, err
	}
	var res PricesResult
	if err := json.Unmarshal(out, &res); err != nil {
		return PricesResult{}, fmt.Errorf("%w: unreadable answer", ErrUnavailable)
	}
	return res, nil
}
