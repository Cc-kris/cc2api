package service

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestParsePricingData_ParsesPriorityAndServiceTierFields(t *testing.T) {
	svc := &PricingService{}
	body := []byte(`{
		"gpt-5.4": {
			"input_cost_per_token": 0.0000025,
			"input_cost_per_token_priority": 0.000005,
			"output_cost_per_token": 0.000015,
			"output_cost_per_token_priority": 0.00003,
			"cache_creation_input_token_cost": 0.0000025,
			"cache_read_input_token_cost": 0.00000025,
			"cache_read_input_token_cost_priority": 0.0000005,
			"supports_service_tier": true,
			"supports_prompt_caching": true,
			"litellm_provider": "openai",
			"mode": "chat"
		}
	}`)

	data, err := svc.parsePricingData(body)
	require.NoError(t, err)
	pricing := data["gpt-5.4"]
	require.NotNil(t, pricing)
	require.InDelta(t, 5e-6, pricing.InputCostPerTokenPriority, 1e-12)
	require.InDelta(t, 3e-5, pricing.OutputCostPerTokenPriority, 1e-12)
	require.InDelta(t, 5e-7, pricing.CacheReadInputTokenCostPriority, 1e-12)
	require.True(t, pricing.SupportsServiceTier)
}

func TestGetModelPricing_Gpt53CodexSparkUsesGpt51CodexPricing(t *testing.T) {
	sparkPricing := &LiteLLMModelPricing{InputCostPerToken: 1}
	gpt53Pricing := &LiteLLMModelPricing{InputCostPerToken: 9}

	svc := &PricingService{
		pricingData: map[string]*LiteLLMModelPricing{
			"gpt-5.1-codex": sparkPricing,
			"gpt-5.3":       gpt53Pricing,
		},
	}

	got := svc.GetModelPricing("gpt-5.3-codex-spark")
	require.Same(t, sparkPricing, got)
}

func TestGetModelPricing_Gpt53CodexFallbackStillUsesGpt52Codex(t *testing.T) {
	gpt52CodexPricing := &LiteLLMModelPricing{InputCostPerToken: 2}

	svc := &PricingService{
		pricingData: map[string]*LiteLLMModelPricing{
			"gpt-5.2-codex": gpt52CodexPricing,
		},
	}

	got := svc.GetModelPricing("gpt-5.3-codex")
	require.Same(t, gpt52CodexPricing, got)
}

func TestGetModelPricing_OpenAIFallbackMatchedLoggedAsInfo(t *testing.T) {
	logSink, restore := captureStructuredLog(t)
	defer restore()

	gpt52CodexPricing := &LiteLLMModelPricing{InputCostPerToken: 2}
	svc := &PricingService{
		pricingData: map[string]*LiteLLMModelPricing{
			"gpt-5.2-codex": gpt52CodexPricing,
		},
	}

	got := svc.GetModelPricing("gpt-5.3-codex")
	require.Same(t, gpt52CodexPricing, got)

	require.True(t, logSink.ContainsMessageAtLevel("[Pricing] OpenAI fallback matched gpt-5.3-codex -> gpt-5.2-codex", "info"))
	require.False(t, logSink.ContainsMessageAtLevel("[Pricing] OpenAI fallback matched gpt-5.3-codex -> gpt-5.2-codex", "warn"))
}

func TestGetModelPricing_Gpt54UsesStaticFallbackWhenRemoteMissing(t *testing.T) {
	svc := &PricingService{
		pricingData: map[string]*LiteLLMModelPricing{
			"gpt-5.1-codex": &LiteLLMModelPricing{InputCostPerToken: 1.25e-6},
		},
	}

	got := svc.GetModelPricing("gpt-5.4")
	require.NotNil(t, got)
	require.InDelta(t, 2.5e-6, got.InputCostPerToken, 1e-12)
	require.InDelta(t, 1.5e-5, got.OutputCostPerToken, 1e-12)
	require.InDelta(t, 2.5e-7, got.CacheReadInputTokenCost, 1e-12)
	// 静态兜底价保留基线 272K 阶梯（输入 2x、输出 1.5x）；目录给出阶梯时以目录为准。
	require.Equal(t, 272000, got.LongContextInputTokenThreshold)
	require.InDelta(t, 2.0, got.LongContextInputCostMultiplier, 1e-12)
	require.InDelta(t, 1.5, got.LongContextOutputCostMultiplier, 1e-12)
}

func TestGetModelPricing_OpenAICompactAliasUsesStaticFallback(t *testing.T) {
	svc := &PricingService{
		pricingData: map[string]*LiteLLMModelPricing{
			"gpt-5.1-codex": {InputCostPerToken: 1.25e-6},
		},
	}

	got := svc.GetModelPricing("openai/gpt5.5")
	require.NotNil(t, got)
	require.InDelta(t, 2.5e-6, got.InputCostPerToken, 1e-12)
	require.InDelta(t, 1.5e-5, got.OutputCostPerToken, 1e-12)
}

