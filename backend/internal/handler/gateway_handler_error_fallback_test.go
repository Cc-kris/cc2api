package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

func TestGatewayChatAntigravityCredentialFailureReturnsActionableMessage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)

	(&GatewayHandler{}).handleCCFailoverExhausted(c, &service.UpstreamFailoverError{
		StatusCode:       http.StatusUnauthorized,
		Reason:           service.AntigravityCredentialRejectedReason,
		ClientStatusCode: http.StatusBadGateway,
		ClientMessage:    service.AntigravityCredentialRejectedClientMessage,
		ResponseBody:     []byte(`{"error":{"message":"Invalid bearer token","refresh_token":"must-not-leak"}}`),
	}, false)

	require.Equal(t, http.StatusBadGateway, recorder.Code)
	require.Contains(t, recorder.Body.String(), service.AntigravityCredentialRejectedClientMessage)
	require.NotContains(t, recorder.Body.String(), "bearer")
	require.NotContains(t, recorder.Body.String(), "refresh_token")
}

func TestGatewayEnsureForwardErrorResponse_WritesFallbackWhenNotWritten(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)

	h := &GatewayHandler{}
	wrote := h.ensureForwardErrorResponse(c, false)

	require.True(t, wrote)
	require.Equal(t, http.StatusBadGateway, w.Code)

	var parsed map[string]any
	err := json.Unmarshal(w.Body.Bytes(), &parsed)
	require.NoError(t, err)
	assert.Equal(t, "error", parsed["type"])
	errorObj, ok := parsed["error"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "upstream_error", errorObj["type"])
	assert.Equal(t, "Upstream request failed", errorObj["message"])
}

// Writer 已写后 ensureForwardErrorResponse 必须把错误以 SSE 形式追加，
// 而不是 silent EOF。非 /responses 路径走 legacy data:{"type":"error"} 分支。
func TestGatewayEnsureForwardErrorResponse_AppendsSSEAfterWritten(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	c.String(http.StatusTeapot, "already written")

	h := &GatewayHandler{}
	wrote := h.ensureForwardErrorResponse(c, false)

	require.True(t, wrote)
	require.Equal(t, http.StatusTeapot, w.Code)
	assert.Contains(t, w.Body.String(), "already written")
	assert.Contains(t, w.Body.String(), `data: {"type":"error"`)
}

func TestGatewayEnsureForwardErrorResponse_SkipsCommittedTerminal(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	const terminal = "event: error\ndata: {\"type\":\"error\"}\n\n"
	_, err := c.Writer.WriteString(terminal)
	require.NoError(t, err)
	service.MarkResponseCommitted(c)

	require.False(t, (&GatewayHandler{}).ensureForwardErrorResponse(c, true))
	require.Equal(t, terminal, w.Body.String())
}

// case B 回归：Anthropic-backed /responses，Writer 已被写过时
// ensureForwardErrorResponse 仍要发 response.failed。
func TestGatewayEnsureForwardErrorResponse_ResponsesRouteAfterWrittenEmitsResponseFailed(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, EndpointResponses, nil)
	_, _ = c.Writer.WriteString(":\n\n")

	h := &GatewayHandler{}
	wrote := h.ensureForwardErrorResponse(c, false)

	require.True(t, wrote)
	body := w.Body.String()
	assert.Contains(t, body, ":\n\n")
	assert.Contains(t, body, "event: response.failed\n")
	assert.Contains(t, body, `"type":"response.failed"`)
}

func TestGatewayForwardErrorAlreadyCommunicated(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("non_sse_json_written_returns_true", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		before := c.Writer.Size()
		c.JSON(http.StatusBadRequest, gin.H{"error": gin.H{"message": "bad request"}})
		require.True(t, gatewayForwardErrorAlreadyCommunicated(c, before, errors.New("upstream 400")))
	})

	t.Run("sse_stream_written_returns_false", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		before := c.Writer.Size()
		c.Header("Content-Type", "text/event-stream; charset=utf-8")
		_, _ = c.Writer.WriteString(":\n\n")
		require.False(t, gatewayForwardErrorAlreadyCommunicated(c, before, errors.New("stream broke")))
	})

	t.Run("unwritten_returns_false", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		before := c.Writer.Size()
		c.Header("Content-Type", "application/json")
		require.False(t, gatewayForwardErrorAlreadyCommunicated(c, before, errors.New("upstream err")))
	})

	t.Run("nil_error_returns_false", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		before := c.Writer.Size()
		c.JSON(http.StatusBadRequest, gin.H{"error": "x"})
		require.False(t, gatewayForwardErrorAlreadyCommunicated(c, before, nil))
	})

	t.Run("empty_content_type_returns_false", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		before := c.Writer.Size()
		_, _ = c.Writer.WriteString("partial")
		require.False(t, gatewayForwardErrorAlreadyCommunicated(c, before, errors.New("err")))
	})
}

