package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// V13-R34 (upstream cf3577a3c5): closeOpenAIWSFailoverExhausted must record
// Ops stream failure evidence (intended status, error type, error code, sanitized
// message) BEFORE closing the client WebSocket connection.
func TestV13R34_WSFailoverExhausted_MarksOpsStreamFailureByErrorClass(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cases := []struct {
		name            string
		failoverErr     *service.UpstreamFailoverError
		wantStatus      int
		wantErrType     string
		wantErrCode     string
		wantMessage     string
		wantCloseStatus coderws.StatusCode
	}{
		{
			name:            "nil_failover_defaults_to_502_exhausted",
			failoverErr:     nil,
			wantStatus:      http.StatusBadGateway,
			wantErrType:     "upstream_error",
			wantErrCode:     "upstream_ws_failover_exhausted",
			wantMessage:     "upstream websocket proxy failed",
			wantCloseStatus: coderws.StatusInternalError,
		},
		{
			name: "account_auth_records_503_with_fixed_exhausted_code",
			failoverErr: &service.UpstreamFailoverError{
				Stage:             service.GatewayFailureStageAccountAuth,
				Scope:             service.GatewayFailureScopeAccount,
				Reason:            service.GrokCredentialReasonRevoked,
				NextAccountAction: service.NextAccountStop,
				ResponseBody:      []byte(`{"secret":"must-not-leak"}`),
			},
			wantStatus:      http.StatusServiceUnavailable,
			wantErrType:     "api_error",
			wantErrCode:     "upstream_ws_failover_exhausted",
			wantMessage:     service.GrokCredentialUnavailableClientMessage,
			wantCloseStatus: coderws.StatusTryAgainLater,
		},
		{
			name: "rate_limit_429_records_rate_limit_error",
			failoverErr: &service.UpstreamFailoverError{
				StatusCode:   http.StatusTooManyRequests,
				ResponseBody: []byte(`{"error":{"message":"internal upstream token quota"}}`),
			},
			wantStatus:      http.StatusTooManyRequests,
			wantErrType:     "rate_limit_error",
			wantErrCode:     "upstream_ws_failover_exhausted",
			wantMessage:     "upstream rate limit exceeded, please retry later",
			wantCloseStatus: coderws.StatusTryAgainLater,
		},
		{
			name: "upstream_503_records_503_temporarily_unavailable_without_overriding_code",
			failoverErr: &service.UpstreamFailoverError{
				StatusCode:   http.StatusServiceUnavailable,
				Reason:       "upstream_overloaded",
				ResponseBody: []byte(`secret-backend-host.internal`),
			},
			wantStatus:      http.StatusServiceUnavailable,
			wantErrType:     "upstream_error",
			wantErrCode:     "upstream_ws_failover_exhausted",
			wantMessage:     "upstream service temporarily unavailable",
			wantCloseStatus: coderws.StatusTryAgainLater,
		},
		{
			name: "upstream_529_preserves_529_intended_status",
			failoverErr: &service.UpstreamFailoverError{
				StatusCode: 529,
			},
			wantStatus:      529,
			wantErrType:     "upstream_error",
			wantErrCode:     "upstream_ws_failover_exhausted",
			wantMessage:     "upstream service temporarily unavailable",
			wantCloseStatus: coderws.StatusTryAgainLater,
		},
		{
			name: "auth_401_records_authentication_error_and_policy_violation",
			failoverErr: &service.UpstreamFailoverError{
				StatusCode:   http.StatusUnauthorized,
				ResponseBody: []byte(`sk-secret-key-leak`),
			},
			wantStatus:      http.StatusUnauthorized,
			wantErrType:     "authentication_error",
			wantErrCode:     "upstream_ws_failover_exhausted",
			wantMessage:     "upstream websocket authentication failed",
			wantCloseStatus: coderws.StatusPolicyViolation,
		},
		{
			name: "auth_403_records_authentication_error_and_policy_violation",
			failoverErr: &service.UpstreamFailoverError{
				StatusCode: http.StatusForbidden,
			},
			wantStatus:      http.StatusForbidden,
			wantErrType:     "authentication_error",
			wantErrCode:     "upstream_ws_failover_exhausted",
			wantMessage:     "upstream websocket authentication failed",
			wantCloseStatus: coderws.StatusPolicyViolation,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var capturedStreamErr service.OpsStreamError
			var recorded bool
			serverDone := make(chan struct{})

			server := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(serverDone)
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = r
				conn, err := coderws.Accept(w, r, nil)
				if err != nil {
					t.Errorf("accept ws failed: %v", err)
					return
				}
				closeOpenAIWSFailoverExhausted(c, conn, tc.failoverErr)
				capturedStreamErr, recorded = service.GetOpsStreamError(c)
			}))

			clientConn := dialOpenAIWSTestClientWithHTTP(t, server.URL, server.Client)
			defer func() { _ = clientConn.CloseNow() }()

			readCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_, _, err := clientConn.Read(readCtx)
			var closeErr coderws.CloseError
			require.ErrorAs(t, err, &closeErr)
			require.Equal(t, tc.wantCloseStatus, closeErr.Code)
			require.Equal(t, tc.wantMessage, closeErr.Reason)
			require.NotContains(t, closeErr.Reason, "secret")

			select {
			case <-serverDone:
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for server close")
			}

			require.True(t, recorded, "Ops stream failure must be recorded before closing WS")
			require.True(t, capturedStreamErr.CountTowardsSLA)
			require.Equal(t, tc.wantStatus, capturedStreamErr.IntendedStatus)
			require.Equal(t, tc.wantErrType, capturedStreamErr.ErrType)
			require.Equal(t, "upstream_ws_failover_exhausted", capturedStreamErr.Code)
			require.Equal(t, tc.wantErrCode, capturedStreamErr.Code)
			require.Equal(t, tc.wantMessage, capturedStreamErr.Message)
		})
	}
}

