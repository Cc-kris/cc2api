package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestConcurrencyErrorResponse(t *testing.T) {
	tests := []struct {
		name        string
		err         error
		slotType    string
		wantStatus  int
		wantType    string
		wantCode    string
		wantMessage string
	}{
		{
			name:        "concurrency error uses error slot type and gateway code",
			err:         &ConcurrencyError{SlotType: "account", IsTimeout: true},
			slotType:    "user",
			wantStatus:  http.StatusTooManyRequests,
			wantType:    "rate_limit_error",
			wantCode:    gatewayConcurrencyLimitCode,
			wantMessage: "Concurrency limit exceeded for account, please retry later",
		},
		{
			name:        "wait queue full uses gateway queue full code",
			err:         &WaitQueueFullError{SlotType: "user"},
			slotType:    "user",
			wantStatus:  http.StatusTooManyRequests,
			wantType:    "rate_limit_error",
			wantCode:    gatewayQueueFullCode,
			wantMessage: "Too many pending requests, please retry later",
		},
		{
			name:        "client cancellation maps to 499 without code",
			err:         context.Canceled,
			slotType:    "user",
			wantStatus:  statusClientClosedRequest,
			wantType:    "api_error",
			wantCode:    "",
			wantMessage: "context canceled",
		},
		{
			name:        "deadline exceeded maps to 503 without code",
			err:         context.DeadlineExceeded,
			slotType:    "account",
			wantStatus:  http.StatusServiceUnavailable,
			wantType:    "api_error",
			wantCode:    "",
			wantMessage: "Service temporarily unavailable, please retry later",
		},
		{
			name:        "redis failure maps to 503 without code",
			err:         errors.New("redis connection refused"),
			slotType:    "account",
			wantStatus:  http.StatusServiceUnavailable,
			wantType:    "api_error",
			wantCode:    "",
			wantMessage: "Service temporarily unavailable, please retry later",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, errType, code, message := concurrencyErrorResponse(tt.err, tt.slotType)
			require.Equal(t, tt.wantStatus, status)
			require.Equal(t, tt.wantType, errType)
			require.Equal(t, tt.wantCode, code)
			require.Equal(t, tt.wantMessage, message)
		})
	}
}

func TestGoogleConcurrencyError(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("wait queue full writes 429 RESOURCE_EXHAUSTED", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", nil)

		googleConcurrencyError(c, &WaitQueueFullError{SlotType: "user"}, "user")
		require.Equal(t, http.StatusTooManyRequests, rec.Code)

		var payload map[string]map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
		require.Equal(t, "RESOURCE_EXHAUSTED", payload["error"]["status"])
		require.Equal(t, "Too many pending requests, please retry later", payload["error"]["message"])
	})

	t.Run("concurrency limit writes 429 RESOURCE_EXHAUSTED", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", nil)

		googleConcurrencyError(c, &ConcurrencyError{SlotType: "account", IsTimeout: true}, "account")
		require.Equal(t, http.StatusTooManyRequests, rec.Code)

		var payload map[string]map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
		require.Equal(t, "RESOURCE_EXHAUSTED", payload["error"]["status"])
		require.Contains(t, payload["error"]["message"], "account")
	})

	t.Run("redis failure writes 503 INTERNAL", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", nil)

		googleConcurrencyError(c, errors.New("redis down"), "user")
		require.Equal(t, http.StatusServiceUnavailable, rec.Code)

		var payload map[string]map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
		require.Equal(t, "INTERNAL", payload["error"]["status"])
	})

	t.Run("canceled request context overrides error to 499 CANCELLED", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", nil).WithContext(ctx)

		googleConcurrencyError(c, errors.New("redis timeout"), "user")
		require.Equal(t, statusClientClosedRequest, rec.Code)

		var payload map[string]map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
		require.Equal(t, "CANCELLED", payload["error"]["status"])
	})
}
