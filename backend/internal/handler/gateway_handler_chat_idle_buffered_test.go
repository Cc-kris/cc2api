package handler

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Handler-level counterpart of the service test for a buffered Anthropic->Chat request
// whose upstream SSE stays silent past StreamDataIntervalTimeout before any output.
// The gateway must return one 502 JSON error, not fail over, and not bill or log usage.
func TestGatewayHandlerChat_BufferedBeforeOutputIdleTimeoutReturnsOne502NoBilling(t *testing.T) {
	first := newStreamBillingAccount(941, 0, 1)
	fallback := newStreamBillingAccount(942, 0, 2)
	billingRepo := newStreamBillingRepo()
	usageRepo := &streamBillingUsageLogRepo{}
	h := newStreamBillingHarnessWithRepositories(t, true, []*service.Account{first, fallback}, map[int64][]streamBillingUpstreamStep{
		first.ID:    {{stall: true}},
		fallback.ID: {{body: responsesContinuationAttemptSSE("msg_fallback", "must not replay", true)}},
	}, nil, usageRepo, billingRepo, func(cfg *config.Config) {
		cfg.Gateway.StreamDataIntervalTimeout = 1
	})
	h.billing = billingRepo
	h.usage = usageRepo
	t.Cleanup(h.cleanup)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	body := `{"model":"claude-sonnet-4-6","max_tokens":1024,"stream":false,"messages":[{"role":"user","content":"hello"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	ctx := context.WithValue(req.Context(), ctxkey.Group, h.group)
	ctx = context.WithValue(ctx, ctxkey.RequestID, "fixture-v06-t65-chat-idle")
	c.Request = req.WithContext(ctx)
	c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 10})
	h.handler.ChatCompletions(c)

	require.Equal(t, http.StatusBadGateway, rec.Code)
	require.JSONEq(t, `{"error":{"type":"server_error","message":"Upstream stream data interval timeout"}}`, rec.Body.String())
	require.NotContains(t, rec.Body.String(), "must not replay")
	require.Equal(t, 1, h.upstream.callCount(first.ID))
	require.Zero(t, h.upstream.callCount(fallback.ID))

	applied, calls := h.billing.snapshot()
	require.Empty(t, applied, "a request that produced no output must not be charged")
	require.Zero(t, calls, "no billing Apply call on the idle-timeout path")
	require.Empty(t, h.usage.snapshot(), "no usage log on the idle-timeout path")
}
