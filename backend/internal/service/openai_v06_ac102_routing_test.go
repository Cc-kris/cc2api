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
