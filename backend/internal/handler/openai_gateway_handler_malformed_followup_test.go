package handler

import (
	"testing"

	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"
)

func TestOpenAIResponsesWebSocket_MalformedJSONOnFollowupTurnClosesWithoutUpstream(t *testing.T) {
	got := runOpenAIResponsesWebSocketFollowupUnsupportedImageCase(t, openAIResponsesWSUsageLogCase{
		firstPayload: `{"type":"response.create","model":"gpt-5.4","stream":true,"input":"first text turn"}`,
		nextPayload:  `{"type":"response.create","model":"gpt-5.4","stream":true,"input":`,
		userAgent:    testStringPtr("Codex Desktop test"),
	})

	require.Empty(t, got.event)
	require.Error(t, got.readErr)
	require.NotNil(t, got.closeErr, "malformed followup JSON must surface as a websocket close frame")
	require.Equal(t, coderws.StatusPolicyViolation, got.closeErr.Code)
	require.Equal(t, "invalid websocket request payload", got.closeErr.Reason)
	require.Equal(t, int32(1), got.upstreamHits, "malformed followup must not open another upstream websocket")
	require.False(t, got.upstreamReceivedFollowup, "malformed followup must not be written to the existing upstream websocket")
}
