package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const alphaSearchPATSyntheticToken = "at-synthetic-test-token"

func alphaSearchPATAccount() *Account {
	return &Account{
		ID: 21, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Credentials: map[string]any{
			"access_token": alphaSearchPATSyntheticToken,
			"auth_mode":    OpenAIAuthModePersonalAccessToken,
		},
	}
}

func alphaSearchPATContext(t *testing.T) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	rec := httptest.NewRecorder()
	gctx, _ := gin.CreateTestContext(rec)
	gctx.Request = httptest.NewRequest(http.MethodPost, "/alpha/search", nil)
	return gctx, rec
}

const alphaSearchPATCompletedSSE = "event: response.output_text.delta\n" +
	"data: {\"type\":\"response.output_text.delta\",\"delta\":\"Synthetic answer.\"}\n\n" +
	"event: response.completed\n" +
	"data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"type\":\"web_search_call\",\"status\":\"completed\"}," +
	"{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"Synthetic answer.\",\"annotations\":" +
	"[{\"type\":\"url_citation\",\"url\":\"https://example.invalid/a\",\"title\":\"A\"}]}]}]}}\n\n" +
	"data: [DONE]\n\n"

func TestForwardAlphaSearch_PATUsesHostedWebSearchFallback(t *testing.T) {
	stub := &alphaSearchUpstreamStub{status: http.StatusOK, body: alphaSearchPATCompletedSSE}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: stub}
	gctx, rec := alphaSearchPATContext(t)

	body := []byte(`{"model":"gpt-5.1","store":false,"id":"search-session","commands":{"search_query":[{"q":"news"}]}}`)
	res, err := svc.ForwardAlphaSearch(context.Background(), gctx, alphaSearchPATAccount(), body)
	require.NoError(t, err)
	require.NotNil(t, res)
	require.Equal(t, 1, res.WebSearchCalls)
	require.Equal(t, "gpt-5.1", res.Model)
	require.Equal(t, "/v1/responses", res.UpstreamEndpoint)
	require.Equal(t, "req-synthetic-1", res.RequestID)

	require.Equal(t, 1, stub.calls)
	require.Equal(t, chatgptCodexURL, stub.lastURL, "PAT fallback must use the fixed Codex Responses destination")
	require.Equal(t, "Bearer "+alphaSearchPATSyntheticToken, stub.lastAuth)
	require.Equal(t, "web_search", gjson.GetBytes(stub.lastBody, "tools.0.type").String())
	require.True(t, gjson.GetBytes(stub.lastBody, "stream").Bool())
	require.Equal(t, res.UpstreamModel, gjson.GetBytes(stub.lastBody, "model").String(), "body carries the mapped upstream model")

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "Synthetic answer.", gjson.Get(rec.Body.String(), "output").String())
	require.Equal(t, "https://example.invalid/a", gjson.Get(rec.Body.String(), "results.0.url").String())
	require.Equal(t, 1, strings.Count(rec.Body.String(), "\"output\""), "exactly one downstream JSON document")
}

func TestForwardAlphaSearch_PATIncompleteStreamFailsOverWithoutDownstreamBytes(t *testing.T) {
	cases := map[string]string{
		"no completed event":             "data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n",
		"completed status not completed": "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"in_progress\"}}\n\n",
		"response failed":                "data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\"}}\n\n",
		"malformed json":                 "data: {\"type\":\"response.completed\"\n\n",
		"empty body":                     "",
	}
	for name, sse := range cases {
		t.Run(name, func(t *testing.T) {
			stub := &alphaSearchUpstreamStub{status: http.StatusOK, body: sse}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: stub}
			gctx, rec := alphaSearchPATContext(t)

			res, err := svc.ForwardAlphaSearch(context.Background(), gctx, alphaSearchPATAccount(), []byte(`{"model":"gpt-5.1"}`))
			require.Nil(t, res)
			var failover *UpstreamFailoverError
			require.ErrorAs(t, err, &failover)
			require.Equal(t, http.StatusBadGateway, failover.StatusCode)
			require.Empty(t, rec.Body.String(), "no downstream bytes on a failed stream")
			require.Equal(t, 1, stub.calls)
		})
	}
}

func TestForwardAlphaSearch_PATRateLimitReturnsFailover(t *testing.T) {
	stub := &alphaSearchUpstreamStub{status: http.StatusTooManyRequests, body: `{"error":{"message":"synthetic rate limit"}}`}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: stub}
	gctx, rec := alphaSearchPATContext(t)

	res, err := svc.ForwardAlphaSearch(context.Background(), gctx, alphaSearchPATAccount(), []byte(`{"model":"gpt-5.1"}`))
	require.Nil(t, res)
	var failover *UpstreamFailoverError
	require.ErrorAs(t, err, &failover)
	require.Equal(t, http.StatusTooManyRequests, failover.StatusCode)
	require.Empty(t, rec.Body.String())
}

func TestForwardAlphaSearch_NonPATOAuthKeepsNativeEndpoint(t *testing.T) {
	stub := &alphaSearchUpstreamStub{status: http.StatusOK, body: `{"results":[]}`}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: stub}
	gctx, _ := alphaSearchPATContext(t)
	account := &Account{
		ID: 22, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Credentials: map[string]any{"access_token": "synthetic-access-token"},
	}

	res, err := svc.ForwardAlphaSearch(context.Background(), gctx, account, []byte(`{"model":"gpt-5.1","commands":{}}`))
	require.NoError(t, err)
	require.Equal(t, 1, res.WebSearchCalls)
	require.Equal(t, chatgptCodexAlphaSearchURL, stub.lastURL)
	require.Empty(t, res.UpstreamEndpoint)
}

