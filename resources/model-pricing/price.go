package modelpricing

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
)

//go:embed model_prices_and_context_window.json
var pricingFile []byte

// openai_model_prices.json supplements the bundled LiteLLM snapshot with the
// newer OpenAI/Codex aliases published by EasyCLIProxyAPI. Keeping the data in
// the binary makes quota enforcement independent of network availability.
//
//go:embed openai_model_prices.json
var openAIPriceFile []byte

var (
	defaultOnce    sync.Once
	defaultService *Service
	defaultErr     error
	openAIOnce     sync.Once
	openAIPrices   []KnownModelPrice
	openAIErr      error
	nameReplacer   = strings.NewReplacer("-", "", "_", "", ".", "", ":", "", "/", "", " ", "")
)

// Service 提供模型价格相关的计算能力。
type Service struct {
	pricingMap   map[string]*PricingEntry
	normalized   map[string]string
	ephemeral1h  map[string]float64
	longContexts map[string]LongContextPricing
}

// PricingEntry 映射 JSON 内的字段。
type PricingEntry struct {
	InputCostPerToken                   float64 `json:"input_cost_per_token"`
	OutputCostPerToken                  float64 `json:"output_cost_per_token"`
	OutputCostPerReasoningToken         float64 `json:"output_cost_per_reasoning_token"`
	CacheCreationInputTokenCost         float64 `json:"cache_creation_input_token_cost"`
	CacheCreationInputTokenCostAbove1Hr float64 `json:"cache_creation_input_token_cost_above_1hr"`
	CacheCreationInputTokenCostAbove200 float64 `json:"cache_creation_input_token_cost_above_200k_tokens"`
	CacheReadInputTokenCost             float64 `json:"cache_read_input_token_cost"`
	InputCostPerTokenAbove200k          float64 `json:"input_cost_per_token_above_200k_tokens"`
	InputCostPerTokenAbove128k          float64 `json:"input_cost_per_token_above_128k_tokens"`
	OutputCostPerTokenAbove200k         float64 `json:"output_cost_per_token_above_200k_tokens"`
	LongContextThreshold                int     `json:"long_context_threshold,omitempty"`
	LongContextInputMultiplier          float64 `json:"long_context_input_multiplier,omitempty"`
	LongContextOutputMultiplier         float64 `json:"long_context_output_multiplier,omitempty"`
	LiteLLMProvider                     string  `json:"litellm_provider"`
	Mode                                string  `json:"mode"`
}

// KnownModelPrice is a bundled OpenAI model price expressed in USD per one
// million tokens. Decimal strings avoid introducing floating-point values at
// the quota accounting boundary.
type KnownModelPrice struct {
	Model                       string
	Input                       string
	CachedInput                 string
	Output                      string
	ReasoningOutput             string
	LongContextThreshold        int
	LongContextInputMultiplier  float64
	LongContextOutputMultiplier float64
}

type bundledOpenAIPrice struct {
	Input                       string  `json:"input"`
	CachedInput                 string  `json:"cachedInput"`
	Output                      string  `json:"output"`
	ReasoningOutput             string  `json:"reasoningOutput"`
	LongContextThreshold        int     `json:"longContextThreshold,omitempty"`
	LongContextInputMultiplier  float64 `json:"longContextInputMultiplier,omitempty"`
	LongContextOutputMultiplier float64 `json:"longContextOutputMultiplier,omitempty"`
}

type bundledOpenAIPriceFile struct {
	Models map[string]bundledOpenAIPrice `json:"models"`
}

// KnownOpenAIModelPrices returns all OpenAI chat/response prices known by the
// local LiteLLM snapshot, overlaid with the newer bundled Codex price source.
func KnownOpenAIModelPrices() ([]KnownModelPrice, error) {
	openAIOnce.Do(loadKnownOpenAIModelPrices)
	if openAIErr != nil {
		return nil, openAIErr
	}
	result := make([]KnownModelPrice, len(openAIPrices))
	copy(result, openAIPrices)
	return result, nil
}

