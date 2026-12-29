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
		{name: "preserves_permission_error", errType: "permission_error", code: "", wantCode: "permission_error"},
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

func TestV12W3_OpsServiceQueueBoundary_RedactsTokenInEventAndTopLevelMessages(t *testing.T) {
	t.Parallel()

	var captured *OpsInsertErrorLogInput
	svc := &OpsService{
		opsRepo: &opsRepoMock{
			InsertErrorLogFn: func(_ context.Context, input *OpsInsertErrorLogInput) (int64, error) {
				captured = input
				return 1, nil
			},
		},
	}

	topUpstreamMsg := "upstream rejected token=upTopSecret456 Bearer bearerTop789 status=401"
	status := http.StatusUnauthorized
	err := svc.RecordError(context.Background(), &OpsInsertErrorLogInput{
		ErrorMessage:         "request failed token=topSecretTok123 max_tokens=1024 request_id=req-top",
		UpstreamStatusCode:   &status,
		UpstreamErrorMessage: &topUpstreamMsg,
		UpstreamErrors: []*OpsUpstreamErrorEvent{
			{
				Platform:           PlatformOpenAI,
				UpstreamStatusCode: http.StatusBadGateway,
				Kind:               "http_error",
				Message:            "attempt failed token=evSecret789 Authorization: Bearer evBearer111 status=502",
			},
		},
	})
	require.NoError(t, err)
	require.NotNil(t, captured)
	require.NotNil(t, captured.UpstreamErrorMessage)
	require.NotNil(t, captured.UpstreamErrorsJSON)

	for _, leak := range []string{"topSecretTok123", "upTopSecret456", "bearerTop789", "evSecret789", "evBearer111"} {
		require.NotContains(t, captured.ErrorMessage, leak)
		require.NotContains(t, *captured.UpstreamErrorMessage, leak)
		require.NotContains(t, *captured.UpstreamErrorsJSON, leak)
	}
	require.Contains(t, captured.ErrorMessage, "token=[REDACTED]")
	require.Contains(t, captured.ErrorMessage, "max_tokens=1024")
	require.Contains(t, captured.ErrorMessage, "request_id=req-top")
	require.Contains(t, *captured.UpstreamErrorMessage, "token=[REDACTED]")
	require.Contains(t, *captured.UpstreamErrorMessage, "status=401")

	parsed, err := ParseOpsUpstreamErrors(*captured.UpstreamErrorsJSON)
	require.NoError(t, err)
	require.Len(t, parsed, 1)
	require.Contains(t, parsed[0].Message, "token=[REDACTED]")
	require.Contains(t, parsed[0].Message, "status=502")
}

func TestV12W3_JSONCredentialSanitizer_FailsClosedAtMaxDepth(t *testing.T) {
	t.Parallel()

	t.Run("nested_object_exceeding_max_depth_fails_closed", func(t *testing.T) {
		raw := `{"l1":{"l2":{"l3":{"l4":{"l5":{"l6":{"note":"deep-nested-secret-obj","token":"deep-tok-999"}}}}}}}`
		gotText := SanitizeOpsErrorText(raw)
		require.True(t, json.Valid([]byte(gotText)), "got: %s", gotText)
		require.NotContains(t, gotText, "deep-nested-secret-obj")
		require.NotContains(t, gotText, "deep-tok-999")
		require.Equal(t, opsRedactedMaxDepthPlaceholder, gjson.Get(gotText, "l1.l2.l3.l4.l5.l6").String())

		gotBody, _ := SanitizeOpsErrorBodyForQueue(raw)
		require.True(t, json.Valid([]byte(gotBody)), "got: %s", gotBody)
		require.NotContains(t, gotBody, "deep-nested-secret-obj")
		require.NotContains(t, gotBody, "deep-tok-999")
		require.Equal(t, opsRedactedMaxDepthPlaceholder, gjson.Get(gotBody, "l1.l2.l3.l4.l5.l6").String())

		gotGemini := redactGeminiCredentialText(raw)
		require.True(t, json.Valid([]byte(gotGemini)), "got: %s", gotGemini)
		require.NotContains(t, gotGemini, "deep-nested-secret-obj")
		require.Equal(t, opsRedactedMaxDepthPlaceholder, gjson.Get(gotGemini, "l1.l2.l3.l4.l5.l6").String())
	})

	t.Run("nested_array_exceeding_max_depth_fails_closed", func(t *testing.T) {
		raw := `[[[[[[["deep-nested-secret-arr"]]]]]]]`
		got := SanitizeOpsErrorText(raw)
		require.True(t, json.Valid([]byte(got)), "got: %s", got)
		require.NotContains(t, got, "deep-nested-secret-arr")
		require.Contains(t, got, opsRedactedMaxDepthPlaceholder)
	})

	t.Run("nested_json_string_at_max_depth_fails_closed", func(t *testing.T) {
		raw := `{"l1":{"l2":{"l3":{"l4":{"l5":{"payload":"{\"signature\":\"deep-json-str-secret\"}"}}}}}}`
		got := SanitizeOpsErrorText(raw)
		require.True(t, json.Valid([]byte(got)), "got: %s", got)
		require.NotContains(t, got, "deep-json-str-secret")
		require.Equal(t, opsRedactedMaxDepthPlaceholder, gjson.Get(got, "l1.l2.l3.l4.l5.payload").String())
	})
}

