package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestSparkShadowAccountCreationRouting verifies the basic properties of shadow accounts
func TestSparkShadowAccountCreationRouting(t *testing.T) {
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
}
