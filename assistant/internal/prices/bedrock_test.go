package prices

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/pricing"
	pricingtypes "github.com/aws/aws-sdk-go-v2/service/pricing/types"

	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

// fakeProducts serves the recorded price list in pages of pageSize, and remembers what it was asked.
type fakeProducts struct {
	list     []string
	pageSize int
	calls    []*pricing.GetProductsInput
	err      error
}

func (f *fakeProducts) GetProducts(_ context.Context, in *pricing.GetProductsInput, _ ...func(*pricing.Options)) (*pricing.GetProductsOutput, error) {
	f.calls = append(f.calls, in)
	if f.err != nil {
		return nil, f.err
	}
	start := 0
	if in.NextToken != nil {
		for i, item := range f.list {
			if item == *in.NextToken {
				start = i
			}
		}
	}
	end := min(start+f.pageSize, len(f.list))
	out := &pricing.GetProductsOutput{PriceList: f.list[start:end]}
	if end < len(f.list) {
		token := f.list[end]
		out.NextToken = &token
	}
	return out, nil
}

// recordedList is a trimmed copy of the public AmazonBedrockFoundationModels price list, one JSON document per
// product as GetProducts returns it: Claude Sonnet 5.5 in us-east-1 and eu-central-1, Claude Haiku 5.5 (with its
// long-context rows) and Claude Sonnet 5 in us-east-1.
func recordedList(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile("testdata/bedrock_products.json")
	if err != nil {
		t.Fatal(err)
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatal(err)
	}
	list := make([]string, len(items))
	for i, item := range items {
		list[i] = string(item)
	}
	return list
}

func bedrockLookup(t *testing.T, region string, models ...string) []wire.PriceRow {
	t.Helper()
	return Bedrock{API: &fakeProducts{list: recordedList(t), pageSize: 7}}.Lookup(context.Background(), region, models)
}

func TestBedrockGlobalProfileGetsTheGlobalRate(t *testing.T) {
	rows := bedrockLookup(t, "us-east-1", "global.anthropic.claude-sonnet-5-5")
	want := wire.PriceRow{Model: "global.anthropic.claude-sonnet-5-5", In: 2, Out: 10, Source: wire.PriceSourceAWS, Rate: wire.PriceRateGlobal, Found: true}
	if len(rows) != 1 || rows[0] != want {
		t.Fatalf("rows = %+v, want [%+v]", rows, want)
	}
}

func TestBedrockPlainModelGetsTheRegionalRate(t *testing.T) {
	rows := bedrockLookup(t, "us-east-1", "anthropic.claude-sonnet-5-5")
	want := wire.PriceRow{Model: "anthropic.claude-sonnet-5-5", In: 2.2, Out: 11, Source: wire.PriceSourceAWS, Rate: wire.PriceRateRegional, Found: true}
	if len(rows) != 1 || rows[0] != want {
		t.Fatalf("rows = %+v, want [%+v]", rows, want)
	}
}

func TestBedrockIdWithDateAndVersionSuffixesStillMatches(t *testing.T) {
	rows := bedrockLookup(t, "eu-central-1", "global.anthropic.claude-sonnet-5-5-20261001-v1:0")
	if len(rows) != 1 || !rows[0].Found || rows[0].In != 2 || rows[0].Out != 10 {
		t.Fatalf("rows = %+v, want the global 2 / 10 of Sonnet 5.5 in eu-central-1", rows)
	}
}

func TestBedrockNeverPicksALongContextRow(t *testing.T) {
	rows := bedrockLookup(t, "us-east-1", "anthropic.claude-haiku-5-5", "global.anthropic.claude-haiku-5-5")
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want two", rows)
	}
	for _, row := range rows {
		if !row.Found {
			t.Fatalf("haiku was not found: %+v", row)
		}
	}
	standard := standardRates(t, "Claude Haiku 5.5", "us-east-1")
	// The long-context rows of Haiku 5.5 are priced differently; only the standard ones are the answer.
	for _, row := range rows {
		if got := [2]float64{row.In, row.Out}; got != standard[row.Rate] {
			t.Errorf("%s %s = %v, want the standard rate %v", row.Model, row.Rate, got, standard[row.Rate])
		}
	}
}

