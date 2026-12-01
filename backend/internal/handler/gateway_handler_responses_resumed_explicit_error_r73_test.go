package handler

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// TestGatewayHandlerResponses_R73ResumedExplicitErrorAfterTextWritesOneFailed covers an
// explicit upstream event:error on a resumed attempt that already emitted text. Attempt one
// commits "ALPHA " and then ends without a terminal, which is a recoverable interruption.
// Attempt two emits "BETA " and then event:error, which is still recoverable because no
// tool use or stop_reason was seen. With only two accounts, the continuation is exhausted.
// The client must get exactly one response.failed that reuses msg_A with contiguous
// sequence numbers, the upstream error text must not reach the client, and no third
// dispatch may happen.
func TestGatewayHandlerResponses_R73ResumedExplicitErrorAfterTextWritesOneFailed(t *testing.T) {
	const secret = "fixture-r73-explicit-private-query-value"
	const upstreamMessage = "synthetic upstream overload at https://compat.invalid/responses?key=" + secret
	attemptTwo := sseEvent("message_start", `{"type":"message_start","message":{"id":"msg_B","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[],"usage":{"input_tokens":19,"output_tokens":7}}}`) +
		sseEvent("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`) +
		sseEvent("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"BETA "}}`) +
		sseEvent("error", `{"type":"error","error":{"type":"overloaded_error","message":"`+upstreamMessage+`"}}`)

	h := newAC149UsageHarnessSteps(t, true, map[int64][]ac149UsageScript{
		ac149FirstAccountID:    {{body: ac149R73ResumeAttemptOne}},
		ac149FallbackAccountID: {{body: attemptTwo}},
	})
	t.Cleanup(h.cleanup)

	synctest.Test(t, func(t *testing.T) {
		rec, _ := serveAC149R73Responses(h, context.Background(), `{"model":"claude-sonnet-4-6","stream":true,"input":"hello"}`, "fixture-r73-resumed-explicit-error")

		wire := rec.Body.String()
		require.Equal(t, http.StatusOK, rec.Code)
		require.False(t, strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json"), "committed stream must stay SSE, got %q", rec.Header().Get("Content-Type"))

		// Exact dispatch order: the first account, then one resumed attempt on the fallback.
		require.Equal(t, 1, h.upstream.callCount(ac149FirstAccountID))
		require.Equal(t, 1, h.upstream.callCount(ac149FallbackAccountID), "the explicit error on the resumed attempt must not dispatch again")

		require.Contains(t, wire, "ALPHA ", "first attempt text must reach the client, wire: %q", wire)
		require.Contains(t, wire, "BETA ", "resumed attempt text must reach the client, wire: %q", wire)
		require.NotContains(t, wire, secret, "upstream query value leaked to the client, wire: %q", wire)
		require.NotContains(t, wire, "msg_B", "resumed attempt id must not leak, wire: %q", wire)
		require.NotContains(t, wire, "msg_fallback", "wire: %q", wire)
		require.NotContains(t, wire, "response.completed", "no success terminal, wire: %q", wire)
		require.NotContains(t, wire, "event: error", "the upstream error event must not be forwarded, wire: %q", wire)
		require.Equal(t, 1, strings.Count(wire, "event: response.failed"), "exactly one response.failed, wire: %q", wire)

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
		require.Equal(t, "msg_A", gjson.Get(last, "response.id").String(), "failed event must reuse the client-visible id, wire: %q", wire)
		require.Equal(t, "failed", gjson.Get(last, "response.status").String(), "wire: %q", wire)
		require.Equal(t, "All available accounts exhausted", gjson.Get(last, "response.error.message").String(), "wire: %q", wire)
		for i, f := range frames {
			require.True(t, gjson.Get(f, "sequence_number").Exists(), "frame %d lacks sequence_number: %q", i, f)
			if i > 0 {
				require.Equal(t, gjson.Get(frames[i-1], "sequence_number").Int()+1, gjson.Get(f, "sequence_number").Int(), "sequence gap at frame %d, wire: %q", i, wire)
			}
		}

		applied, calls := h.billing.snapshot()
		require.Equal(t, 1, calls, "observed usage must be billed exactly once")
		require.Len(t, applied, 1)
		require.Equal(t, ac149FallbackAccountID, applied[0].AccountID)
		require.Equal(t, 19, applied[0].InputTokens)
		require.Equal(t, 7, applied[0].OutputTokens)
		require.Positive(t, applied[0].BalanceCost)
		logs := h.usage.snapshot()
		require.Len(t, logs, 1)
		require.Equal(t, applied[0].AccountID, logs[0].AccountID)
		require.Equal(t, applied[0].InputTokens, logs[0].InputTokens)
		require.Equal(t, applied[0].OutputTokens, logs[0].OutputTokens)
		attempts := logs[0].UpstreamAttempts
		require.Len(t, attempts, 2, "keep both upstream costs without duplicating the last attempt")
		require.Equal(t, ac149FirstAccountID, attempts[0].AccountID)
		require.Equal(t, ac149FallbackAccountID, attempts[1].AccountID)
		require.EqualValues(t, 19, attempts[1].InputTokens)
		require.EqualValues(t, 7, attempts[1].OutputTokens)
	})
}