func TestOpenAIForwardErrorAlreadyCommunicated(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("json_error_written_returns_true", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		before := c.Writer.Size()
		c.JSON(http.StatusBadRequest, gin.H{"error": gin.H{"message": "invalid"}})
		require.True(t, openAIForwardErrorAlreadyCommunicated(c, before, errors.New("upstream 400")))
	})

	t.Run("upstream_response_failed_sse_returns_true", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		before := c.Writer.Size()
		c.Header("Content-Type", "text/event-stream")
		_, _ = c.Writer.WriteString("event: response.failed\ndata: {}\n\n")
		require.True(t, openAIForwardErrorAlreadyCommunicated(c, before, errors.New("upstream response failed: policy")))
	})

	t.Run("partial_sse_generic_error_returns_false", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		before := c.Writer.Size()
		c.Header("Content-Type", "text/event-stream")
		_, _ = c.Writer.WriteString(":\n\n")
		require.False(t, openAIForwardErrorAlreadyCommunicated(c, before, errors.New("connection reset")))
	})

	t.Run("unwritten_returns_false", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		before := c.Writer.Size()
		require.False(t, openAIForwardErrorAlreadyCommunicated(c, before, errors.New("upstream response failed: x")))
	})
}

func TestOpenAIEnsureForwardErrorResponse_PreservesCommittedStreamError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, EndpointResponses, nil)
	const body = "event: error\ndata: {\"type\":\"error\",\"code\":\"upstream_stream_read_error\",\"message\":\"Upstream response stream was interrupted\",\"param\":null,\"sequence_number\":0}\n\n"
	_, err := c.Writer.WriteString(body)
	require.NoError(t, err)
	service.MarkResponseCommitted(c)

	require.False(t, (&OpenAIGatewayHandler{}).ensureForwardErrorResponse(c, true))
	require.Equal(t, body, w.Body.String())
}

func TestClientCanceled_EnsureForwardErrorResponseAndPreCommitHelpers(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("gateway_ensure_skips_canceled_unwritten_and_marks_499", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		c.Request = httptest.NewRequest(http.MethodPost, EndpointMessages, nil).WithContext(ctx)

		require.False(t, (&GatewayHandler{}).ensureForwardErrorResponse(c, false))
		require.Equal(t, statusClientClosedRequest, w.Code)
		require.Empty(t, w.Body.String())
	})

	t.Run("gateway_ensure_skips_canceled_after_stream_started", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		c.Request = httptest.NewRequest(http.MethodPost, EndpointMessages, nil).WithContext(ctx)
		_, _ = c.Writer.WriteString(":\n\n")

		require.False(t, (&GatewayHandler{}).ensureForwardErrorResponse(c, true))
		require.Equal(t, ":\n\n", w.Body.String())
	})

	t.Run("openai_ensure_skips_canceled_and_marks_499", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		c.Request = httptest.NewRequest(http.MethodPost, EndpointResponses, nil).WithContext(ctx)

		require.False(t, (&OpenAIGatewayHandler{}).ensureForwardErrorResponse(c, false))
		require.Equal(t, statusClientClosedRequest, w.Code)
		require.Empty(t, w.Body.String())
	})

	t.Run("client_disconnected_before_commit_marks_499_unless_committed", func(t *testing.T) {
		w1 := httptest.NewRecorder()
		c1, _ := gin.CreateTestContext(w1)
		ctx1, cancel1 := context.WithCancel(context.Background())
		cancel1()
		c1.Request = httptest.NewRequest(http.MethodPost, EndpointChatCompletions, nil).WithContext(ctx1)
		require.True(t, clientDisconnectedBeforeCommit(c1))
		require.Equal(t, statusClientClosedRequest, w1.Code)

		w2 := httptest.NewRecorder()
		c2, _ := gin.CreateTestContext(w2)
		ctx2, cancel2 := context.WithCancel(context.Background())
		cancel2()
		c2.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", nil).WithContext(ctx2)
		service.MarkResponseCommitted(c2)
		markGeminiClientCanceledStatus(c2)
		require.NotEqual(t, statusClientClosedRequest, w2.Code)
	})
}

