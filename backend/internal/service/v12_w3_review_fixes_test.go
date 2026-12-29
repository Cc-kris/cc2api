//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestV12W3_OpsServiceRedaction_NonJSONAndMessagesAndOrdinaryJSON(t *testing.T) {
	t.Run("sanitizes_free_text_and_messages_preserving_diagnostics", func(t *testing.T) {
		raw := "upstream status=502 request_id=req-42 failed: Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.sig123456 " +
			"key=sk-proj-secretValue123456789 url=https://alice:hunter2@api.example.com/v1?api_key=myKey999&token=tok888 " +
			"X-Api-Key: secret-header-val Cookie: sid=cookieSecret; pref=1"
		got := SanitizeOpsErrorText(raw)

		for _, leak := range []string{
			"eyJhbGciOiJIUzI1NiJ9",
			"sig123456",
			"sk-proj-secretValue123456789",
			"alice:hunter2",
			"hunter2",
			"myKey999",
			"tok888",
			"secret-header-val",
			"cookieSecret",
		} {
			require.NotContains(t, got, leak, "must redact %q from %q", leak, got)
		}
		require.Contains(t, got, "upstream status=502")
		require.Contains(t, got, "request_id=req-42")
	})

	t.Run("sanitizes_ordinary_json_error_body_values_and_keys", func(t *testing.T) {
		raw := `{"error":{"type":"authentication_error","code":"invalid_api_key","message":"Invalid Bearer sk-live-secret987654321 for https://u:pw@host/v1?token=qsSecret"},"cookie":"session=topsecret"}`
		got, truncated := SanitizeOpsErrorBodyForQueue(raw)
		require.False(t, truncated)
		require.True(t, json.Valid([]byte(got)))
		for _, leak := range []string{"sk-live-secret987654321", "u:pw", "qsSecret", "topsecret"} {
			require.NotContains(t, got, leak)
		}
		require.Equal(t, "invalid_api_key", gjson.Get(got, "error.code").String())
		require.Equal(t, "[REDACTED]", gjson.Get(got, "cookie").String())
	})

	t.Run("sanitizes_non_json_and_unparseable_payloads", func(t *testing.T) {
		plain, trunc := sanitizeErrorBodyForStorage("502 Bad Gateway: Authorization: Bearer superSecretToken123 Cookie: s=abc", 4096)
		require.False(t, trunc)
		require.NotContains(t, plain, "superSecretToken123")
		require.NotContains(t, plain, "s=abc")
		require.Contains(t, plain, "502 Bad Gateway")

		malformedJSON, trunc := sanitizeErrorBodyForStorage(`{"api_key":"sk-truncated-secret`, 4096)
		require.True(t, trunc)
		require.NotContains(t, malformedJSON, "sk-truncated-secret")
		require.Equal(t, `{"payload_truncated":true}`, malformedJSON)

		binaryBlob, trunc := sanitizeErrorBodyForStorage("bad\x00\x01payload sk-secret-123456789", 4096)
		require.True(t, trunc)
		require.NotContains(t, binaryBlob, "sk-secret-123456789")
		require.Equal(t, opsRedactedNonJSONPlaceholder, binaryBlob)
	})

	t.Run("record_error_redacts_message_and_non_json_body", func(t *testing.T) {
		var captured *OpsInsertErrorLogInput
		svc := &OpsService{
			opsRepo: &opsRepoMock{
				InsertErrorLogFn: func(_ context.Context, input *OpsInsertErrorLogInput) (int64, error) {
					captured = input
					return 1, nil
				},
			},
		}
		err := svc.RecordError(context.Background(), &OpsInsertErrorLogInput{
			ErrorMessage: "upstream rejected Bearer secret-bearer-999 with sk-live-key123456789",
			ErrorBody:    "Upstream text error X-Api-Key: secret-hdr-999 Cookie: sid=secret-cookie",
		})
		require.NoError(t, err)
		require.NotNil(t, captured)
		for _, leak := range []string{"secret-bearer-999", "sk-live-key123456789", "secret-hdr-999", "secret-cookie"} {
			require.NotContains(t, captured.ErrorMessage, leak)
			require.NotContains(t, captured.ErrorBody, leak)
		}
	})
}

