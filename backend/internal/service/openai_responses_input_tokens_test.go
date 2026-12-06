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
	"github.com/tidwall/gjson"
)

func newResponsesInputTokensContext(t *testing.T) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses/input_tokens", nil)
	return c, recorder
}

func TestForwardResponsesInputTokensCustomRelayUsesLocalEstimate(t *testing.T) {
	c, recorder := newResponsesInputTokensContext(t)

	upstream := &httpUpstreamRecorder{}
	svc := &OpenAIGatewayService{
		cfg:          &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}},
		httpUpstream: upstream,
	}
	account := &Account{
		ID:          159,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":  "relay-key",
			"base_url": "https://relay.example/v1",
		},
	}
	body := []byte(`{"model":"gpt-5.4","instructions":"Be concise.","input":"hello world","tools":[{"type":"function","name":"lookup","description":"Look up a value","parameters":{"type":"object"}}]}`)

	require.NoError(t, svc.ForwardResponsesInputTokens(context.Background(), c, account, body))
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Equal(t, "response.input_tokens", gjson.Get(recorder.Body.String(), "object").String())
	require.Positive(t, gjson.Get(recorder.Body.String(), "input_tokens").Int())
	require.Nil(t, upstream.lastReq, "custom relay must not receive /v1/responses/input_tokens")
}

func TestForwardResponsesInputTokensGrokOAuthUsesLocalEstimate(t *testing.T) {
	c, recorder := newResponsesInputTokensContext(t)

	upstream := &httpUpstreamRecorder{}
	svc := &OpenAIGatewayService{httpUpstream: upstream}
	account := &Account{ID: 160, Platform: PlatformGrok, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "grok-token"}}

	require.NoError(t, svc.ForwardResponsesInputTokens(context.Background(), c, account, []byte(`{"model":"grok-4.1","input":"hello world"}`)))
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Equal(t, "response.input_tokens", gjson.Get(recorder.Body.String(), "object").String())
	require.Positive(t, gjson.Get(recorder.Body.String(), "input_tokens").Int())
	require.Nil(t, upstream.lastReq)
}

func TestForwardResponsesInputTokensCNProviderAndUpstreamUseLocalEstimate(t *testing.T) {
	for _, tc := range []struct {
		name    string
		account *Account
	}{
		{name: "kimi api key", account: &Account{ID: 161, Platform: PlatformKimi, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "sk-kimi"}}},
		{name: "deepseek api key", account: &Account{ID: 162, Platform: PlatformDeepSeek, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "sk-deepseek"}}},
		{name: "upstream relay", account: &Account{ID: 163, Platform: PlatformOpenAI, Type: AccountTypeUpstream, Credentials: map[string]any{"api_key": "relay", "base_url": "https://relay.example/v1"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, recorder := newResponsesInputTokensContext(t)
			upstream := &httpUpstreamRecorder{}
			svc := &OpenAIGatewayService{httpUpstream: upstream}
			require.NoError(t, svc.ForwardResponsesInputTokens(context.Background(), c, tc.account, []byte(`{"model":"gpt-5.4","input":"hello world"}`)))
			require.Equal(t, http.StatusOK, recorder.Code)
			require.Positive(t, gjson.Get(recorder.Body.String(), "input_tokens").Int())
			require.Nil(t, upstream.lastReq)
			// Local estimation must never touch account health.
			require.NotEqual(t, StatusDisabled, tc.account.Status)
		})
	}
}

