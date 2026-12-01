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

// TestGatewayHandlerChat_T65UsageThenCleanEOFEndsWithOneErrorFrameAndBillsOnce is the
// Chat compatibility counterpart of the Responses usage-only clean-EOF case. The Anthropic
// upstream sends only a usage-only message_delta (no message_start, no terminal, no
// stop_reason) and then closes with io.EOF. Nothing reached the client and no [DONE] may be
// synthesized: the 200 SSE must end with exactly one Chat error frame of type
// stream_incomplete, must not contain a stop chunk or [DONE], must not fail over, and the
// observed 11/7 tokens are billed and logged exactly once.
func TestGatewayHandlerChat_T65UsageThenCleanEOFEndsWithOneErrorFrameAndBillsOnce(t *testing.T) {
	h := newAC149UsageHarness(t, false, map[int64]ac149UsageScript{
		ac149FirstAccountID:    {body: ac149MessageDeltaUsageOnly},
		ac149FallbackAccountID: {body: ac149FallbackSSE},
	})
	t.Cleanup(h.cleanup)

	synctest.Test(t, func(t *testing.T) {
		rec := serveAC149Usage(t, h, "/v1/chat/completions", `{"model":"claude-sonnet-4-6","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hello"}]}`, "fixture-t65-chat-usage-clean-eof", func(gh *GatewayHandler, c *gin.Context) {
			gh.ChatCompletions(c)
		})

		wire := rec.Body.String()
		require.Equal(t, http.StatusOK, rec.Code, wire)
		require.Contains(t, rec.Header().Get("Content-Type"), "text/event-stream")
		frame, complete := strings.CutSuffix(wire, "\n\n")
		require.True(t, complete, "missing SSE terminator: %q", wire)
		payload, ok := strings.CutPrefix(frame, "data: ")
		require.True(t, ok && !strings.ContainsAny(payload, "\r\n"), "expected one complete failure frame: %q", wire)
		require.True(t, gjson.Valid(payload), wire)
		require.Equal(t, "stream_incomplete", gjson.Get(payload, "error.type").String())
		require.False(t, gjson.Get(payload, "choices").Exists(), wire)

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
		require.EqualValues(t, ac149FirstAccountID, logs[0].AccountID)
		require.Equal(t, 11, logs[0].InputTokens)
		require.Equal(t, 7, logs[0].OutputTokens)
		require.True(t, logs[0].Stream, "streaming request must record stream=true")
		require.Equal(t, applied[0].RequestID, logs[0].RequestID)
	})
}
