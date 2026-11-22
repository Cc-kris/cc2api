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

// Two supported file parts with an unsupported empty part between them must
// reach the OpenAI Responses upstream as two input_file parts, in order.
func TestV06T40ChatFilePartsReachResponsesEgressInOrder(t *testing.T) {
	t.Parallel()

	body := []byte(`{
		"model":"gpt-5.5",
		"stream":false,
		"messages":[{"role":"user","content":[
			{"type":"file","file":{"filename":"first.pdf","file_data":"data:application/pdf;base64,QQ=="}},
			{"type":"file","file":{"filename":"empty.pdf"}},
			{"type":"file","file":{"file_id":"file-second"}}
		]}]
	}`)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")

	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusBadRequest,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"invalid_request_error","message":"stop after capture"}}`)),
	}}
	svc := &OpenAIGatewayService{
		httpUpstream: upstream,
		cfg:          &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}},
	}
	account := &Account{
		ID:          74,
		Name:        "synthetic-openai-apikey",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://api.example.com"},
		Extra:       map[string]any{openai_compat.ExtraKeyResponsesSupported: true},
	}

	result, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body, "", "")
	require.Error(t, err)
	require.Nil(t, result)
	require.Len(t, upstream.requests, 1)
	require.Equal(t, "/v1/responses", upstream.requests[0].URL.Path)

	content := gjson.GetBytes(upstream.lastBody, "input.0.content")
	require.Equal(t, "user", gjson.GetBytes(upstream.lastBody, "input.0.role").String())
	require.Len(t, content.Array(), 2)

	require.Equal(t, "input_file", content.Get("0.type").String())
	require.Equal(t, "first.pdf", content.Get("0.filename").String())
	require.Equal(t, "data:application/pdf;base64,QQ==", content.Get("0.file_data").String())
	require.False(t, content.Get("0.file_id").Exists())

	require.Equal(t, "input_file", content.Get("1.type").String())
	require.Equal(t, "file-second", content.Get("1.file_id").String())
	require.False(t, content.Get("1.file_data").Exists())
}
