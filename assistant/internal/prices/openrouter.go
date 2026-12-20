package prices

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

const (
	// OpenRouterURL is the public model list. It needs no key.
	OpenRouterURL         = "https://openrouter.ai/api/v1/models"
	openRouterTimeout     = 10 * time.Second
	openRouterMaxBodySize = 5 << 20
)

// vendorPrefix is the OpenRouter id prefix of each provider.
var vendorPrefix = map[string]string{"anthropic": "anthropic/", "openai": "openai/", "gemini": "google/"}

// OpenRouter reads prices from the public OpenRouter model list. URL and Client default to the public list and a
// client with a 10 second timeout. The request carries no credential and nothing that names the installation.
type OpenRouter struct {
	URL    string
	Client *http.Client
}

type openRouterModel struct {
	ID      string `json:"id"`
	Pricing struct {
		Prompt     string `json:"prompt"`
		Completion string `json:"completion"`
	} `json:"pricing"`
}

// Lookup returns one row per model, in the order asked. It never fails as a whole: a failed call is an error row for
// each model.
func (o OpenRouter) Lookup(ctx context.Context, provider string, models []string) []wire.PriceRow {
	list, err := o.list(ctx)
	rows := make([]wire.PriceRow, len(models))
	prefix := vendorPrefix[provider]
	byID := map[string]openRouterModel{}
	byName := map[string]openRouterModel{}
	for _, entry := range list {
		if strings.ContainsRune(entry.ID, ':') || !strings.HasPrefix(entry.ID, prefix) || prefix == "" {
			continue // a variant such as :batch or :free is not the model's price
		}
		byID[entry.ID] = entry
		key := Normalise(strings.TrimPrefix(entry.ID, prefix))
		if _, dup := byName[key]; !dup {
			byName[key] = entry
		}
	}
	for i, model := range models {
		row := wire.PriceRow{Model: model, Source: wire.PriceSourceOpenRouter}
		switch {
		case err != nil:
			row.Error = "the OpenRouter price list could not be read: " + err.Error()
		case prefix == "":
			row.Error = "no price source for the provider " + provider
		case strings.ContainsRune(model, ':'):
			row.Error = "a model id with a variant tag has no public price"
		default:
			entry, ok := byID[prefix+model]
			if !ok {
				entry, ok = byName[Normalise(model)]
			}
			in, out, priced := tokenPrices(entry)
			if ok && priced {
				row.In, row.Out, row.Found = in, out, true
			} else {
				row.Error = "no price found for this model"
			}
		}
		rows[i] = row
	}
	return rows
}

// tokenPrices converts OpenRouter's USD per token into USD per million tokens, and reports whether both are usable.
func tokenPrices(entry openRouterModel) (in, out float64, ok bool) {
	prompt, err1 := strconv.ParseFloat(entry.Pricing.Prompt, 64)
	completion, err2 := strconv.ParseFloat(entry.Pricing.Completion, 64)
	if err1 != nil || err2 != nil || prompt < 0 || completion < 0 {
		return 0, 0, false
	}
	round := func(perToken float64) float64 { return math.Round(perToken*1e12) / 1e6 }
	return round(prompt), round(completion), true
}

func (o OpenRouter) list(ctx context.Context) ([]openRouterModel, error) {
	target := o.URL
	if target == "" {
		target = OpenRouterURL
	}
	client := o.Client
	if client == nil {
		client = &http.Client{Timeout: openRouterTimeout}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, errors.New("cannot build the request")
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, errors.New("the request failed")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, openRouterMaxBodySize+1))
	if err != nil {
		return nil, errors.New("the answer was cut off")
	}
	if len(body) > openRouterMaxBodySize {
		return nil, errors.New("the answer is larger than 5 MB")
	}
	var parsed struct {
		Data []openRouterModel `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, errors.New("the answer is not the expected list")
	}
	return parsed.Data, nil
}
