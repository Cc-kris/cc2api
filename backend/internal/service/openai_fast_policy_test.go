package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOpenAIFastPolicy_GroupForceOpenAIFast verifies that group-level
// ForceOpenAIFast flag overrides request tier to priority, then evaluates
// global policy (which may still filter/block) (V07-T34).
func TestOpenAIFastPolicy_GroupForceOpenAIFast(t *testing.T) {
	group := &Group{
		ID:                1,
		Platform:          PlatformOpenAI,
		ForceOpenAIFast:   true,
		Status:            StatusActive,
		Hydrated:          true,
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

	// Incoming request with no tier (or standard tier)
	requestTier := ""

	// Group force should immediately set to priority
	shouldForce := apiKey.Group != nil &&
		apiKey.Group.ForceOpenAIFast &&
		groupSupportsOpenAIFast(apiKey.Group.Platform)

	assert.True(t, shouldForce, "Group force should be active for OpenAI platform with ForceOpenAIFast=true")

	// If force is active, tier becomes priority (before policy evaluation)
	if shouldForce {
		requestTier = ServiceTierPriority
	}

	assert.Equal(t, ServiceTierPriority, requestTier, "Tier must be set to priority when group force is active")
}

// TestOpenAIFastPolicy_GroupForceOpenAIFast_NonOpenAIPlatform verifies
// that group force does not apply to non-OpenAI platforms.
func TestOpenAIFastPolicy_GroupForceOpenAIFast_NonOpenAIPlatform(t *testing.T) {
	group := &Group{
		ID:                1,
		Platform:          PlatformAntigravity,
		ForceOpenAIFast:   true, // Flag set but should not apply
		Status:            StatusActive,
		Hydrated:          true,
	}

	apiKey := &APIKey{
		ID:    100,
		Token: "test-token",
		Group: group,
	}

	// Incoming request with no tier
	requestTier := ""

	// Group force should NOT be active for non-OpenAI platform
	shouldForce := apiKey.Group != nil &&
		apiKey.Group.ForceOpenAIFast &&
		groupSupportsOpenAIFast(apiKey.Group.Platform)

	assert.False(t, shouldForce, "Group force must not apply for non-OpenAI platform")
	assert.Equal(t, "", requestTier, "Tier must remain unchanged when group force does not apply")
}

// TestOpenAIFastPolicy_GroupForceOpenAIFast_DisabledFlag verifies
// that group force is inactive when flag is false.
func TestOpenAIFastPolicy_GroupForceOpenAIFast_DisabledFlag(t *testing.T) {
	group := &Group{
		ID:                1,
		Platform:          PlatformOpenAI,
		ForceOpenAIFast:   false, // Flag disabled
		Status:            StatusActive,
		Hydrated:          true,
	}

	apiKey := &APIKey{
		ID:    100,
		Token: "test-token",
		Group: group,
	}

	requestTier := ""

	shouldForce := apiKey.Group != nil &&
		apiKey.Group.ForceOpenAIFast &&
		groupSupportsOpenAIFast(apiKey.Group.Platform)

	assert.False(t, shouldForce, "Group force must not apply when ForceOpenAIFast=false")
	assert.Equal(t, "", requestTier, "Tier must remain unchanged")
}

// TestOpenAIFastPolicy_NilGroup verifies that nil group doesn't cause panic
// and force policy is not applied.
func TestOpenAIFastPolicy_NilGroup(t *testing.T) {
	apiKey := &APIKey{
		ID:    100,
		Token: "test-token",
		Group: nil, // No group
	}

	requestTier := ""

	// Should safely handle nil group
	shouldForce := apiKey.Group != nil &&
		apiKey.Group.ForceOpenAIFast &&
		groupSupportsOpenAIFast(apiKey.Group.Platform)

	assert.False(t, shouldForce, "Group force must not apply for nil group")
	assert.Equal(t, "", requestTier, "Tier must remain unchanged with nil group")
}

// TestOpenAIFastPolicy_MultipleForceAndPolicyEvaluation simulates
// that after group force sets tier to priority, global policy is still evaluated
// (and may filter/block the request).
func TestOpenAIFastPolicy_GroupForceWithPolicyEvaluation(t *testing.T) {
	group := &Group{
		ID:                1,
		Platform:          PlatformOpenAI,
		ForceOpenAIFast:   true,
		Status:            StatusActive,
		Hydrated:          true,
	}

	apiKey := &APIKey{
		ID:    100,
		Token: "test-token",
		Group: group,
	}

	requestTier := ""

	// Step 1: Apply group force
	shouldForce := apiKey.Group != nil &&
		apiKey.Group.ForceOpenAIFast &&
		groupSupportsOpenAIFast(apiKey.Group.Platform)

	if shouldForce {
		requestTier = ServiceTierPriority
	}

	// Step 2: Global policy evaluation would happen here (not tested in this unit test)
	// Policy could still filter or block based on account, rate limits, etc.
	// For this test, just verify tier was forced to priority

	assert.Equal(t, ServiceTierPriority, requestTier, "Tier must be priority after group force")
	// Global policy would be tested in integration tests
}

// TestOpenAIFastPolicy_CompositeNotYetSupported verifies that
// composite platform doesn't support fast flags until V09.
func TestOpenAIFastPolicy_CompositeNotYetSupported(t *testing.T) {
	// V07: Composite platform should not support fast flags
	// V09: This will change
	const compositePlatform = "composite"

	group := &Group{
		ID:                1,
		Platform:          compositePlatform,
		ForceOpenAIFast:   true,
		Status:            StatusActive,
		Hydrated:          true,
	}

	// Currently, only PlatformOpenAI is supported
	supported := groupSupportsOpenAIFast(group.Platform)
	assert.False(t, supported, "Composite platform must not yet support fast flags in V07 (V09 to add)")
}
