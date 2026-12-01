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

// Attempt one commits 200 SSE with the text "ALPHA " and ends without a terminal event.
// That is a recoverable interruption, so the gateway resumes on the second account.
var ac149R73ResumeAttemptOne = sseEvent("message_start", `{"type":"message_start","message":{"id":"msg_A","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[],"usage":{"input_tokens":11,"output_tokens":1}}}`) +
	sseEvent("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`) +
	sseEvent("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ALPHA "}}`)

// Attempt two opens a tool_use block, which makes the stream non-recoverable, then stalls.
// Its response id differs from attempt one, so the client-visible id must stay msg_A.
var ac149R73ResumeAttemptTwo = sseEvent("message_start", `{"type":"message_start","message":{"id":"msg_B","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[],"usage":{"input_tokens":11,"output_tokens":1}}}`) +
	sseEvent("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_ac149","name":"lookup","input":{}}}`)

// A complete successful Anthropic stream: message_stop is the upstream terminal.
var ac149R73CompleteStream = ac149R73ResumeAttemptOne +
	sseEvent("content_block_stop", `{"type":"content_block_stop","index":0}`) +
	sseEvent("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":7}}`) +
	sseEvent("message_stop", `{"type":"message_stop"}`)

// TestGatewayHandlerResponses_R73ResumedIdleAfterToolOutputWritesOneFailed covers idle
// after a resumed attempt. The client-visible response id is the first attempt's id
// (msg_A), and sequence numbers must stay contiguous across both attempts. The idle must
// not start a third attempt.
func TestGatewayHandlerResponses_R73ResumedIdleAfterToolOutputWritesOneFailed(t *testing.T) {
	h := newAC149UsageHarnessSteps(t, true, map[int64][]ac149UsageScript{
		ac149FirstAccountID:    {{body: ac149R73ResumeAttemptOne}},
		ac149FallbackAccountID: {{body: ac149R73ResumeAttemptTwo, stallAfter: true}},
	})
	t.Cleanup(h.cleanup)

	synctest.Test(t, func(t *testing.T) {
		rec := serveAC149Usage(t, h, "/v1/responses", `{"model":"claude-sonnet-4-6","stream":true,"input":"hello"}`, "fixture-r73-resumed-idle", func(gh *GatewayHandler, c *gin.Context) {
			gh.Responses(c)
		})

		wire := rec.Body.String()
		require.Equal(t, http.StatusOK, rec.Code)
		require.False(t, strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json"), "committed stream must stay SSE, got %q", rec.Header().Get("Content-Type"))
		require.Contains(t, wire, `"type":"function_call"`, "resumed attempt must reach non-recoverable tool output, wire: %q", wire)
		require.Equal(t, 1, h.upstream.callCount(ac149FirstAccountID))
		require.Equal(t, 1, h.upstream.callCount(ac149FallbackAccountID), "idle after resume must not start a third attempt")

		require.Equal(t, 1, strings.Count(wire, "event: response.failed"), "exactly one response.failed, wire: %q", wire)
		require.NotContains(t, wire, "response.completed")
		require.NotContains(t, wire, "msg_fallback")

		frames := ac149R73DataFrames(wire)
		require.NotEmpty(t, frames, "wire: %q", wire)
		createdID := ""
		for _, f := range frames {
			if gjson.Get(f, "type").String() == "response.created" {
				createdID = gjson.Get(f, "response.id").String()
			}
		}
		require.Equal(t, "msg_A", createdID, "response.created must carry the first attempt's id, wire: %q", wire)

		last := frames[len(frames)-1]
		require.Equal(t, "response.failed", gjson.Get(last, "type").String(), "wire: %q", wire)
		require.Equal(t, createdID, gjson.Get(last, "response.id").String(), "failed event must reuse the client-visible response id, wire: %q", wire)
		for i, f := range frames {
			require.True(t, gjson.Get(f, "sequence_number").Exists(), "frame %d lacks sequence_number: %q", i, f)
			if i > 0 {
				require.Equal(t, gjson.Get(frames[i-1], "sequence_number").Int()+1, gjson.Get(f, "sequence_number").Int(), "sequence gap at frame %d, wire: %q", i, wire)
			}
		}

		applied, calls := h.billing.snapshot()
		require.Equal(t, 1, calls, "observed usage must be billed exactly once")
		require.Len(t, applied, 1)
		require.Len(t, h.usage.snapshot(), 1)
	})
}

// TestGatewayHandlerResponses_R73LegitTerminalThenIdleWritesNoFailed is the control. The
// upstream sends message_stop and the downstream completes. The later idle must not add
// a second terminal, and the successful response.completed must stay exactly once.
func TestGatewayHandlerResponses_R73LegitTerminalThenIdleWritesNoFailed(t *testing.T) {
	h := newAC149UsageHarnessSteps(t, true, map[int64][]ac149UsageScript{
		ac149FirstAccountID:    {{body: ac149R73CompleteStream, stallAfter: true}},
		ac149FallbackAccountID: {{body: ac149FallbackSSE}},
	})
	t.Cleanup(h.cleanup)

	synctest.Test(t, func(t *testing.T) {
		rec := serveAC149Usage(t, h, "/v1/responses", `{"model":"claude-sonnet-4-6","stream":true,"input":"hello"}`, "fixture-r73-terminal-then-idle", func(gh *GatewayHandler, c *gin.Context) {
			gh.Responses(c)
		})

		wire := rec.Body.String()
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, 1, strings.Count(wire, "event: response.completed"), "exactly one response.completed, wire: %q", wire)
		require.Zero(t, strings.Count(wire, "event: response.failed"), "a legit terminal must not gain a response.failed, wire: %q", wire)
		require.Equal(t, 1, h.upstream.callCount(ac149FirstAccountID))
		require.Zero(t, h.upstream.callCount(ac149FallbackAccountID))

		applied, calls := h.billing.snapshot()
		require.Equal(t, 1, calls, "completed usage must be billed exactly once")
		require.Len(t, applied, 1)
	})
}
