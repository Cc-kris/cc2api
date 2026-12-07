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

func TestOpsErrorLogger_GoogleLocalErrorClassification(t *testing.T) {
	gin.SetMode(gin.TestMode)

	tests := []struct {
		name              string
		handlerFn         gin.HandlerFunc
		wantStatus        int
		wantType          string
		wantPhase         string
		wantOwner         string
		wantSource        string
		wantBizLimited    bool
	}{
		{
			name: "googleError 400 invalid_request_error",
			handlerFn: func(c *gin.Context) {
				googleError(c, http.StatusBadRequest, "Request body is empty")
			},
			wantStatus:     http.StatusBadRequest,
			wantType:       "invalid_request_error",
			wantPhase:      "request",
			wantOwner:      "client",
			wantSource:     "client_request",
			wantBizLimited: false,
		},
		{
			name: "googleError 403 permission_error",
			handlerFn: func(c *gin.Context) {
				googleError(c, http.StatusForbidden, "Forbidden action")
			},
			wantStatus:     http.StatusForbidden,
			wantType:       "permission_error",
			wantPhase:      "auth",
			wantOwner:      "client",
			wantSource:     "client_request",
			wantBizLimited: false,
		},
		{
			name: "googlePlatformError 500 stays platform internal error",
			handlerFn: func(c *gin.Context) {
				googlePlatformError(c, http.StatusInternalServerError, "Explicit cache pricing is not configured")
			},
			wantStatus:     http.StatusInternalServerError,
			wantType:       "api_error",
			wantPhase:      "internal",
			wantOwner:      "platform",
			wantSource:     "gateway",
			wantBizLimited: false,
		},
		{
			name: "googleErrorWithType billing error excluded from SLA",
			handlerFn: func(c *gin.Context) {
				googleErrorWithType(c, http.StatusPaymentRequired, "billing_error", "INSUFFICIENT_BALANCE", "Insufficient balance")
			},
			wantStatus:     http.StatusPaymentRequired,
			wantType:       "billing_error",
			wantPhase:      "request",
			wantOwner:      "client",
			wantSource:     "client_request",
			wantBizLimited: true,
		},
		{
			name: "MarkOpsRequestScopedError ignores upstream attribution",
			handlerFn: func(c *gin.Context) {
				service.SetOpsUpstreamError(c, http.StatusNotFound, "CachedContent not found", "")
				service.MarkOpsRequestScopedError(c, "not_found_error")
				c.JSON(http.StatusNotFound, gin.H{"error": gin.H{"code": 404, "message": "CachedContent not found", "status": "NOT_FOUND"}})
			},
			wantStatus:     http.StatusNotFound,
			wantType:       "not_found_error",
			wantPhase:      "internal",
			wantOwner:      "platform",
			wantSource:     "gateway",
			wantBizLimited: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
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
			r.POST("/v1beta/models/gemini-2.5-pro:generateContent", tt.handlerFn)

			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:generateContent", nil)
			r.ServeHTTP(rec, req)
			require.Equal(t, tt.wantStatus, rec.Code)

			var entry *service.OpsInsertErrorLogInput
			select {
			case entry = <-captured:
			case <-time.After(time.Second):
				t.Fatal("timeout waiting for ops error log")
			}
			require.NotNil(t, entry)
			require.Equal(t, tt.wantType, entry.ErrorType)
			require.Equal(t, tt.wantPhase, entry.ErrorPhase)
			require.Equal(t, tt.wantOwner, entry.ErrorOwner)
			require.Equal(t, tt.wantSource, entry.ErrorSource)
			require.Equal(t, tt.wantBizLimited, entry.IsBusinessLimited)
		})
	}
}
