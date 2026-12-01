package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// V06-AC115 reverse direction at the service layer: a Responses request with
// input_file parts, forwarded to a Chat-only API key endpoint, must reach the
// upstream /v1/chat/completions wire as Chat file parts in the original order,
// with the empty file part omitted.
func TestV06T40ResponsesFilePartsReachChatWireInOrder(t *testing.T) {
	t.Parallel()

	body := []byte(`{
		"model":"gpt-4o",
		"stream":false,
		"input":[{"type":"message","role":"user","content":[
			{"type":"input_text","text":"read these"},
			{"type":"input_file","filename":"first.pdf","file_data":"data:application/pdf;base64,QQ=="},
			{"type":"input_file","filename":"empty.pdf"},
			{"type":"input_file","file_id":"file-second"}
		]}]
	}`)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")

	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}, "x-request-id": []string{"rid_t40_ac115"}},
		Body: io.NopCloser(strings.NewReader(`{"id":"chatcmpl_t40","object":"chat.completion","model":"gpt-4o",` +
			`"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],` +
			`"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)),
	}}
	svc := &OpenAIGatewayService{
		httpUpstream: upstream,
		cfg:          &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}},
	}
	account := &Account{
		ID:          75,
		Name:        "synthetic-chat-only-apikey",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://api.example.com"},
		Extra:       map[string]any{openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceChatCompletions)},
	}

	result, err := svc.Forward(context.Background(), c, account, body)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, upstream.requests, 1)
	require.Equal(t, "/v1/chat/completions", upstream.requests[0].URL.Path)

	wire := upstream.lastBody
	require.Equal(t, "user", gjson.GetBytes(wire, "messages.0.role").String(), string(wire))
	content := gjson.GetBytes(wire, "messages.0.content")
	require.Len(t, content.Array(), 3, string(wire))

	require.Equal(t, "text", content.Get("0.type").String())
	require.Equal(t, "read these", content.Get("0.text").String())

	require.Equal(t, "file", content.Get("1.type").String())
	require.Equal(t, "first.pdf", content.Get("1.file.filename").String())
	require.Equal(t, "data:application/pdf;base64,QQ==", content.Get("1.file.file_data").String())
	require.False(t, content.Get("1.file.file_id").Exists())

	require.Equal(t, "file", content.Get("2.type").String())
	require.Equal(t, "file-second", content.Get("2.file.file_id").String())
	require.False(t, content.Get("2.file.file_data").Exists())
	require.False(t, content.Get("2.file.filename").Exists())

	require.NotContains(t, string(wire), "empty.pdf")
}
