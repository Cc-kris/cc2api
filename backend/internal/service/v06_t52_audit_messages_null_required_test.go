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

// TestForwardAsAnthropic_DropsNullRequiredToolSchemaBeforeUpstream checks that a
// Messages tool whose input_schema carries required:null reaches the OpenAI
// upstream without that null. The tool schema sanitizer runs before routing, so
// this covers the Messages Forward boundary. The request and upstream are synthetic.
func TestForwardAsAnthropic_DropsNullRequiredToolSchemaBeforeUpstream(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	body := []byte(`{"model":"claude-opus-4-7","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"look it up"}],"tools":[{"name":"lookup","description":"synthetic lookup","input_schema":{"type":"object","required":null,"properties":{"q":{"type":"string"}}}}]}`)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")

	upstreamBody := strings.Join([]string{
		`data: {"type":"response.created","response":{"id":"resp_schema","model":"gpt-5.5","status":"in_progress","output":[]}}`,
		"",
		`data: {"type":"response.completed","response":{"id":"resp_schema","object":"response","model":"gpt-5.5","status":"completed","output":[{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"ok"}]}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}}`,
		"",
		"data: [DONE]",
		"",
	}, "\n")
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "x-request-id": []string{"rid_schema"}},
		Body:       io.NopCloser(strings.NewReader(upstreamBody)),
	}}

	svc := &OpenAIGatewayService{
		httpUpstream: upstream,
		cfg:          &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}},
	}
	account := &Account{
		ID:          2,
		Name:        "openai-apikey-schema",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":  "sk-test",
			"base_url": "https://api.openai.com/v1",
			"model_mapping": map[string]any{
				"gpt-5.5": "gpt-5.5",
			},
		},
	}

	result, err := svc.ForwardAsAnthropic(context.Background(), c, account, body, "", "gpt-5.5")
	require.NoError(t, err)
	require.NotNil(t, result)

	wire := gjson.GetBytes(upstream.lastBody, "tools.0")
	require.Equal(t, "lookup", wire.Get("name").String(), "tool must still reach the upstream")
	require.False(t, wire.Get("parameters.required").Exists(), "required:null must be removed, not preserved as JSON null")
	require.Equal(t, "string", wire.Get("parameters.properties.q.type").String(), "valid properties must be kept")
	require.Equal(t, "object", wire.Get("parameters.type").String(), "valid root type must be kept")
}
