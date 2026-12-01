package apicompat

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// runUsageStream feeds a message_start with startUsage, an optional
// message_delta with deltaUsage, and a message_stop through a fresh state. It
// returns the state and the usage on the terminal response.completed event.
func runUsageStream(t *testing.T, aliasUsage bool, startUsage AnthropicUsage, deltaUsage *AnthropicUsage) (*AnthropicEventToResponsesState, *ResponsesUsage) {
	t.Helper()
	state := NewAnthropicEventToResponsesState()
	state.Model = "claude-sonnet-4-5"
	state.AliasUsage = aliasUsage

	var completed *ResponsesUsage
	feed := func(evt *AnthropicStreamEvent) {
		for _, out := range AnthropicEventToResponsesEvents(evt, state) {
			if out.Type == "response.completed" && out.Response != nil {
				completed = out.Response.Usage
			}
		}
	}
	feed(&AnthropicStreamEvent{Type: "message_start", Message: &AnthropicResponse{ID: "msg_1", Model: "claude-sonnet-4-5", Usage: startUsage}})
	if deltaUsage != nil {
		feed(&AnthropicStreamEvent{Type: "message_delta", Usage: deltaUsage})
	}
	feed(&AnthropicStreamEvent{Type: "message_stop"})
	require.NotNil(t, completed, "response.completed must carry usage")
	return state, completed
}

func TestAnthropicUsageAliasOptIn_LateHitOnlyAndZeroMiss(t *testing.T) {
	start := AnthropicUsage{InputTokens: 50}
	late := &AnthropicUsage{OutputTokens: 3, PromptCacheHitTokens: usageIntPtr(15), PromptCacheMissTokens: usageIntPtr(0)}

	// Default (provider not opted in): aliases are ignored, so the earlier
	// uncached input survives and the hit count never reaches the wire.
	st, wire := runUsageStream(t, false, start, late)
	require.Equal(t, 50, st.InputTokens)
	require.Equal(t, 0, st.CacheReadInputTokens)
	require.Equal(t, 50, wire.InputTokens)
	require.Equal(t, 53, wire.TotalTokens)

	// Opted in: zero miss is an explicit authoritative uncached count, and the
	// hit count becomes cache read.
	st, wire = runUsageStream(t, true, start, late)
	require.Equal(t, 0, st.InputTokens)
	require.Equal(t, 15, st.CacheReadInputTokens)
	require.Equal(t, 15, wire.InputTokens)
	require.Equal(t, 18, wire.TotalTokens)
}

func TestAnthropicUsageAliasOptIn_HitOnlyKeepsEarlierInput(t *testing.T) {
	start := AnthropicUsage{InputTokens: 50}
	late := &AnthropicUsage{OutputTokens: 3, PromptCacheHitTokens: usageIntPtr(15)}

	st, wire := runUsageStream(t, true, start, late)
	require.Equal(t, 50, st.InputTokens)
	require.Equal(t, 15, st.CacheReadInputTokens)
	require.Equal(t, 65, wire.InputTokens)
	require.Equal(t, 68, wire.TotalTokens)
}

func TestAnthropicUsageAliasOptIn_PromptTotalPartialSplit(t *testing.T) {
	start := AnthropicUsage{InputTokens: 0}
	late := &AnthropicUsage{OutputTokens: 2, PromptTokens: 40, CachedTokens: 10}

	// Default ignores the prompt total and cached alias entirely.
	st, wire := runUsageStream(t, false, start, late)
	require.Equal(t, 0, st.InputTokens)
	require.Equal(t, 0, st.CacheReadInputTokens)
	require.Equal(t, 0, wire.InputTokens)

	// Opted in: uncached input is the prompt total minus the cache read.
	st, wire = runUsageStream(t, true, start, late)
	require.Equal(t, 30, st.InputTokens)
	require.Equal(t, 10, st.CacheReadInputTokens)
	require.Equal(t, 40, wire.InputTokens)
}

func TestAnthropicUsageAliasOptIn_InvalidCountsDoNotErase(t *testing.T) {
	start := AnthropicUsage{InputTokens: 50, CacheReadInputTokens: 7}
	late := &AnthropicUsage{OutputTokens: 3, PromptCacheHitTokens: usageIntPtr(-4), PromptCacheMissTokens: usageIntPtr(-1)}

	st, wire := runUsageStream(t, true, start, late)
	require.Equal(t, 50, st.InputTokens)
	require.Equal(t, 7, st.CacheReadInputTokens)
	require.Equal(t, 57, wire.InputTokens)
}

func TestAnthropicUsageAliasOptIn_CanonicalControlUnchanged(t *testing.T) {
	// Canonical Anthropic fields behave the same with and without the flag.
	start := AnthropicUsage{InputTokens: 20, CacheReadInputTokens: 11}
	late := &AnthropicUsage{OutputTokens: 3, CacheCreationInputTokens: 4}

	for _, alias := range []bool{false, true} {
		st, wire := runUsageStream(t, alias, start, late)
		require.Equal(t, 20, st.InputTokens)
		require.Equal(t, 11, st.CacheReadInputTokens)
		require.Equal(t, 4, st.CacheCreationInputTokens)
		require.Equal(t, 35, wire.InputTokens)
		require.Equal(t, 38, wire.TotalTokens)
	}
}

func usageIntPtr(v int) *int { return &v }
