package handler

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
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

// TestGatewayHandlerCompat_AC149StreamingIdleBeforeOutputWritesSingleJSON502 covers
// stream:true Anthropic->Responses and Anthropic->Chat requests whose upstream stays
// silent past the data interval before any client output. The gateway must commit
// one JSON 502 with a JSON content type, must not fail over, and must not bill
// when no tokens were observed.
func TestGatewayHandlerCompat_AC149StreamingIdleBeforeOutputWritesSingleJSON502(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name string
		path string
		body string
		call func(*GatewayHandler, *gin.Context)
	}{
		{
			name: "responses streaming idle before output",
			path: "/v1/responses",
			body: `{"model":"claude-sonnet-4-6","stream":true,"input":"hello"}`,
			call: func(h *GatewayHandler, c *gin.Context) { h.Responses(c) },
		},
		{
			name: "chat streaming idle before output",
			path: "/v1/chat/completions",
			body: `{"model":"claude-sonnet-4-6","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hello"}]}`,
			call: func(h *GatewayHandler, c *gin.Context) { h.ChatCompletions(c) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := newStreamBillingAccount(14931, 0, 1)
			fallback := newStreamBillingAccount(14932, 0, 2)
			billingRepo := newStreamBillingRepo()
			usageRepo := &streamBillingUsageLogRepo{}
			// Single-account exhaustion control: an uncommitted idle with no usage fails over,
			// and with no next account the request ends in the JSON 502.
			h := newStreamBillingHarnessWithRepositories(t, false, []*service.Account{first}, map[int64][]streamBillingUpstreamStep{
				first.ID:    {{stall: true}},
				fallback.ID: {{body: responsesContinuationAttemptSSE("msg_fallback", "must not replay", true)}},
			}, nil, usageRepo, billingRepo, func(cfg *config.Config) {
				cfg.Gateway.StreamDataIntervalTimeout = 1
			})
			t.Cleanup(h.cleanup)

			synctest.Test(t, func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				req := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewBufferString(tc.body))
				req.Header.Set("Content-Type", "application/json")
				ctx := context.WithValue(req.Context(), ctxkey.Group, h.group)
				ctx = context.WithValue(ctx, ctxkey.RequestID, "fixture-ac149-stream-idle")
				c.Request = req.WithContext(ctx)
				c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 10})

				tc.call(h.handler, c)

				require.Equal(t, http.StatusBadGateway, rec.Code)
				require.True(t, strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json"),
					"uncommitted idle 502 must not keep the SSE content type, got %q", rec.Header().Get("Content-Type"))
				wire := rec.Body.String()
				require.True(t, gjson.Valid(wire), "streaming idle 502 must be a single valid JSON object: %q", wire)
				require.NotContains(t, wire, "data: ")
				require.NotContains(t, wire, "event: ")
				require.NotContains(t, wire, "must not replay")
				// Idle before output with no usage is a typed failover; with no next account the
				// exhausted handler writes the generic JSON error, not the raw idle message.
				require.Equal(t, "All available accounts exhausted", gjson.Get(wire, "error.message").String())
				require.Equal(t, 1, h.upstream.callCount(first.ID))
				require.Zero(t, h.upstream.callCount(fallback.ID))
				require.Empty(t, usageRepo.snapshot())
				_, applyCalls := billingRepo.snapshot()
				require.Zero(t, applyCalls)
			})
		})
	}
}