func TestForwardResponsesInputTokensUpstream404FallsBackLocally(t *testing.T) {
	c, recorder := newResponsesInputTokensContext(t)

	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusNotFound,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"invalid_request_error","message":"Invalid URL (POST /v1/responses/input_tokens)"}}`)),
	}}
	svc := &OpenAIGatewayService{
		cfg:          &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}},
		httpUpstream: upstream,
	}
	account := &Account{
		ID:          171,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":  "official-key",
			"base_url": "https://api.openai.com/v1",
		},
	}
	body := []byte(`{"model":"gpt-5.4","instructions":"Be concise.","input":"hello world"}`)

	require.NoError(t, svc.ForwardResponsesInputTokens(context.Background(), c, account, body))
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Equal(t, "response.input_tokens", gjson.Get(recorder.Body.String(), "object").String())
	require.Positive(t, gjson.Get(recorder.Body.String(), "input_tokens").Int())
	require.NotNil(t, upstream.lastReq)
	require.Equal(t, StatusActive, account.Status)
	require.True(t, account.Schedulable)
}

func TestForwardResponsesInputTokensOfficialForwardsAndRewritesModel(t *testing.T) {
	c, recorder := newResponsesInputTokensContext(t)

	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"object":"response.input_tokens","input_tokens":42}`)),
	}}
	svc := &OpenAIGatewayService{
		cfg:          &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}},
		httpUpstream: upstream,
	}
	account := &Account{
		ID:          172,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":       "official-key",
			"base_url":      "https://api.openai.com/v1",
			"model_mapping": map[string]any{"gpt-5.4": "gpt-5.4-mapped"},
		},
		Proxy: &Proxy{Protocol: "http", Host: "proxy.example.test", Port: 8080},
	}
	body := []byte(`{"model":"gpt-5.4","instructions":"Be concise.","input":"hello world"}`)

	require.NoError(t, svc.ForwardResponsesInputTokens(context.Background(), c, account, body))
	require.Equal(t, http.StatusOK, recorder.Code)
	require.JSONEq(t, `{"object":"response.input_tokens","input_tokens":42}`, recorder.Body.String())
	require.NotNil(t, upstream.lastReq)
	require.Equal(t, "https://api.openai.com/v1/responses/input_tokens", upstream.lastReq.URL.String())
	require.Equal(t, "http://proxy.example.test:8080", upstream.lastProxyURL)
	require.Equal(t, "Bearer official-key", upstream.lastReq.Header.Get("authorization"))
	require.Equal(t, "gpt-5.4-mapped", gjson.GetBytes(upstream.lastBody, "model").String())
}

func TestForwardResponsesInputTokensRejectsInvalidBody(t *testing.T) {
	for _, body := range []string{`{`, `{"input":"hi"}`, `{"model":"   ","input":"hi"}`} {
		c, recorder := newResponsesInputTokensContext(t)
		svc := &OpenAIGatewayService{httpUpstream: &httpUpstreamRecorder{}}
		account := &Account{ID: 173, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "sk"}}
		require.Error(t, svc.ForwardResponsesInputTokens(context.Background(), c, account, []byte(body)))
		require.Equal(t, http.StatusBadRequest, recorder.Code)
		require.True(t, gjson.Get(recorder.Body.String(), "error").Exists(), recorder.Body.String())
	}
}

func TestForwardResponsesInputTokensNonUnsupportedUpstreamErrorIsNotFaked(t *testing.T) {
	c, recorder := newResponsesInputTokensContext(t)

	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusInternalServerError,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"synthetic upstream failure"}}`)),
	}}
	svc := &OpenAIGatewayService{
		cfg:          &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}},
		httpUpstream: upstream,
	}
	account := &Account{
		ID:          174,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{"api_key": "official-key", "base_url": "https://api.openai.com/v1"},
	}
	err := svc.ForwardResponsesInputTokens(context.Background(), c, account, []byte(`{"model":"gpt-5.4","input":"hello"}`))
	require.Error(t, err)
	require.Equal(t, http.StatusInternalServerError, recorder.Code)
	require.True(t, gjson.Get(recorder.Body.String(), "error").Exists())
	require.False(t, gjson.Get(recorder.Body.String(), "input_tokens").Exists())
}

func TestForwardCountTokensAsAnthropicCNProviderEstimatesLocally(t *testing.T) {
	for _, platform := range []string{PlatformKimi, PlatformZhipu, PlatformDeepSeek} {
		t.Run(platform, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", nil)

			upstream := &httpUpstreamRecorder{}
			svc := &OpenAIGatewayService{httpUpstream: upstream}
			account := &Account{ID: 180, Platform: platform, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "sk-cn"}}
			body := []byte(`{"model":"claude-sonnet-4-5","system":"You are helpful.","messages":[{"role":"user","content":"hello"}]}`)

			require.NoError(t, svc.ForwardCountTokensAsAnthropic(context.Background(), c, account, body, ""))
			require.Equal(t, http.StatusOK, recorder.Code)
			require.Positive(t, gjson.Get(recorder.Body.String(), "input_tokens").Int())
			require.Nil(t, upstream.lastReq, "CN providers must be estimated locally")
		})
	}
}