func loadKnownOpenAIModelPrices() {
	var supplemental bundledOpenAIPriceFile
	if err := json.Unmarshal(openAIPriceFile, &supplemental); err != nil {
		openAIErr = fmt.Errorf("parse bundled OpenAI pricing file: %w", err)
		return
	}
	openAIPrices = make([]KnownModelPrice, 0, len(supplemental.Models))
	for model, price := range supplemental.Models {
		reasoning := price.ReasoningOutput
		if reasoning == "" {
			reasoning = price.Output
		}
		openAIPrices = append(openAIPrices, KnownModelPrice{
			Model:                       model,
			Input:                       price.Input,
			CachedInput:                 price.CachedInput,
			Output:                      price.Output,
			ReasoningOutput:             reasoning,
			LongContextThreshold:        price.LongContextThreshold,
			LongContextInputMultiplier:  price.LongContextInputMultiplier,
			LongContextOutputMultiplier: price.LongContextOutputMultiplier,
		})
	}
	sort.Slice(openAIPrices, func(i, j int) bool { return openAIPrices[i].Model < openAIPrices[j].Model })
}

func perTokenPriceToMillion(value float64) string {
	if value <= 0 {
		return "0"
	}
	text := strconv.FormatFloat(value*1_000_000, 'f', 9, 64)
	text = strings.TrimRight(strings.TrimRight(text, "0"), ".")
	if text == "" {
		return "0"
	}
	return text
}

// UsageSnapshot 描述一次请求的 token 用量。
type UsageSnapshot struct {
	InputTokens       int
	OutputTokens      int
	ReasoningTokens   int
	CacheCreateTokens int
	CacheReadTokens   int
	CacheCreation     *CacheCreationDetail
}

// CacheCreationDetail 细分缓存创建 tokens。
type CacheCreationDetail struct {
	Ephemeral5mTokens int
	Ephemeral1hTokens int
}

// CostBreakdown 表示一次费用计算的结果。
type CostBreakdown struct {
	InputCost       float64 `json:"input_cost"`
	OutputCost      float64 `json:"output_cost"`
	ReasoningCost   float64 `json:"reasoning_cost"`
	CacheCreateCost float64 `json:"cache_create_cost"`
	CacheReadCost   float64 `json:"cache_read_cost"`
	Ephemeral5mCost float64 `json:"ephemeral_5m_cost"`
	Ephemeral1hCost float64 `json:"ephemeral_1h_cost"`
	TotalCost       float64 `json:"total_cost"`
	OfficialCost    float64 `json:"official_cost"`
	HasPricing      bool    `json:"has_pricing"`
	IsLongContext   bool    `json:"is_long_context"`
}

// LongContextPricing 描述 1M 上下文模型的单价。
type LongContextPricing struct {
	Input  float64
	Output float64
}

// DefaultService 返回单例。
func DefaultService() (*Service, error) {
	defaultOnce.Do(func() {
		defaultService, defaultErr = NewService()
	})
	return defaultService, defaultErr
}

