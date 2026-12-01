package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// V06-T51 / AC135: the Codex bare-error terminal synthesis is scoped to
// OAuth-like OpenAI accounts. A compatible API-key upstream's bare `error`
// event must reach the client unchanged and must not be rewritten into a
// synthesized `response.failed` terminal.
//
// Upstream reference (b2b2adcf8) test:
// TestOpenAIResponseFlush_CompatibleAPIKeyDoesNotUseCodexBareErrorSynthesis.
func TestOpenAIResponsesT51CompatibleAPIKeyBareErrorPassesThrough(t *testing.T) {
	apiKey := &Account{ID: 5111, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	const payload = `{"type":"error","error":{"code":"content_policy","message":"provider failed"}}`
	for _, passthrough := range []bool{false, true} {
		t.Run(map[bool]string{false: "direct", true: "passthrough"}[passthrough], func(t *testing.T) {
			for _, tc := range []struct {
				name, suffix string
				wantFailure  bool
			}{
				{name: "eof", wantFailure: true},
				{name: "sentinel", suffix: "data: [DONE]\n\n", wantFailure: true},
				{name: "completed", suffix: `data: {"type":"response.completed","response":{"id":"resp_fixture","status":"completed"}}` + "\n\n"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					const frame = "event: error\ndata: " + payload + "\n\n"
					_, hasResult, err, out := t51RunStreaming(t, passthrough, frame+tc.suffix, apiKey)
					if tc.wantFailure {
						require.ErrorContains(t, err, "stream ended after an error event")
					} else {
						require.NoError(t, err)
						require.Contains(t, out, `"type":"response.completed"`)
					}
					require.True(t, hasResult)
					require.Contains(t, out, frame)
					require.NotContains(t, out, `"type":"response.failed"`)
					if tc.name == "sentinel" {
						require.Equal(t, frame+tc.suffix, out)
					}
				})
			}
		})
	}
}

// V06-T51 / AC135: the OAuth-like Codex path must keep synthesizing exactly one
// response.failed for a bare error that is never superseded, so the scoping
// above cannot silently disable the Codex behavior.
func TestOpenAIResponsesT51OAuthLikeBareErrorStillSynthesizesFailed(t *testing.T) {
	oauth := &Account{ID: 5112, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	body := `data: {"type":"error","error":{"code":"content_policy","message":"provider failed"}}` + "\n\n" +
		"data: [DONE]\n\n"

	_, _, err, out := t51RunStreaming(t, false, body, oauth)
	require.Error(t, err)
	require.NotContains(t, out, `"type":"error"`)
	require.Equal(t, []string{"response.failed"}, t51TerminalTypes(out), "body: %s", out)
}