// TestGatewayHandlerCompat_AC149StreamingImmediateEOFWritesSingleJSON502 covers
// stream:true Anthropic->Responses and Anthropic->Chat requests whose upstream
// closes cleanly with no SSE events at all. Such a stream carries no message_start
// and no terminal event, so it must not be reported as a success marker or billed.
func TestGatewayHandlerCompat_AC149StreamingImmediateEOFWritesSingleJSON502(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name string
		path string
		body string
		call func(*GatewayHandler, *gin.Context)
	}{
		{
			name: "responses streaming immediate EOF",
			path: "/v1/responses",
			body: `{"model":"claude-sonnet-4-6","stream":true,"input":"hello"}`,
			call: func(h *GatewayHandler, c *gin.Context) { h.Responses(c) },
		},
		{
			name: "chat streaming immediate EOF",
			path: "/v1/chat/completions",
			body: `{"model":"claude-sonnet-4-6","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hello"}]}`,
			call: func(h *GatewayHandler, c *gin.Context) { h.ChatCompletions(c) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := newStreamBillingAccount(14941, 0, 1)
			fallback := newStreamBillingAccount(14942, 0, 2)
			billingRepo := newStreamBillingRepo()
			usageRepo := &streamBillingUsageLogRepo{}
			// Single-account exhaustion control for uncommitted empty EOF.
			h := newStreamBillingHarnessWithRepositories(t, false, []*service.Account{first}, map[int64][]streamBillingUpstreamStep{
				first.ID:    {{body: ""}},
				fallback.ID: {{body: responsesContinuationAttemptSSE("msg_fallback", "must not replay", true)}},
			}, nil, usageRepo, billingRepo)
			t.Cleanup(h.cleanup)

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			req := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewBufferString(tc.body))
			req.Header.Set("Content-Type", "application/json")
			ctx := context.WithValue(req.Context(), ctxkey.Group, h.group)
			ctx = context.WithValue(ctx, ctxkey.RequestID, "fixture-ac149-stream-eof")
			c.Request = req.WithContext(ctx)
			c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 10})

			tc.call(h.handler, c)

			require.Equal(t, http.StatusBadGateway, rec.Code)
			require.True(t, strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json"),
				"empty upstream 502 must be JSON, got %q", rec.Header().Get("Content-Type"))
			wire := rec.Body.String()
			require.True(t, gjson.Valid(wire), "empty upstream 502 must be a single valid JSON object: %q", wire)
			require.NotContains(t, wire, "data: ")
			require.NotContains(t, wire, "event: ")
			require.NotContains(t, wire, "[DONE]")
			require.NotContains(t, wire, "must not replay")
			require.Equal(t, 1, h.upstream.callCount(first.ID))
			require.Zero(t, h.upstream.callCount(fallback.ID))
			require.Empty(t, usageRepo.snapshot())
			_, applyCalls := billingRepo.snapshot()
			require.Zero(t, applyCalls)
		})
	}
}

