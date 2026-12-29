package modelpricing

import (
	"math"
	"testing"
)

func TestSupplementalAstraPriceAndMissingModel(t *testing.T) {
	service, err := NewService()
	if err != nil {
		t.Fatal(err)
	}
	cost := service.CalculateCost("gpt-6-astra", UsageSnapshot{InputTokens: 200000, CacheReadTokens: 800000, OutputTokens: 60000, ReasoningTokens: 40000})
	if !cost.HasPricing || math.Abs(cost.TotalCost-7.8) > 1e-9 {
		t.Fatalf("bad Astra price: %+v", cost)
	}
	for _, name := range []string{"unknown-model", "gpt-6-astra-made-up", "claude-unknown[1m]"} {
		cost = service.CalculateCost(name, UsageSnapshot{InputTokens: 1000000})
		if cost.HasPricing || cost.TotalCost != 0 {
			t.Fatalf("unknown %s accidentally matched: %+v", name, cost)
		}
	}
}

func TestGPT6FamilyPricingAndReasoningSuffixes(t *testing.T) {
	service, err := NewService()
	if err != nil {
		t.Fatal(err)
	}
	// Use 100k + 100k = 200k total input (below 272k long-context cliff) to verify base 1M rates.
	usage := UsageSnapshot{InputTokens: 100_000, CacheReadTokens: 100_000, OutputTokens: 100_000, ReasoningTokens: 100_000}
	for _, tc := range []struct {
		models                []string
		input, cached, output float64
	}{
		{[]string{"gpt-6-luna", "gpt-6.1-luna"}, 1, 0.1, 6},
		{[]string{"gpt-6-terra", "gpt-6.1-terra"}, 2.5, 0.25, 15},
		{[]string{"gpt-6-sol", "gpt-6.1-sol", "gpt-6.2-sol"}, 5, 0.5, 30},
		{[]string{"gpt-6.2-astra", "gpt-6.3-astra"}, 10, 1, 50},
	} {
		for _, model := range tc.models {
			for _, suffix := range []string{"", "-minimal", "-LOW", "-Medium", "-high", "-xHigh", "-max", "-ULTRA"} {
				cost := service.CalculateCost(model+suffix, usage)
				if !cost.HasPricing || math.Abs(cost.InputCost*10-tc.input) > 1e-9 || math.Abs(cost.CacheReadCost*10-tc.cached) > 1e-9 ||
					math.Abs(cost.OutputCost*10-tc.output) > 1e-9 || math.Abs(cost.ReasoningCost*10-tc.output) > 1e-9 {
					t.Errorf("%s%s: unexpected price %+v", model, suffix, cost)
				}
			}
		}
	}
	for _, model := range []string{"accounting-unknown-model", "accounting-unknown-model-high", "gpt-6.3-astra-high-low", "gpt-6.3-astra-higher", "gpt-6.1-sol-high-extra", "other-gpt-6.1-sol-low"} {
		if cost := service.CalculateCost(model, usage); cost.HasPricing || cost.TotalCost != 0 {
			t.Errorf("%q should be unpriced: %+v", model, cost)
		}
	}
}

func TestOpenAI272kLongContextCliffAndSupplementalModels(t *testing.T) {
	service, err := NewService()
	if err != nil {
		t.Fatal(err)
	}
	// Exactly at 272,000 total input tokens -> standard 1x rates ($10/M input, $1/M cache, $50/M output)
	atThreshold := service.CalculateCost("gpt-6.3-astra", UsageSnapshot{
		InputTokens: 72_000, CacheReadTokens: 200_000, OutputTokens: 10_000, ReasoningTokens: 10_000,
	})
	wantBase := 0.072*10 + 0.2*1 + 0.02*50
	if atThreshold.IsLongContext || math.Abs(atThreshold.TotalCost-wantBase) > 1e-9 {
		t.Fatalf("at 272k should not trigger cliff: got=%+v want=%f", atThreshold, wantBase)
	}

	// At 272,001 total input tokens -> 2x input & cache_read ($20/M, $2/M), 1.5x output & reasoning ($75/M)
	aboveThreshold := service.CalculateCost("gpt-6.3-astra", UsageSnapshot{
		InputTokens: 72_001, CacheReadTokens: 200_000, OutputTokens: 10_000, ReasoningTokens: 10_000,
	})
	wantCliff := 0.072001*20 + 0.2*2 + 0.02*75
	if !aboveThreshold.IsLongContext || math.Abs(aboveThreshold.TotalCost-wantCliff) > 1e-9 {
		t.Fatalf("above 272k should trigger 2x/1.5x cliff: got=%+v want=%f", aboveThreshold, wantCliff)
	}

	// Supplemental non-OpenAI & mini models previously seen unpriced in production
	for _, model := range []string{
		"deepseek-v4.1-flash-1214",
		"deepseek-v4.1-flash",
		"deepseek-ai/DeepSeek-V4-Flash",
		"deepseek-flash",
		"kimi-k3",
		"gemini-3.8-flash",
		"grok-4.6",
		"gpt-5.4-mini",
		"gpt-5-mini",
		"gpt-4o-mini",
	} {
		c := service.CalculateCost(model, UsageSnapshot{InputTokens: 100_000, OutputTokens: 10_000})
		if !c.HasPricing || c.TotalCost <= 0 {
			t.Errorf("expected %s to have valid pricing, got %+v", model, c)
		}
	}
}
