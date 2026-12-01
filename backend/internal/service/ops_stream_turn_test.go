package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpsStreamErrorsKeepOneSnapshotPerWebSocketTurn(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())

	BeginOpsStreamTurn(c, 1)
	SetOpsUpstreamError(c, 502, "first upstream", "first detail")
	MarkOpsStreamFailure(c, "server_error", "UPSTREAM", "turn one", 502)
	MarkOpsStreamFailure(c, "server_error", "UPSTREAM", "duplicate turn one", 502)

	BeginOpsStreamTurn(c, 2)
	SetOpsUpstreamError(c, 429, "second upstream", "second detail")
	MarkOpsStreamFailure(c, "rate_limit_error", "CAPACITY", "turn two", 429)

	got := GetOpsStreamErrors(c)
	require.Len(t, got, 2)
	require.Equal(t, 1, got[0].Turn)
	require.Equal(t, "turn one", got[0].Message)
	require.Equal(t, 502, got[0].UpstreamStatus)
	require.Equal(t, "first upstream", got[0].UpstreamMessage)
	require.Equal(t, 2, got[1].Turn)
	require.Equal(t, "turn two", got[1].Message)
	require.Equal(t, 429, got[1].UpstreamStatus)
	require.Equal(t, "second upstream", got[1].UpstreamMessage)
}

func TestMarkOpenAIWSTurnFailurePersistsSanitizedFailurePerTurn(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())

	BeginOpsStreamTurn(c, 1)
	SetOpsUpstreamError(c, 502, sanitizeUpstreamErrorMessage("upstream https://example.invalid/?api_key=synthetic-secret"), "")
	markOpenAIWSTurnFailure(c, " server_error ", " UPSTREAM ", "failed https://example.invalid/?api_key=synthetic-secret", 502)
	markOpenAIWSTurnFailure(c, "server_error", "UPSTREAM", "duplicate turn error", 502)

	BeginOpsStreamTurn(c, 2)
	SetOpsUpstreamError(c, 429, "capacity", "")
	markOpenAIWSTurnFailure(c, "rate_limit_error", "CAPACITY", "second turn", 429)

	got := GetOpsStreamErrors(c)
	require.Len(t, got, 2)
	require.Equal(t, 1, got[0].Turn)
	require.Equal(t, "server_error", got[0].ErrType)
	require.Equal(t, "UPSTREAM", got[0].Code)
	require.NotContains(t, got[0].Message, "synthetic-secret")
	require.NotContains(t, got[0].UpstreamMessage, "synthetic-secret")
	require.Equal(t, 2, got[1].Turn)
	require.Equal(t, "second turn", got[1].Message)
	require.Equal(t, 429, got[1].UpstreamStatus)
}

func TestMarkOpenAIWSTurnFailureDoesNotChangeHTTPBehavior(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())

	markOpenAIWSTurnFailure(c, "server_error", "UPSTREAM", "not a websocket turn", 502)
	require.Empty(t, GetOpsStreamErrors(c))
}

func TestOpsStreamErrorsKeepHTTPFirstFailureBehavior(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())

	MarkOpsStreamFailure(c, "server_error", "UPSTREAM", "first", 502)
	MarkOpsStreamFailure(c, "rate_limit_error", "CAPACITY", "second", 429)

	got := GetOpsStreamErrors(c)
	require.Len(t, got, 1)
	require.Equal(t, "first", got[0].Message)
	require.Zero(t, got[0].Turn)
}

func TestParseOpenAIWSErrorEventFieldsSupportsResponseFailed(t *testing.T) {
	code, errType, message := parseOpenAIWSErrorEventFields([]byte(`{"type":"response.failed","response":{"error":{"code":"synthetic_code","type":"server_error","message":"synthetic failure"}}}`))

	require.Equal(t, "synthetic_code", code)
	require.Equal(t, "server_error", errType)
	require.Equal(t, "synthetic failure", message)
}

