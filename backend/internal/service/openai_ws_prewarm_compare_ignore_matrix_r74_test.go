package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// V06-R74 WS prewarm comparison matrix. Each case changes one field that the
// comparison ignores (input, previous_response_id, client_metadata, stream_options,
// generate=false) and expects strict keep. Each negative case changes generate=true
// semantics, which the comparison still enforces.
func TestShouldKeepIngressPreviousResponseID_PrewarmIgnoreMatrix_R74(t *testing.T) {
	t.Parallel()

	prewarm := []byte(`{"type":"response.create","model":"gpt-5.1","store":false,"generate":false,"client_metadata":{"x-codex-ws-stream-request-start-ms":"100"},"stream_options":{"include_usage":true},"input":[{"type":"input_text","text":"hello"}]}`)

	keepCases := []struct {
		name    string
		current string
	}{
		{
			name:    "generate_false_omitted_on_business",
			current: `{"type":"response.create","model":"gpt-5.1","store":false,"client_metadata":{"x-codex-ws-stream-request-start-ms":"100"},"stream_options":{"include_usage":true},"input":[{"type":"input_text","text":"hello"}],"previous_response_id":"resp_prewarm"}`,
		},
		{
			name:    "client_metadata_only_changed",
			current: `{"type":"response.create","model":"gpt-5.1","store":false,"generate":false,"client_metadata":{"x-codex-ws-stream-request-start-ms":"999"},"stream_options":{"include_usage":true},"input":[{"type":"input_text","text":"hello"}],"previous_response_id":"resp_prewarm"}`,
		},
		{
			name:    "stream_options_only_changed",
			current: `{"type":"response.create","model":"gpt-5.1","store":false,"generate":false,"client_metadata":{"x-codex-ws-stream-request-start-ms":"100"},"stream_options":{"include_usage":false},"input":[{"type":"input_text","text":"hello"}],"previous_response_id":"resp_prewarm"}`,
		},
		{
			name:    "input_extended",
			current: `{"type":"response.create","model":"gpt-5.1","store":false,"generate":false,"client_metadata":{"x-codex-ws-stream-request-start-ms":"100"},"stream_options":{"include_usage":true},"input":[{"type":"input_text","text":"hello"},{"type":"input_text","text":"next"}],"previous_response_id":"resp_prewarm"}`,
		},
		{
			name:    "previous_response_id_only",
			current: `{"type":"response.create","model":"gpt-5.1","store":false,"generate":false,"client_metadata":{"x-codex-ws-stream-request-start-ms":"100"},"stream_options":{"include_usage":true},"input":[{"type":"input_text","text":"hello"}],"previous_response_id":"resp_prewarm"}`,
		},
	}
	for _, tc := range keepCases {
		t.Run("keep_"+tc.name, func(t *testing.T) {
			keep, reason, err := shouldKeepIngressPreviousResponseID(prewarm, []byte(tc.current), "resp_prewarm", false)
			require.NoError(t, err)
			require.True(t, keep)
			require.Equal(t, "strict_incremental_ok", reason)
		})
	}

	rejectCases := []struct {
		name     string
		previous []byte
		current  string
	}{
		{
			name:     "generate_true_on_business_vs_false_prewarm",
			previous: prewarm,
			current:  `{"type":"response.create","model":"gpt-5.1","store":false,"generate":true,"client_metadata":{"x-codex-ws-stream-request-start-ms":"100"},"stream_options":{"include_usage":true},"input":[{"type":"input_text","text":"hello"}],"previous_response_id":"resp_prewarm"}`,
		},
		{
			name:     "generate_true_prewarm_vs_omitted_business",
			previous: []byte(`{"type":"response.create","model":"gpt-5.1","store":false,"generate":true,"client_metadata":{"x-codex-ws-stream-request-start-ms":"100"},"stream_options":{"include_usage":true},"input":[{"type":"input_text","text":"hello"}]}`),
			current:  `{"type":"response.create","model":"gpt-5.1","store":false,"client_metadata":{"x-codex-ws-stream-request-start-ms":"100"},"stream_options":{"include_usage":true},"input":[{"type":"input_text","text":"hello"}],"previous_response_id":"resp_prewarm"}`,
		},
		{
			name:     "generate_false_on_business_vs_generate_true_prewarm",
			previous: []byte(`{"type":"response.create","model":"gpt-5.1","store":false,"generate":true,"client_metadata":{"x-codex-ws-stream-request-start-ms":"100"},"stream_options":{"include_usage":true},"input":[{"type":"input_text","text":"hello"}]}`),
			current:  `{"type":"response.create","model":"gpt-5.1","store":false,"generate":false,"client_metadata":{"x-codex-ws-stream-request-start-ms":"100"},"stream_options":{"include_usage":true},"input":[{"type":"input_text","text":"hello"}],"previous_response_id":"resp_prewarm"}`,
		},
	}
	for _, tc := range rejectCases {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			keep, reason, err := shouldKeepIngressPreviousResponseID(tc.previous, []byte(tc.current), "resp_prewarm", false)
			require.NoError(t, err)
			require.False(t, keep)
			require.Equal(t, "non_input_changed", reason)
		})
	}
}
