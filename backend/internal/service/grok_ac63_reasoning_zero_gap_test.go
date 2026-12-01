package service

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestGrokAC63ReasoningZeroGapHTTPAndWS pins the zero-gap boundary of the AC63
// usage rule: when total_tokens equals input + visible output, the upstream
// already accounts for every token, so reasoning_tokens must not be added again.
// The same upstream completed-event fixture is fed through the HTTP SSE usage
// parser, the non-stream JSON parser, and the WS completed-event parser.
func TestGrokAC63ReasoningZeroGapHTTPAndWS(t *testing.T) {
	for _, tc := range []struct {
		name   string
		usage  string
		output int
	}{
		{
			name:   "zero gap keeps visible output",
			usage:  `"input_tokens":32,"output_tokens":9,"total_tokens":41,"output_tokens_details":{"reasoning_tokens":110}`,
			output: 9,
		},
		{
			name:   "zero gap with reasoning equal to output keeps visible output",
			usage:  `"input_tokens":32,"output_tokens":9,"total_tokens":41,"output_tokens_details":{"reasoning_tokens":9}`,
			output: 9,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			usageJSON := fmt.Sprintf(`{%s,"input_tokens_details":{"cached_tokens":3}}`, tc.usage)
			payload := []byte(fmt.Sprintf(`{"type":"response.completed","response":{"usage":%s}}`, usageJSON))

			var httpUsage, wsUsage OpenAIUsage
			(&OpenAIGatewayService{}).parseSSEUsageBytes(payload, &httpUsage)
			parseOpenAIWSResponseUsageFromCompletedEvent(payload, &wsUsage)

			require.Equal(t, 32, httpUsage.InputTokens)
			require.Equal(t, tc.output, httpUsage.OutputTokens, "zero gap must not add reasoning_tokens")
			require.Equal(t, 3, httpUsage.CacheReadInputTokens)
			require.Equal(t, httpUsage, wsUsage)

			nonStream, ok := extractOpenAIUsageFromJSONBytes([]byte(`{"usage":` + usageJSON + `}`))
			require.True(t, ok)
			require.Equal(t, httpUsage, nonStream)
		})
	}
}
