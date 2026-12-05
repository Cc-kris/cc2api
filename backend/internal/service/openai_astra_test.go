package service

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNormalizeKnownOpenAICodexModelGPT6Astra(t *testing.T) {
	for _, model := range []string{"gpt-6-astra", "openai/gpt-6-astra", "OPENAI/GPT-6_ASTRA", "gpt-6", "openai/gpt-6"} {
		require.Equal(t, "gpt-6-astra", normalizeKnownOpenAICodexModel(model), model)
		require.Equal(t, "gpt-6-astra", normalizeCodexModel(model), model)
	}
}

func TestGPT6AstraConfiguredDescriptor(t *testing.T) {
	astra := newConfiguredCodexModelDescriptor("gpt-6-astra")
	require.Equal(t, "GPT-6 Astra", astra.DisplayName)
	require.True(t, strings.HasPrefix(strings.TrimSpace(astra.ModelMessages.InstructionsTemplate), "You are Codex, an agent based on GPT-6."))
	require.NotNil(t, astra.DefaultReasoningLevel)
	require.Equal(t, "medium", *astra.DefaultReasoningLevel)
	require.Equal(t, []string{"low", "medium", "high", "xhigh", "max", "ultra"}, effortsFromConfiguredCodexLevels(astra.SupportedReasoningLevels))
	require.NotNil(t, astra.MultiAgentReasoningEffort)
	require.Equal(t, "xhigh", *astra.MultiAgentReasoningEffort)
	require.Equal(t, "v2", astra.MultiAgentVersion)
	require.NotContains(t, astra.SupportedReasoningLevels, configuredCodexReasoningLevel{Effort: "none"})
	require.NotContains(t, astra.SupportedReasoningLevels, configuredCodexReasoningLevel{Effort: "minimal"})
	require.Len(t, astra.ServiceTiers, 1)
	require.Equal(t, "priority", astra.ServiceTiers[0].ID)
	require.True(t, astra.SupportsParallelToolCalls)
	require.True(t, astra.SupportVerbosity)
	require.Equal(t, int64(1_050_000), astra.ContextWindow)
	require.Equal(t, int64(1_050_000), astra.MaxContextWindow)
	require.Equal(t, configuredCodexTruncationPolicy{Mode: "tokens", Limit: 10_000}, astra.TruncationPolicy)

	gpt6 := newConfiguredCodexModelDescriptor("gpt-6")
	require.Equal(t, "GPT-6 (Astra)", gpt6.DisplayName)
	require.True(t, strings.HasPrefix(strings.TrimSpace(gpt6.ModelMessages.InstructionsTemplate), "You are Codex, an agent based on GPT-6."))
	require.Equal(t, []string{"low", "medium", "high", "xhigh", "max", "ultra"}, effortsFromConfiguredCodexLevels(gpt6.SupportedReasoningLevels))
	require.NotNil(t, gpt6.MultiAgentReasoningEffort)
	require.Equal(t, "xhigh", *gpt6.MultiAgentReasoningEffort)
	require.Equal(t, int64(1_050_000), gpt6.ContextWindow)
}

func TestNormalizeOpenAIReasoningEffortAstraKeepsMax(t *testing.T) {
	for _, model := range []string{"gpt-6-astra", "openai/gpt-6-astra", "gpt-6", "openai/gpt-6"} {
		require.Equal(t, "max", normalizeOpenAIReasoningEffortForModel("max", model), model)
	}
	require.Equal(t, "xhigh", normalizeOpenAIReasoningEffortForModel("max", "gpt-5.3-codex"))
}