func TestV12W3_SafeUpstreamURL_AndOpsServiceQueue_StripsUserinfoQueryFragment(t *testing.T) {
	t.Parallel()

	t.Run("safeUpstreamURL_rebuilds_clean_url_and_rejects_malformed_credentials", func(t *testing.T) {
		cases := []struct {
			name  string
			input string
			want  string
		}{
			{
				name:  "strips_userinfo_query_and_fragment",
				input: "https://user:pass@host/path?key=secret#frag",
				want:  "https://host/path",
			},
			{
				name:  "preserves_port_and_strips_credentials",
				input: "https://alice:hunter2@api.example.com:8443/v1/messages?api_key=k1&token=t2#top",
				want:  "https://api.example.com:8443/v1/messages",
			},
			{
				name:  "handles_websocket_and_ipv6_urls",
				input: "wss://u:p@[2001:db8::1]:8443/v1/realtime?model=gpt-5#frag",
				want:  "wss://[2001:db8::1]:8443/v1/realtime",
			},
			{
				name:  "strips_trailing_empty_query",
				input: "https://host/path?",
				want:  "https://host/path",
			},
			{
				name:  "rejects_unparseable_credential_bearing_url",
				input: "https://user:pass@host:badport/path?key=secret#frag",
				want:  "",
			},
			{
				name:  "rejects_opaque_credential_bearing_url",
				input: "https:user:pass@host/path?key=secret",
				want:  "",
			},
			{
				name:  "rejects_schemeless_userinfo_url",
				input: "//user:pass@host/path?key=secret",
				want:  "",
			},
			{
				name:  "rejects_invalid_escape_userinfo_url",
				input: "https://user:p%ZZ@host/path?token=xyz",
				want:  "",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got := safeUpstreamURL(tc.input)
				require.Equal(t, tc.want, got)
				for _, leak := range []string{"user", "pass", "alice", "hunter2", "secret", "frag", "xyz"} {
					require.NotContains(t, got, leak)
				}
			})
		}
	})

	t.Run("ops_service_queue_strips_url_credentials_and_rejects_malformed_url", func(t *testing.T) {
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
			ErrorMessage: "upstream failed",
			UpstreamErrors: []*OpsUpstreamErrorEvent{
				{
					Platform:           PlatformAnthropic,
					UpstreamStatusCode: http.StatusBadGateway,
					Kind:               "http_error",
					UpstreamURL:        "https://user:pass@host/path?key=secret#frag",
					Message:            "first attempt",
				},
				{
					Platform:           PlatformAnthropic,
					UpstreamStatusCode: http.StatusBadGateway,
					Kind:               "http_error",
					UpstreamURL:        "https://alice:hunter2@host:badport/v1?token=leak999#frag2",
					Message:            "second attempt",
				},
			},
		})
		require.NoError(t, err)
		require.NotNil(t, captured)
		require.NotNil(t, captured.UpstreamErrorsJSON)

		for _, leak := range []string{"user", "pass", "key=secret", "frag", "alice", "hunter2", "leak999"} {
			require.NotContains(t, *captured.UpstreamErrorsJSON, leak)
		}

		parsed, err := ParseOpsUpstreamErrors(*captured.UpstreamErrorsJSON)
		require.NoError(t, err)
		require.Len(t, parsed, 2)
		require.Equal(t, "https://host/path", parsed[0].UpstreamURL)
		require.Equal(t, "", parsed[1].UpstreamURL)
	})
}

