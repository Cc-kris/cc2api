package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// TestOpenAIForward_StreamContinuationOnWSv2FailsOverWithoutUpstreamRequest covers the
// explicit continuation branch in Forward: when content was already streamed to the
// client and the selected account resolves to the Responses WebSocket v2 transport,
// Forward must return a safe-to-failover unsupported-continuation error and must not
// send any upstream request.
func TestOpenAIForward_StreamContinuationOnWSv2FailsOverWithoutUpstreamRequest(t *testing.T) {
	gin.SetMode(gin.TestMode)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil)
	groupID := int64(1501)
	c.Set("api_key", &APIKey{GroupID: &groupID})

	sc := AttachStreamContinuation(c)
	require.NotNil(t, sc)
	data, keep := sc.RewriteResponsesData(`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"prefix"}`, true)
	require.True(t, keep)
	prefix := "data: " + data + "\n\n"
	_, err := c.Writer.WriteString(prefix)
	require.NoError(t, err)
	require.True(t, c.Writer.Written())
	require.True(t, StreamContinuationFromContext(c).Active())

	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.OAuthEnabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 2
	cfg.Gateway.OpenAIWS.QueueLimitPerConn = 8
	cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

	upstream := &httpUpstreamRecorder{
		resp: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"usage":{"input_tokens":1,"output_tokens":1}}`)),
		},
	}

	svc := &OpenAIGatewayService{
		cfg:              cfg,
		httpUpstream:     upstream,
		cache:            &stubGatewayCache{},
		openaiWSResolver: NewOpenAIWSProtocolResolver(cfg),
		toolCorrector:    NewCodexToolCorrector(),
	}

	account := &Account{
		ID:          1502,
		Name:        "openai-ws-continuation-unsupported",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 2,
		Credentials: map[string]any{
			"api_key":  "sk-test",
			"base_url": "https://in-memory.invalid",
		},
		Extra: map[string]any{
			"responses_websockets_v2_enabled": true,
		},
	}
	require.Equal(t, OpenAIUpstreamTransportResponsesWebsocketV2,
		svc.getOpenAIWSProtocolResolver().Resolve(account).Transport,
		"fixture must resolve to the WS v2 transport")

	body := []byte(`{"model":"gpt-5.1","stream":true,"input":[{"type":"input_text","text":"continue"}]}`)
	result, err := svc.Forward(context.Background(), c, account, body)
	require.Nil(t, result)
	require.Error(t, err)

	var failover *UpstreamFailoverError
	require.ErrorAs(t, err, &failover)
	require.Equal(t, GatewayFailureReasonStreamContinuationUnsupported, failover.Reason)
	require.True(t, failover.SafeToFailoverAfterWrite)
	require.Equal(t, http.StatusBadGateway, failover.StatusCode)
	require.Contains(t, string(failover.ResponseBody), "Upstream stream interrupted")
	require.Empty(t, upstream.requests, "unsupported continuation must fail over before any upstream request")
	require.Equal(t, prefix, rec.Body.String(), "unsupported continuation must not append a terminal frame")
}