func TestDefaultPricingIncludesCodexAutoReview(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "resources", "model-pricing", "model_prices_and_context_window.json"))
	require.NoError(t, err)

	svc := &PricingService{}
	pricingData, err := svc.parsePricingData(data)
	require.NoError(t, err)
	svc.pricingData = pricingData

	got := svc.GetModelPricing("codex-auto-review")
	require.NotNil(t, got)
	require.InDelta(t, 2.5e-6, got.InputCostPerToken, 1e-12)
	require.InDelta(t, 1.5e-5, got.OutputCostPerToken, 1e-12)
	require.InDelta(t, 2.5e-7, got.CacheReadInputTokenCost, 1e-12)
}

func TestGetModelPricing_Gpt54MiniUsesDedicatedStaticFallbackWhenRemoteMissing(t *testing.T) {
	svc := &PricingService{
		pricingData: map[string]*LiteLLMModelPricing{
			"gpt-5.1-codex": {InputCostPerToken: 1.25e-6},
		},
	}

	got := svc.GetModelPricing("gpt-5.4-mini")
	require.NotNil(t, got)
	require.InDelta(t, 7.5e-7, got.InputCostPerToken, 1e-12)
	require.InDelta(t, 4.5e-6, got.OutputCostPerToken, 1e-12)
	require.InDelta(t, 7.5e-8, got.CacheReadInputTokenCost, 1e-12)
	require.Zero(t, got.LongContextInputTokenThreshold)
}

func TestGetModelPricing_Gpt54NanoUsesDedicatedStaticFallbackWhenRemoteMissing(t *testing.T) {
	svc := &PricingService{
		pricingData: map[string]*LiteLLMModelPricing{
			"gpt-5.1-codex": {InputCostPerToken: 1.25e-6},
		},
	}

	got := svc.GetModelPricing("gpt-5.4-nano")
	require.NotNil(t, got)
	require.InDelta(t, 2e-7, got.InputCostPerToken, 1e-12)
	require.InDelta(t, 1.25e-6, got.OutputCostPerToken, 1e-12)
	require.InDelta(t, 2e-8, got.CacheReadInputTokenCost, 1e-12)
	require.Zero(t, got.LongContextInputTokenThreshold)
}

func TestGetModelPricing_ImageModelDoesNotFallbackToTextModel(t *testing.T) {
	imagePricing := &LiteLLMModelPricing{InputCostPerToken: 3}
	textPricing := &LiteLLMModelPricing{InputCostPerToken: 9}

	svc := &PricingService{
		pricingData: map[string]*LiteLLMModelPricing{
			"gpt-image-2": imagePricing,
			"gpt-5.4":     textPricing,
		},
	}

	got := svc.GetModelPricing("gpt-image-3")
	require.Same(t, imagePricing, got)
}

func TestParsePricingData_PreservesPriorityAndServiceTierFields(t *testing.T) {
	raw := map[string]any{
		"gpt-5.4": map[string]any{
			"input_cost_per_token":                 2.5e-6,
			"input_cost_per_token_priority":        5e-6,
			"output_cost_per_token":                15e-6,
			"output_cost_per_token_priority":       30e-6,
			"cache_read_input_token_cost":          0.25e-6,
			"cache_read_input_token_cost_priority": 0.5e-6,
			"supports_service_tier":                true,
			"supports_prompt_caching":              true,
			"litellm_provider":                     "openai",
			"mode":                                 "chat",
		},
	}
	body, err := json.Marshal(raw)
	require.NoError(t, err)

	svc := &PricingService{}
	pricingMap, err := svc.parsePricingData(body)
	require.NoError(t, err)

	pricing := pricingMap["gpt-5.4"]
	require.NotNil(t, pricing)
	require.InDelta(t, 2.5e-6, pricing.InputCostPerToken, 1e-12)
	require.InDelta(t, 5e-6, pricing.InputCostPerTokenPriority, 1e-12)
	require.InDelta(t, 15e-6, pricing.OutputCostPerToken, 1e-12)
	require.InDelta(t, 30e-6, pricing.OutputCostPerTokenPriority, 1e-12)
	require.InDelta(t, 0.25e-6, pricing.CacheReadInputTokenCost, 1e-12)
	require.InDelta(t, 0.5e-6, pricing.CacheReadInputTokenCostPriority, 1e-12)
	require.True(t, pricing.SupportsServiceTier)
}