// NewService 从嵌入的 JSON 创建服务实例。
func NewService() (*Service, error) {
	raw := make(map[string]PricingEntry)
	if err := json.Unmarshal(pricingFile, &raw); err != nil {
		return nil, fmt.Errorf("parse pricing file: %w", err)
	}
	pricing := make(map[string]*PricingEntry, len(raw))
	normalized := make(map[string]string, len(raw))
	keys := make([]string, 0, len(raw))
	for key := range raw {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		entry := raw[key]
		item := entry
		ensureCachePricing(&item)
		pricing[key] = &item
		norm := normalizeName(key)
		if _, exists := normalized[norm]; !exists {
			normalized[norm] = key
		}
	}
	// Use the same supplemental price catalog as relay quota accounting.
	known, err := KnownOpenAIModelPrices()
	if err != nil {
		return nil, err
	}
	for _, price := range known {
		values := []string{price.Input, price.CachedInput, price.Output, price.ReasoningOutput}
		rates := make([]float64, len(values))
		for i, value := range values {
			rate, err := strconv.ParseFloat(value, 64)
			if err != nil {
				return nil, fmt.Errorf("invalid price for %s: %w", price.Model, err)
			}
			rates[i] = rate / 1_000_000
		}
		pricing[price.Model] = &PricingEntry{
			InputCostPerToken:           rates[0],
			CacheReadInputTokenCost:     rates[1],
			OutputCostPerToken:          rates[2],
			OutputCostPerReasoningToken: rates[3],
			LongContextThreshold:        price.LongContextThreshold,
			LongContextInputMultiplier:  price.LongContextInputMultiplier,
			LongContextOutputMultiplier: price.LongContextOutputMultiplier,
		}
		normalized[normalizeName(price.Model)] = price.Model
	}
	for model, entry := range buildSupplementalNonOpenAIPricing() {
		item := entry
		pricing[model] = &item
		normalized[normalizeName(model)] = model
	}
	return &Service{
		pricingMap:   pricing,
		normalized:   normalized,
		ephemeral1h:  buildEphemeral1hPricing(),
		longContexts: buildLongContextPricing(),
	}, nil
}

// CalculateCost 根据模型与 token 用量返回费用明细（美元）。
func (s *Service) CalculateCost(model string, usage UsageSnapshot) CostBreakdown {
	if s == nil || model == "" {
		return CostBreakdown{}
	}
	entry, hasPricing := s.getPricing(model)
	breakdown := CostBreakdown{HasPricing: hasPricing}
	if entry == nil {
		return breakdown
	}
	longTier, useLong := s.longContextTier(model, usage)
	if entry == nil {
		entry = &PricingEntry{}
	}
	inputRate, outputRate := entry.InputCostPerToken, entry.OutputCostPerToken
	cacheReadRate := entry.CacheReadInputTokenCost
	cacheCreateRate := entry.CacheCreationInputTokenCost
	reasoningRate := entry.OutputCostPerReasoningToken
	if reasoningRate == 0 {
		reasoningRate = outputRate
	}
	totalInput := usage.InputTokens + usage.CacheReadTokens + usage.CacheCreateTokens
	if useLong {
		breakdown.IsLongContext = true
		inputRate, outputRate = longTier.Input, longTier.Output
		if entry.OutputCostPerReasoningToken == 0 {
			reasoningRate = outputRate
		}
	} else if entry.LongContextThreshold > 0 && totalInput > entry.LongContextThreshold {
		breakdown.IsLongContext = true
		inMult := entry.LongContextInputMultiplier
		if inMult <= 0 {
			inMult = 1
		}
		outMult := entry.LongContextOutputMultiplier
		if outMult <= 0 {
			outMult = 1
		}
		inputRate *= inMult
		cacheReadRate *= inMult
		cacheCreateRate *= inMult
		outputRate *= outMult
		reasoningRate *= outMult
	} else if totalInput > 200000 {
		if entry.InputCostPerTokenAbove200k > 0 {
			inputRate = entry.InputCostPerTokenAbove200k
		}
		if entry.OutputCostPerTokenAbove200k > 0 {
			outputRate = entry.OutputCostPerTokenAbove200k
			if entry.OutputCostPerReasoningToken == 0 {
				reasoningRate = outputRate
			}
		}
	} else if totalInput > 128000 && entry.InputCostPerTokenAbove128k > 0 {
		inputRate = entry.InputCostPerTokenAbove128k
	}
	breakdown.InputCost = float64(usage.InputTokens) * inputRate
	breakdown.OutputCost = float64(usage.OutputTokens) * outputRate
	breakdown.ReasoningCost = float64(usage.ReasoningTokens) * reasoningRate
	cacheCreateTokens, cache1hTokens := resolveCacheTokens(usage)
	cache5mCost := float64(cacheCreateTokens) * cacheCreateRate
	cache1hCost := float64(cache1hTokens) * s.getEphemeral1hPricing(model)
	breakdown.Ephemeral5mCost = cache5mCost
	breakdown.Ephemeral1hCost = cache1hCost
	breakdown.CacheCreateCost = cache5mCost + cache1hCost
	breakdown.CacheReadCost = float64(usage.CacheReadTokens) * cacheReadRate
	breakdown.TotalCost = breakdown.InputCost + breakdown.OutputCost + breakdown.ReasoningCost + breakdown.CacheCreateCost + breakdown.CacheReadCost
	breakdown.OfficialCost = breakdown.TotalCost
	if breakdown.TotalCost > 0 {
		breakdown.HasPricing = true
	}
	return breakdown
}

