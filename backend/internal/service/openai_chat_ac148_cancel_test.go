//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpenAIChatAC148CanceledClientSkipsStructuredInputFallback(t *testing.T) {
	const (
		base     = "https://compat.fixture.invalid/api/v4"
		original = `{"model":"fixture-chat","messages":[{"role":"user","content":"hello"}],"stream":false}`
		invalid  = `{"error":{"type":"invalid_request_error","code":"invalid_type","param":"input","message":"Invalid type for 'input': expected a string, but got an array instead."}}`
	)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	body := []byte(original)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(original)).WithContext(ctx)
	upstream := &httpUpstreamRecorder{
		responses: []*http.Response{
			{StatusCode: http.StatusBadRequest, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(invalid))},
			{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{}`))},
		},
		resp: &http.Response{StatusCode: http.StatusTeapot, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{}`))},
	}
	account := rawChatCompletionsTestAccount()
	account.Credentials["base_url"] = base
	account.Credentials["model_mapping"] = map[string]any{"fixture-chat": "gpt-5.4"}
	account.Extra = map[string]any{
		openai_compat.ExtraKeyResponsesMode:      string(openai_compat.ResponsesSupportModeAuto),
		openai_compat.ExtraKeyResponsesSupported: true,
	}
	svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
	result, err := svc.ForwardAsChatCompletions(ctx, c, account, body, "", "")

	// A canceled client must not get a second chat-completions attempt.
	require.Len(t, upstream.requests, 1)
	require.Equal(t, base+"/responses", upstream.requests[0].URL.String())
	require.Error(t, err)
	require.Nil(t, result)
	require.NotContains(t, rec.Body.String(), "[DONE]")
	require.Equal(t, original, string(body))
}