// V13-R34 (upstream cf3577a3c5): OpsErrorLoggerMiddleware persists the
// WebSocket failover-exhausted failure with intended status and sanitized message.
func TestV13R34_WSFailoverExhausted_OpsMiddlewareRecordsEntry(t *testing.T) {
	setupGeminiOpsErrorLogTestQueue(t)
	gin.SetMode(gin.TestMode)
	ops := service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	router := gin.New()
	router.Use(OpsErrorLoggerMiddleware(ops))
	router.GET("/openai/v1/responses", func(c *gin.Context) {
		c.Set(service.OpsUpstreamErrorsKey, []*service.OpsUpstreamErrorEvent{{
			Stage:   string(service.GatewayFailureStageAccountAuth),
			Scope:   string(service.GatewayFailureScopeAccount),
			Reason:  string(service.GrokCredentialReasonRevoked),
			Message: "Grok OAuth credentials require account action",
		}})
		closeOpenAIWSFailoverExhausted(c, nil, &service.UpstreamFailoverError{
			Stage:             service.GatewayFailureStageAccountAuth,
			Scope:             service.GatewayFailureScopeAccount,
			Reason:            service.GrokCredentialReasonRevoked,
			NextAccountAction: service.NextAccountStop,
		})
	})

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/openai/v1/responses", nil)
	request.Header.Set("Connection", "Upgrade")
	request.Header.Set("Upgrade", "websocket")
	router.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusOK, recorder.Code)
	require.Equal(t, int64(1), OpsErrorLogQueueLength())
	job := <-opsErrorLogQueue
	require.Equal(t, http.StatusServiceUnavailable, job.entry.StatusCode)
	require.Equal(t, service.GrokCredentialUnavailableClientMessage, job.entry.ErrorMessage)
	require.Contains(t, job.entry.ErrorBody, `"code":"upstream_ws_failover_exhausted"`)
	require.NotContains(t, job.entry.ErrorBody, string(service.GrokCredentialReasonRevoked))
}
