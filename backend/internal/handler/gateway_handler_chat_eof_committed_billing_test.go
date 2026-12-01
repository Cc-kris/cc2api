package handler

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// AC149 Chat counterpart of the committed Responses EOF test: a read error after
// the Chat stream committed output and observed usage must end with one stream
// error, no fallback replay, and exactly one balance charge and usage log.
func TestGatewayHandlerChat_AC149CommittedUnexpectedEOFBillsObservedUsageOnce(t *testing.T) {
	first := newStreamBillingAccount(731, 0, 1)
	fallback := newStreamBillingAccount(732, 0, 2)
	upstream := responsesContinuationAttemptSSE("msg_ac149_chat", "partial", false) +
		sseEvent("message_delta", `{"type":"message_delta","delta":{},"usage":{"output_tokens":300}}`)
	h := newStreamBillingHarness(t, false, []*service.Account{first, fallback}, map[int64][]streamBillingUpstreamStep{
		first.ID:    {{body: upstream, readErr: io.ErrUnexpectedEOF}},
		fallback.ID: {{body: responsesContinuationAttemptSSE("msg_fallback", "must not replay", true)}},
	})
	t.Cleanup(h.cleanup)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	body := `{"model":"claude-sonnet-4-6","max_tokens":1024,"stream":true,"messages":[{"role":"user","content":"hello"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	ctx := context.WithValue(req.Context(), ctxkey.Group, h.group)
	ctx = context.WithValue(ctx, ctxkey.RequestID, "fixture-ac149-chat-eof")
	c.Request = req.WithContext(ctx)
	c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 10})
	h.handler.ChatCompletions(c)

	wire := rec.Body.String()
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, wire, `"content":"partial"`)
	require.Contains(t, wire, `"stream_read_error"`)
	require.NotContains(t, wire, `"finish_reason":"stop"`)
	require.NotContains(t, wire, "data: [DONE]")
	require.NotContains(t, wire, "must not replay")
	require.Equal(t, 1, h.upstream.callCount(first.ID))
	require.Zero(t, h.upstream.callCount(fallback.ID))

	cmd := requireSingleBalanceCharge(t, h, 0.0075)
	require.Equal(t, first.ID, cmd.AccountID)
	require.Equal(t, 1000, cmd.InputTokens)
	require.Equal(t, 300, cmd.OutputTokens)
	_, calls := h.billing.snapshot()
	require.Equal(t, 1, calls, "count Apply calls before the stub deduplicates them")
	logs := h.usage.snapshot()
	require.Len(t, logs, 1)
	require.Equal(t, cmd.InputTokens, logs[0].InputTokens)
	require.Equal(t, cmd.OutputTokens, logs[0].OutputTokens)
	require.InDelta(t, cmd.BalanceCost, logs[0].ActualCost, 1e-12)
}
