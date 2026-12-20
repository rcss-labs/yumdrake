package prices

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/pricing"
	pricingtypes "github.com/aws/aws-sdk-go-v2/service/pricing/types"

	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

const (
	bedrockServiceCode = "AmazonBedrockFoundationModels"
	// maxPriceListPages stops a runaway NextToken; one region of Anthropic models is a few pages.
	maxPriceListPages = 100
	perMillionTokens  = "1M tokens"
)

// standardRate selects the plain input and output rows. The price list also holds cache, batch and long-context
// rows; none of them ends like this. The region prefix of the usage type (USE1, EUC1, ...) is not matched.
var standardRate = regexp.MustCompile(`_(input|output)_tokens(_global)?_standard-Units$`)

// ProductsAPI is the part of the AWS Price List client that Bedrock lookups use.
type ProductsAPI interface {
	GetProducts(ctx context.Context, in *pricing.GetProductsInput, opts ...func(*pricing.Options)) (*pricing.GetProductsOutput, error)
}

// Bedrock reads Bedrock model prices from the AWS Price List. The Price List API lives in us-east-1 (and ap-south-1),
// so API must be a client for one of them; the region asked about is only a filter.
type Bedrock struct{ API ProductsAPI }

type bedrockRate struct{ in, out float64 }

type bedrockRates struct{ global, regional map[string]*bedrockRate } // by normalised model name

func (r *bedrockRates) slot(rate string) map[string]*bedrockRate {
	if rate == wire.PriceRateGlobal {
		return r.global
	}
	return r.regional
}

// Lookup returns one row per model, in the order asked. A model whose id starts with "global." gets the global rate
// of the model and any other the regional one. It never fails as a whole: a failed call is an error row for each model.
func (b Bedrock) Lookup(ctx context.Context, region string, models []string) []wire.PriceRow {
	rates, err := b.fetch(ctx, region)
	rows := make([]wire.PriceRow, len(models))
	for i, model := range models {
		row := wire.PriceRow{Model: model, Source: wire.PriceSourceAWS}
		if err != nil {
			row.Error = "the AWS price list could not be read: " + err.Error()
			rows[i] = row
			continue
		}
		rate := wire.PriceRateRegional
		if strings.HasPrefix(model, "global.") {
			rate = wire.PriceRateGlobal
		}
		if found := rates.slot(rate)[Normalise(model)]; found != nil && found.in > 0 && found.out > 0 {
			row.In, row.Out, row.Rate, row.Found = found.in, found.out, rate, true
		} else {
			row.Error = "no price found for this model in " + region
		}
		rows[i] = row
	}
	return rows
}

func (b Bedrock) fetch(ctx context.Context, region string) (*bedrockRates, error) {
	rates := &bedrockRates{global: map[string]*bedrockRate{}, regional: map[string]*bedrockRate{}}
	input := &pricing.GetProductsInput{
		ServiceCode: aws.String(bedrockServiceCode),
		Filters: []pricingtypes.Filter{
			{Type: pricingtypes.FilterTypeTermMatch, Field: aws.String("regionCode"), Value: aws.String(region)},
			{Type: pricingtypes.FilterTypeTermMatch, Field: aws.String("provider"), Value: aws.String("Anthropic")},
		},
	}
	for page := 0; page < maxPriceListPages; page++ {
		out, err := b.API.GetProducts(ctx, input)
		if err != nil {
			return nil, err
		}
		for _, item := range out.PriceList {
			rates.add(item, region)
		}
		if out.NextToken == nil || *out.NextToken == "" {
			return rates, nil
		}
		next := *input
		next.NextToken = out.NextToken
		input = &next
	}
	return nil, fmt.Errorf("the price list has more than %d pages", maxPriceListPages)
}

// priceDocument is the part of one GetProducts item that matters.
type priceDocument struct {
	Product struct {
		Attributes map[string]string `json:"attributes"`
	} `json:"product"`
	Terms struct {
		OnDemand map[string]struct {
			PriceDimensions map[string]struct {
				Unit         string            `json:"unit"`
				PricePerUnit map[string]string `json:"pricePerUnit"`
			} `json:"priceDimensions"`
		} `json:"OnDemand"`
	} `json:"terms"`
}

// add records the item when it is a standard input or output rate of the region; anything else is skipped.
func (r *bedrockRates) add(item, region string) {
	var doc priceDocument
	if json.Unmarshal([]byte(item), &doc) != nil {
		return
	}
	attrs := doc.Product.Attributes
	if attrs["provider"] != "Anthropic" || attrs["regionCode"] != region {
		return
	}
	match := standardRate.FindStringSubmatch(attrs["usagetype"])
	if match == nil {
		return
	}
	for _, term := range doc.Terms.OnDemand {
		for _, dimension := range term.PriceDimensions {
			if dimension.Unit != perMillionTokens {
				continue
			}
			value, err := strconv.ParseFloat(dimension.PricePerUnit["USD"], 64)
			if err != nil || value <= 0 {
				continue
			}
			rate := wire.PriceRateRegional
			if match[2] != "" {
				rate = wire.PriceRateGlobal
			}
			slot := r.slot(rate)
			key := Normalise(attrs["model"])
			if slot[key] == nil {
				slot[key] = &bedrockRate{}
			}
			if match[1] == "input" {
				slot[key].in = value
			} else {
				slot[key].out = value
			}
		}
	}
}