func TestOpenAIAlphaSearchResponseFromCompletedSSE_ParsesCompletedStream(t *testing.T) {
	out, err := openAIAlphaSearchResponseFromCompletedSSE([]byte(alphaSearchPATCompletedSSE))
	require.NoError(t, err)
	require.Equal(t, "Synthetic answer.", gjson.GetBytes(out, "output").String())
	require.Equal(t, "A", gjson.GetBytes(out, "results.0.title").String())
}

func TestForwardAlphaSearch_PATTerminalFailuresWriteNothingAndDoNotBill(t *testing.T) {
	const msgOnly = "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"no search\"}]}]}}\n\n"
	const inProgress = "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"type\":\"web_search_call\",\"status\":\"in_progress\"}]}}\n\n"
	const missingStatus = "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"type\":\"web_search_call\"}]}}\n\n"
	const duplicateTerminal = "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"type\":\"web_search_call\",\"status\":\"completed\"}]}}\n\n" +
		"data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"type\":\"web_search_call\",\"status\":\"completed\"}]}}\n\n"
	cases := map[string]struct {
		status int
		body   string
	}{
		"3xx redirect":           {status: http.StatusFound, body: ""},
		"no web_search evidence": {status: http.StatusOK, body: msgOnly},
		"in_progress search":     {status: http.StatusOK, body: inProgress},
		"missing search status":  {status: http.StatusOK, body: missingStatus},
		"duplicate terminal":     {status: http.StatusOK, body: duplicateTerminal},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			stub := &alphaSearchUpstreamStub{status: tc.status, body: tc.body}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: stub}
			gctx, rec := alphaSearchPATContext(t)

			res, err := svc.ForwardAlphaSearch(context.Background(), gctx, alphaSearchPATAccount(), []byte(`{"model":"gpt-5.1"}`))
			require.Nil(t, res, "no billable result on a terminal failure")
			require.Error(t, err)
			var failover *UpstreamFailoverError
			require.ErrorAs(t, err, &failover)
			require.Empty(t, rec.Body.String(), "no downstream bytes")
		})
	}
}

func TestForwardAlphaSearch_PATOversizedStreamRemainsUncommitted(t *testing.T) {
	stub := &alphaSearchUpstreamStub{status: http.StatusOK, body: alphaSearchPATCompletedSSE}
	cfg := &config.Config{}
	cfg.Gateway.UpstreamResponseReadMaxBytes = int64(len(alphaSearchPATCompletedSSE) - 1)
	svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: stub}
	gctx, rec := alphaSearchPATContext(t)

	res, err := svc.ForwardAlphaSearch(t.Context(), gctx, alphaSearchPATAccount(), []byte(`{"model":"gpt-5.1"}`))
	require.Nil(t, res)
	var failover *UpstreamFailoverError
	require.ErrorAs(t, err, &failover)
	require.Equal(t, http.StatusBadGateway, failover.StatusCode)
	require.False(t, gctx.Writer.Written())
	require.Empty(t, rec.Body.String())
}

func TestForwardAlphaSearch_PATProtectedHeadersCannotBeOverridden(t *testing.T) {
	capture := &alphaSearchHeaderCaptureStub{alphaSearchUpstreamStub: alphaSearchUpstreamStub{status: http.StatusOK, body: alphaSearchPATCompletedSSE}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: capture}
	gctx, _ := alphaSearchPATContext(t)
	account := alphaSearchPATAccount()
	account.Credentials["chatgpt_account_id"] = "synthetic-account-id"
	account.Credentials["header_override_enabled"] = true
	account.Credentials["header_overrides"] = map[string]any{
		"Authorization":      "Bearer synthetic-override",
		"ChatGPT-Account-Id": "synthetic-other-account",
		"Cookie":             "synthetic=1",
	}

	res, err := svc.ForwardAlphaSearch(context.Background(), gctx, account, []byte(`{"model":"gpt-5.1"}`))
	require.NoError(t, err)
	require.NotNil(t, res)
	require.Equal(t, "Bearer "+alphaSearchPATSyntheticToken, capture.auth)
	require.Equal(t, "synthetic-account-id", capture.accountID)
	require.Empty(t, capture.cookie)
}

// alphaSearchHeaderCaptureStub records the headers that the fallback sends upstream.
type alphaSearchHeaderCaptureStub struct {
	alphaSearchUpstreamStub
	auth      string
	accountID string
	cookie    string
}

func (s *alphaSearchHeaderCaptureStub) Do(req *http.Request, proxyURL string, accountID int64, accountConcurrency int) (*http.Response, error) {
	s.auth = req.Header.Get("Authorization")
	s.accountID = req.Header.Get("ChatGPT-Account-Id")
	s.cookie = req.Header.Get("Cookie")
	return s.alphaSearchUpstreamStub.Do(req, proxyURL, accountID, accountConcurrency)
}

func TestForwardAlphaSearch_PATProxyIDWithoutLoadedProxyFailsOverBeforeDispatch(t *testing.T) {
	stub := &alphaSearchUpstreamStub{status: http.StatusOK, body: alphaSearchPATCompletedSSE}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: stub}
	gctx, rec := alphaSearchPATContext(t)
	account := alphaSearchPATAccount()
	proxyID := int64(9001)
	account.ProxyID = &proxyID
	account.Proxy = nil

	res, err := svc.ForwardAlphaSearch(context.Background(), gctx, account, []byte(`{"model":"gpt-5.1"}`))
	require.Nil(t, res)
	var failover *UpstreamFailoverError
	require.ErrorAs(t, err, &failover)
	require.Equal(t, 0, stub.calls, "no direct dispatch without the configured proxy")
	require.Empty(t, rec.Body.String())
}
