//go:build unit

package service

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/stretchr/testify/require"
)

// TestMergeAnthropicUsageLegacy_IgnoresAliasesForAntigravity pins the default
// provider control. Antigravity keeps the pre-alias merge, so OpenAI-style
// alias counts must not change its billing.
func TestMergeAnthropicUsageLegacy_IgnoresAliasesForAntigravity(t *testing.T) {
	got := ClaudeUsage{InputTokens: 50}
	mergeAnthropicUsageLegacy(&got, apicompat.AnthropicUsage{
		OutputTokens:          3,
		PromptCacheHitTokens:  usageAliasIntPtr(15),
		PromptCacheMissTokens: usageAliasIntPtr(0),
		PromptTokens:          40,
		CachedTokens:          10,
	})
	require.Equal(t, ClaudeUsage{InputTokens: 50, OutputTokens: 3}, got)
}

// TestMergeAnthropicUsage_AliasesApplyOnAnthropicPath pins the opt-in side on
// the same input, so the two merges can be compared directly.
func TestMergeAnthropicUsage_AliasesApplyOnAnthropicPath(t *testing.T) {
	got := ClaudeUsage{InputTokens: 50}
	mergeAnthropicUsage(&got, apicompat.AnthropicUsage{
		OutputTokens:          3,
		PromptCacheHitTokens:  usageAliasIntPtr(15),
		PromptCacheMissTokens: usageAliasIntPtr(0),
	})
	require.Equal(t, ClaudeUsage{InputTokens: 0, OutputTokens: 3, CacheReadInputTokens: 15}, got)
}
