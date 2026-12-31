//go:build unit

package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Exercise the actual forwarding handlers with their usage worker blocked. The
// same Gin context then handles another request before the queued charge runs.
// HandleContext makes that reuse deterministic, including under -race (where
// sync.Pool is allowed to randomly discard entries).
func TestGatewayUsageKeepsModelAfterGinContextReuse(t *testing.T) {
	runGatewayUsageContextReuseTest(t)
}

func TestUsageRecordContextReuseKeepsModelSnapshot(t *testing.T) {
	runGatewayUsageContextReuseTest(t)
}

func runGatewayUsageContextReuseTest(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const upstreamSSE = "event: message_start\n" +
		`data: {"type":"message_start","message":{"id":"msg_ctx_reuse","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":11,"output_tokens":1}}}` + "\n\n" +
		"event: content_block_start\n" +
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n" +
		"event: content_block_delta\n" +
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}` + "\n\n" +
		"event: content_block_stop\n" +
		`data: {"type":"content_block_stop","index":0}` + "\n\n" +
		"event: message_delta\n" +
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":7}}` + "\n\n" +
		"event: message_stop\n" +
		`data: {"type":"message_stop"}` + "\n\n"

	for _, endpoint := range []string{"messages", "chat/completions", "responses"} {
		t.Run(endpoint, func(t *testing.T) {
			usageRepo := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 1)}
			billingRepo := newStreamBillingRepo()
			account := newStreamBillingAccount(9301, 7001, 0)
			steps := map[int64][]streamBillingUpstreamStep{
				account.ID: {{status: http.StatusOK, body: upstreamSSE}},
			}
			harness := newStreamBillingHarnessWithRepositories(t, false, []*service.Account{account}, steps, nil, usageRepo, billingRepo)
			t.Cleanup(harness.cleanup)

			// Exercise composite public alias attribution alongside standard model/header snapshots.
			harness.group.Platform = service.PlatformComposite
			harness.apiKey.Group = harness.group

			pool := newUsageRecordTestPool(t)
			blocked, release := make(chan struct{}), make(chan struct{})
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			t.Cleanup(unblock)
			pool.Submit(func(context.Context) { close(blocked); <-release })
			<-blocked
			harness.handler.usageRecordWorkerPool = pool

			var first *gin.Context
			router := gin.New()
			router.Use(InboundEndpointMiddleware())
			router.POST("/v1/"+endpoint, func(c *gin.Context) {
				first = c
				ctx := context.WithValue(c.Request.Context(), ctxkey.Group, harness.group)
				ctx = service.WithCompositeRouteDecision(ctx, harness.group.ID, "public-model-A", service.CompositeRouteDecision{
					Matched:        true,
					TargetPlatform: service.PlatformAnthropic,
					UpstreamModel:  "claude-sonnet-4-6",
					Source:         "route",
				})
				c.Request = c.Request.WithContext(ctx)
				c.Set(string(middleware.ContextKeyAPIKey), harness.apiKey)
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: harness.apiKey.UserID, Concurrency: 10})
				switch endpoint {
				case "messages":
					harness.handler.Messages(c)
				case "chat/completions":
					harness.handler.ChatCompletions(c)
				case "responses":
					harness.handler.Responses(c)
				}
			})
			router.GET("/next", func(c *gin.Context) {
				ctx := service.WithCompositeRouteDecision(c.Request.Context(), harness.group.ID, "public-model-B", service.CompositeRouteDecision{
					Matched:        true,
					TargetPlatform: service.PlatformAnthropic,
					UpstreamModel:  "claude-haiku-4-5",
					Source:         "route",
				})
				c.Request = c.Request.WithContext(ctx)
				c.Status(http.StatusNoContent)
			})

			var body string
			switch endpoint {
			case "messages":
				body = `{"model":"public-model-A","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hello"}]}`
			case "chat/completions":
				body = `{"model":"public-model-A","stream":true,"messages":[{"role":"user","content":"hello"}]}`
			case "responses":
				body = `{"model":"public-model-A","stream":true,"input":"hello"}`
			}
			req := httptest.NewRequest(http.MethodPost, "/v1/"+endpoint, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("User-Agent", "agent-client-A/1.0")
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, req)
			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			require.Equal(t, uint64(1), pool.Stats().WaitingTasks)

			// Deterministically reuse the exact same *gin.Context for an unrelated request
			// with different headers, path, and composite model before unblocking the usage pool.
			nextReq := httptest.NewRequest(http.MethodGet, "/next", nil)
			nextReq.Header.Set("User-Agent", "agent-client-B/2.0")
			first.Request = nextReq
			router.HandleContext(first)

			unblock()
			select {
			case usage := <-usageRepo.created:
				require.Equal(t, "public-model-A", usage.RequestedModel)
				require.NotNil(t, usage.UserAgent)
				require.Equal(t, "agent-client-A/1.0", *usage.UserAgent)
				require.NotNil(t, usage.InboundEndpoint)
				require.Equal(t, "/v1/"+endpoint, *usage.InboundEndpoint)
			case <-time.After(2 * time.Second):
				t.Fatal("queued request usage was not recorded")
			}
		})
	}
}
