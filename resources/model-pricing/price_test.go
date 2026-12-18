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
	usage := UsageSnapshot{InputTokens: 1_000_000, CacheReadTokens: 1_000_000, OutputTokens: 1_000_000, ReasoningTokens: 1_000_000}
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
			for _, suffix := range []string{"", "-minimal", "-LOW", "-Medium", "-high", "-xHigh"} {
				cost := service.CalculateCost(model+suffix, usage)
				if !cost.HasPricing || math.Abs(cost.InputCost-tc.input) > 1e-9 || math.Abs(cost.CacheReadCost-tc.cached) > 1e-9 ||
					math.Abs(cost.OutputCost-tc.output) > 1e-9 || math.Abs(cost.ReasoningCost-tc.output) > 1e-9 {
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