func TestV12W3_OpsUnsafeProxyName_RedactedInEventsAndQueue(t *testing.T) {
	t.Parallel()
	gin.SetMode(gin.TestMode)

	t.Run("attribution_and_append_redact_unsafe_proxy_names", func(t *testing.T) {
		pid := int64(55)
		unsafeNames := []string{
			"socks5://alice:hunter2@proxy.internal:1080/path?token=tok999",
			"egress token=secretTok123",
			"edge Bearer sk-live-secret123456789",
			"user:pass@proxy.internal",
		}
		for _, unsafe := range unsafeNames {
			acc := &Account{
				ID:      1,
				ProxyID: &pid,
				Proxy:   &Proxy{ID: pid, Name: unsafe},
			}
			gotID, gotName := opsUpstreamProxyAttribution(acc)
			require.NotNil(t, gotID)
			require.Equal(t, pid, *gotID)
			require.Equal(t, redactedProxyNameValue, gotName, "unsafe name %q must be redacted", unsafe)

			wsID, wsName := OpsUpstreamWSProxyAttribution(acc)
			require.NotNil(t, wsID)
			require.Equal(t, pid, *wsID)
			require.Equal(t, redactedProxyNameValue, wsName, "WS unsafe name %q must be redacted", unsafe)
		}

		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		AppendOpsUpstreamError(c, OpsUpstreamErrorEvent{
			Platform:           PlatformOpenAI,
			ProxyID:            &pid,
			ProxyName:          "http://bob:pw999@egress.internal?api_key=k999",
			UpstreamStatusCode: http.StatusBadGateway,
			UpstreamURL:        "https://user:pass@host/path?key=secret#frag",
			Kind:               "http_error",
			Message:            "upstream error token=ctxSecret123",
		})
		rawEvents, ok := c.Get(OpsUpstreamErrorsKey)
		require.True(t, ok)
		events, ok := rawEvents.([]*OpsUpstreamErrorEvent)
		require.True(t, ok)
		require.Len(t, events, 1)
		require.Equal(t, redactedProxyNameValue, events[0].ProxyName)
		require.Equal(t, "https://host/path", events[0].UpstreamURL)
		require.NotContains(t, events[0].Message, "ctxSecret123")
	})

	t.Run("ops_service_queue_redacts_unsafe_proxy_name_and_preserves_safe_names", func(t *testing.T) {
		var captured *OpsInsertErrorLogInput
		svc := &OpsService{
			opsRepo: &opsRepoMock{
				InsertErrorLogFn: func(_ context.Context, input *OpsInsertErrorLogInput) (int64, error) {
					captured = input
					return 1, nil
				},
			},
		}
		pid1 := int64(101)
		pid2 := int64(102)
		err := svc.RecordError(context.Background(), &OpsInsertErrorLogInput{
			ErrorMessage: "failover exhausted",
			UpstreamErrors: []*OpsUpstreamErrorEvent{
				{
					Platform:           PlatformOpenAI,
					ProxyID:            &pid1,
					ProxyName:          "socks5://alice:hunter2@proxy.bad:1080?token=proxySecret999",
					UpstreamStatusCode: http.StatusServiceUnavailable,
					Kind:               "failover",
					Message:            "attempt 1",
				},
				{
					Platform:           PlatformOpenAI,
					ProxyID:            &pid2,
					ProxyName:          "jp-tokyo-01",
					UpstreamStatusCode: http.StatusBadGateway,
					Kind:               "http_error",
					Message:            "attempt 2",
				},
				{
					Platform:           PlatformOpenAI,
					ProxyID:            nil,
					ProxyName:          opsProxyNameDirect,
					UpstreamStatusCode: http.StatusBadGateway,
					Kind:               "http_error",
					Message:            "attempt 3",
				},
			},
		})
		require.NoError(t, err)
		require.NotNil(t, captured)
		require.NotNil(t, captured.UpstreamErrorsJSON)

		for _, leak := range []string{"alice", "hunter2", "proxy.bad", "proxySecret999"} {
			require.NotContains(t, *captured.UpstreamErrorsJSON, leak)
		}

		parsed, err := ParseOpsUpstreamErrors(*captured.UpstreamErrorsJSON)
		require.NoError(t, err)
		require.Len(t, parsed, 3)
		require.Equal(t, redactedProxyNameValue, parsed[0].ProxyName)
		require.Equal(t, "jp-tokyo-01", parsed[1].ProxyName)
		require.Equal(t, opsProxyNameDirect, parsed[2].ProxyName)
	})

	t.Run("legacy_json_readback_also_redacts_unsafe_proxy_name", func(t *testing.T) {
		legacy := `[{"platform":"openai","proxy_id":7,"proxy_name":"http://u:secretpw@bad.proxy/path?token=t1"}]`
		normalized, err := normalizeOpsUpstreamErrorsJSON(legacy)
		require.NoError(t, err)
		for _, leak := range []string{"secretpw", "bad.proxy", "token=t1"} {
			require.NotContains(t, normalized, leak)
		}
		require.Contains(t, normalized, `"proxy_name":"[REDACTED]"`)
	})
}

