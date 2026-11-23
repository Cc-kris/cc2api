package service

import (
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

const ac102MessagesRequest = `{"model":"public-model","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hello"}]}`

func ac102APIKeyAccount(mode openai_compat.ResponsesSupportMode, supports bool) *Account {
	return &Account{
		ID: 101, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
		Credentials: map[string]any{
			"api_key": "synthetic-key", "base_url": "https://upstream.example",
			"model_mapping": map[string]any{"public-model": "gpt-4o"},
		},
		Extra: map[string]any{
			openai_compat.ExtraKeyResponsesMode:      string(mode),
			openai_compat.ExtraKeyResponsesSupported: supports,
		},
	}
}

func TestAnthropicChatFallbackAC102_RoutingGate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name     string
		mode     openai_compat.ResponsesSupportMode
		supports bool
		oauth    bool
		path     string
	}{
		{"forced Chat", openai_compat.ResponsesSupportModeForceChatCompletions, true, false, "/v1/chat/completions"},
		{"auto incompatible", openai_compat.ResponsesSupportModeAuto, false, false, "/v1/chat/completions"},
		{"auto supported", openai_compat.ResponsesSupportModeAuto, true, false, "/v1/responses"},
		{"forced Responses", openai_compat.ResponsesSupportModeForceResponses, false, false, "/v1/responses"},
		{"OAuth ignores Chat override", openai_compat.ResponsesSupportModeForceChatCompletions, false, true, "/backend-api/codex/responses"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := ac102APIKeyAccount(tc.mode, tc.supports)
			if tc.oauth {
				account.Type = AccountTypeOAuth
				account.Credentials = map[string]any{"access_token": "synthetic-token"}
			}
			account.Proxy = &Proxy{Protocol: "http", Host: "proxy.example", Port: 8080}
			chat := tc.path == "/v1/chat/completions"
			if chat {
				account.Credentials[credKeyHeaderOverrideEnabled] = true
				// Deliberately bypass save-time validation to also cover an old stored
				// override that must not replace the credential-derived header.
				account.Credentials[credKeyHeaderOverrides] = map[string]any{
					"x-ac102-route": "fixture-route",
					"authorization": "not-the-account-credential",
				}
			}
			upstreamBody := `data: {"type":"response.completed","response":{"id":"resp_ac102","object":"response","status":"completed","output":[],"usage":{"input_tokens":21,"output_tokens":8}}}` + "\n\n"
			if chat {
				upstreamBody = ac102Text + ac102Usage + ac102Done
			}
			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}, "X-Request-Id": {"req-ac102"}},
				Body: io.NopCloser(strings.NewReader(upstreamBody)),
			}}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			result, err := svc.ForwardAsAnthropic(c.Request.Context(), c, account, []byte(ac102MessagesRequest), "", "gpt-4o")
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Len(t, upstream.requests, 1)
			require.Equal(t, tc.path, upstream.lastReq.URL.Path)
			require.Equal(t, 21, result.Usage.InputTokens)
			require.Equal(t, 8, result.Usage.OutputTokens)
			require.Contains(t, w.Body.String(), "event: message_stop")
			if chat {
				require.Equal(t, "text/event-stream", upstream.lastReq.Header.Get("Accept"))
				require.Equal(t, "fixture-route", getHeaderRaw(upstream.lastReq.Header, "x-ac102-route"))
				require.Equal(t, []string{"Bearer synthetic-key"}, upstream.lastReq.Header.Values("Authorization"))
				require.Equal(t, "http://proxy.example:8080", upstream.lastProxyURL)
				require.True(t, gjson.GetBytes(upstream.lastBody, "stream_options.include_usage").Bool())
				require.Equal(t, "hello", gjson.GetBytes(upstream.lastBody, "messages.0.content").String())
				require.False(t, gjson.GetBytes(upstream.lastBody, "input").Exists())
				require.Equal(t, "public-model", result.Model)
				require.Equal(t, "gpt-4o", result.BillingModel)
				require.Equal(t, "gpt-4o", result.UpstreamModel)
			}
		})
	}
}

