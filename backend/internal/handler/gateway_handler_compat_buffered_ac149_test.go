package handler

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// TestGatewayHandlerCompat_AC149BufferedEmptyStreamWritesSingleJSON502 verifies
// that buffered Anthropic->Responses and Anthropic->Chat requests whose upstream
// closes without emitting message_start write exactly one valid JSON 502 error
// without appending an SSE fallback frame, without failing over, and without billing.
func TestGatewayHandlerCompat_AC149BufferedEmptyStreamWritesSingleJSON502(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name string
		path string
		body string
		call func(*GatewayHandler, *gin.Context)
	}{
		{
			name: "responses buffered empty stream",
			path: "/v1/responses",
			body: `{"model":"claude-sonnet-4-6","stream":false,"input":"hello"}`,
			call: func(h *GatewayHandler, c *gin.Context) { h.Responses(c) },
		},
		{
			name: "chat buffered empty stream",
			path: "/v1/chat/completions",
			body: `{"model":"claude-sonnet-4-6","max_tokens":64,"stream":false,"messages":[{"role":"user","content":"hello"}]}`,
			call: func(h *GatewayHandler, c *gin.Context) { h.ChatCompletions(c) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := newStreamBillingAccount(14911, 0, 1)
			fallback := newStreamBillingAccount(14912, 0, 2)
			h := newStreamBillingHarness(t, false, []*service.Account{first, fallback}, map[int64][]streamBillingUpstreamStep{
				first.ID:    {{body: ""}},
				fallback.ID: {{body: responsesContinuationAttemptSSE("msg_fallback", "must not replay", true)}},
			})
			t.Cleanup(h.cleanup)

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			req := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewBufferString(tc.body))
			req.Header.Set("Content-Type", "application/json")
			ctx := context.WithValue(req.Context(), ctxkey.Group, h.group)
			ctx = context.WithValue(ctx, ctxkey.RequestID, "fixture-ac149-empty-buffered")
			c.Request = req.WithContext(ctx)
			c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 10})

			tc.call(h.handler, c)

			require.Equal(t, http.StatusBadGateway, rec.Code)
			wire := rec.Body.String()
			require.True(t, gjson.Valid(wire), "buffered 502 must be a single valid JSON object without appended SSE: %q", wire)
			require.NotContains(t, wire, "event: response.failed")
			require.NotContains(t, wire, "data: ")
			require.Equal(t, "Upstream stream ended without a response", gjson.Get(wire, "error.message").String())
			require.Equal(t, 1, h.upstream.callCount(first.ID))
			require.Zero(t, h.upstream.callCount(fallback.ID))
			require.Empty(t, h.usage.snapshot())
			_, applyCalls := h.billing.snapshot()
			require.Zero(t, applyCalls)
		})
	}
}

// TestGatewayHandlerResponses_AC149BufferedIdleTimeoutWritesSingleJSON502
// verifies that a buffered Anthropic->Responses idle timeout commits the JSON
// 502 so GatewayHandler.Responses never appends an SSE response.failed frame.
func TestGatewayHandlerResponses_AC149BufferedIdleTimeoutWritesSingleJSON502(t *testing.T) {
	gin.SetMode(gin.TestMode)
	first := newStreamBillingAccount(14921, 0, 1)
	fallback := newStreamBillingAccount(14922, 0, 2)
	billingRepo := newStreamBillingRepo()
	usageRepo := &streamBillingUsageLogRepo{}
	h := newStreamBillingHarnessWithRepositories(
		t,
		false,
		[]*service.Account{first, fallback},
		map[int64][]streamBillingUpstreamStep{
			first.ID:    {{stall: true}},
			fallback.ID: {{body: responsesContinuationAttemptSSE("msg_fallback", "must not replay", true)}},
		},
		nil,
		usageRepo,
		billingRepo,
		func(cfg *config.Config) {
			cfg.Gateway.StreamDataIntervalTimeout = 1
		},
	)
	t.Cleanup(h.cleanup)

	synctest.Test(t, func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewBufferString(`{"model":"claude-sonnet-4-6","stream":false,"input":"hello"}`))
		req.Header.Set("Content-Type", "application/json")
		ctx := context.WithValue(req.Context(), ctxkey.Group, h.group)
		ctx = context.WithValue(ctx, ctxkey.RequestID, "fixture-ac149-resp-idle")
		c.Request = req.WithContext(ctx)
		c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 10})

		h.handler.Responses(c)

		require.Equal(t, http.StatusBadGateway, rec.Code)
		wire := rec.Body.String()
		require.True(t, gjson.Valid(wire), "buffered idle timeout must produce a single valid JSON 502 without appended SSE: %q", wire)
		require.NotContains(t, wire, "event: response.failed")
		require.Equal(t, "Upstream stream data interval timeout", gjson.Get(wire, "error.message").String())
		require.Equal(t, 1, h.upstream.callCount(first.ID))
		require.Zero(t, h.upstream.callCount(fallback.ID))
		require.Empty(t, usageRepo.snapshot())
		_, applyCalls := billingRepo.snapshot()
		require.Zero(t, applyCalls)
	})
}
