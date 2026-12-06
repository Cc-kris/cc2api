package handler

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIResponsesWebSocket_CodexExplicitHostedImageUsesHTTPFallback(t *testing.T) {
	metadata := `{"request_kind":"turn","thread_source":"user"}`
	got := runOpenAIResponsesWebSocketUsageLogCase(t, openAIResponsesWSUsageLogCase{
		firstPayload: `{"type":"response.create","model":"gpt-5.6-terra","stream":true,"client_metadata":{"x-codex-turn-metadata":` + strconv.Quote(metadata) + `},"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"draw a blue paper airplane"}]}],"tools":[{"type":"image_generation"}]}`,
		userAgent:    testStringPtr("Codex Desktop/0.144.0-alpha.4 Windows"),
		channelMapping: map[string]string{
			"gpt-5.6-terra": "gpt-image-2",
		},
		codexBridge: true,
	})

	require.Equal(t, "gpt-image-2", gjson.GetBytes(got.upstreamFirstPayload, "model").String())
	require.False(t, gjson.GetBytes(got.upstreamFirstPayload, "type").Exists(), "WS frame type must not leak into HTTP /responses")
	require.Equal(t, "image_generation", gjson.GetBytes(got.upstreamFirstPayload, "tools.0.type").String())
	require.Equal(t, 1, got.log.ImageCount)
	require.NotNil(t, got.log.BillingMode)
	require.Equal(t, string(service.BillingModeImage), *got.log.BillingMode)
	require.Equal(t, int64(9901), got.log.AccountID)
}

func TestOpenAIResponsesWebSocket_CodexPrewarmBypassesImageMapping(t *testing.T) {
	metadata := `{"request_kind":"prewarm","thread_source":"user"}`
	firstPayload := `{"type":"response.create","model":"gpt-5.4-mini","stream":true,"client_metadata":{"x-codex-turn-metadata":` + strconv.Quote(metadata) + `},"input":"warm"}`
	got := runOpenAIResponsesWebSocketUsageLogCase(t, openAIResponsesWSUsageLogCase{
		firstPayload: firstPayload,
		userAgent:    testStringPtr("Codex Desktop/0.144.0-alpha.4 Windows"),
		channelMapping: map[string]string{
			"gpt-5.4-mini": "gpt-image-2",
		},
		codexBridge: true,
	})

	require.JSONEq(t, firstPayload, string(got.upstreamFirstPayload))
	require.Equal(t, "gpt-5.4-mini", got.log.Model)
	require.Zero(t, got.log.ImageCount)
	require.Nil(t, got.log.ChannelID)
	require.Nil(t, got.log.ModelMappingChain)
}

func TestOpenAIResponsesWebSocket_LegacyCodexWithoutMetadataUsesHostedImageTool(t *testing.T) {
	got := runOpenAIResponsesWebSocketUsageLogCase(t, openAIResponsesWSUsageLogCase{
		firstPayload: `{"type":"response.create","model":"gpt-5.5","stream":true,"input":"draw a red circle"}`,
		userAgent:    testStringPtr("codex_cli_rs/0.90.0"),
		channelMapping: map[string]string{
			"gpt-5.5": "gpt-image-2",
		},
		codexBridge: true,
	})

	require.Equal(t, "gpt-image-2", gjson.GetBytes(got.upstreamFirstPayload, "model").String())
	require.Equal(t, "image_generation", gjson.GetBytes(got.upstreamFirstPayload, "tools.0.type").String())
	require.Equal(t, "gpt-image-2", gjson.GetBytes(got.upstreamFirstPayload, "tools.0.model").String())
	require.Equal(t, "image_generation", gjson.GetBytes(got.upstreamFirstPayload, "tool_choice.type").String())
	require.Equal(t, 1, got.log.ImageCount)
}

