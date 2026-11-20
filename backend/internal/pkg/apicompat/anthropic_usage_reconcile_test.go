package apicompat

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"
)

func reconcileIntPtr(v int) *int { return &v }

func TestReconcileAnthropicUsage_PresenceRules(t *testing.T) {
	base := AnthropicUsage{InputTokens: 20, OutputTokens: 3, CacheReadInputTokens: 11, CacheCreationInputTokens: 4}
	tests := []struct {
		name  string
		patch AnthropicUsage
		want  AnthropicUsage
	}{
		{
			name:  "empty patch keeps prior values",
			patch: AnthropicUsage{},
			want:  base,
		},
		{
			name:  "hit-only keeps input and creation",
			patch: AnthropicUsage{PromptCacheHitTokens: reconcileIntPtr(15)},
			want:  AnthropicUsage{InputTokens: 20, OutputTokens: 3, CacheReadInputTokens: 15, CacheCreationInputTokens: 4},
		},
		{
			name:  "zero miss sets uncached input to zero",
			patch: AnthropicUsage{PromptCacheMissTokens: reconcileIntPtr(0)},
			want:  AnthropicUsage{InputTokens: 0, OutputTokens: 3, CacheReadInputTokens: 11, CacheCreationInputTokens: 4},
		},
		{
			name:  "negative miss is absent",
			patch: AnthropicUsage{PromptCacheMissTokens: reconcileIntPtr(-1)},
			want:  base,
		},
		{
			name:  "prompt total minus merged buckets",
			patch: AnthropicUsage{PromptTokens: 50, PromptCacheHitTokens: reconcileIntPtr(15)},
			want:  AnthropicUsage{InputTokens: 31, OutputTokens: 3, CacheReadInputTokens: 15, CacheCreationInputTokens: 4},
		},
		{
			name:  "prompt total smaller than buckets clamps at zero",
			patch: AnthropicUsage{PromptTokens: 5},
			want:  AnthropicUsage{InputTokens: 0, OutputTokens: 3, CacheReadInputTokens: 11, CacheCreationInputTokens: 4},
		},
		{
			name:  "canonical input_tokens is the fallback when no total or miss",
			patch: AnthropicUsage{InputTokens: 9},
			want:  AnthropicUsage{InputTokens: 9, OutputTokens: 3, CacheReadInputTokens: 11, CacheCreationInputTokens: 4},
		},
		{
			name:  "prompt total beats canonical input_tokens in the same patch",
			patch: AnthropicUsage{InputTokens: 9, PromptTokens: 50},
			want:  AnthropicUsage{InputTokens: 35, OutputTokens: 3, CacheReadInputTokens: 11, CacheCreationInputTokens: 4},
		},
		{
			name:  "zero and negative cache buckets never erase",
			patch: AnthropicUsage{CacheReadInputTokens: 0, CachedTokens: -2, CacheCreationInputTokens: -1},
			want:  base,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ReconcileAnthropicUsage(base, tt.patch)
			require.Equal(t, tt.want, got)
		})
	}
}

// TestReconcileAnthropicUsage_MixedFieldsContract pins the precedence when every
// uncached-input source is present in one patch: miss > total > canonical input.
func TestReconcileAnthropicUsage_MixedFieldsContract(t *testing.T) {
	base := AnthropicUsage{InputTokens: 100, CacheReadInputTokens: 10, CacheCreationInputTokens: 2}
	mixed := AnthropicUsage{
		InputTokens:           90,
		PromptTokens:          60,
		PromptCacheMissTokens: reconcileIntPtr(40),
		PromptCacheHitTokens:  reconcileIntPtr(15),
	}
	got := ReconcileAnthropicUsage(base, mixed)
	require.Equal(t, 40, got.InputTokens, "explicit miss wins over total and canonical input")
	require.Equal(t, 15, got.CacheReadInputTokens)
	require.Equal(t, 2, got.CacheCreationInputTokens)

	noMiss := mixed
	noMiss.PromptCacheMissTokens = nil
	got = ReconcileAnthropicUsage(base, noMiss)
	require.Equal(t, 43, got.InputTokens, "total minus retained cache read 15 and creation 2 wins over canonical input")

	zeroMiss := mixed
	zeroMiss.PromptCacheMissTokens = reconcileIntPtr(0)
	got = ReconcileAnthropicUsage(base, zeroMiss)
	require.Equal(t, 0, got.InputTokens, "valid explicit zero miss is authoritative")

	hitOnly := AnthropicUsage{PromptCacheHitTokens: reconcileIntPtr(15)}
	got = ReconcileAnthropicUsage(base, hitOnly)
	require.Equal(t, 100, got.InputTokens, "hit-only keeps the established uncached input")
	require.Equal(t, 15, got.CacheReadInputTokens)
}

func TestReconcileAnthropicUsage_OutputNotReducedByZero(t *testing.T) {
	got := ReconcileAnthropicUsage(AnthropicUsage{OutputTokens: 7}, AnthropicUsage{OutputTokens: 0})
	require.Equal(t, 7, got.OutputTokens)
}

func TestReconcileAnthropicUsage_DropsAliasFields(t *testing.T) {
	got := ReconcileAnthropicUsage(AnthropicUsage{}, AnthropicUsage{
		PromptTokens:         30,
		CachedTokens:         5,
		PromptTokensDetails:  &AnthropicPromptTokensDetails{CachedTokens: 5},
		PromptCacheHitTokens: reconcileIntPtr(5),
	})
	require.Equal(t, AnthropicUsage{InputTokens: 25, CacheReadInputTokens: 5}, got)
}

func TestSubtractClamped(t *testing.T) {
	require.Equal(t, 10, subtractClamped(10, 0))
	require.Equal(t, 10, subtractClamped(10, -3))
	require.Equal(t, 0, subtractClamped(10, 10))
	require.Equal(t, 0, subtractClamped(10, 11))
	require.Equal(t, 4, subtractClamped(10, 6))
}

func TestSaturatingAddTokens(t *testing.T) {
	require.Equal(t, 5, saturatingAddTokens(2, 3))
	require.Equal(t, 2, saturatingAddTokens(2, 0))
	require.Equal(t, 2, saturatingAddTokens(2, -9))
	require.Equal(t, 0, saturatingAddTokens(-4, 0))
	require.Equal(t, math.MaxInt, saturatingAddTokens(math.MaxInt, 1))
	require.Equal(t, math.MaxInt, saturatingAddTokens(math.MaxInt-1, math.MaxInt))
	require.Equal(t, math.MaxInt, saturatingAddTokens(math.MaxInt, math.MaxInt))
}
