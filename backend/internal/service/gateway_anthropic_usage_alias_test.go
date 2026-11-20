//go:build unit

package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func usageAliasIntPtr(v int) *int { return &v }

func TestMergeAnthropicUsage_OpenAIAliases(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		start  ClaudeUsage
		patch  apicompat.AnthropicUsage
		expect ClaudeUsage
	}{
		{
			name:   "hit-only late event preserves input and creation",
			start:  ClaudeUsage{InputTokens: 20, CacheCreationInputTokens: 4, CacheReadInputTokens: 11},
			patch:  apicompat.AnthropicUsage{PromptCacheHitTokens: usageAliasIntPtr(15)},
			expect: ClaudeUsage{InputTokens: 20, CacheCreationInputTokens: 4, CacheReadInputTokens: 15},
		},
		{
			name:   "cached-only late event preserves input and creation",
			start:  ClaudeUsage{InputTokens: 20, CacheCreationInputTokens: 4, CacheReadInputTokens: 11},
			patch:  apicompat.AnthropicUsage{PromptTokensDetails: &apicompat.AnthropicPromptTokensDetails{CachedTokens: 15}},
			expect: ClaudeUsage{InputTokens: 20, CacheCreationInputTokens: 4, CacheReadInputTokens: 15},
		},
		{
			name:   "prompt total derives uncached from merged cache buckets",
			start:  ClaudeUsage{CacheCreationInputTokens: 4},
			patch:  apicompat.AnthropicUsage{PromptTokens: 30, PromptCacheHitTokens: usageAliasIntPtr(15)},
			expect: ClaudeUsage{InputTokens: 11, CacheCreationInputTokens: 4, CacheReadInputTokens: 15},
		},
		{
			name:   "prompt total clamps negative uncached to zero",
			start:  ClaudeUsage{},
			patch:  apicompat.AnthropicUsage{PromptTokens: 10, CachedTokens: 15},
			expect: ClaudeUsage{InputTokens: 0, CacheReadInputTokens: 15},
		},
		{
			name:   "explicit zero miss is a valid uncached value",
			start:  ClaudeUsage{InputTokens: 20},
			patch:  apicompat.AnthropicUsage{PromptCacheMissTokens: usageAliasIntPtr(0)},
			expect: ClaudeUsage{InputTokens: 0},
		},
		{
			name:   "explicit miss sets uncached input",
			start:  ClaudeUsage{InputTokens: 20},
			patch:  apicompat.AnthropicUsage{PromptCacheMissTokens: usageAliasIntPtr(7), PromptCacheHitTokens: usageAliasIntPtr(15)},
			expect: ClaudeUsage{InputTokens: 7, CacheReadInputTokens: 15},
		},
		{
			name:   "negative miss is ignored",
			start:  ClaudeUsage{InputTokens: 20},
			patch:  apicompat.AnthropicUsage{PromptCacheMissTokens: usageAliasIntPtr(-1)},
			expect: ClaudeUsage{InputTokens: 20},
		},
		{
			name:   "prompt total beats native input_tokens",
			start:  ClaudeUsage{},
			patch:  apicompat.AnthropicUsage{InputTokens: 9, PromptTokens: 30, CachedTokens: 15},
			expect: ClaudeUsage{InputTokens: 15, CacheReadInputTokens: 15},
		},
		{
			name:   "zero cache read does not erase earlier cache read",
			start:  ClaudeUsage{CacheReadInputTokens: 11},
			patch:  apicompat.AnthropicUsage{CachedTokens: 0, PromptCacheHitTokens: usageAliasIntPtr(0)},
			expect: ClaudeUsage{CacheReadInputTokens: 11},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := tt.start
			mergeAnthropicUsage(&got, tt.patch)
			require.Equal(t, tt.expect.InputTokens, got.InputTokens, "input")
			require.Equal(t, tt.expect.CacheReadInputTokens, got.CacheReadInputTokens, "cache read")
			require.Equal(t, tt.expect.CacheCreationInputTokens, got.CacheCreationInputTokens, "cache creation")
		})
	}
}

func TestHandleCCStreamingFromAnthropic_OpenAIAliasLateCacheKeepsInput(t *testing.T) {
	t.Parallel()

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)

	reasoningEffort := "medium"
	resp := &http.Response{
		Header: http.Header{"x-request-id": []string{"rid_cc_alias_cache"}},
		Body: io.NopCloser(strings.NewReader(strings.Join([]string{
			`event: message_start`,
			`data: {"type":"message_start","message":{"id":"msg_a","type":"message","role":"assistant","content":[],"model":"claude-sonnet-4.5","stop_reason":"","usage":{"input_tokens":20,"cache_read_input_tokens":11,"cache_creation_input_tokens":4}}}`,
			``,
			`event: content_block_start`,
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":"hello"}}`,
			``,
			`event: message_delta`,
			`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":8,"prompt_cache_hit_tokens":15}}`,
			``,
			`event: message_stop`,
			`data: {"type":"message_stop"}`,
			``,
		}, "\n"))),
	}

	svc := &GatewayService{}
	result, err := svc.handleCCStreamingFromAnthropic(resp, c, "gpt-5", "claude-sonnet-4.5", &reasoningEffort, time.Now(), true)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 20, result.Usage.InputTokens, "hit-only late event must not zero input")
	require.Equal(t, 8, result.Usage.OutputTokens)
	require.Equal(t, 15, result.Usage.CacheReadInputTokens)
	require.Equal(t, 4, result.Usage.CacheCreationInputTokens)
	require.Contains(t, rec.Body.String(), `[DONE]`)
}

func TestHandleResponsesStreamingResponse_OpenAIAliasPromptTotalDerivesInput(t *testing.T) {
	t.Parallel()

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)

	resp := &http.Response{
		Header: http.Header{"x-request-id": []string{"rid_resp_alias_total"}},
		Body: io.NopCloser(strings.NewReader(strings.Join([]string{
			`event: message_start`,
			`data: {"type":"message_start","message":{"id":"msg_b","type":"message","role":"assistant","content":[],"model":"claude-sonnet-4.5","stop_reason":"","usage":{"input_tokens":0,"cache_creation_input_tokens":4}}}`,
			``,
			`event: content_block_start`,
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":"hello"}}`,
			``,
			`event: message_delta`,
			`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":8,"prompt_tokens":30,"prompt_cache_hit_tokens":15}}`,
			``,
			`event: message_stop`,
			`data: {"type":"message_stop"}`,
			``,
		}, "\n"))),
	}

	svc := &GatewayService{}
	result, err := svc.handleResponsesStreamingResponse(resp, c, "claude-sonnet-4.5", "claude-sonnet-4.5", nil, time.Now(), apicompat.ResponsesClientToolMapping{})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 11, result.Usage.InputTokens, "prompt total minus merged cache read and creation")
	require.Equal(t, 8, result.Usage.OutputTokens)
	require.Equal(t, 15, result.Usage.CacheReadInputTokens)
	require.Equal(t, 4, result.Usage.CacheCreationInputTokens)
	require.Contains(t, rec.Body.String(), `response.completed`)
}