func TestMarkOpenAIWSIngressRelayFailureRecordsSanitizedFinalFailureOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	BeginOpsStreamTurn(c, 1)

	relayErr := wrapOpenAIWSIngressTurnError(
		"read_upstream",
		errors.New("read failed https://example.invalid/?api_key=synthetic-secret"),
		false,
	)
	MarkOpenAIWSIngressRelayFailure(context.Background(), c, relayErr)
	MarkOpenAIWSIngressRelayFailure(context.Background(), c, wrapOpenAIWSIngressTurnError("write_upstream", errors.New("duplicate final failure"), false))

	got := GetOpsStreamErrors(c)
	require.Len(t, got, 1)
	require.Equal(t, 1, got[0].Turn)
	require.Equal(t, "server_error", got[0].ErrType)
	require.Equal(t, "read_upstream", got[0].Code)
	require.Equal(t, http.StatusBadGateway, got[0].IntendedStatus)
	require.Equal(t, http.StatusBadGateway, got[0].UpstreamStatus)
	require.NotContains(t, got[0].Message, "synthetic-secret")
	require.NotContains(t, got[0].UpstreamMessage, "synthetic-secret")
}

func TestMarkOpenAIWSIngressRelayFailureMapsAccountAccessAndSkipsNonUpstreamErrors(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("account access state maps to forbidden authentication failure", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		BeginOpsStreamTurn(c, 1)
		MarkOpenAIWSIngressRelayFailure(context.Background(), c, wrapOpenAIWSIngressTurnError(
			openAIWSIngressStageAccountAccessState,
			errors.New("workspace suspended"),
			false,
		))

		got := GetOpsStreamErrors(c)
		require.Len(t, got, 1)
		require.Equal(t, "authentication_error", got[0].ErrType)
		require.Equal(t, "account_access", got[0].Code)
		require.Equal(t, http.StatusForbidden, got[0].IntendedStatus)
		require.Equal(t, http.StatusForbidden, got[0].UpstreamStatus)
	})

	for _, cause := range []error{io.EOF, context.DeadlineExceeded} {
		t.Run(cause.Error(), func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			BeginOpsStreamTurn(c, 1)
			MarkOpenAIWSIngressRelayFailure(context.Background(), c, wrapOpenAIWSIngressTurnError("read_upstream", cause, false))
			got := GetOpsStreamErrors(c)
			require.Len(t, got, 1)
			require.Equal(t, "read_upstream", got[0].Code)
			require.Equal(t, http.StatusBadGateway, got[0].IntendedStatus)
		})
	}

	t.Run("client cancellation or write failure", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		BeginOpsStreamTurn(c, 1)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		MarkOpenAIWSIngressRelayFailure(ctx, c, wrapOpenAIWSIngressTurnError("read_upstream", context.Canceled, false))
		MarkOpenAIWSIngressRelayFailure(context.Background(), c, wrapOpenAIWSIngressTurnError("write_client", io.EOF, false))
		require.Empty(t, GetOpsStreamErrors(c))
	})
}

func TestOpenAIWSErrorEventStatusAndSanitizationForResponsesFailure(t *testing.T) {
	code, errType, message := parseOpenAIWSErrorEventFields([]byte(`{"type":"response.failed","response":{"error":{"code":"invalid_api_key","type":"authentication_error","message":"denied https://example.invalid/?api_key=synthetic-secret"}}}`))
	status := openAIWSErrorHTTPStatusFromRaw(code, errType)

	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	BeginOpsStreamTurn(c, 1)
	SetOpsUpstreamError(c, status, sanitizeUpstreamErrorMessage(message), "")
	markOpenAIWSTurnFailure(c, errType, code, message, status)

	got := GetOpsStreamErrors(c)
	require.Len(t, got, 1)
	require.Equal(t, http.StatusUnauthorized, got[0].IntendedStatus)
	require.Equal(t, http.StatusUnauthorized, got[0].UpstreamStatus)
	require.NotContains(t, got[0].Message, "synthetic-secret")
	require.NotContains(t, got[0].UpstreamMessage, "synthetic-secret")
}
