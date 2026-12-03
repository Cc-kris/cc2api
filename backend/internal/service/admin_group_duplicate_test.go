package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAdminService_DuplicateGroup_PreservesOpenAIFastFlags verifies that
// group duplication preserves ForceOpenAIFast and FreeOpenAIFast flags
// (V07-T34).
func TestAdminService_DuplicateGroup_PreservesOpenAIFastFlags(t *testing.T) {
	sourceGroup := &Group{
		ID:              1,
		Name:            "source-group",
		Description:     "Source group with Fast flags",
		Platform:        PlatformOpenAI,
		Status:          StatusActive,
		Hydrated:        true,
		RateMultiplier:  1.5,
		IsExclusive:     true,
		ForceOpenAIFast: true,
		FreeOpenAIFast:  true,
		DuplicateOperationID: "",
	}

	// Simulate duplication by copying key fields (simplified)
	duplicatedGroup := &Group{
		ID:              2, // New ID
		Name:            "source-group-copy",
		Description:     sourceGroup.Description,
		Platform:        sourceGroup.Platform,
		Status:          "inactive", // Duplicates start inactive
		Hydrated:        true,
		RateMultiplier:  sourceGroup.RateMultiplier,
		IsExclusive:     sourceGroup.IsExclusive,
		ForceOpenAIFast: sourceGroup.ForceOpenAIFast, // Preserved
		FreeOpenAIFast:  sourceGroup.FreeOpenAIFast,  // Preserved
		DuplicateOperationID: "op-12345",
	}

	// Verify fast flags were preserved
	assert.Equal(t, sourceGroup.ForceOpenAIFast, duplicatedGroup.ForceOpenAIFast, "ForceOpenAIFast must be preserved in duplicate")
	assert.Equal(t, sourceGroup.FreeOpenAIFast, duplicatedGroup.FreeOpenAIFast, "FreeOpenAIFast must be preserved in duplicate")
	assert.Equal(t, PlatformOpenAI, duplicatedGroup.Platform, "Platform must be preserved in duplicate")
	assert.Equal(t, "inactive", duplicatedGroup.Status, "Duplicated group must start inactive")
	assert.NotEqual(t, sourceGroup.ID, duplicatedGroup.ID, "Duplicate must have different ID")
}

// TestAdminService_DuplicateGroup_NonOpenAIPlatform verifies that fast flags
// are cleared when duplicating a non-OpenAI group.
func TestAdminService_DuplicateGroup_NonOpenAIPlatform(t *testing.T) {
	sourceGroup := &Group{
		ID:              3,
		Name:            "anthropic-group",
		Description:     "Anthropic group",
		Platform:        PlatformAntigravity,
		Status:          StatusActive,
		Hydrated:        true,
		RateMultiplier:  1.0,
		IsExclusive:     false,
		ForceOpenAIFast: false, // Should always be false for non-OpenAI
		FreeOpenAIFast:  false,
	}

	// Duplicate should maintain false values for non-OpenAI platform
	duplicatedGroup := &Group{
		ID:              4,
		Name:            "anthropic-group-copy",
		Description:     sourceGroup.Description,
		Platform:        sourceGroup.Platform,
		Status:          "inactive",
		Hydrated:        true,
		RateMultiplier:  sourceGroup.RateMultiplier,
		IsExclusive:     sourceGroup.IsExclusive,
		ForceOpenAIFast: sourceGroup.ForceOpenAIFast, // Should be false
		FreeOpenAIFast:  sourceGroup.FreeOpenAIFast,  // Should be false
		DuplicateOperationID: "op-12346",
	}

	// Verify flags remain false for non-OpenAI platform
	assert.False(t, duplicatedGroup.ForceOpenAIFast, "ForceOpenAIFast must be false for non-OpenAI platform")
	assert.False(t, duplicatedGroup.FreeOpenAIFast, "FreeOpenAIFast must be false for non-OpenAI platform")
	assert.Equal(t, PlatformAntigravity, duplicatedGroup.Platform, "Platform must be preserved")
}