func TestParsePricingData_PreservesServiceTierPriorityFields(t *testing.T) {
	svc := &PricingService{}
	pricingData, err := svc.parsePricingData([]byte(`{
		"gpt-5.4": {
			"input_cost_per_token": 0.0000025,
			"input_cost_per_token_priority": 0.000005,
			"output_cost_per_token": 0.000015,
			"output_cost_per_token_priority": 0.00003,
			"cache_read_input_token_cost": 0.00000025,
			"cache_read_input_token_cost_priority": 0.0000005,
			"supports_service_tier": true,
			"litellm_provider": "openai",
			"mode": "chat"
		}
	}`))
	require.NoError(t, err)

	pricing := pricingData["gpt-5.4"]
	require.NotNil(t, pricing)
	require.InDelta(t, 0.0000025, pricing.InputCostPerToken, 1e-12)
	require.InDelta(t, 0.000005, pricing.InputCostPerTokenPriority, 1e-12)
	require.InDelta(t, 0.000015, pricing.OutputCostPerToken, 1e-12)
	require.InDelta(t, 0.00003, pricing.OutputCostPerTokenPriority, 1e-12)
	require.InDelta(t, 0.00000025, pricing.CacheReadInputTokenCost, 1e-12)
	require.InDelta(t, 0.0000005, pricing.CacheReadInputTokenCostPriority, 1e-12)
	require.True(t, pricing.SupportsServiceTier)
}

// ---------------------------------------------------------------------------
// ListModelNamesByProvider
// ---------------------------------------------------------------------------

func TestListModelNamesByProvider_ReturnsMatchingModels(t *testing.T) {
	svc := &PricingService{
		pricingData: map[string]*LiteLLMModelPricing{
			"claude-opus-4-5-20251101": {LiteLLMProvider: "anthropic", InputCostPerToken: 1.5e-5},
			"claude-sonnet-4-5":        {LiteLLMProvider: "anthropic", InputCostPerToken: 3e-6},
			"gpt-4o":                   {LiteLLMProvider: "openai", InputCostPerToken: 5e-6},
			"gemini-2.5-pro":           {LiteLLMProvider: "google", InputCostPerToken: 1.25e-6},
		},
	}

	got := svc.ListModelNamesByProvider("anthropic")
	require.ElementsMatch(t, []string{"claude-opus-4-5-20251101", "claude-sonnet-4-5"}, got)
	// Must be sorted
	require.Equal(t, "claude-opus-4-5-20251101", got[0])
	require.Equal(t, "claude-sonnet-4-5", got[1])
}

func TestListModelNamesByProvider_CaseInsensitive(t *testing.T) {
	svc := &PricingService{
		pricingData: map[string]*LiteLLMModelPricing{
			"gpt-4o": {LiteLLMProvider: "OpenAI", InputCostPerToken: 5e-6},
		},
	}

	got := svc.ListModelNamesByProvider("openai")
	require.Equal(t, []string{"gpt-4o"}, got)

	got2 := svc.ListModelNamesByProvider("OPENAI")
	require.Equal(t, []string{"gpt-4o"}, got2)
}

func TestListModelNamesByProvider_NoMatch(t *testing.T) {
	svc := &PricingService{
		pricingData: map[string]*LiteLLMModelPricing{
			"gpt-4o": {LiteLLMProvider: "openai", InputCostPerToken: 5e-6},
		},
	}

	got := svc.ListModelNamesByProvider("anthropic")
	require.NotNil(t, got)
	require.Empty(t, got)
}

func TestListModelNamesByProvider_EmptyCatalog(t *testing.T) {
	svc := &PricingService{
		pricingData: map[string]*LiteLLMModelPricing{},
	}

	got := svc.ListModelNamesByProvider("openai")
	require.NotNil(t, got)
	require.Empty(t, got)
}

func TestPricingService_GetIdentifiedModelPricingAndCacheStorageOverride(t *testing.T) {
	svc := &PricingService{}
	data, err := svc.parsePricingData([]byte(`{
		"claude-sonnet-4-5": {"litellm_provider": "anthropic", "input_cost_per_token": 3e-6, "output_cost_per_token": 1.5e-5},
		"gemini-3.6-flash": {
			"litellm_provider": "vertex_ai-language-models",
			"input_cost_per_token": 7.5e-7,
			"output_cost_per_token": 3.75e-6,
			"cache_read_input_token_cost": 7.5e-8,
			"cache_storage_cost_per_token_per_hour": 1.25e-6
		}
	}`))
	require.NoError(t, err)
	svc.pricingData = data

	identified := svc.GetIdentifiedModelPricing("models/gemini-3.6-flash")
	require.NotNil(t, identified)
	require.InDelta(t, 1.25e-6, identified.CacheStorageCostPerTokenPerHour, 1e-15)

	// GetIdentifiedModelPricing 不退化为家族模糊匹配
	require.Nil(t, svc.GetIdentifiedModelPricing("custom-sonnet-alias"))
	require.NotNil(t, svc.GetModelPricing("custom-sonnet-alias"))
}

