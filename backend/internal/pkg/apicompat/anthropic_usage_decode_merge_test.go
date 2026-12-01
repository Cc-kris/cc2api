package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestAnthropicUsageDecode_OmittedKeysKeepPriorValues pins the encoding/json
// merge contract. Decoding into an already-populated AnthropicUsage must leave
// keys absent from the input untouched.
func TestAnthropicUsageDecode_OmittedKeysKeepPriorValues(t *testing.T) {
	u := AnthropicUsage{InputTokens: 20, CacheReadInputTokens: 11, CacheCreationInputTokens: 4, PromptTokens: 9}
	require.NoError(t, json.Unmarshal([]byte(`{"output_tokens":8}`), &u))
	require.Equal(t, 20, u.InputTokens)
	require.Equal(t, 8, u.OutputTokens)
	require.Equal(t, 11, u.CacheReadInputTokens)
	require.Equal(t, 4, u.CacheCreationInputTokens)
	require.Equal(t, 9, u.PromptTokens)
}

// TestAnthropicUsageDecode_MatchesStdlibForCanonical checks that a canonical-only
// object decodes to the same value as the default struct decoder.
func TestAnthropicUsageDecode_MatchesStdlibForCanonical(t *testing.T) {
	type plain struct {
		InputTokens              int `json:"input_tokens"`
		OutputTokens             int `json:"output_tokens"`
		CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
		CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	}
	payload := []byte(`{"INPUT_tokens":7,"output_tokens":3,"cache_read_input_tokens":5}`)
	var got AnthropicUsage
	var want plain
	require.NoError(t, json.Unmarshal(payload, &got))
	require.NoError(t, json.Unmarshal(payload, &want))
	require.Equal(t, want.InputTokens, got.InputTokens)
	require.Equal(t, want.OutputTokens, got.OutputTokens)
	require.Equal(t, want.CacheReadInputTokens, got.CacheReadInputTokens)
	require.Equal(t, want.CacheCreationInputTokens, got.CacheCreationInputTokens)
	require.Nil(t, got.PromptCacheMissTokens)
	require.Nil(t, got.PromptTokensDetails)
}

// TestAnthropicUsageDecode_CanonicalOnlyAllocations measures the canonical-only
// hot path. Alias RawMessage fields that are absent must not allocate.
func TestAnthropicUsageDecode_CanonicalOnlyAllocations(t *testing.T) {
	payload := []byte(`{"input_tokens":20,"output_tokens":8,"cache_read_input_tokens":11,"cache_creation_input_tokens":4}`)
	allocs := testing.AllocsPerRun(200, func() {
		var u AnthropicUsage
		_ = json.Unmarshal(payload, &u)
	})
	t.Logf("canonical-only AnthropicUsage decode allocs/op=%.1f", allocs)
	// Measured 2.0 allocs/op on this decoder. The bound of 12 is a loose guard
	// against regression to map-based or per-key allocation, not a tight budget.
	require.LessOrEqual(t, allocs, float64(12))
}