func TestOpenAIResponsesWebSocket_CodexMetadataOnlyUserTurnUsesHostedImageFallback(t *testing.T) {
	metadata := `{"request_kind":"turn","thread_source":"user"}`
	got := runOpenAIResponsesWebSocketUsageLogCase(t, openAIResponsesWSUsageLogCase{
		firstPayload: `{"type":"response.create","model":"gpt-5.6-terra","stream":true,"client_metadata":{"x-codex-turn-metadata":` + strconv.Quote(metadata) + `},"input":"draw a paper airplane"}`,
		userAgent:    testStringPtr("Codex Desktop/0.144.0-alpha.4 Windows"),
		channelMapping: map[string]string{
			"gpt-5.6-terra": "gpt-image-2",
		},
		codexBridge: true,
	})

	require.Equal(t, "gpt-image-2", gjson.GetBytes(got.upstreamFirstPayload, "model").String())
	require.False(t, gjson.GetBytes(got.upstreamFirstPayload, "type").Exists(), "WS frame type must not leak into HTTP /responses")
	require.Equal(t, "image_generation", gjson.GetBytes(got.upstreamFirstPayload, "tools.0.type").String())
	require.Equal(t, "gpt-image-2", gjson.GetBytes(got.upstreamFirstPayload, "tools.0.model").String())
	require.Equal(t, "image_generation", gjson.GetBytes(got.upstreamFirstPayload, "tool_choice.type").String())
	require.Equal(t, int64(9901), got.log.AccountID)
	require.Equal(t, 1, got.log.ImageCount)
	require.NotNil(t, got.log.BillingMode)
	require.Equal(t, string(service.BillingModeImage), *got.log.BillingMode)
}

func TestOpenAIResponsesWebSocket_CodexHostedImageHTTPFailureDoesNotRetryWebSocket(t *testing.T) {
	metadata := `{"request_kind":"turn","thread_source":"user"}`
	got := runOpenAIResponsesWebSocketUsageLogCase(t, openAIResponsesWSUsageLogCase{
		firstPayload: `{"type":"response.create","model":"gpt-5.6-terra","stream":true,"client_metadata":{"x-codex-turn-metadata":` + strconv.Quote(metadata) + `},"input":"draw a paper airplane"}`,
		userAgent:    testStringPtr("Codex Desktop/0.144.0-alpha.4 Windows"),
		channelMapping: map[string]string{
			"gpt-5.6-terra": "gpt-image-2",
		},
		codexBridge:        true,
		upstreamHTTPStatus: http.StatusBadGateway,
	})

	require.NotNil(t, got.closeErr)
	require.Equal(t, coderws.StatusInternalError, got.closeErr.Code)
	require.Equal(t, int32(1), got.upstreamHTTPHits, "图片请求只能调用一次 HTTP 上游")
	require.Zero(t, got.upstreamWSHits, "HTTP 图片失败后不得再调用 WebSocket 上游")
}

func TestOpenAIResponsesWebSocket_CodexPrewarmThenUserImageReconnectsBeforeRouting(t *testing.T) {
	prewarmMetadata := `{"request_kind":"prewarm","thread_source":"user"}`
	got := runOpenAIResponsesWebSocketFollowupUnsupportedImageCase(t, openAIResponsesWSUsageLogCase{
		firstPayload:       `{"type":"response.create","model":"gpt-5.6-terra","stream":true,"input":"warm"}`,
		nextPayload:        `{"type":"response.create","model":"gpt-5.6-terra","stream":true,"input":"draw a paper airplane"}`,
		userAgent:          testStringPtr("Codex Desktop/0.144.0-alpha.4 Windows"),
		turnMetadataHeader: testStringPtr(prewarmMetadata),
		channelMapping: map[string]string{
			"gpt-5.6-terra": "gpt-image-2",
		},
		codexBridge: true,
	})

	require.Empty(t, got.event)
	require.NotNil(t, got.closeErr)
	require.Equal(t, coderws.StatusTryAgainLater, got.closeErr.Code)
	require.Equal(t, "request route changed; reconnect and retry", got.closeErr.Reason)
	require.Equal(t, int32(1), got.upstreamHits, "用户生图请求不得继续发送到预热任务绑定的文本上游")
}

func TestAttachCodexTurnMetadataEnablesWebSocketRouting(t *testing.T) {
	metadata := `{"request_kind":"turn","thread_source":"user"}`
	body, err := service.AttachCodexTurnMetadata([]byte(`{"model":"gpt-5.6-terra","stream":true,"input":"draw"}`), metadata)
	require.NoError(t, err)
	require.Equal(t, metadata, gjson.GetBytes(body, "client_metadata.x-codex-turn-metadata").String())
	decision := service.ClassifyCodexImageRequest("gpt-5.6-terra", "gpt-image-2", body)
	require.True(t, decision.HasMetadata)
	require.Equal(t, service.CodexRequestRoleUserTurn, decision.Role)
}