func TestV12W3_PreSerializedUpstreamErrorsJSON_SanitizedOrDiscarded(t *testing.T) {
	t.Parallel()

	t.Run("valid_preserialized_json_runs_full_sanitization_pipeline", func(t *testing.T) {
		svc := &OpsService{opsRepo: &opsRepoMock{}}
		preSerialized := `[{"platform":"openai","proxy_id":42,"proxy_name":"http://bob:pw999@bad.proxy:8080?api_key=k999","upstream_status_code":502,"upstream_url":"https://alice:hunter2@api.openai.com:443/v1/responses?token=qsSecret#frag","message":"attempt failed secret=example#suffix Bearer sk-live-secret123456789","upstream_response_body":"{\"token\":\"bodyTok999\",\"l1\":{\"l2\":{\"l3\":{\"l4\":{\"l5\":{\"l6\":{\"deep\":\"bodyDeepSecret\"}}}}}}}","detail":"{\"l1\":{\"l2\":{\"l3\":{\"l4\":{\"l5\":{\"l6\":{\"deep\":\"detailDeepSecret\"}}}}}}}","kind":"http_error","unknown_secret":"rawLeakShouldDrop999"},{"platform":"openai","upstream_status_code":502,"upstream_url":"javascript://example.com/path","message":"bad scheme"},{"platform":"openai","upstream_status_code":502,"upstream_url":"https://example.com:99999/path","message":"bad port"}]`
		entry := &OpsInsertErrorLogInput{
			ErrorMessage:       "upstream failed",
			UpstreamErrorsJSON: &preSerialized,
		}

		prepared, ok, err := svc.prepareErrorLogInput(context.Background(), entry)
		require.NoError(t, err)
		require.True(t, ok)
		require.NotNil(t, prepared)
		require.Nil(t, prepared.UpstreamErrors)
		require.NotNil(t, prepared.UpstreamErrorsJSON)
		require.True(t, json.Valid([]byte(*prepared.UpstreamErrorsJSON)))

		for _, leak := range []string{
			"bob", "pw999", "bad.proxy", "k999",
			"alice", "hunter2", "qsSecret", "frag",
			"example#suffix", "suffix", "sk-live-secret123456789",
			"bodyTok999", "bodyDeepSecret", "detailDeepSecret",
			"rawLeakShouldDrop999", "javascript://", ":99999",
		} {
			require.NotContains(t, *prepared.UpstreamErrorsJSON, leak)
		}

		parsed, err := ParseOpsUpstreamErrors(*prepared.UpstreamErrorsJSON)
		require.NoError(t, err)
		require.Len(t, parsed, 3)

		require.NotNil(t, parsed[0].ProxyID)
		require.Equal(t, int64(42), *parsed[0].ProxyID)
		require.Equal(t, redactedProxyNameValue, parsed[0].ProxyName)
		require.Equal(t, "https://api.openai.com:443/v1/responses", parsed[0].UpstreamURL)
		require.Contains(t, parsed[0].Message, "secret=[REDACTED]")
		require.Equal(t, opsRedactedMaxDepthPlaceholder, gjson.Get(parsed[0].UpstreamResponseBody, "l1.l2.l3.l4.l5.l6").String())
		require.Equal(t, opsRedactedMaxDepthPlaceholder, gjson.Get(parsed[0].Detail, "l1.l2.l3.l4.l5.l6").String())

		require.Equal(t, "", parsed[1].UpstreamURL)
		require.Equal(t, "", parsed[2].UpstreamURL)
	})

	t.Run("malformed_or_non_array_preserialized_json_is_discarded", func(t *testing.T) {
		svc := &OpsService{opsRepo: &opsRepoMock{}}
		cases := []struct {
			name string
			raw  string
		}{
			{name: "raw_text_with_secret", raw: "not-json token=rawSecret123"},
			{name: "truncated_json_array", raw: `[{"message":"Bearer sk-trunc-secret123456789`},
			{name: "json_object_not_array", raw: `{"token":"objSecret123","upstream_url":"https://u:p@host"}`},
			{name: "whitespace_only", raw: "   \t\n  "},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				raw := tc.raw
				entry := &OpsInsertErrorLogInput{
					ErrorMessage:       "upstream failed",
					UpstreamErrorsJSON: &raw,
				}
				prepared, ok, err := svc.prepareErrorLogInput(context.Background(), entry)
				require.NoError(t, err)
				require.True(t, ok)
				require.NotNil(t, prepared)
				require.Nil(t, prepared.UpstreamErrorsJSON)

				directRaw := tc.raw
				directEntry := &OpsInsertErrorLogInput{UpstreamErrorsJSON: &directRaw}
				require.NoError(t, sanitizeOpsUpstreamErrors(directEntry))
				require.Nil(t, directEntry.UpstreamErrorsJSON)
			})
		}
	})
}

