package modeltrace

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"testing"
)

func TestLoadBankAndMultiFamilyModels(t *testing.T) {
	bank, err := LoadBank()
	if err != nil {
		t.Fatalf("LoadBank failed: %v", err)
	}
	if len(bank.Models) < 80 {
		t.Fatalf("expected >= 80 enrolled models, got %d", len(bank.Models))
	}

	mustSupport := []string{
		// GPT 6.1 / 6.2 / 6.3 + aliases
		"gpt-6.1-sol",
		"gpt-6.1-terra",
		"gpt-6.2-sol",
		"gpt-6.2-astra",
		"gpt-6.3-astra",
		"gpt-6-astra",
		"openai/gpt-6.3-astra",
		// Gemini family
		"gemini-2.5-pro",
		"gemini-3.1-pro-preview",
		"gemini-3.5-flash",
		"gemini-3.5-flash-lite",
		"gemini-3.6-flash",
		"gemini-3.7-flash",
		"gemini-3.8-flash",
		"gemini-4-carbon",
		"gemini-4-argon",
		"gemini-4-hydrogen",
		"gemini-4-neon",
		// Claude hyphen & dot styles
		"claude-opus-5-5",
		"claude-opus-5.5",
		"claude-sonnet-5-5",
		"claude-haiku-5-5",
		"claude-haiku-4-5-20251001",
		"claude-fable-5-2",
		// DeepSeek / Qwen / Grok / GLM / Kimi
		"deepseek-v4.1-flash-1214",
		"deepseek-v3.2",
		"qwen4-max",
		"grok-4.7",
		"glm-5.4",
		"kimi-k3.1-pro",
	}
	for _, m := range mustSupport {
		if !bank.ContainsModel(m) {
			t.Errorf("expected ContainsModel(%q) == true", m)
		}
	}

	// Verify gpt-6.1-sol matches canonical gpt-6-astra
	if !bank.MatchesModel("gpt-6-astra", "gpt-6.1-sol") {
		t.Error("expected gpt-6-astra top prediction to match expected gpt-6.1-sol")
	}
	if !bank.MatchesModel("claude-opus-5.5", "claude-opus-5-5") {
		t.Error("expected claude-opus-5.5 top prediction to match expected claude-opus-5-5")
	}
	if bank.ContainsModel("gpt-4o-mini") {
		t.Error("unexpected ContainsModel(gpt-4o-mini) == true")
	}
}

func TestGenerateChallenges(t *testing.T) {
	ch := GenerateChallenges(5)
	if len(ch) != 5 {
		t.Fatalf("expected 5 challenges, got %d", len(ch))
	}
	seenCounts := map[int]bool{}
	for _, c := range ch {
		if c.ExpectedCount < 292 || c.ExpectedCount > 332 {
			t.Fatalf("unexpected ExpectedCount: %d", c.ExpectedCount)
		}
		if c.Prompt == "" {
			t.Fatal("empty challenge prompt")
		}
		seenCounts[c.ExpectedCount] = true
	}
	if len(seenCounts) != 5 {
		t.Fatalf("expected 5 distinct lengths, got %d", len(seenCounts))
	}
}

func TestDubiasConformanceSamples(t *testing.T) {
	raw, err := os.ReadFile("testdata/conformance_samples.json")
	if err != nil {
		t.Fatalf("read conformance_samples.json: %v", err)
	}
	var cases []struct {
		Name                string   `json:"name"`
		Outputs             []Output `json:"outputs"`
		ExpectedDecision    string   `json:"expected_decision"`
		ExpectedPrediction  string   `json:"expected_prediction"`
		ExpectedProbability *float64 `json:"expected_probability"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatalf("unmarshal conformance_samples.json: %v", err)
	}

	bank, err := LoadBank()
	if err != nil {
		t.Fatalf("LoadBank: %v", err)
	}

	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			res, err := Analyze(tc.Outputs, "", bank)
			switch tc.ExpectedDecision {
			case "unscorable":
				if !errors.Is(err, ErrInsufficientValidNumbers) {
					t.Fatalf("expected ErrInsufficientValidNumbers, got res=%+v err=%v", res, err)
				}
			case "not_model":
				if !errors.Is(err, ErrNotModelSequence) {
					t.Fatalf("expected ErrNotModelSequence, got res=%+v err=%v", res, err)
				}
			case "scored", "partial":
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if res.Decision != tc.ExpectedDecision {
					t.Fatalf("decision = %q, want %q", res.Decision, tc.ExpectedDecision)
				}
				if res.TopModel != tc.ExpectedPrediction {
					t.Fatalf("TopModel = %q, want %q", res.TopModel, tc.ExpectedPrediction)
				}
				if tc.ExpectedProbability != nil {
					diff := math.Abs(res.Probability - *tc.ExpectedProbability)
					if diff > 1e-7 {
						t.Fatalf("Probability = %.12f, want %.12f (diff=%g)", res.Probability, *tc.ExpectedProbability, diff)
					}
				}
			default:
				t.Fatalf("unknown expected_decision %q", tc.ExpectedDecision)
			}
		})
	}
}
