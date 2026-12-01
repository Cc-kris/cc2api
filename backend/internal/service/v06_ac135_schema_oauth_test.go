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
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Exercise the OAuth side of the Messages schema boundary through the actual
// service and capture the request in process without contacting an upstream.
func TestForwardAsAnthropic_OAuthSchemaRepairedBeforeUpstream(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	body := []byte(`{"model":"claude-opus-4-7","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"look it up"}],"tools":[{"name":"lookup","description":"synthetic lookup","input_schema":{"type":null,"required":null,"properties":{"q":{"type":"string","pattern":"(?=keep)"}}}}]}`)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")

	upstreamBody := strings.Join([]string{
		`data: {"type":"response.created","response":{"id":"resp_schema","model":"gpt-5.5","status":"in_progress","output":[]}}`,
		"",
		`data: {"type":"response.completed","response":{"id":"resp_schema","object":"response","model":"gpt-5.5","status":"completed","output":[]}}`,
		"",
		"data: [DONE]",
		"",
	}, "\n")
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "x-request-id": []string{"rid_schema_oauth"}},
		Body:       io.NopCloser(strings.NewReader(upstreamBody)),
	}}

	svc := &OpenAIGatewayService{
		httpUpstream: upstream,
		cfg:          &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}},
	}
	account := &Account{
		ID:          3,
		Name:        "openai-oauth-schema",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Concurrency: 1,
		Credentials: map[string]any{
			"access_token": "synthetic-token",
			"model_mapping": map[string]any{
				"gpt-5.5": "gpt-5.5",
			},
		},
	}

	result, err := svc.ForwardAsAnthropic(context.Background(), c, account, body, "", "gpt-5.5")
	require.NoError(t, err)
	require.NotNil(t, result)

	require.NotNil(t, upstream.lastReq)
	require.Equal(t, chatgptCodexURL, upstream.lastReq.URL.String())
	require.Equal(t, "Bearer synthetic-token", upstream.lastReq.Header.Get("Authorization"))

	wire := gjson.GetBytes(upstream.lastBody, "tools.0")
	require.Equal(t, "lookup", wire.Get("name").String())
	require.False(t, wire.Get("parameters.required").Exists(), "required:null must be removed")
	require.Equal(t, "object", wire.Get("parameters.type").String(), "null root type must be repaired")
	require.False(t, wire.Get("parameters.properties.q.pattern").Exists(), "lookaround pattern must be removed for OpenAI")
	require.Equal(t, "string", wire.Get("parameters.properties.q.type").String())
}