func TestBillingService_Gemini36FlashPromoWindowAndRestore(t *testing.T) {
	beforeCutoff := time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)
	atCutoff := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

	billing := NewBillingService(&config.Config{}, nil)
	for _, model := range []string{"gemini-3.6-flash", "gemini-3.6-flash-high", "gemini-3.6-flash-tiered"} {
		promo, err := billing.GetModelPricingAt(model, beforeCutoff)
		require.NoError(t, err)
		require.InDelta(t, 0.75e-6, promo.InputPricePerToken, 1e-12, "2026-12-31 输入优惠价: "+model)
		require.InDelta(t, 3.75e-6, promo.OutputPricePerToken, 1e-12, "2026-12-31 输出优惠价: "+model)
		require.InDelta(t, 0.075e-6, promo.CacheReadPricePerToken, 1e-12, "2026-12-31 缓存读优惠价: "+model)

		restored, err := billing.GetModelPricingAt(model, atCutoff)
		require.NoError(t, err)
		require.InDelta(t, 1.5e-6, restored.InputPricePerToken, 1e-12, "2027-01-01 输入恢复价: "+model)
		require.InDelta(t, 7.5e-6, restored.OutputPricePerToken, 1e-12, "2027-01-01 输出恢复价: "+model)
		require.InDelta(t, 0.15e-6, restored.CacheReadPricePerToken, 1e-12, "2027-01-01 缓存读恢复价: "+model)
	}
}

// P1-11: 加载真实动态定价目录（含 data/model_pricing.json 风格的 gemini-3.6-flash 优惠项）时，
// 2026-12-31 走优惠价，2027-01-01 自动恢复为标准价 $1.50/$7.50/$0.15，且运营商自定义非优惠价不被覆盖。
func TestBillingService_Gemini36FlashDynamicCatalogPromoCutoff(t *testing.T) {
	beforeCutoff := time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)
	atCutoff := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

	dir := t.TempDir()
	catalog := `{
		"gemini-3.6-flash": {
			"litellm_provider": "gemini",
			"mode": "chat",
			"input_cost_per_token": 7.5e-07,
			"output_cost_per_token": 3.75e-06,
			"cache_read_input_token_cost": 7.5e-08,
			"cache_storage_cost_per_token_per_hour": 5e-07
		},
		"gemini-3.8-flash-custom-override": {
			"litellm_provider": "gemini",
			"mode": "chat",
			"input_cost_per_token": 2e-06,
			"output_cost_per_token": 9e-06,
			"cache_read_input_token_cost": 2e-07,
			"cache_storage_cost_per_token_per_hour": 2e-06
		}
	}`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "model_pricing.json"), []byte(catalog), 0o644))

	cfg := &config.Config{}
	cfg.Pricing.DataDir = dir
	cfg.Pricing.UpdateIntervalHours = 100000
	pricingSvc := NewPricingService(cfg, nil)
	require.NoError(t, pricingSvc.Initialize())
	billing := NewBillingService(cfg, pricingSvc)

	promo, err := billing.GetModelPricingAt("gemini-3.6-flash", beforeCutoff)
	require.NoError(t, err)
	require.InDelta(t, 0.75e-6, promo.InputPricePerToken, 1e-12)
	require.InDelta(t, 3.75e-6, promo.OutputPricePerToken, 1e-12)
	require.InDelta(t, 0.075e-6, promo.CacheReadPricePerToken, 1e-12)
	require.InDelta(t, 0.5e-6, billing.CacheStoragePricePerTokenHourAt("gemini-3.6-flash", beforeCutoff), 1e-12)

	restored, err := billing.GetModelPricingAt("gemini-3.6-flash", atCutoff)
	require.NoError(t, err)
	require.InDelta(t, 1.5e-6, restored.InputPricePerToken, 1e-12, "动态目录 2027-01-01 自动恢复标准输入价")
	require.InDelta(t, 7.5e-6, restored.OutputPricePerToken, 1e-12, "动态目录 2027-01-01 自动恢复标准输出价")
	require.InDelta(t, 0.15e-6, restored.CacheReadPricePerToken, 1e-12, "动态目录 2027-01-01 自动恢复标准缓存读价")
	require.InDelta(t, 1.0e-6, billing.CacheStoragePricePerTokenHourAt("gemini-3.6-flash", atCutoff), 1e-12, "动态目录 2027-01-01 自动恢复标准存储价")

	// 运营商自定义非优惠价在 2027-01-01 后保持不变
	custom, err := billing.GetModelPricingAt("gemini-3.8-flash-custom-override", atCutoff)
	require.NoError(t, err)
	require.InDelta(t, 2e-6, custom.InputPricePerToken, 1e-12)
	require.InDelta(t, 2e-6, billing.CacheStoragePricePerTokenHourAt("gemini-3.8-flash-custom-override", atCutoff), 1e-12)
}
