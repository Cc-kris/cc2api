package handler

import (
	"io"
	"net/http"
	"testing"
	"testing/synctest"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestGatewayHandlerCompat_T65NoUsageBeforeFrameFailsOver(t *testing.T) {
	const completed = ac149FallbackSSE +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"fallback answer\"}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":3}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	for _, endpoint := range []struct {
		name, path, request, terminal string
		handle                        func(*GatewayHandler, *gin.Context)
	}{
		{"chat", "/v1/chat/completions", `{"model":"claude-sonnet-4-6","stream":true,"messages":[{"role":"user","content":"hello"}]}`, "data: [DONE]", (*GatewayHandler).ChatCompletions},
		{"responses", "/v1/responses", `{"model":"claude-sonnet-4-6","stream":true,"input":"hello"}`, "event: response.completed\n", (*GatewayHandler).Responses},
	} {
		for _, tc := range []struct {
			name   string
			script ac149UsageScript
		}{
			{"idle", ac149UsageScript{stallAfter: true}},
			{"empty EOF", ac149UsageScript{}},
			{"read error", ac149UsageScript{readErr: io.ErrUnexpectedEOF}},
		} {
			t.Run(endpoint.name+"/"+tc.name, func(t *testing.T) {
				h := newAC149UsageHarness(t, false, map[int64]ac149UsageScript{
					ac149FirstAccountID:    tc.script,
					ac149FallbackAccountID: {body: completed},
				})
				t.Cleanup(h.cleanup)
				synctest.Test(t, func(t *testing.T) {
					rec := serveAC149Usage(t, h, endpoint.path, endpoint.request, "fixture-t65-preframe", endpoint.handle)
					require.Equal(t, 1, h.upstream.callCount(ac149FirstAccountID))
					require.Equal(t, 1, h.upstream.callCount(ac149FallbackAccountID))
					require.Equal(t, http.StatusOK, rec.Code)
					require.Equal(t, "text/event-stream", rec.Header().Get("Content-Type"))
					wire := rec.Body.String()
					require.Contains(t, wire, "fallback answer")
					require.Contains(t, wire, endpoint.terminal)
					require.NotContains(t, wire, "stream_read_error")
					require.NotContains(t, wire, "response.failed")
					applied, calls := h.billing.snapshot()
					require.Equal(t, 1, calls)
					require.Len(t, applied, 1)
					require.Equal(t, ac149FallbackAccountID, applied[0].AccountID)
					logs := h.usage.snapshot()
					require.Len(t, logs, 1)
					require.Equal(t, ac149FallbackAccountID, logs[0].AccountID)
					require.Equal(t, 1, logs[0].InputTokens)
					require.Equal(t, 3, logs[0].OutputTokens)
				})
			})
		}
	}
}
