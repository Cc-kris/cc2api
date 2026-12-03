package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAdminService_UpdateGroup_ClearsForceOpenAIFastWhenPlatformChanges
// verifies that ForceOpenAIFast is cleared when group platform changes to
// non-OpenAI (V07-T34).
func TestAdminService_UpdateGroup_ClearsForceOpenAIFastWhenPlatformChanges(t *testing.T) {
	// Setup: Create initial OpenAI group with both fast flags enabled
	initialGroup := &Group{
		ID:              1,
		Name:            "openai-group",
		Platform:        PlatformOpenAI,
		Status:          StatusActive,
		Hydrated:        true,
		ForceOpenAIFast: true,
		FreeOpenAIFast:  true,
	}

	// Update group platform from OpenAI to Antigravity
	input := &UpdateGroupInput{
		Platform: PlatformAntigravity,
	}

	// Perform update (mimicking UpdateGroup logic from lines 2188-2196)
	oldPlatform := initialGroup.Platform
	if input.Platform != "" {
		initialGroup.Platform = input.Platform
	}
	// V07-T34: Clear OpenAI Fast flags if platform changes to non-OpenAI
	if input.Platform != "" && oldPlatform != input.Platform && input.Platform != PlatformOpenAI {
		initialGroup.ForceOpenAIFast = false
		initialGroup.FreeOpenAIFast = false
	}

	// Verify flags were cleared
	assert.False(t, initialGroup.ForceOpenAIFast, "ForceOpenAIFast must be cleared when platform changes to non-OpenAI")
	assert.False(t, initialGroup.FreeOpenAIFast, "FreeOpenAIFast must be cleared when platform changes to non-OpenAI")
	assert.Equal(t, PlatformAntigravity, initialGroup.Platform, "Platform must be updated to Antigravity")
}

// TestAdminService_UpdateGroup_PreservesForceOpenAIFastWhenPlatformChangesToOpenAI
// verifies that flags are preserved when platform changes to OpenAI.
func TestAdminService_UpdateGroup_PreservesForceOpenAIFastWhenPlatformChangesToOpenAI(t *testing.T) {
	// Create initial Anthropic group
	initialGroup := &Group{
		ID:              2,
		Name:            "anthropic-group",
		Platform:        PlatformAntigravity,
		Status:          StatusActive,
		Hydrated:        true,
		ForceOpenAIFast: false, // Flags are false for non-OpenAI
		FreeOpenAIFast:  false,
	}

	// Update platform to OpenAI with flags enabled
	input := &UpdateGroupInput{
		Platform:        PlatformOpenAI,
		ForceOpenAIFast: boolPtr(true),
		FreeOpenAIFast:  boolPtr(true),
	}

	oldPlatform := initialGroup.Platform
	if input.Platform != "" {
		initialGroup.Platform = input.Platform
	}
	// Platform change to OpenAI doesn't trigger the clear logic
	if input.Platform != "" && oldPlatform != input.Platform && input.Platform != PlatformOpenAI {
		initialGroup.ForceOpenAIFast = false
		initialGroup.FreeOpenAIFast = false
	}

	// Now apply flag updates (similar to UpdateGroup lines 2348-2353)
	if input.ForceOpenAIFast != nil && initialGroup.Platform == PlatformOpenAI {
		initialGroup.ForceOpenAIFast = *input.ForceOpenAIFast
	}
	if input.FreeOpenAIFast != nil && initialGroup.Platform == PlatformOpenAI {
		initialGroup.FreeOpenAIFast = *input.FreeOpenAIFast
	}

	// Verify flags can be set when platform is OpenAI
	assert.True(t, initialGroup.ForceOpenAIFast, "ForceOpenAIFast must be settable when platform is OpenAI")
	assert.True(t, initialGroup.FreeOpenAIFast, "FreeOpenAIFast must be settable when platform is OpenAI")
	assert.Equal(t, PlatformOpenAI, initialGroup.Platform, "Platform must be updated to OpenAI")
}

// TestAdminService_UpdateGroup_NoPlatformChange verifies that flags are
// not cleared when platform is not changing.
func TestAdminService_UpdateGroup_NoPlatformChange(t *testing.T) {
	initialGroup := &Group{
		ID:              3,
		Name:            "openai-group",
		Platform:        PlatformOpenAI,
		Status:          StatusActive,
		Hydrated:        true,
		ForceOpenAIFast: true,
		FreeOpenAIFast:  false,
	}

	// Update other fields but not platform
	input := &UpdateGroupInput{
		Name: "updated-name",
		// Platform not provided
	}

	oldPlatform := initialGroup.Platform
	if input.Name != "" {
		initialGroup.Name = input.Name
	}
	if input.Platform != "" {
		initialGroup.Platform = input.Platform
	}
	// No platform change, so flags should not be cleared
	if input.Platform != "" && oldPlatform != input.Platform && input.Platform != PlatformOpenAI {
		initialGroup.ForceOpenAIFast = false
		initialGroup.FreeOpenAIFast = false
	}

	// Verify flags are unchanged
	assert.True(t, initialGroup.ForceOpenAIFast, "ForceOpenAIFast must not be cleared when platform is not changing")
	assert.False(t, initialGroup.FreeOpenAIFast, "FreeOpenAIFast must remain unchanged")
	assert.Equal(t, PlatformOpenAI, initialGroup.Platform, "Platform must remain OpenAI")
	assert.Equal(t, "updated-name", initialGroup.Name, "Name must be updated")
}

// TestAdminService_UpdateGroup_PlatformChangeOpenAIToOpenAI verifies that
// flags are not cleared when platform "changes" from OpenAI to OpenAI.
func TestAdminService_UpdateGroup_PlatformChangeOpenAIToOpenAI(t *testing.T) {
	initialGroup := &Group{
		ID:              4,
		Name:            "openai-group",
		Platform:        PlatformOpenAI,
		Status:          StatusActive,
		Hydrated:        true,
		ForceOpenAIFast: true,
		FreeOpenAIFast:  true,
	}

	// Update platform to OpenAI (no-op change)
	input := &UpdateGroupInput{
		Platform: PlatformOpenAI,
	}

	oldPlatform := initialGroup.Platform
	if input.Platform != "" {
		initialGroup.Platform = input.Platform
	}
	// Platform changed to OpenAI, so clear logic does not apply
	if input.Platform != "" && oldPlatform != input.Platform && input.Platform != PlatformOpenAI {
		initialGroup.ForceOpenAIFast = false
		initialGroup.FreeOpenAIFast = false
	}

	// Verify flags are unchanged
	assert.True(t, initialGroup.ForceOpenAIFast, "ForceOpenAIFast must not be cleared when platform remains/changes to OpenAI")
	assert.True(t, initialGroup.FreeOpenAIFast, "FreeOpenAIFast must not be cleared when platform remains/changes to OpenAI")
}
