package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestChannel_IsBedrockCCCompatEnabled_Enabled(t *testing.T) {
	c := &Channel{
		FeaturesConfig: map[string]any{
			featureKeyBedrockCCCompat: true,
		},
	}
	require.True(t, c.IsBedrockCCCompatEnabled("bedrock"))
}

func TestChannel_IsBedrockCCCompatEnabled_AppliesToAllPlatforms(t *testing.T) {
	c := &Channel{
		FeaturesConfig: map[string]any{
			featureKeyBedrockCCCompat: true,
		},
	}
	require.True(t, c.IsBedrockCCCompatEnabled("anthropic"))
	require.True(t, c.IsBedrockCCCompatEnabled("openai"))
	require.True(t, c.IsBedrockCCCompatEnabled(""))
}

func TestChannel_IsBedrockCCCompatEnabled_Disabled(t *testing.T) {
	c := &Channel{
		FeaturesConfig: map[string]any{
			featureKeyBedrockCCCompat: false,
		},
	}
	require.False(t, c.IsBedrockCCCompatEnabled("bedrock"))
}

func TestChannel_IsBedrockCCCompatEnabled_NilFeaturesConfig(t *testing.T) {
	c := &Channel{FeaturesConfig: nil}
	require.False(t, c.IsBedrockCCCompatEnabled("bedrock"))
}

func TestChannel_IsBedrockCCCompatEnabled_NilChannel(t *testing.T) {
	var c *Channel
	require.False(t, c.IsBedrockCCCompatEnabled("bedrock"))
}

func TestChannel_IsBedrockCCCompatEnabled_WrongType(t *testing.T) {
	c := &Channel{
		FeaturesConfig: map[string]any{
			featureKeyBedrockCCCompat: "yes",
		},
	}
	require.False(t, c.IsBedrockCCCompatEnabled("bedrock"))
}

func TestChannel_IsBedrockCCCompatEnabled_PerPlatformMapEnabledForMatchingPlatform(t *testing.T) {
	c := &Channel{
		FeaturesConfig: map[string]any{
			featureKeyBedrockCCCompat: map[string]any{"anthropic": true},
		},
	}
	require.True(t, c.IsBedrockCCCompatEnabled("anthropic"))
}

func TestChannel_IsBedrockCCCompatEnabled_PerPlatformMapDoesNotLeakToOtherPlatforms(t *testing.T) {
	c := &Channel{
		FeaturesConfig: map[string]any{
			featureKeyBedrockCCCompat: map[string]any{"anthropic": true},
		},
	}
	require.False(t, c.IsBedrockCCCompatEnabled("openai"))
	require.False(t, c.IsBedrockCCCompatEnabled("gemini"))
	require.False(t, c.IsBedrockCCCompatEnabled(""))
}

func TestChannel_IsBedrockCCCompatEnabled_PerPlatformMapFalseValueDisabled(t *testing.T) {
	c := &Channel{
		FeaturesConfig: map[string]any{
			featureKeyBedrockCCCompat: map[string]any{"anthropic": false},
		},
	}
	require.False(t, c.IsBedrockCCCompatEnabled("anthropic"))
}

func TestChannel_IsBedrockCCCompatEnabled_PerPlatformMapNonBoolValueDisabled(t *testing.T) {
	c := &Channel{
		FeaturesConfig: map[string]any{
			featureKeyBedrockCCCompat: map[string]any{"anthropic": "true"},
		},
	}
	require.False(t, c.IsBedrockCCCompatEnabled("anthropic"))
}

func TestChannel_IsBedrockCCCompatEnabled_LegacyBoolStillAppliesToAnyPlatform(t *testing.T) {
	c := &Channel{
		FeaturesConfig: map[string]any{
			featureKeyBedrockCCCompat: true,
		},
	}
	require.True(t, c.IsBedrockCCCompatEnabled("anthropic"))
	require.True(t, c.IsBedrockCCCompatEnabled("openai"))
}

func TestChannel_IsBedrockCCCompatEnabled_MissingKey(t *testing.T) {
	c := &Channel{
		FeaturesConfig: map[string]any{
			"other_feature": true,
		},
	}
	require.False(t, c.IsBedrockCCCompatEnabled("bedrock"))
}