// TestGatewayHandlerCompat_AC149HeartbeatOnlyEOFIsNotSuccess covers stream:true
// Anthropic->Chat and Anthropic->Responses upstreams that send only heartbeats
// (ping events or SSE comments) and then close. Heartbeats are not meaningful
// events, so no [DONE] or terminal success may be synthesized and nothing may be
// billed. A Chat ping is forwarded as an SSE comment before EOF, so that response
// is already committed and must end with one Chat error frame instead of a JSON 502.
func TestGatewayHandlerCompat_AC149HeartbeatOnlyEOFIsNotSuccess(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const pingEvent = "event: ping\ndata: {\"type\": \"ping\"}\n\n"
	const keepalive = ": keepalive\n\n"
	chatBody := `{"model":"claude-sonnet-4-6","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hello"}]}`
	responsesBody := `{"model":"claude-sonnet-4-6","stream":true,"input":"hello"}`
	for _, tc := range []struct {
		name      string
		path      string
		body      string
		upstream  string
		call      func(*GatewayHandler, *gin.Context)
		committed bool // Chat ping already wrote a 200 SSE comment before EOF
	}{
		{name: "chat ping only", path: "/v1/chat/completions", body: chatBody, upstream: pingEvent, call: func(h *GatewayHandler, c *gin.Context) { h.ChatCompletions(c) }, committed: true},
		{name: "chat comment only", path: "/v1/chat/completions", body: chatBody, upstream: keepalive, call: func(h *GatewayHandler, c *gin.Context) { h.ChatCompletions(c) }},
		{name: "chat ping and comment", path: "/v1/chat/completions", body: chatBody, upstream: pingEvent + keepalive, call: func(h *GatewayHandler, c *gin.Context) { h.ChatCompletions(c) }, committed: true},
		{name: "responses ping only", path: "/v1/responses", body: responsesBody, upstream: pingEvent, call: func(h *GatewayHandler, c *gin.Context) { h.Responses(c) }},
		{name: "responses comment only", path: "/v1/responses", body: responsesBody, upstream: keepalive, call: func(h *GatewayHandler, c *gin.Context) { h.Responses(c) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := newStreamBillingAccount(14951, 0, 1)
			fallback := newStreamBillingAccount(14952, 0, 2)
			billingRepo := newStreamBillingRepo()
			usageRepo := &streamBillingUsageLogRepo{}
			// Single account: uncommitted heartbeat-only EOF has no usage and fails over only
			// when a next account exists; this control checks that no success is synthesized.
			h := newStreamBillingHarnessWithRepositories(t, false, []*service.Account{first}, map[int64][]streamBillingUpstreamStep{
				first.ID:    {{body: tc.upstream}},
				fallback.ID: {{body: responsesContinuationAttemptSSE("msg_fallback", "must not replay", true)}},
			}, nil, usageRepo, billingRepo)
			t.Cleanup(h.cleanup)

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			req := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewBufferString(tc.body))
			req.Header.Set("Content-Type", "application/json")
			ctx := context.WithValue(req.Context(), ctxkey.Group, h.group)
			ctx = context.WithValue(ctx, ctxkey.RequestID, "fixture-ac149-heartbeat-eof")
			c.Request = req.WithContext(ctx)
			c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 10})

			tc.call(h.handler, c)

			wire := rec.Body.String()
			require.NotContains(t, wire, "[DONE]", "heartbeat-only EOF must not synthesize a [DONE] success: %q", wire)
			require.NotContains(t, wire, "finish_reason", "heartbeat-only EOF must not synthesize a stop chunk: %q", wire)
			require.NotContains(t, wire, "response.completed", "heartbeat-only EOF must not synthesize a completed event: %q", wire)
			require.NotContains(t, wire, "must not replay")
			require.Equal(t, 1, h.upstream.callCount(first.ID))
			require.Zero(t, h.upstream.callCount(fallback.ID))
			require.Empty(t, usageRepo.snapshot())
			_, applyCalls := billingRepo.snapshot()
			require.Zero(t, applyCalls)
			if tc.committed {
				require.Equal(t, http.StatusOK, rec.Code)
				require.Equal(t, 1, strings.Count(wire, `data: {"error"`), "committed heartbeat EOF must end with exactly one Chat error frame: %q", wire)
				return
			}
			require.Equal(t, http.StatusBadGateway, rec.Code)
			require.True(t, strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json"),
				"uncommitted heartbeat EOF must be JSON, got %q", rec.Header().Get("Content-Type"))
			require.True(t, gjson.Valid(wire), "uncommitted heartbeat EOF must be a single valid JSON object: %q", wire)
			require.NotContains(t, wire, "data: ")
		})
	}
}

// TestGatewayHandlerCompat_AC149PingThenCompleteChatStillSucceeds is the positive
// control: a ping followed by a genuine terminal stream keeps the normal success,
// with [DONE], no error frame, one primary call, and billed usage.
func TestGatewayHandlerCompat_AC149PingThenCompleteChatStillSucceeds(t *testing.T) {
	gin.SetMode(gin.TestMode)
	first := newStreamBillingAccount(14961, 0, 1)
	fallback := newStreamBillingAccount(14962, 0, 2)
	billingRepo := newStreamBillingRepo()
	usageRepo := &streamBillingUsageLogRepo{}
	h := newStreamBillingHarnessWithRepositories(t, false, []*service.Account{first, fallback}, map[int64][]streamBillingUpstreamStep{
		first.ID:    {{body: "event: ping\ndata: {\"type\": \"ping\"}\n\n" + responsesContinuationAttemptSSE("msg_ok", "done", true)}},
		fallback.ID: {{body: responsesContinuationAttemptSSE("msg_fallback", "must not replay", true)}},
	}, nil, usageRepo, billingRepo)
	t.Cleanup(h.cleanup)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"claude-sonnet-4-6","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hello"}]}`))
	req.Header.Set("Content-Type", "application/json")
	ctx := context.WithValue(req.Context(), ctxkey.Group, h.group)
	ctx = context.WithValue(ctx, ctxkey.RequestID, "fixture-ac149-ping-complete")
	c.Request = req.WithContext(ctx)
	c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 10})

	h.handler.ChatCompletions(c)

	wire := rec.Body.String()
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, wire, "data: [DONE]")
	require.NotContains(t, wire, `data: {"error"`)
	require.NotContains(t, wire, "must not replay")
	require.Equal(t, 1, h.upstream.callCount(first.ID))
	require.Zero(t, h.upstream.callCount(fallback.ID))
	require.NotEmpty(t, usageRepo.snapshot())
}