// ReasoningBaseModel removes one standard effort suffix. Callers must still
// find an exact price for the resulting base name.
func ReasoningBaseModel(model string) (string, bool) {
	i := strings.LastIndexByte(model, '-')
	if i > 0 {
		switch strings.ToLower(model[i+1:]) {
		case "minimal", "low", "medium", "high", "xhigh", "max", "ultra":
			return model[:i], true
		}
	}
	return model, false
}

func (s *Service) getPricing(model string) (*PricingEntry, bool) {
	if model == "" {
		return nil, false
	}
	if entry, ok := s.pricingMap[model]; ok {
		return entry, true
	}
	if model == "gpt-5-codex" {
		if entry, ok := s.pricingMap["gpt-5"]; ok {
			return entry, true
		}
	}
	withoutRegion := stripRegionPrefix(model)
	if entry, ok := s.pricingMap[withoutRegion]; ok {
		return entry, true
	}
	withoutProvider := strings.TrimPrefix(withoutRegion, "anthropic.")
	if entry, ok := s.pricingMap[withoutProvider]; ok {
		return entry, true
	}
	normalizedTarget := normalizeName(model)
	if key, ok := s.normalized[normalizedTarget]; ok {
		return s.pricingMap[key], true
	}
	if base, ok := ReasoningBaseModel(withoutProvider); ok {
		if entry, found := s.pricingMap[base]; found {
			return entry, true
		}
		if key, found := s.normalized[normalizeName(base)]; found {
			return s.pricingMap[key], true
		}
	}
	// Explicit namespaces and context tags may alias a known model. Never
	// choose an arbitrary substring match: that can price an unknown model as free.
	if slash := strings.LastIndex(withoutProvider, "/"); slash >= 0 {
		return s.getPricing(withoutProvider[slash+1:])
	}
	base := strings.TrimSuffix(withoutProvider, "[1m]")
	if base != withoutProvider {
		return s.getPricing(base)
	}
	return nil, false
}

func (s *Service) longContextTier(model string, usage UsageSnapshot) (LongContextPricing, bool) {
	totalInput := usage.InputTokens + usage.CacheCreateTokens + usage.CacheReadTokens
	lower := strings.ToLower(strings.TrimSpace(model))
	if strings.Contains(lower, "[1m]") && totalInput > 200000 && len(s.longContexts) > 0 {
		if tier, ok := s.longContexts[lower]; ok {
			return tier, true
		}
		if strings.Contains(lower, "claude") {
			for _, tier := range s.longContexts {
				return tier, true
			}
		}
	}
	return LongContextPricing{}, false
}

func (s *Service) getEphemeral1hPricing(model string) float64 {
	if price, ok := s.ephemeral1h[model]; ok {
		return price
	}
	name := strings.ToLower(model)
	switch {
	case strings.Contains(name, "opus"):
		return 0.00003
	case strings.Contains(name, "sonnet"):
		return 0.000006
	case strings.Contains(name, "haiku"):
		return 0.0000016
	default:
		return 0
	}
}

func ensureCachePricing(entry *PricingEntry) {
	if entry == nil {
		return
	}
	if entry.CacheCreationInputTokenCost == 0 && entry.InputCostPerToken > 0 {
		entry.CacheCreationInputTokenCost = entry.InputCostPerToken * 1.25
	}
	if entry.CacheReadInputTokenCost == 0 && entry.InputCostPerToken > 0 {
		entry.CacheReadInputTokenCost = entry.InputCostPerToken * 0.1
	}
}

