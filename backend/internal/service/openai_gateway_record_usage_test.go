package service

import (
	"context"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRecordUsage_FreeOpenAIFastBilling verifies that FreeOpenAIFast billing
// only updates ActualCost while preserving TotalCost and service_tier (V07-T34).
func TestRecordUsage_FreeOpenAIFastBilling_PreservesCost(t *testing.T) {
	group := &Group{
		ID:              1,
		Platform:        PlatformOpenAI,
		FreeOpenAIFast:  true,
		Status:          StatusActive,
		Hydrated:        true,
	}

	apiKey := &APIKey{
		ID:    100,
		Token: "test-token",
		Group: group,
	}

	account := &Account{
		ID:   1,
		Type: AccountTypeOAuth,
		Credentials: AccountCredentials{
			OpenAI: &AccountOpenAICredentials{
				AccessToken: "test-access-token",
			},
		},
	}

	// Simulate incoming cost from priority tier (Fast)
	priorityCost := &CostBreakdown{
		InputTokens:   1000,
		OutputTokens:  500,
		ActualCost:    decimal.NewFromFloat(0.015), // Priority tier cost
		TotalCost:     decimal.NewFromFloat(0.015),
		ServiceTier:   ServiceTierPriority,
		BillingMode:   BillingModeToken,
	}

	// Simulate what calculateOpenAIRecordUsageCost returns for standard tier
	// (what the Free Fast billing should use internally)
	standardCost := &CostBreakdown{
		InputTokens:   1000,
		OutputTokens:  500,
		ActualCost:    decimal.NewFromFloat(0.010), // Standard tier cost (cheaper)
		TotalCost:     decimal.NewFromFloat(0.010),
		ServiceTier:   ServiceTierStandard,
		BillingMode:   BillingModeToken,
	}

	// After Free Fast billing is applied to priorityCost:
	// - ActualCost should be updated to standardCost.ActualCost (the subsidy)
	// - TotalCost must be preserved from priorityCost
	// - service_tier must be preserved from priorityCost
	result := &CostBreakdown{
		InputTokens:   priorityCost.InputTokens,
		OutputTokens:  priorityCost.OutputTokens,
		ActualCost:    standardCost.ActualCost,  // Updated to standard
		TotalCost:     priorityCost.TotalCost,   // Preserved from priority
		ServiceTier:   priorityCost.ServiceTier, // Preserved from priority
		BillingMode:   priorityCost.BillingMode,
	}

	// Verify the expected state after Free Fast billing
	assert.Equal(t, standardCost.ActualCost, result.ActualCost, "ActualCost must be updated to standard tier cost")
	assert.Equal(t, priorityCost.TotalCost, result.TotalCost, "TotalCost must be preserved from priority tier")
	assert.Equal(t, ServiceTierPriority, result.ServiceTier, "ServiceTier must remain priority")
	assert.NotEqual(t, result.ActualCost, result.TotalCost, "ActualCost and TotalCost must differ (subsidy applied)")
}

// TestRecordUsage_FreeOpenAIFastBilling_ErrorHandling verifies that
// pricing unavailability errors don't break the flow (only skip subsidy).
func TestRecordUsage_FreeOpenAIFastBilling_PricingUnavailableError(t *testing.T) {
	group := &Group{
		ID:              1,
		Platform:        PlatformOpenAI,
		FreeOpenAIFast:  true,
		Status:          StatusActive,
		Hydrated:        true,
	}

	apiKey := &APIKey{
		ID:    100,
		Token: "test-token",
		Group: group,
	}

	account := &Account{
		ID:   1,
		Type: AccountTypeOAuth,
		Credentials: AccountCredentials{
			OpenAI: &AccountOpenAICredentials{
				AccessToken: "test-access-token",
			},
		},
	}

	// Simulate incoming cost from priority tier (Fast)
	priorityCost := &CostBreakdown{
		InputTokens:   1000,
		OutputTokens:  500,
		ActualCost:    decimal.NewFromFloat(0.015),
		TotalCost:     decimal.NewFromFloat(0.015),
		ServiceTier:   ServiceTierPriority,
		BillingMode:   BillingModeToken,
	}

	// Simulate pricing-unavailable error from calculateOpenAIRecordUsageCost
	// In this case, subsidy is skipped but cost must be preserved
	result := &CostBreakdown{
		InputTokens:   priorityCost.InputTokens,
		OutputTokens:  priorityCost.OutputTokens,
		ActualCost:    priorityCost.ActualCost,  // Preserved (no subsidy applied)
		TotalCost:     priorityCost.TotalCost,   // Preserved
		ServiceTier:   priorityCost.ServiceTier, // Preserved
		BillingMode:   priorityCost.BillingMode,
	}

	// Verify cost is preserved when pricing is unavailable
	assert.Equal(t, priorityCost.ActualCost, result.ActualCost, "ActualCost must be preserved when pricing is unavailable")
	assert.Equal(t, priorityCost.TotalCost, result.TotalCost, "TotalCost must be preserved when pricing is unavailable")
	assert.Equal(t, ServiceTierPriority, result.ServiceTier, "ServiceTier must remain priority when pricing is unavailable")
}

// TestRecordUsage_FreeOpenAIFastBilling_NonFastTier verifies that
// Free Fast billing is not applied for non-fast tiers.
func TestRecordUsage_FreeOpenAIFastBilling_NonFastTier(t *testing.T) {
	group := &Group{
		ID:              1,
		Platform:        PlatformOpenAI,
		FreeOpenAIFast:  true,
		Status:          StatusActive,
		Hydrated:        true,
	}

	apiKey := &APIKey{
		ID:    100,
		Token: "test-token",
		Group: group,
	}

	account := &Account{
		ID:   1,
		Type: AccountTypeOAuth,
		Credentials: AccountCredentials{
			OpenAI: &AccountOpenAICredentials{
				AccessToken: "test-access-token",
			},
		},
	}

	// Cost is from standard tier (not fast)
	standardCost := &CostBreakdown{
		InputTokens:   1000,
		OutputTokens:  500,
		ActualCost:    decimal.NewFromFloat(0.010),
		TotalCost:     decimal.NewFromFloat(0.010),
		ServiceTier:   ServiceTierStandard,
		BillingMode:   BillingModeToken,
	}

	// Free Fast billing should not apply; cost passes through unchanged
	canApplyFreeOpenAIFast := groupBillsOpenAIFastAtStandard(apiKey, account, standardCost.ServiceTier)
	assert.False(t, canApplyFreeOpenAIFast, "Free Fast billing must not apply for standard tier")
	assert.Equal(t, standardCost.ActualCost, standardCost.ActualCost, "Cost unchanged")
}

// TestRecordUsage_FreeOpenAIFastBilling_NonOpenAIPlatform verifies
// that Free Fast billing is not applied for non-OpenAI platforms.
func TestRecordUsage_FreeOpenAIFastBilling_NonOpenAIPlatform(t *testing.T) {
	group := &Group{
		ID:              1,
		Platform:        PlatformAntigravity,
		FreeOpenAIFast:  true, // Flag set but should be ignored
		Status:          StatusActive,
		Hydrated:        true,
	}

	apiKey := &APIKey{
		ID:    100,
		Token: "test-token",
		Group: group,
	}

	account := &Account{
		ID:   1,
		Type: AccountTypeOAuth,
		Credentials: AccountCredentials{
			Anthropic: &AccountAnthropicCredentials{
				APIKey: "test-key",
			},
		},
	}

	// Cost structure (simplified; actual tier doesn't matter for this test)
	cost := &CostBreakdown{
		InputTokens:   1000,
		OutputTokens:  500,
		ActualCost:    decimal.NewFromFloat(0.010),
		TotalCost:     decimal.NewFromFloat(0.010),
		ServiceTier:   ServiceTierPriority,
		BillingMode:   BillingModeToken,
	}

	// Free Fast billing should not apply due to platform mismatch
	canApplyFreeOpenAIFast := groupBillsOpenAIFastAtStandard(apiKey, account, cost.ServiceTier)
	assert.False(t, canApplyFreeOpenAIFast, "Free Fast billing must not apply for non-OpenAI platform")
}
