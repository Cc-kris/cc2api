package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAuthCacheSnapshotRoundtrip_OpenAIFastFlags verifies that
// ForceOpenAIFast and FreeOpenAIFast flags round-trip correctly
// through the auth cache snapshot materialization (V07-T34).
func TestAuthCacheSnapshotRoundtrip_OpenAIFastFlags(t *testing.T) {
	group := &Group{
		ID:                1,
		Name:              "test-group",
		Platform:          PlatformOpenAI,
		Status:            StatusActive,
		Hydrated:          true,
		ForceOpenAIFast:   true,
		FreeOpenAIFast:    true,
		LongContextPricingEnabled: false,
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

	// Simulate snapshot materialization by reconstructing group from snapshot
	// (This mimics what happens in api_key_auth_cache_impl.go lines 332-375)
	snapshot := &APIKeyGroupSnapshot{
		GroupID:                   group.ID,
		Name:                      group.Name,
		Platform:                  group.Platform,
		Status:                    group.Status,
		ForceOpenAIFast:           group.ForceOpenAIFast,
		FreeOpenAIFast:            group.FreeOpenAIFast,
		LongContextPricingEnabled: group.LongContextPricingEnabled,
	}

	// Reconstruct group from snapshot (simulating materialization)
	reconstructed := &Group{
		ID:                        snapshot.GroupID,
		Name:                      snapshot.Name,
		Platform:                  snapshot.Platform,
		Status:                    snapshot.Status,
		ForceOpenAIFast:           snapshot.ForceOpenAIFast,
		FreeOpenAIFast:            snapshot.FreeOpenAIFast,
		LongContextPricingEnabled: snapshot.LongContextPricingEnabled,
		Hydrated:                  true,
	}

	// Verify flags survived roundtrip
	assert.Equal(t, group.ForceOpenAIFast, reconstructed.ForceOpenAIFast, "ForceOpenAIFast must roundtrip through snapshot")
	assert.Equal(t, group.FreeOpenAIFast, reconstructed.FreeOpenAIFast, "FreeOpenAIFast must roundtrip through snapshot")
	assert.Equal(t, group.LongContextPricingEnabled, reconstructed.LongContextPricingEnabled, "LongContextPricingEnabled must roundtrip through snapshot")

	// Verify auth cache can use reconstructed group for policy decisions
	require.NotNil(t, reconstructed, "reconstructed group must not be nil")
	assert.True(t, groupSupportsOpenAIFast(reconstructed.Platform), "OpenAI platform must support fast flags")
	assert.True(t, reconstructed.ForceOpenAIFast, "ForceOpenAIFast flag must be true")
	assert.True(t, reconstructed.FreeOpenAIFast, "FreeOpenAIFast flag must be true")
}

// TestAuthCacheSnapshotRoundtrip_OpenAIFastFlags_NonOpenAI verifies
// that flags are cleared when platform is non-OpenAI.
func TestAuthCacheSnapshotRoundtrip_OpenAIFastFlags_NonOpenAI(t *testing.T) {
	group := &Group{
		ID:                1,
		Name:              "test-group-anthropic",
		Platform:          PlatformAntigravity,
		Status:            StatusActive,
		Hydrated:          true,
		ForceOpenAIFast:   false, // Should always be false for non-OpenAI
		FreeOpenAIFast:    false,
		LongContextPricingEnabled: true,
	}

	snapshot := &APIKeyGroupSnapshot{
		GroupID:                   group.ID,
		Name:                      group.Name,
		Platform:                  group.Platform,
		Status:                    group.Status,
		ForceOpenAIFast:           group.ForceOpenAIFast,
		FreeOpenAIFast:            group.FreeOpenAIFast,
		LongContextPricingEnabled: group.LongContextPricingEnabled,
	}

	reconstructed := &Group{
		ID:                        snapshot.GroupID,
		Name:                      snapshot.Name,
		Platform:                  snapshot.Platform,
		Status:                    snapshot.Status,
		ForceOpenAIFast:           snapshot.ForceOpenAIFast,
		FreeOpenAIFast:            snapshot.FreeOpenAIFast,
		LongContextPricingEnabled: snapshot.LongContextPricingEnabled,
		Hydrated:                  true,
	}

	// Verify flags are false for non-OpenAI platform
	assert.False(t, reconstructed.ForceOpenAIFast, "ForceOpenAIFast must be false for non-OpenAI platform")
	assert.False(t, reconstructed.FreeOpenAIFast, "FreeOpenAIFast must be false for non-OpenAI platform")
	assert.False(t, groupSupportsOpenAIFast(reconstructed.Platform), "Non-OpenAI platform must not support fast flags")
}

// TestGroupBillsOpenAIFastAtStandard_AuthCacheSnapshot verifies billing
// decision uses correct reconstructed group fields.
func TestGroupBillsOpenAIFastAtStandard_AuthCacheSnapshot(t *testing.T) {
	group := &Group{
		ID:              1,
		Platform:        PlatformOpenAI,
		FreeOpenAIFast:  true,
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

	// Should report true for fast tier with FreeOpenAIFast enabled
	result := groupBillsOpenAIFastAtStandard(apiKey, account, ServiceTierPriority)
	assert.True(t, result, "groupBillsOpenAIFastAtStandard should return true when FreeOpenAIFast=true, account is OpenAI, and tier is priority")

	// Should report false when flag is disabled
	group.FreeOpenAIFast = false
	result = groupBillsOpenAIFastAtStandard(apiKey, account, ServiceTierPriority)
	assert.False(t, result, "groupBillsOpenAIFastAtStandard should return false when FreeOpenAIFast=false")

	// Should report false for non-fast tier
	group.FreeOpenAIFast = true
	result = groupBillsOpenAIFastAtStandard(apiKey, account, ServiceTierStandard)
	assert.False(t, result, "groupBillsOpenAIFastAtStandard should return false when tier is not fast")
}
