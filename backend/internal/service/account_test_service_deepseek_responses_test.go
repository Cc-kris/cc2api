package service

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// deepSeekProbeUpstream 是离线假 transport：记录探测请求并返回预置响应，不发出任何网络请求。
type deepSeekProbeUpstream struct {
	resp     *http.Response
	req      *http.Request
	reqBody  []byte
	requests int
}

func (u *deepSeekProbeUpstream) Do(_ *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return nil, fmt.Errorf("unexpected Do call")
}

func (u *deepSeekProbeUpstream) DoWithTLS(req *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	u.requests++
	u.req = req
	if req.Body != nil {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		u.reqBody = body
	}
	return u.resp, nil
}

func deepSeekResponsesAccount(baseURL string) *Account {
	return &Account{
		ID:          601,
		Name:        "deepseek-responses-test",
		Platform:    PlatformDeepSeek,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":      "sk-synthetic",
			"base_url":     baseURL,
			"api_protocol": OpenAIAPIProtocolResponses,
		},
	}
}

func deepSeekResponsesTestContext() *gin.Context {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/601/test", nil)
	return c
}

func deepSeekCompletedStream() *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader("data: {\"type\":\"response.completed\"}\n\n")),
	}
}

func TestAccountTestKimiNativeResponsesProbeUsesConfiguredURL(t *testing.T) {
	for _, tc := range []struct {
		name     string
		protocol string
		baseURL  string
	}{
		{"fixed_moonshot", OpenAIAPIProtocolResponses, "https://api.moonshot.cn/v1"},
		{"fixed_coding", OpenAIAPIProtocolResponses, "https://api.kimi.ai/coding/v1"},
		{"adaptive_moonshot", OpenAIAPIProtocolAdaptive, "https://api.moonshot.cn/v1"},
		{"adaptive_coding", OpenAIAPIProtocolAdaptive, "https://api.kimi.ai/coding/v1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &deepSeekProbeUpstream{resp: deepSeekCompletedStream()}
			svc := &AccountTestService{httpUpstream: upstream, cfg: &config.Config{}}
			account := kimiResponsesAccount(tc.protocol, map[string]any{
				OpenAIAPIProtocolResponses: tc.baseURL,
				OpenAIAPIProtocolChat:      "https://chat.example.com/v1",
			})

			err := svc.testOpenAIAccountConnection(deepSeekResponsesTestContext(), account, "kimi-k2", "", "")
			require.NoError(t, err)
			require.Equal(t, 1, upstream.requests)
			require.Equal(t, tc.baseURL+"/responses", upstream.req.URL.String())
			require.Equal(t, "Bearer sk-test", upstream.req.Header.Get("Authorization"))
			require.Equal(t, "kimi-k2", gjson.GetBytes(upstream.reqBody, "model").String())
			require.True(t, gjson.GetBytes(upstream.reqBody, "input").Exists())
		})
	}
}

func TestAccountTestKimiLegacyResponsesProbeUsesChat(t *testing.T) {
	upstream := &deepSeekProbeUpstream{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader("data: [DONE]\n\n")),
	}}
	svc := &AccountTestService{httpUpstream: upstream, cfg: &config.Config{}}
	account := kimiResponsesAccount(OpenAIAPIProtocolResponses, map[string]any{
		OpenAIAPIProtocolChat: "https://chat.example.com/v1",
	})

	err := svc.testOpenAIAccountConnection(deepSeekResponsesTestContext(), account, "kimi-k2", "", "")
	require.NoError(t, err)
	require.Equal(t, 1, upstream.requests)
	require.Equal(t, "https://chat.example.com/v1/chat/completions", upstream.req.URL.String())
	require.True(t, gjson.GetBytes(upstream.reqBody, "messages").Exists())
}