func TestV12W3_PostHeartbeatServiceErrorWriters_EmitSingleSSEFrameInsteadOfBareJSON(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("writeResponsesError_after_heartbeat_emits_single_response_failed", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		c.Header("Content-Type", "text/event-stream")
		n, err := c.Writer.WriteString(":\n\n")
		require.NoError(t, err)
		RecordGatewayStreamHeartbeat(c, n)
		c.Writer.Flush()

		writeResponsesError(c, http.StatusBadRequest, "invalid_request", "upstream bad input")
		// Second write must be suppressed once committed.
		writeResponsesError(c, http.StatusBadGateway, "server_error", "duplicate error")

		wire := rec.Body.String()
		require.Equal(t, 1, strings.Count(wire, "event: response.failed\n"), "wire: %q", wire)
		require.NotContains(t, wire, "duplicate error")
		require.True(t, IsResponseCommitted(c))

		afterHeartbeat := strings.TrimPrefix(wire, ":\n\n")
		eventLine, rest, ok := strings.Cut(afterHeartbeat, "\n")
		require.True(t, ok)
		require.Equal(t, "event: response.failed", eventLine)
		dataLine := strings.TrimSpace(strings.TrimPrefix(rest, "data: "))
		require.True(t, json.Valid([]byte(dataLine)), "data must be valid JSON, got %q", dataLine)
		require.Equal(t, "response.failed", gjson.Get(dataLine, "type").String())
		require.Equal(t, "invalid_request", gjson.Get(dataLine, "response.error.code").String())
		require.Equal(t, "upstream bad input", gjson.Get(dataLine, "response.error.message").String())
		require.Greater(t, gjson.Get(dataLine, "response.created_at").Int(), int64(0))
	})

	t.Run("writeGatewayCCError_after_heartbeat_emits_single_sse_error", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		c.Header("Content-Type", "text/event-stream")
		n, err := c.Writer.WriteString("data: {\"type\": \"ping\"}\n\n")
		require.NoError(t, err)
		RecordGatewayStreamHeartbeat(c, n)
		c.Writer.Flush()

		writeGatewayCCError(c, http.StatusBadRequest, "invalid_request_error", "bad chat request")
		writeGatewayCCError(c, http.StatusBadGateway, "server_error", "duplicate")

		wire := rec.Body.String()
		require.Equal(t, 1, strings.Count(wire, "event: error\n"), "wire: %q", wire)
		require.NotContains(t, wire, "duplicate")
		require.True(t, IsResponseCommitted(c))
		require.Contains(t, wire, `"message":"bad chat request"`)
	})

	t.Run("writeResponsesError_preserves_active_continuation_response_id_and_seq", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		c.Header("Content-Type", "text/event-stream")
		sc := AttachStreamContinuation(c)
		sc.RewriteResponsesData(`{"type":"response.created","response":{"id":"resp_cont_1"},"sequence_number":0}`, false)
		sc.RewriteResponsesData(`{"type":"response.output_text.delta","delta":"hi","sequence_number":1}`, true)
		_, _ = c.Writer.WriteString("event: response.output_text.delta\ndata: {}\n\n")
		c.Writer.Flush()

		writeResponsesError(c, http.StatusBadGateway, "server_error", "continuation rejected")

		wire := rec.Body.String()
		require.Equal(t, 1, strings.Count(wire, "event: response.failed\n"))
		require.Contains(t, wire, `"id":"resp_cont_1"`)
		require.Contains(t, wire, `"sequence_number":2`)
		require.True(t, IsResponseCommitted(c))
	})
}

func TestV12W3_ConcurrencyService_TryIncrementWaitCount(t *testing.T) {
	t.Run("success_returns_allowed_and_counted", func(t *testing.T) {
		svc := NewConcurrencyService(&stubConcurrencyCacheForTest{waitAllowed: true})
		allowed, counted, err := svc.TryIncrementWaitCount(context.Background(), 1, 10)
		require.NoError(t, err)
		require.True(t, allowed)
		require.True(t, counted)

		allowedAcc, countedAcc, errAcc := svc.TryIncrementAccountWaitCount(context.Background(), 2, 10)
		require.NoError(t, errAcc)
		require.True(t, allowedAcc)
		require.True(t, countedAcc)
	})

	t.Run("queue_full_returns_false_false_nil", func(t *testing.T) {
		svc := NewConcurrencyService(&stubConcurrencyCacheForTest{waitAllowed: false})
		allowed, counted, err := svc.TryIncrementWaitCount(context.Background(), 1, 10)
		require.NoError(t, err)
		require.False(t, allowed)
		require.False(t, counted)
	})

	t.Run("nil_cache_fails_open_without_counted_flag", func(t *testing.T) {
		svc := &ConcurrencyService{cache: nil}
		allowed, counted, err := svc.TryIncrementWaitCount(context.Background(), 1, 10)
		require.NoError(t, err)
		require.True(t, allowed)
		require.False(t, counted)

		allowedAcc, countedAcc, errAcc := svc.TryIncrementAccountWaitCount(context.Background(), 2, 10)
		require.NoError(t, errAcc)
		require.True(t, allowedAcc)
		require.False(t, countedAcc)
	})

	t.Run("cache_error_returns_error_and_not_counted", func(t *testing.T) {
		redisErr := errors.New("redis down")
		svc := NewConcurrencyService(&stubConcurrencyCacheForTest{waitErr: redisErr})
		allowed, counted, err := svc.TryIncrementWaitCount(context.Background(), 1, 10)
		require.ErrorIs(t, err, redisErr)
		require.False(t, allowed)
		require.False(t, counted)

		allowedAcc, countedAcc, errAcc := svc.TryIncrementAccountWaitCount(context.Background(), 2, 10)
		require.ErrorIs(t, errAcc, redisErr)
		require.False(t, allowedAcc)
		require.False(t, countedAcc)
	})
}