func TestV12W3_PlainTextAndQuerySecretRedaction_DelimiterSeparation(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "free_text_secret_with_hash_redacted_completely",
			input: "secret=example#suffix",
			want:  "secret=[REDACTED]",
		},
		{
			name:  "free_text_password_with_ampersand_redacted_completely",
			input: "password=example&suffix",
			want:  "password=[REDACTED]",
		},
		{
			name:  "free_text_token_stops_at_comma_but_eats_hash_and_ampersand",
			input: "token=abc#def&ghi, status=502",
			want:  "token=[REDACTED], status=502",
		},
		{
			name:  "free_text_api_key_stops_at_semicolon_but_eats_ampersand_and_hash",
			input: "api_key=k1&k2#k3; request_id=req-9",
			want:  "api_key=[REDACTED]; request_id=req-9",
		},
		{
			name:  "url_query_preserves_subsequent_params_and_fragment",
			input: "https://api.example.com/v1?token=abc&foo=bar#frag",
			want:  "https://api.example.com/v1?token=[REDACTED]&foo=bar#frag",
		},
		{
			name:  "bare_query_preserves_next_param",
			input: "?token=abc&foo=bar",
			want:  "?token=[REDACTED]&foo=bar",
		},
		{
			name:  "max_tokens_budget_field_unchanged",
			input: "max_tokens=4096",
			want:  "max_tokens=4096",
		},
		{
			name:  "combined_free_text_query_and_max_tokens",
			input: "err secret=example#suffix password=example&suffix url=https://api.example.com/v1?token=abc&foo=bar max_tokens=4096",
			want:  "err secret=[REDACTED] password=[REDACTED] url=https://api.example.com/v1?token=[REDACTED]&foo=bar max_tokens=4096",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SanitizeOpsErrorText(tc.input)
			require.Equal(t, tc.want, got)
			// Redaction must be idempotent across write-time and read-time passes.
			require.Equal(t, tc.want, SanitizeOpsErrorText(got))
		})
	}
}