// standardRates reads the standard-tier (not long-context, not cache) input and output rate of a model straight from
// the recorded list, by rate name, so the test does not repeat the implementation's selection.
func standardRates(t *testing.T, model, region string) map[string][2]float64 {
	t.Helper()
	type document struct {
		Product struct {
			Attributes map[string]string `json:"attributes"`
		} `json:"product"`
		Terms struct {
			OnDemand map[string]struct {
				PriceDimensions map[string]struct {
					PricePerUnit map[string]string `json:"pricePerUnit"`
				} `json:"priceDimensions"`
			} `json:"OnDemand"`
		} `json:"terms"`
	}
	out := map[string][2]float64{}
	for _, raw := range recordedList(t) {
		var doc document
		if err := json.Unmarshal([]byte(raw), &doc); err != nil {
			t.Fatal(err)
		}
		attrs := doc.Product.Attributes
		if attrs["model"] != model || attrs["regionCode"] != region {
			continue
		}
		usage := attrs["usagetype"]
		var rate, kind string
		switch {
		case hasSuffix(usage, "_input_tokens_global_standard-Units"):
			rate, kind = wire.PriceRateGlobal, "in"
		case hasSuffix(usage, "_output_tokens_global_standard-Units"):
			rate, kind = wire.PriceRateGlobal, "out"
		case hasSuffix(usage, "_input_tokens_standard-Units"):
			rate, kind = wire.PriceRateRegional, "in"
		case hasSuffix(usage, "_output_tokens_standard-Units"):
			rate, kind = wire.PriceRateRegional, "out"
		default:
			continue
		}
		for _, term := range doc.Terms.OnDemand {
			for _, dim := range term.PriceDimensions {
				var value float64
				if err := json.Unmarshal([]byte(dim.PricePerUnit["USD"]), &value); err != nil {
					t.Fatal(err)
				}
				pair := out[rate]
				if kind == "in" {
					pair[0] = value
				} else {
					pair[1] = value
				}
				out[rate] = pair
			}
		}
	}
	return out
}

func hasSuffix(s, suffix string) bool {
	return len(s) >= len(suffix) && s[len(s)-len(suffix):] == suffix
}

func TestBedrockUnknownModelIsNotFound(t *testing.T) {
	rows := bedrockLookup(t, "us-east-1", "anthropic.claude-nothing-9")
	if len(rows) != 1 || rows[0].Found || rows[0].Error == "" || rows[0].Model != "anthropic.claude-nothing-9" {
		t.Fatalf("rows = %+v, want one row with found false and an error", rows)
	}
}

func TestBedrockSonnet5IsNotSonnet55(t *testing.T) {
	rows := bedrockLookup(t, "us-east-1", "global.anthropic.claude-sonnet-5")
	if len(rows) != 1 || !rows[0].Found {
		t.Fatalf("rows = %+v, want Sonnet 5 found", rows)
	}
	other := bedrockLookup(t, "us-east-1", "global.anthropic.claude-sonnet-5-5")
	if rows[0].In == other[0].In && rows[0].Out == other[0].Out && rows[0].Model == other[0].Model {
		t.Fatal("two models gave the same row")
	}
}

func TestBedrockAsksForThisRegionAndAnthropicAndFollowsPages(t *testing.T) {
	api := &fakeProducts{list: recordedList(t), pageSize: 5}
	Bedrock{API: api}.Lookup(context.Background(), "eu-central-1", []string{"anthropic.claude-sonnet-5-5"})
	if len(api.calls) < 2 {
		t.Fatalf("only %d page asked for; the list has several", len(api.calls))
	}
	first := api.calls[0]
	if got := str(first.ServiceCode); got != "AmazonBedrockFoundationModels" {
		t.Errorf("service code = %q", got)
	}
	filters := map[string]string{}
	for _, f := range first.Filters {
		if f.Type != pricingtypes.FilterTypeTermMatch {
			t.Errorf("filter %s is %v, want TERM_MATCH", str(f.Field), f.Type)
		}
		filters[str(f.Field)] = str(f.Value)
	}
	if filters["regionCode"] != "eu-central-1" || filters["provider"] != "Anthropic" {
		t.Errorf("filters = %v, want regionCode eu-central-1 and provider Anthropic", filters)
	}
}

func str(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func TestBedrockAPIErrorGivesAnErrorRowForEachModelAndNoPanic(t *testing.T) {
	api := &fakeProducts{err: errors.New("AccessDeniedException: not authorized to perform pricing:GetProducts")}
	rows := Bedrock{API: api}.Lookup(context.Background(), "us-east-1", []string{"anthropic.claude-sonnet-5-5", "global.anthropic.claude-haiku-5-5"})
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want two", rows)
	}
	for _, row := range rows {
		if row.Found || row.Error == "" {
			t.Errorf("row %+v, want found false with an error", row)
		}
	}
}
