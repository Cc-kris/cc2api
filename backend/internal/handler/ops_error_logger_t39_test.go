package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestClassifyOpsLocalPolicyDenialsExcludedFromSLA(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cases := []struct {
		name    string
		errType string
		code    string
		message string
		status  int
	}{
		{"group deleted code", "api_error", "GROUP_DELETED", "group deleted", http.StatusForbidden},
		{"group disabled code", "api_error", "GROUP_DISABLED", "group disabled", http.StatusForbidden},
		{"unassigned group message", "api_error", "", "API key is not assigned to any group", http.StatusForbidden},
		{"openai fast tier denied", "permission_error", "", "OpenAI service_tier=priority is not allowed for model gpt-5", http.StatusForbidden},
		{"beta feature blocked", "invalid_request_error", "", "Beta feature context-1m is not allowed", http.StatusBadRequest},
		{"model not in whitelist", "permission_error", "", "Model gpt-4o not in whitelist", http.StatusForbidden},
		{"images api unsupported", "not_found_error", "", "Images API is not supported for this platform", http.StatusNotFound},
		{"codex official clients only", "permission_error", "", "This account only allows Codex official clients", http.StatusForbidden},
		{"wsv1 unsupported", "invalid_request_error", "", "OpenAI WSv1 is temporarily unsupported", http.StatusBadRequest},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			_, isBiz, _, _ := classifyOpsErrorLog(c, tc.errType, tc.message, tc.code, tc.status)
			require.True(t, isBiz, "expected local policy denial to be excluded from SLA")
		})
	}
}

func TestClassifyOpsModelConfiguration404ExcludedFromSLAAndClearsUpstream(t *testing.T) {
	gin.SetMode(gin.TestMode)
	captured := make(chan *service.OpsInsertErrorLogInput, 1)
	repo := &opsErrorLoggerRepoStub{
		insertErrorLogFn: func(ctx context.Context, input *service.OpsInsertErrorLogInput) (int64, error) {
			captured <- input
			return 1, nil
		},
	}
	opsSvc := service.NewOpsService(repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	r := gin.New()
	r.Use(OpsErrorLoggerMiddleware(opsSvc))
	r.POST("/v1/messages", func(c *gin.Context) {
		// Simulate stale upstream context that must be suppressed for local model configuration 404.
		c.Set(opsAccountIDKey, int64(99))
		service.SetOpsUpstreamError(c, http.StatusBadGateway, "stale upstream error", "stale detail")
		service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalModelConfiguration)
		c.JSON(http.StatusNotFound, gin.H{
			"type": "error",
			"error": gin.H{
				"type":    "not_found_error",
				"message": "Model claude-unknown is not available",
			},
		})
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	r.ServeHTTP(rec, req)
	require.Equal(t, http.StatusNotFound, rec.Code)

	var entry *service.OpsInsertErrorLogInput
	select {
	case entry = <-captured:
	case <-time.After(time.Second):
		t.Fatal("timeout waiting for ops error log")
	}
	require.Equal(t, "routing", entry.ErrorPhase)
	require.True(t, entry.IsBusinessLimited)
	require.Equal(t, "platform", entry.ErrorOwner)
	require.Equal(t, "gateway", entry.ErrorSource)
	require.Nil(t, entry.AccountID)
	require.Nil(t, entry.UpstreamStatusCode)
	require.Nil(t, entry.UpstreamErrorMessage)
	require.Nil(t, entry.UpstreamErrorDetail)
	require.Empty(t, entry.UpstreamErrors)
}

func TestOpsErrorLogger_InBandSSEStreamErrorPreservesHTTP200(t *testing.T) {
	gin.SetMode(gin.TestMode)
	captured := make(chan *service.OpsInsertErrorLogInput, 1)
	repo := &opsErrorLoggerRepoStub{
		insertErrorLogFn: func(ctx context.Context, input *service.OpsInsertErrorLogInput) (int64, error) {
			captured <- input
			return 1, nil
		},
	}
	opsSvc := service.NewOpsService(repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	h := &GatewayHandler{}
	r := gin.New()
	r.Use(OpsErrorLoggerMiddleware(opsSvc))
	r.POST("/v1/messages", func(c *gin.Context) {
		c.Header("Content-Type", "text/event-stream")
		c.Status(http.StatusOK)
		_, _ = c.Writer.Write([]byte(": ping\n\n"))
		h.handleStreamingAwareError(c, http.StatusTooManyRequests, "rate_limit_error", "User concurrency limit exceeded", true)
		// Second fallback call must not overwrite first-wins root cause.
		h.handleStreamingAwareError(c, http.StatusBadGateway, "upstream_error", "Upstream request failed", true)
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	r.ServeHTTP(rec, req)

	// Wire HTTP status MUST remain 200.
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), "User concurrency limit exceeded")

	var entry *service.OpsInsertErrorLogInput
	select {
	case entry = <-captured:
	case <-time.After(time.Second):
		t.Fatal("timeout waiting for ops stream error log")
	}
	require.Equal(t, http.StatusOK, entry.StatusCode)
	require.Equal(t, "rate_limit_error", entry.ErrorType)
	require.Equal(t, "User concurrency limit exceeded", entry.ErrorMessage)
	require.Equal(t, "P1", entry.Severity) // scored from IntendedStatus 429
	require.True(t, entry.IsBusinessLimited)
	require.True(t, entry.Stream)
}

func TestOpsErrorLogger_InBandSSEStreamErrorRespectsSkipMonitoring(t *testing.T) {
	gin.SetMode(gin.TestMode)
	captured := make(chan *service.OpsInsertErrorLogInput, 1)
	repo := &opsErrorLoggerRepoStub{
		insertErrorLogFn: func(ctx context.Context, input *service.OpsInsertErrorLogInput) (int64, error) {
			captured <- input
			return 1, nil
		},
	}
	opsSvc := service.NewOpsService(repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	r := gin.New()
	r.Use(OpsErrorLoggerMiddleware(opsSvc))
	r.POST("/v1/messages", func(c *gin.Context) {
		c.Status(http.StatusOK)
		service.MarkOpsStreamError(c, "rate_limit_error", "User concurrency limit exceeded", http.StatusTooManyRequests)
		c.Set(service.OpsSkipPassthroughKey, true)
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	r.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	select {
	case entry := <-captured:
		t.Fatalf("expected skip_monitoring to suppress stream error log, got: %+v", entry)
	case <-time.After(150 * time.Millisecond):
	}
}