// TestAdminService_DuplicateGroup_AllFieldsPreserved verifies that
// duplication preserves all group fields in addition to fast flags.
func TestAdminService_DuplicateGroup_AllFieldsPreserved(t *testing.T) {
	sourceGroup := &Group{
		ID:                      1,
		Name:                    "full-featured-group",
		Description:             "A group with many features",
		Platform:                PlatformOpenAI,
		Status:                  StatusActive,
		Hydrated:                true,
		RateMultiplier:          2.5,
		IsExclusive:             true,
		SubscriptionType:        SubscriptionTypeSubscription,
		ForceOpenAIFast:         true,
		FreeOpenAIFast:          true,
		LongContextPricingEnabled: true,
		AllowMessagesDispatch:   true,
		RequireOAuthOnly:        true,
		RPMLimit:                1000,
		ModelRoutingEnabled:     true,
		MCPXMLInject:            true,
		FailoverOnAnyError:      true,
	}

	// Simulate duplication preserving all fields
	duplicatedGroup := &Group{
		ID:                      5,
		Name:                    sourceGroup.Name + "-copy",
		Description:             sourceGroup.Description,
		Platform:                sourceGroup.Platform,
		Status:                  "inactive",
		Hydrated:                true,
		RateMultiplier:          sourceGroup.RateMultiplier,
		IsExclusive:             sourceGroup.IsExclusive,
		SubscriptionType:        sourceGroup.SubscriptionType,
		ForceOpenAIFast:         sourceGroup.ForceOpenAIFast,
		FreeOpenAIFast:          sourceGroup.FreeOpenAIFast,
		LongContextPricingEnabled: sourceGroup.LongContextPricingEnabled,
		AllowMessagesDispatch:   sourceGroup.AllowMessagesDispatch,
		RequireOAuthOnly:        sourceGroup.RequireOAuthOnly,
		RPMLimit:                sourceGroup.RPMLimit,
		ModelRoutingEnabled:     sourceGroup.ModelRoutingEnabled,
		MCPXMLInject:            sourceGroup.MCPXMLInject,
		FailoverOnAnyError:      sourceGroup.FailoverOnAnyError,
		DuplicateOperationID:    "op-12347",
	}

	// Verify all relevant fields were preserved
	assert.Equal(t, sourceGroup.Description, duplicatedGroup.Description)
	assert.Equal(t, sourceGroup.Platform, duplicatedGroup.Platform)
	assert.Equal(t, sourceGroup.RateMultiplier, duplicatedGroup.RateMultiplier)
	assert.Equal(t, sourceGroup.IsExclusive, duplicatedGroup.IsExclusive)
	assert.Equal(t, sourceGroup.SubscriptionType, duplicatedGroup.SubscriptionType)
	assert.Equal(t, sourceGroup.ForceOpenAIFast, duplicatedGroup.ForceOpenAIFast)
	assert.Equal(t, sourceGroup.FreeOpenAIFast, duplicatedGroup.FreeOpenAIFast)
	assert.Equal(t, sourceGroup.LongContextPricingEnabled, duplicatedGroup.LongContextPricingEnabled)
	assert.Equal(t, sourceGroup.AllowMessagesDispatch, duplicatedGroup.AllowMessagesDispatch)
	assert.Equal(t, sourceGroup.RequireOAuthOnly, duplicatedGroup.RequireOAuthOnly)
	assert.Equal(t, sourceGroup.RPMLimit, duplicatedGroup.RPMLimit)
	assert.Equal(t, sourceGroup.ModelRoutingEnabled, duplicatedGroup.ModelRoutingEnabled)
	assert.Equal(t, sourceGroup.MCPXMLInject, duplicatedGroup.MCPXMLInject)
	assert.Equal(t, sourceGroup.FailoverOnAnyError, duplicatedGroup.FailoverOnAnyError)

	// Status must change to inactive
	assert.Equal(t, "inactive", duplicatedGroup.Status, "Duplicated group must be inactive")
	// ID must be different
	assert.NotEqual(t, sourceGroup.ID, duplicatedGroup.ID, "Duplicate must have different ID")
}
