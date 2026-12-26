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

// TestKimiNativeResponsesForwardRecordsUsage 走真实 Forward 的 Kimi 原生 Responses
// 分支（假 transport，无网络），确认请求落到 /v1/responses 且 usage 回填到结果中。
func TestKimiNativeResponsesForwardRecordsUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)

	account := kimiResponsesAccount(OpenAIAPIProtocolResponses, map[string]any{
		OpenAIAPIProtocolResponses: "https://api.moonshot.cn/v1",
	})
	account.ID = 603
	account.Concurrency = 1
	account.Name = "kimi-native-responses-usage"
	account.Extra = map[string]any{}
	account.PrepareSharedSnapshot()

	upstream := &deepSeekOutboundUpstream{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(
			`{"id":"resp_kimi_fixture","object":"response","model":"kimi-k2","output":[],"usage":{"input_tokens":7,"output_tokens":3}}`,
		)),
	}}
	svc := &OpenAIGatewayService{httpUpstream: upstream, cfg: &config.Config{}}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

	body := []byte(`{"model":"kimi-k2","input":"fixture","stream":false}`)
	result, err := svc.Forward(context.Background(), c, account, body)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 1, upstream.requests)
	require.NotNil(t, upstream.lastURL)
	require.Equal(t, "https://api.moonshot.cn/v1/responses", upstream.lastURL.String())
	require.Equal(t, 7, result.Usage.InputTokens)
	require.Equal(t, 3, result.Usage.OutputTokens)
}