func TestV12W3_SafeUpstreamURL_SchemeAllowlistAndPortValidation(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "rejects_javascript_scheme",
			input: "javascript://example.com/path",
			want:  "",
		},
		{
			name:  "rejects_file_scheme",
			input: "file://localhost/etc/passwd",
			want:  "",
		},
		{
			name:  "rejects_ftp_scheme",
			input: "ftp://example.com/resource",
			want:  "",
		},
		{
			name:  "rejects_out_of_range_port_99999",
			input: "https://example.com:99999/path",
			want:  "",
		},
		{
			name:  "rejects_port_65536",
			input: "https://example.com:65536/path",
			want:  "",
		},
		{
			name:  "rejects_port_0",
			input: "https://example.com:0/path",
			want:  "",
		},
		{
			name:  "rejects_empty_trailing_colon_port",
			input: "https://example.com:/path",
			want:  "",
		},
		{
			name:  "rejects_non_numeric_port",
			input: "https://example.com:abc/path",
			want:  "",
		},
		{
			name:  "accepts_https_with_explicit_valid_port",
			input: "https://api.openai.com:443/v1/responses",
			want:  "https://api.openai.com:443/v1/responses",
		},
		{
			name:  "accepts_wss_realtime_url",
			input: "wss://api.openai.com/v1/realtime",
			want:  "wss://api.openai.com/v1/realtime",
		},
		{
			name:  "lowercases_uppercase_supported_schemes",
			input: "HTTPS://api.openai.com:443/v1/responses?token=secret#frag",
			want:  "https://api.openai.com:443/v1/responses",
		},
		{
			name:  "accepts_ws_and_http_boundary_ports",
			input: "WS://127.0.0.1:65535/v1/realtime?auth=secret",
			want:  "ws://127.0.0.1:65535/v1/realtime",
		},
		{
			name:  "accepts_http_port_1",
			input: "http://example.com:1/health",
			want:  "http://example.com:1/health",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, safeUpstreamURL(tc.input))
		})
	}
}