func TestV12W3_MarkOpsStreamErrorValue_LocalAdmissionNotSuppressedBySkippedFailover(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("local_admission_stream_error_not_suppressed_by_earlier_skipped_failover", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		SetOpsAccountID(c, 11)
		AppendOpsUpstreamError(c, OpsUpstreamErrorEvent{
			AccountID:          11,
			UpstreamStatusCode: http.StatusTooManyRequests,
			Kind:               "failover",
			Message:            "upstream 429 skipped",
			SkipMonitoring:     true,
		})
		SetOpsAccountID(c, 12)
		MarkOpsStreamErrorValue(c, OpsStreamError{
			ErrType:        "rate_limit_error",
			Code:           "gateway_queue_full",
			Message:        "Too many pending requests, please retry later",
			IntendedStatus: http.StatusTooManyRequests,
		})
		got, ok := GetOpsStreamError(c)
		require.True(t, ok)
		require.False(t, got.SkipMonitoring)
	})

	t.Run("different_account_upstream_stream_failure_not_suppressed_by_prior_account_skip", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		AppendOpsUpstreamError(c, OpsUpstreamErrorEvent{
			AccountID:          11,
			UpstreamStatusCode: http.StatusTooManyRequests,
			Kind:               "http_error",
			Message:            "account 11 skipped",
			SkipMonitoring:     true,
		})
		SetOpsAccountID(c, 12)
		MarkOpsStreamFailure(c, "upstream_error", "server_error", "account 12 failed", http.StatusBadGateway)
		got, ok := GetOpsStreamError(c)
		require.True(t, ok)
		require.False(t, got.SkipMonitoring)
	})

	t.Run("explicit_passthrough_skip_suppresses_stream_error", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		c.Set(OpsSkipPassthroughKey, true)
		MarkOpsStreamError(c, "upstream_error", "skipped passthrough", http.StatusTooManyRequests)
		got, ok := GetOpsStreamError(c)
		require.True(t, ok)
		require.True(t, got.SkipMonitoring)
	})
}

func TestV12W3_CompactSSEFailureWriter_PreservesExplicitCodeAndFallsBackWhenEmpty(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cases := []struct {
		name     string
		errType  string
		code     string
		wantCode string
	}{
		{name: "preserves_gateway_queue_full", errType: "rate_limit_error", code: "gateway_queue_full", wantCode: "gateway_queue_full"},
		{name: "preserves_gateway_concurrency_limit", errType: "rate_limit_error", code: "gateway_concurrency_limit", wantCode: "gateway_concurrency_limit"},
		{name: "maps_empty_rate_limit_error", errType: "rate_limit_error", code: "", wantCode: "rate_limit_exceeded"},
		{name: "maps_empty_api_error", errType: "api_error", code: "", wantCode: "server_error"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses/compact", nil)

			WriteOpenAICompactSSEFailureMessageWithCode(c, http.StatusTooManyRequests, tc.errType, tc.code, "admission rejected")

			body := rec.Body.String()
			require.Contains(t, body, "event: response.failed\n")
			_, payload, ok := strings.Cut(body, "data: ")
			require.True(t, ok)
			require.Equal(t, tc.wantCode, gjson.Get(strings.TrimSpace(payload), "response.error.code").String())
			require.Equal(t, "admission rejected", gjson.Get(strings.TrimSpace(payload), "response.error.message").String())
			require.True(t, IsResponseCommitted(c))
		})
	}
}