func TestAccountTestDomesticProvidersChatCompletions(t *testing.T) {
	for _, tc := range []struct {
		name     string
		platform string
		baseURL  string
	}{
		{name: "kimi", platform: PlatformKimi, baseURL: "https://api.moonshot.cn/v1"},
		{name: "zhipu", platform: PlatformZhipu, baseURL: "https://open.bigmodel.cn/api/paas/v4"},
		{name: "deepseek", platform: PlatformDeepSeek, baseURL: "https://api.deepseek.com/v1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := &Account{ID: 607, Platform: tc.platform, Type: AccountTypeAPIKey, Credentials: map[string]any{
				"api_key": "sk-synthetic", "base_url": tc.baseURL, "api_protocol": OpenAIAPIProtocolChat,
			}}
			upstream := &deepSeekProbeUpstream{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader("data: [DONE]\n\n")),
			}}
			svc := &AccountTestService{httpUpstream: upstream, cfg: &config.Config{}}
			err := svc.testOpenAIAccountConnection(deepSeekResponsesTestContext(), account, "fixture-model", "hello", "")
			require.NoError(t, err)
			require.Equal(t, http.MethodPost, upstream.req.Method)
			require.Equal(t, tc.baseURL+"/chat/completions", upstream.req.URL.String())
			require.Equal(t, "Bearer sk-synthetic", upstream.req.Header.Get("Authorization"))
			require.Equal(t, "fixture-model", gjson.GetBytes(upstream.reqBody, "model").String())
			require.True(t, gjson.GetBytes(upstream.reqBody, "messages").Exists())
		})
	}
}

func TestAccountTestDomesticProvidersChatCompletionsErrorsAreSafe(t *testing.T) {
	for _, platform := range []string{PlatformKimi, PlatformZhipu, PlatformDeepSeek} {
		t.Run(platform, func(t *testing.T) {
			account := &Account{ID: 608, Platform: platform, Type: AccountTypeAPIKey, Credentials: map[string]any{
				"api_key": "sk-synthetic", "base_url": "https://upstream.example/v1", "api_protocol": OpenAIAPIProtocolChat,
			}}
			upstream := &deepSeekProbeUpstream{resp: &http.Response{
				StatusCode: http.StatusBadRequest,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"error":"sk-secret should not leak"}`)),
			}}
			svc := &AccountTestService{httpUpstream: upstream, cfg: &config.Config{}}
			recorder := httptest.NewRecorder()
			gin.SetMode(gin.TestMode)
			ctx, _ := gin.CreateTestContext(recorder)
			ctx.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/608/test", nil)
			err := svc.testOpenAIAccountConnection(ctx, account, "fixture-model", "hello", "")
			require.Error(t, err)
			require.Equal(t, "https://upstream.example/v1/chat/completions", upstream.req.URL.String())
			require.NotContains(t, recorder.Body.String(), "sk-secret")
		})
	}
}

func TestAccountTestDeepSeekResponsesProbeUsesPlatformURL(t *testing.T) {
	t.Run("deepseek_base_url_probes_responses_without_v1", func(t *testing.T) {
		upstream := &deepSeekProbeUpstream{resp: deepSeekCompletedStream()}
		svc := &AccountTestService{
			httpUpstream: upstream,
			cfg:          &config.Config{},
		}
		account := deepSeekResponsesAccount("https://api.deepseek.com")

		err := svc.testOpenAIAccountConnection(deepSeekResponsesTestContext(), account, "deepseek-flash", "", "")
		require.NoError(t, err)
		require.Equal(t, 1, upstream.requests)
		require.Equal(t, "https://api.deepseek.com/responses", upstream.req.URL.String())
		require.Equal(t, http.MethodPost, upstream.req.Method)
		require.Equal(t, "Bearer sk-synthetic", upstream.req.Header.Get("Authorization"))
		require.Equal(t, "deepseek-flash", gjson.GetBytes(upstream.reqBody, "model").String())
	})

	t.Run("relay_base_url_with_v1_keeps_v1_responses", func(t *testing.T) {
		upstream := &deepSeekProbeUpstream{resp: deepSeekCompletedStream()}
		svc := &AccountTestService{
			httpUpstream: upstream,
			cfg:          &config.Config{},
		}
		account := deepSeekResponsesAccount("https://relay.example.com/v1")

		err := svc.testOpenAIAccountConnection(deepSeekResponsesTestContext(), account, "deepseek-flash", "", "")
		require.NoError(t, err)
		require.Equal(t, 1, upstream.requests)
		require.Equal(t, "https://relay.example.com/v1/responses", upstream.req.URL.String())
	})
}
