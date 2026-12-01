package handler

import (
	"net/http"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// TestGatewayHandlerChat_T65UsageThenIdleBeforeFrameWritesJSON502AndBillsOnce is the
// Chat streaming counterpart of the Responses usage-only idle case. The Anthropic upstream
// sends only a usage-only message_delta (no business event reaches the client), then stalls
// until the data interval timeout. The writer must still be uncommitted, so the handler
// replaces the SSE content type with one JSON 502. It must not emit any SSE frame, must not
// fail over, and the observed 11/7 tokens are billed and logged exactly once.
func TestGatewayHandlerChat_T65UsageThenIdleBeforeFrameWritesJSON502AndBillsOnce(t *testing.T) {
	h := newAC149UsageHarness(t, false, map[int64]ac149UsageScript{
		ac149FirstAccountID:    {body: ac149MessageDeltaUsageOnly, stallAfter: true},
		ac149FallbackAccountID: {body: ac149FallbackSSE},
	})
	t.Cleanup(h.cleanup)

	synctest.Test(t, func(t *testing.T) {
		rec := serveAC149Usage(t, h, "/v1/chat/completions", `{"model":"claude-sonnet-4-6","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hello"}]}`, "fixture-t65-chat-usage-idle-pre-frame", func(gh *GatewayHandler, c *gin.Context) {
			gh.ChatCompletions(c)
		})

		require.Equal(t, http.StatusBadGateway, rec.Code, rec.Body.String())
		require.True(t, strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json"),
			"uncommitted idle 502 must replace the SSE content type, got %q", rec.Header().Get("Content-Type"))
		wire := rec.Body.String()
		require.True(t, gjson.Valid(wire), "idle 502 must be one valid JSON object: %q", wire)
		require.NotContains(t, wire, "data: ")
		require.NotContains(t, wire, "[DONE]")
		require.Equal(t, "Upstream stream data interval timeout", gjson.Get(wire, "error.message").String())

		require.Equal(t, 1, h.upstream.callCount(ac149FirstAccountID))
		require.Zero(t, h.upstream.callCount(ac149FallbackAccountID))

		applied, calls := h.billing.snapshot()
		require.Equal(t, 1, calls, "observed usage must be billed exactly once")
		require.Len(t, applied, 1)
		require.EqualValues(t, ac149FirstAccountID, applied[0].AccountID)
		require.Equal(t, 11, applied[0].InputTokens)
		require.Equal(t, 7, applied[0].OutputTokens)

		logs := h.usage.snapshot()
		require.Len(t, logs, 1)
		require.Equal(t, 11, logs[0].InputTokens)
		require.Equal(t, 7, logs[0].OutputTokens)
		require.Equal(t, applied[0].RequestID, logs[0].RequestID)
	})
}