func TestAnthropicChatFallbackAC102_SharedHTTPErrorBoundary(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		status   int
		failover bool
	}{
		{http.StatusBadRequest, false},
		{http.StatusTooManyRequests, true},
		{http.StatusServiceUnavailable, true},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			const envelope = `{"error":{"type":"invalid_request_error","message":"synthetic upstream rejection"}}`
			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: tc.status, Header: http.Header{"X-Request-Id": {"req-ac102-http-error"}},
				Body: io.NopCloser(strings.NewReader(envelope)),
			}}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			account := ac102APIKeyAccount(openai_compat.ResponsesSupportModeForceChatCompletions, false)
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			result, err := svc.ForwardAsAnthropic(c.Request.Context(), c, account, []byte(ac102MessagesRequest), "", "gpt-4o")
			require.Error(t, err)
			require.Nil(t, result)
			require.Len(t, upstream.requests, 1)
			require.Equal(t, "/v1/chat/completions", upstream.lastReq.URL.Path)
			var failoverErr *UpstreamFailoverError
			if tc.failover {
				require.ErrorAs(t, err, &failoverErr)
				require.Equal(t, tc.status, failoverErr.StatusCode)
				require.Equal(t, "req-ac102-http-error", failoverErr.ResponseHeaders.Get("x-request-id"))
				require.False(t, c.Writer.Written())
				return
			}
			require.NotErrorAs(t, err, &failoverErr)
			require.Equal(t, tc.status, w.Code)
			require.JSONEq(t, `{"type":"error","error":{"type":"invalid_request_error","message":"synthetic upstream rejection"}}`, w.Body.String())
		})
	}
}

func TestAnthropicChatFallbackAC102_ModelNormalizationAndAllowedHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)
	account := ac102APIKeyAccount(openai_compat.ResponsesSupportModeForceChatCompletions, false)
	account.Credentials["model_mapping"] = map[string]any{"gpt-5.4": "upstream-gpt-5.4"}
	account.Credentials[credKeyHeaderOverrideEnabled] = true
	account.Credentials[credKeyHeaderOverrides] = map[string]any{
		"x-ac102-override": "account-header-value",
	}

	const chatReply = `{"id":"chatcmpl-norm","object":"chat.completion","model":"upstream-gpt-5.4","choices":[{"index":0,"message":{"role":"assistant","content":"normalized reply"},"finish_reason":"stop"}],"usage":{"prompt_tokens":19,"completion_tokens":6,"total_tokens":25}}`
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}, "X-Request-Id": {"req-ac102-norm"}},
		Body:       io.NopCloser(strings.NewReader(chatReply)),
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	c.Request.Header.Set("User-Agent", "claude-cli/2.1.200")
	c.Request.Header.Set("Accept-Language", "en-US")
	c.Request.Header.Set("OpenAI-Beta", "must-not-forward")
	c.Request.Header.Set("X-Client-Secret", "must-not-forward")

	reqBody := []byte(`{"model":"gpt-5.4-high","max_tokens":64,"stream":false,"messages":[{"role":"user","content":"hello"}]}`)
	result, err := svc.ForwardAsAnthropic(c.Request.Context(), c, account, reqBody, "", "")
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, upstream.requests, 1)
	require.Equal(t, "/v1/chat/completions", upstream.lastReq.URL.Path)

	// Model normalization derives reasoning effort and maps normalized model while
	// keeping the public requested model separate from billing/upstream models.
	require.Equal(t, "upstream-gpt-5.4", gjson.GetBytes(upstream.lastBody, "model").String())
	require.Equal(t, "high", gjson.GetBytes(upstream.lastBody, "reasoning_effort").String())
	require.False(t, gjson.GetBytes(upstream.lastBody, "stream_options").Exists(), "non-stream Chat fallback must not set stream_options")
	require.Equal(t, "gpt-5.4-high", result.Model)
	require.Equal(t, "upstream-gpt-5.4", result.BillingModel)
	require.Equal(t, "upstream-gpt-5.4", result.UpstreamModel)
	require.Equal(t, "gpt-5.4-high", gjson.Get(w.Body.String(), "model").String())

	// Allowed client headers and account overrides are forwarded; disallowed headers are dropped.
	require.Equal(t, "claude-cli/2.1.200", upstream.lastReq.Header.Get("User-Agent"))
	require.Equal(t, "en-US", upstream.lastReq.Header.Get("Accept-Language"))
	require.Equal(t, "account-header-value", getHeaderRaw(upstream.lastReq.Header, "x-ac102-override"))
	require.Empty(t, upstream.lastReq.Header.Get("OpenAI-Beta"))
	require.Empty(t, upstream.lastReq.Header.Get("X-Client-Secret"))
	require.Equal(t, []string{"Bearer synthetic-key"}, upstream.lastReq.Header.Values("Authorization"))
}
