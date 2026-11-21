package handler

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestGatewayHandlerCompat_AC149ExplicitErrorDoesNotReplayOrBill(t *testing.T) {
	for _, tt := range []struct {
		name       string
		path       string
		body       string
		serve      func(*GatewayHandler, *gin.Context)
		delta      string
		completion string
	}{
		{"chat", "/v1/chat/completions", `{"model":"claude-sonnet-4-6","max_tokens":1024,"stream":true,"messages":[{"role":"user","content":"hello"}]}`, (*GatewayHandler).ChatCompletions, `"content":"partial"`, `"finish_reason":"stop"`},
		{"responses", "/v1/responses", `{"model":"claude-sonnet-4-6","max_output_tokens":1024,"stream":true,"input":"hello"}`, (*GatewayHandler).Responses, `"delta":"partial"`, "response.completed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			first := newStreamBillingAccount(721, 0, 1)
			fallback := newStreamBillingAccount(722, 0, 2)
			wire := responsesContinuationAttemptSSE("msg_ac149_explicit", "partial", false) +
				sseEvent("message_delta", `{"type":"message_delta","delta":{},"usage":{"output_tokens":300}}`) +
				sseEvent("error", `{"type":"error","error":{"type":"overloaded_error","message":"synthetic upstream overload"}}`)
			h := newStreamBillingHarness(t, false, []*service.Account{first, fallback}, map[int64][]streamBillingUpstreamStep{
				first.ID:    {{body: wire}},
				fallback.ID: {{body: responsesContinuationAttemptSSE("msg_fallback", "must not replay", true)}},
			})
			t.Cleanup(h.cleanup)

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			req := httptest.NewRequest(http.MethodPost, tt.path, bytes.NewBufferString(tt.body))
			req.Header.Set("Content-Type", "application/json")
			ctx := context.WithValue(req.Context(), ctxkey.Group, h.group)
			ctx = context.WithValue(ctx, ctxkey.RequestID, "fixture-ac149-explicit-"+tt.name)
			c.Request = req.WithContext(ctx)
			c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 10})
			tt.serve(h.handler, c)

			require.Equal(t, http.StatusOK, rec.Code)
			require.Contains(t, rec.Body.String(), tt.delta)
			require.NotContains(t, rec.Body.String(), tt.completion)
			require.NotContains(t, rec.Body.String(), "data: [DONE]")
			require.Equal(t, 1, h.upstream.callCount(first.ID))
			require.Zero(t, h.upstream.callCount(fallback.ID))
			// This harness has no usage worker pool, so the check is synchronous.
			_, calls := h.billing.snapshot()
			require.Zero(t, calls, "an explicit upstream error is not the billable EOF path")
			require.Empty(t, h.usage.snapshot())
		})
	}
}
