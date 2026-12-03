package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestSparkShadowAccountUsageTracking verifies that spark shadow accounts
// track their own usage separately from the parent account.
func TestSparkShadowAccountUsageTracking(t *testing.T) {
	pid := int64(100)
	parent := &Account{
		ID:       100,
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Status:   StatusActive,
	}
	shadow := &Account{
		ID:              200,
		ParentAccountID: &pid,
		Platform:        PlatformOpenAI,
		Type:            AccountTypeOAuth,
		Status:          StatusActive,
		QuotaDimension:  QuotaDimensionSpark,
	}

	// Verify shadow and parent are different accounts for usage tracking
	parentKey := QuotaDimensionKey(parent)
	shadowKey := QuotaDimensionKey(shadow)

	require.Equal(t, "account:100", parentKey)
	require.Equal(t, "shadow:200:100", shadowKey)
	require.NotEqual(t, parentKey, shadowKey, "parent and shadow must have different quota dimension keys")
}

// TestSparkShadowRateLimitIsolation verifies that parent and shadow accounts
// track their rate limits independently.
func TestSparkShadowRateLimitIsolation(t *testing.T) {
	pid := int64(100)
	parent := &Account{
		ID:       100,
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
	}
	shadow := &Account{
		ID:              200,
		ParentAccountID: &pid,
		Platform:        PlatformOpenAI,
		Type:            AccountTypeOAuth,
		QuotaDimension:  QuotaDimensionSpark,
	}

	// Shadow should be rate-limit isolated
	require.True(t, IsShadowRateLimitIsolated(shadow))
	require.False(t, IsShadowRateLimitIsolated(parent))

	// Verify nil safety
	require.False(t, IsShadowRateLimitIsolated(nil))
}

// TestSparkShadowAccountCreationRouting verifies the basic properties of shadow accounts
func TestSparkShadowAccountCreationRouting(t *testing.T) {
	ctx := context.Background()
	pid := int64(100)

	parent := &Account{
		ID:       100,
		Name:     "parent-openai",
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Status:   StatusActive,
	}

	shadow := &Account{
		ID:              200,
		Name:            "shadow-spark",
		Platform:        PlatformOpenAI,
		Type:            AccountTypeOAuth,
		Status:          StatusActive,
		ParentAccountID: &pid,
		QuotaDimension:  QuotaDimensionSpark,
	}

	// Verify parent is not a shadow
	require.False(t, parent.IsShadow())
	require.False(t, parent.IsCredentialShadow())

	// Verify shadow is correctly identified
	require.True(t, shadow.IsShadow())
	require.True(t, shadow.IsCredentialShadow())

	// Verify they can be distinguished during routing
	selected := SelectAccountByShadowRoutingPolicy(parent)
	require.Equal(t, parent.ID, selected.ID)

	selected = SelectAccountByShadowRoutingPolicy(shadow)
	require.Equal(t, shadow.ID, selected.ID)

	// Verify nil safety
	selected = SelectAccountByShadowRoutingPolicy(nil)
	require.Nil(t, selected)

	_ = ctx
}