func TestV12W3_QueryAndPlainSecretKeyAlignment_AndHyphenatedNoOverlap(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "authorization_bearer_header",
			input: "Authorization: Bearer my-secret-token-123",
			want:  "Authorization: [REDACTED]",
		},
		{
			name:  "proxy_authorization_header",
			input: "Proxy-Authorization: Basic dXNlcjpwYXNz",
			want:  "Proxy-Authorization: [REDACTED]",
		},
		{
			name:  "x_api_key_header",
			input: "x-api-key: secret",
			want:  "x-api-key: [REDACTED]",
		},
		{
			name:  "x_goog_api_key_header",
			input: "x-goog-api-key: secret-goog",
			want:  "x-goog-api-key: [REDACTED]",
		},
		{
			name:  "x_auth_token_header",
			input: "x-auth-token: secret-auth",
			want:  "x-auth-token: [REDACTED]",
		},
		{
			name:  "free_text_secret_with_hash",
			input: "secret=example#suffix",
			want:  "secret=[REDACTED]",
		},
		{
			name:  "free_text_password_with_ampersand",
			input: "password=example&suffix",
			want:  "password=[REDACTED]",
		},
		{
			name:  "free_text_hyphenated_secret_keys",
			input: "access-token=tok1 refresh-token=tok2 client-secret=sec3 private-key=pk4 secret-key=sk5 passphrase=pp6",
			want:  "access-token=[REDACTED] refresh-token=[REDACTED] client-secret=[REDACTED] private-key=[REDACTED] secret-key=[REDACTED] passphrase=[REDACTED]",
		},
		{
			name:  "query_access_token_hyphenated_preserves_following_param",
			input: "?access-token=abc&foo=bar",
			want:  "?access-token=[REDACTED]&foo=bar",
		},
		{
			name:  "query_refresh_token_hyphenated_preserves_following_param",
			input: "?refresh-token=abc&foo=bar",
			want:  "?refresh-token=[REDACTED]&foo=bar",
		},
		{
			name:  "query_id_token_and_session_token_hyphenated_preserve_following_param",
			input: "?id-token=abc&session-token=def&foo=bar",
			want:  "?id-token=[REDACTED]&session-token=[REDACTED]&foo=bar",
		},
		{
			name:  "query_x_api_key_preserves_following_param_and_equals",
			input: "?x-api-key=abc&foo=bar",
			want:  "?x-api-key=[REDACTED]&foo=bar",
		},
		{
			name:  "query_x_goog_api_key_and_x_auth_token_preserve_following_param",
			input: "?x-goog-api-key=abc&x-auth-token=def&foo=bar",
			want:  "?x-goog-api-key=[REDACTED]&x-auth-token=[REDACTED]&foo=bar",
		},
		{
			name:  "query_api_key_variants_preserve_following_param",
			input: "?api-key=a&api_key=b&apikey=c&key=d&foo=bar",
			want:  "?api-key=[REDACTED]&api_key=[REDACTED]&apikey=[REDACTED]&key=[REDACTED]&foo=bar",
		},
		{
			name:  "query_client_secret_hyphenated_and_underscored_preserve_following_param",
			input: "?client-secret=abc&client_secret=def&foo=bar",
			want:  "?client-secret=[REDACTED]&client_secret=[REDACTED]&foo=bar",
		},
		{
			name:  "query_private_key_underscored_and_hyphenated_preserve_following_param",
			input: "?private_key=abc&private-key=def&foo=bar",
			want:  "?private_key=[REDACTED]&private-key=[REDACTED]&foo=bar",
		},
		{
			name:  "query_secret_key_underscored_and_hyphenated_preserve_following_param",
			input: "?secret_key=abc&secret-key=def&foo=bar",
			want:  "?secret_key=[REDACTED]&secret-key=[REDACTED]&foo=bar",
		},
		{
			name:  "query_passphrase_and_auth_preserve_following_param",
			input: "?passphrase=abc&auth=def&foo=bar",
			want:  "?passphrase=[REDACTED]&auth=[REDACTED]&foo=bar",
		},
		{
			name:  "query_proxy_authorization_and_set_cookie_preserve_following_param",
			input: "?proxy-authorization=abc&set-cookie=def&foo=bar",
			want:  "?proxy-authorization=[REDACTED]&set-cookie=[REDACTED]&foo=bar",
		},
		{
			name:  "query_empty_hyphenated_values_do_not_consume_following_param",
			input: "?access-token=&x-api-key=&foo=bar",
			want:  "?access-token=&x-api-key=&foo=bar",
		},
		{
			name:  "max_tokens_budget_unchanged",
			input: "max_tokens=4096",
			want:  "max_tokens=4096",
		},
		{
			name:  "combined_headers_free_text_aligned_query_and_max_tokens",
			input: "Authorization: Bearer tok123 x-api-key: secret secret=example#suffix password=example&suffix url=https://api.example.com/v1?access-token=abc&x-api-key=def&private_key=ghi&secret_key=jkl&passphrase=mno&foo=bar#frag max_tokens=4096",
			want:  "Authorization: [REDACTED] x-api-key: [REDACTED] secret=[REDACTED] password=[REDACTED] url=https://api.example.com/v1?access-token=[REDACTED]&x-api-key=[REDACTED]&private_key=[REDACTED]&secret_key=[REDACTED]&passphrase=[REDACTED]&foo=bar#frag max_tokens=4096",
		},
		{
			name:  "non_json_quoted_aligned_keys",
			input: `err {"private_key":"pk1","secret_key":"sk1","passphrase":"pp1","x-auth-token":"xt1","access-token":"at1"}`,
			want:  `err {"private_key":"[REDACTED]","secret_key":"[REDACTED]","passphrase":"[REDACTED]","x-auth-token":"[REDACTED]","access-token":"[REDACTED]"}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SanitizeOpsErrorText(tc.input)
			require.Equal(t, tc.want, got)
			// Redaction must remain idempotent on repeated sanitization passes.
			require.Equal(t, tc.want, SanitizeOpsErrorText(got))
		})
	}
}

func TestV12W3_HyphenPrefixedCredentialRedaction_AndURLQueryBoundaries(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "cli_flag_double_hyphen_password",
			input: "--password=example",
			want:  "--password=[REDACTED]",
		},
		{
			name:  "cli_flag_double_hyphen_password_with_ampersand",
			input: "--password=example&suffix",
			want:  "--password=[REDACTED]",
		},
		{
			name:  "header_x_access_token",
			input: "X-Access-Token: example",
			want:  "X-Access-Token: [REDACTED]",
		},
		{
			name:  "header_x_client_secret",
			input: "X-Client-Secret: example",
			want:  "X-Client-Secret: [REDACTED]",
		},
		{
			name:  "header_x_proxy_authorization",
			input: "X-Proxy-Authorization: Bearer tok123",
			want:  "X-Proxy-Authorization: [REDACTED]",
		},
		{
			name:  "query_access_token_preserves_following_param",
			input: "?access-token=abc&foo=bar",
			want:  "?access-token=[REDACTED]&foo=bar",
		},
		{
			name:  "query_x_api_key_preserves_following_param",
			input: "?x-api-key=abc&foo=bar",
			want:  "?x-api-key=[REDACTED]&foo=bar",
		},
		{
			name:  "query_custom_secret_preserves_following_param",
			input: "?custom-secret=abc&foo=bar",
			want:  "?custom-secret=[REDACTED]&foo=bar",
		},
		{
			name:  "query_custom_secret_preserves_fragment",
			input: "?custom-secret=abc#frag",
			want:  "?custom-secret=[REDACTED]#frag",
		},
		{
			name:  "query_custom_authorization_preserves_following_param",
			input: "?custom-authorization=abc&foo=bar",
			want:  "?custom-authorization=[REDACTED]&foo=bar",
		},
		{
			name:  "query_multiple_hyphenated_and_custom_secrets_all_redacted",
			input: "?access-token=abc&custom-secret=def&other-secret=ghi&foo=bar",
			want:  "?access-token=[REDACTED]&custom-secret=[REDACTED]&other-secret=[REDACTED]&foo=bar",
		},
		{
			name:  "query_empty_hyphenated_followed_by_custom_secret",
			input: "?access-token=&custom-secret=abc&foo=bar",
			want:  "?access-token=&custom-secret=[REDACTED]&foo=bar",
		},
		{
			name:  "query_private_key_preserves_following_param",
			input: "?private_key=abc&foo=bar",
			want:  "?private_key=[REDACTED]&foo=bar",
		},
		{
			name:  "query_secret_key_preserves_following_param",
			input: "?secret_key=abc&foo=bar",
			want:  "?secret_key=[REDACTED]&foo=bar",
		},
		{
			name:  "query_passphrase_preserves_following_param",
			input: "?passphrase=abc&foo=bar",
			want:  "?passphrase=[REDACTED]&foo=bar",
		},
		{
			name:  "free_text_secret_with_hash",
			input: "secret=example#suffix",
			want:  "secret=[REDACTED]",
		},
		{
			name:  "free_text_password_with_ampersand",
			input: "password=example&suffix",
			want:  "password=[REDACTED]",
		},
		{
			name:  "max_tokens_unchanged",
			input: "max_tokens=4096",
			want:  "max_tokens=4096",
		},
		{
			name:  "combined_cli_url_headers_and_free_text",
			input: "cmd --url=https://api.example.com/v1?custom-secret=abc&foo=bar#frag --password=example&suffix X-Access-Token: tok1 X-Client-Secret: sec2 max_tokens=4096",
			want:  "cmd --url=https://api.example.com/v1?custom-secret=[REDACTED]&foo=bar#frag --password=[REDACTED] X-Access-Token: [REDACTED] X-Client-Secret: [REDACTED] max_tokens=4096",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SanitizeOpsErrorText(tc.input)
			require.Equal(t, tc.want, got)
			require.Equal(t, tc.want, SanitizeOpsErrorText(got))
		})
	}
}
