package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func BenchmarkOpenAIParseSSEUsage_DeltaWithoutUsage(b *testing.B) {
	svc := &OpenAIGatewayService{}
	var usage OpenAIUsage
	payload := []byte(`{"type":"response.output_text.delta","delta":"Example response token"}`)
	b.ReportAllocs()
	for b.Loop() {
		svc.parseSSEUsageBytes(payload, &usage)
	}
}

func TestOpenAIParseSSEUsage_ShortTerminalPayload(t *testing.T) {
	svc := &OpenAIGatewayService{}
	t.Run("short exact usage replaces the previous observation", func(t *testing.T) {
		usage := OpenAIUsage{InputTokens: 9, OutputTokens: 9, CacheReadInputTokens: 3}
		svc.parseSSEUsageBytes([]byte(`{"type":"response.done","usage":{"input_tokens":2,"output_tokens":3}}`), &usage)
		require.Equal(t, OpenAIUsage{InputTokens: 2, OutputTokens: 3}, usage)
	})
	t.Run("nested usage on completed is retained", func(t *testing.T) {
		var usage OpenAIUsage
		svc.parseSSEUsageBytes([]byte(`{"type":"response.completed","response":{"usage":{"output_tokens":4}}}`), &usage)
		require.Equal(t, OpenAIUsage{OutputTokens: 4}, usage)
	})
	t.Run("escaped usage keys retain terminal precedence", func(t *testing.T) {
		usage := OpenAIUsage{InputTokens: 9, OutputTokens: 9}
		svc.parseSSEUsageBytes([]byte(`{"type":"response.completed","response":{"usage":{"input_tokens":0,"output_tokens":4}}}`), &usage)
		require.Equal(t, OpenAIUsage{OutputTokens: 4}, usage)
	})
	t.Run("nonterminal positive usage merges and malformed events do not overwrite usage", func(t *testing.T) {
		usage := OpenAIUsage{InputTokens: 7, OutputTokens: 11}
		svc.parseSSEUsageBytes([]byte(`{"type":"response.in_progress","usage":{"output_tokens":4}}`), &usage)
		require.Equal(t, OpenAIUsage{InputTokens: 7, OutputTokens: 4}, usage)

		want := usage
		for _, payload := range []string{
			`{"type":"response.done","usage":{"output_tokens":4}`, // missing close brace
			`{"type":"response.done"}`,
			`[DONE]`,
		} {
			svc.parseSSEUsageBytes([]byte(payload), &usage)
			require.Equal(t, want, usage, "unexpected usage from %q", payload)
		}
	})
}