func TestChannelForwardModel_OpenAI(t *testing.T) {
	tests := []struct {
		name      string
		mapping   service.ChannelMappingResult
		requested string
		want      string
	}{
		{
			name:      "mapped_trimmed_target_wins",
			mapping:   service.ChannelMappingResult{Mapped: true, MappedModel: "  gpt-5.3-codex  "},
			requested: "gpt-5.2",
			want:      "gpt-5.3-codex",
		},
		{
			name:      "mapped_blank_falls_back_to_requested",
			mapping:   service.ChannelMappingResult{Mapped: true, MappedModel: "   "},
			requested: "gpt-5.2",
			want:      "gpt-5.2",
		},
		{
			name:      "unmapped_uses_requested",
			mapping:   service.ChannelMappingResult{Mapped: false, MappedModel: "ignored"},
			requested: "text-embedding-3-large",
			want:      "text-embedding-3-large",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, openAIChannelForwardModel(tt.mapping, tt.requested))
			require.Equal(t, tt.want, resolveChannelMappedAccountSelectionModel(tt.requested, tt.mapping, true))
		})
	}
}

func TestSwitchingOpsProxyFields_Sanitized(t *testing.T) {
	encodeFields := func(fields []zap.Field) map[string]any {
		enc := zapcore.NewMapObjectEncoder()
		for _, f := range fields {
			f.AddTo(enc)
		}
		return enc.Fields
	}

	t.Run("full_proxy_strips_userinfo_and_never_leaks_credentials", func(t *testing.T) {
		pid := int64(42)
		acc := &service.Account{
			ID:      7,
			ProxyID: &pid,
			Proxy: &service.Proxy{
				ID:       42,
				Name:     "jp-egress-01",
				Protocol: "socks5",
				Host:     "user:supersecret@proxy.example.net",
				Port:     1080,
				Username: "alice",
				Password: "top-secret-password",
			},
		}
		got := encodeFields(appendSanitizedProxyLogFields(nil, acc))
		require.Equal(t, int64(42), got["proxy_id"])
		require.Equal(t, "jp-egress-01", got["proxy_name"])
		require.Equal(t, "proxy.example.net", got["proxy_host"])
		require.Equal(t, int64(1080), got["proxy_port"])
		for k, v := range got {
			text := strings.ToLower(k + "=" + jsonString(v))
			require.NotContains(t, text, "supersecret")
			require.NotContains(t, text, "top-secret-password")
			require.NotContains(t, text, "alice")
			require.NotContains(t, text, "password")
			require.NotContains(t, text, "token")
		}
	})

	t.Run("proxy_id_only_still_records_proxy_id", func(t *testing.T) {
		pid := int64(99)
		acc := &service.Account{ID: 8, ProxyID: &pid}
		got := encodeFields(appendSanitizedProxyLogFields(nil, acc))
		require.Equal(t, int64(99), got["proxy_id"])
		require.Len(t, got, 1)
	})

	t.Run("no_proxy_or_nil_account_adds_nothing", func(t *testing.T) {
		require.Empty(t, appendSanitizedProxyLogFields(nil, nil))
		require.Empty(t, appendSanitizedProxyLogFields(nil, &service.Account{ID: 9}))
	})
}

func jsonString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestRoutingCapacity_FiveEntrypointsMarkedExcludedFromSLA(t *testing.T) {
	gin.SetMode(gin.TestMode)
	paths := []string{
		EndpointMessages,
		EndpointChatCompletions,
		EndpointResponses,
		"/v1beta/models/gemini-2.5-flash:generateContent",
		"/v1/embeddings",
		"/v1/messages/count_tokens",
	}
	for _, p := range paths {
		t.Run(p, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, p, nil)

			markOpsRoutingCapacityLimitedIfNoAvailable(c, errors.New("no available accounts"))
			phase, isBusinessLimited, owner, _ := classifyOpsErrorLog(c, "api_error", "No available accounts", "", http.StatusServiceUnavailable)
			require.Equal(t, "routing", phase)
			require.True(t, isBusinessLimited, "routing capacity marker must exclude no-account failures from SLA")
			require.Equal(t, "platform", owner)
		})
	}
}
