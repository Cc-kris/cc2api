package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAnthropicUsageDecode_MalformedAliasIsAbsent(t *testing.T) {
	var u AnthropicUsage
	require.NoError(t, json.Unmarshal([]byte(`{"output_tokens":8,"cache_read_input_tokens":11,"prompt_tokens":"40","cached_tokens":"15","prompt_cache_hit_tokens":"x","prompt_cache_miss_tokens":1.5,"prompt_tokens_details":"bad"}`), &u))
	require.Equal(t, 8, u.OutputTokens)
	require.Equal(t, 11, u.CacheReadInputTokens)
	require.Equal(t, 0, u.PromptTokens)
	require.Equal(t, 0, u.CachedTokens)
	require.Nil(t, u.PromptCacheHitTokens)
	require.Nil(t, u.PromptCacheMissTokens)
	require.Nil(t, u.PromptTokensDetails)
}

func TestAnthropicUsageDecode_ExplicitZeroAndNullDistinct(t *testing.T) {
	var zero AnthropicUsage
	require.NoError(t, json.Unmarshal([]byte(`{"prompt_cache_miss_tokens":0,"prompt_tokens_details":{"cached_tokens":0}}`), &zero))
	require.NotNil(t, zero.PromptCacheMissTokens)
	require.Equal(t, 0, *zero.PromptCacheMissTokens)
	require.NotNil(t, zero.PromptTokensDetails)

	var null AnthropicUsage
	require.NoError(t, json.Unmarshal([]byte(`{"prompt_cache_miss_tokens":null,"prompt_tokens_details":null}`), &null))
	require.Nil(t, null.PromptCacheMissTokens)
	require.Nil(t, null.PromptTokensDetails)
}

func TestAnthropicUsageDecode_CanonicalStaysStrict(t *testing.T) {
	var u AnthropicUsage
	require.Error(t, json.Unmarshal([]byte(`{"input_tokens":"x","prompt_tokens":40}`), &u))
}

func TestAnthropicUsageDecode_EventKeepsCanonicalOutputOnBadAlias(t *testing.T) {
	var evt AnthropicStreamEvent
	require.NoError(t, json.Unmarshal([]byte(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":8,"prompt_tokens":"40"}}`), &evt))
	require.NotNil(t, evt.Usage)
	require.Equal(t, 8, evt.Usage.OutputTokens)
	require.Equal(t, "end_turn", evt.Delta.StopReason)
}