func stripRegionPrefix(name string) string {
	for _, prefix := range []string{"us.", "eu.", "apac."} {
		if strings.HasPrefix(strings.ToLower(name), prefix) {
			return name[len(prefix):]
		}
	}
	return name
}

func normalizeName(name string) string {
	return nameReplacer.Replace(strings.ToLower(name))
}

func resolveCacheTokens(usage UsageSnapshot) (fiveMin int, oneHour int) {
	if usage.CacheCreation == nil {
		return usage.CacheCreateTokens, 0
	}
	five := usage.CacheCreation.Ephemeral5mTokens
	one := usage.CacheCreation.Ephemeral1hTokens
	remaining := usage.CacheCreateTokens - five - one
	if remaining > 0 {
		five += remaining
	}
	if five < 0 {
		five = 0
	}
	if one < 0 {
		one = 0
	}
	return five, one
}

func buildEphemeral1hPricing() map[string]float64 {
	return map[string]float64{
		"claude-opus-4-5":            0.00001,
		"claude-opus-4-5-20251101":   0.00001,
		"claude-opus-4-5-20250929":   0.00001,
		"claude-opus-4-1":            0.00003,
		"claude-opus-4-1-20250805":   0.00003,
		"claude-opus-4":              0.00003,
		"claude-opus-4-20250514":     0.00003,
		"claude-3-opus":              0.00003,
		"claude-3-opus-latest":       0.00003,
		"claude-3-opus-20240229":     0.00003,
		"claude-3-5-sonnet":          0.000006,
		"claude-3-5-sonnet-latest":   0.000006,
		"claude-3-5-sonnet-20241022": 0.000006,
		"claude-3-5-sonnet-20240620": 0.000006,
		"claude-3-sonnet":            0.000006,
		"claude-3-sonnet-20240307":   0.000006,
		"claude-sonnet-3":            0.000006,
		"claude-sonnet-3-5":          0.000006,
		"claude-sonnet-3-7":          0.000006,
		"claude-sonnet-4":            0.000006,
		"claude-sonnet-4-20250514":   0.000006,
		"claude-3-5-haiku":           0.0000016,
		"claude-3-5-haiku-latest":    0.0000016,
		"claude-3-5-haiku-20241022":  0.0000016,
		"claude-3-haiku":             0.0000016,
		"claude-3-haiku-20240307":    0.0000016,
		"claude-haiku-3":             0.0000016,
		"claude-haiku-3-5":           0.0000016,
		"claude-haiku-4-5":           0.000002,
		"claude-haiku-4-5-20251001":  0.000002,
	}
}

func buildLongContextPricing() map[string]LongContextPricing {
	return map[string]LongContextPricing{
		"claude-sonnet-4-20250514[1m]": {
			Input:  0.000006,
			Output: 0.0000225,
		},
	}
}

func buildSupplementalNonOpenAIPricing() map[string]PricingEntry {
	perM := func(in, cached, out float64) PricingEntry {
		return PricingEntry{
			InputCostPerToken:           in / 1_000_000,
			CacheReadInputTokenCost:     cached / 1_000_000,
			CacheCreationInputTokenCost: in * 1.25 / 1_000_000,
			OutputCostPerToken:          out / 1_000_000,
			OutputCostPerReasoningToken: out / 1_000_000,
		}
	}
	dsFlash := perM(0.14, 0.014, 0.28)
	return map[string]PricingEntry{
		"deepseek-v4.1-flash-1214": dsFlash,
		"deepseek-v4.1-flash":      dsFlash,
		"deepseek-v4-flash":        dsFlash,
		"deepseek-flash":           dsFlash,
		"kimi-k3":                  perM(0.60, 0.15, 2.50),
		"gemini-3.8-flash":         perM(0.30, 0.03, 2.50),
		"grok-4.6":                 perM(3.00, 0.75, 15.00),
	}
}
