package service

import (
	"context"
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

func TestSanitizeOpenAIAlphaSearchBody_RemovesResponsesOnlyFields(t *testing.T) {
	body := []byte(`{"id":"search-session","store":false,"prompt_cache_key":"cache","prompt_cache_retention":"24h","commands":{"search_query":[{"q":"news"}]}}`)

	normalized, err := sanitizeOpenAIAlphaSearchBody(body)
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(normalized, "store").Exists())
	require.False(t, gjson.GetBytes(normalized, "prompt_cache_key").Exists())
	require.False(t, gjson.GetBytes(normalized, "prompt_cache_retention").Exists())
	require.Equal(t, "news", gjson.GetBytes(normalized, "commands.search_query.0.q").String())
	require.Equal(t, "search-session", gjson.GetBytes(normalized, "id").String())
}

func TestSanitizeOpenAIAlphaSearchBody_PreservesRawWhenUnchanged(t *testing.T) {
	body := []byte(`{"id":"s",  "commands":{"q":"news"}}`)

	out, err := sanitizeOpenAIAlphaSearchBody(body)
	require.NoError(t, err)
	require.Equal(t, body, out)
	require.Equal(t, &body[0], &out[0], "unchanged body must return the original slice")
}

func TestSanitizeOpenAIAlphaSearchBody_PassesThroughNonObjectAndEmpty(t *testing.T) {
	for _, body := range [][]byte{nil, []byte(`not json`), []byte(`["store"]`), []byte(`null`)} {
		out, err := sanitizeOpenAIAlphaSearchBody(body)
		require.NoError(t, err)
		require.Equal(t, body, out)
	}
}

func TestOpenAIAlphaSearchURL_SelectsByAccountType(t *testing.T) {
	svc := &OpenAIGatewayService{cfg: &config.Config{}}

	u, err := svc.openAIAlphaSearchURL(&Account{Type: AccountTypeOAuth})
	require.NoError(t, err)
	require.Equal(t, chatgptCodexAlphaSearchURL, u)

	u, err = svc.openAIAlphaSearchURL(&Account{Type: AccountTypeAPIKey})
	require.NoError(t, err)
	require.Equal(t, openAIPlatformAlphaSearchURL, u)

	_, err = svc.openAIAlphaSearchURL(&Account{Type: "unknown"})
	require.Error(t, err)

	_, err = svc.openAIAlphaSearchURL(nil)
	require.Error(t, err)
}

func TestOpenAIAlphaSearchURL_APIKeyBaseURLIsValidated(t *testing.T) {
	svc := &OpenAIGatewayService{cfg: &config.Config{}}
	svc.cfg.Security.URLAllowlist.Enabled = false

	account := &Account{
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"base_url": "https://gateway.example.test/v1"},
	}
	u, err := svc.openAIAlphaSearchURL(account)
	require.NoError(t, err)
	require.Equal(t, "https://gateway.example.test/v1/alpha/search", u)
}

func TestBuildOpenAIAlphaSearchRequest_OAuthNativeShape(t *testing.T) {
	svc := &OpenAIGatewayService{cfg: &config.Config{}}
	gctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	gctx.Request = httptest.NewRequest(http.MethodPost, "/alpha/search?trace=1", nil)
	gctx.Request.Header.Set("OpenAI-Beta", "responses=v1")
	gctx.Request.Header.Set("Session_ID", "sess")
	gctx.Request.Header.Set("X-Codex-Turn-State", "state")

	body := []byte(`{"model":"gpt-5","commands":{"q":"news"}}`)
	req, err := svc.buildOpenAIAlphaSearchRequest(context.Background(), gctx, &Account{Type: AccountTypeOAuth}, body, "synthetic-token")
	require.NoError(t, err)

	require.Equal(t, http.MethodPost, req.Method)
	require.Equal(t, "chatgpt.com", req.Host)
	require.Equal(t, "https", req.URL.Scheme)
	require.Equal(t, "chatgpt.com", req.URL.Host)
	require.Equal(t, "/backend-api/codex/alpha/search", req.URL.Path)
	require.Equal(t, "1", req.URL.Query().Get("trace"))
	require.Equal(t, "Bearer synthetic-token", req.Header.Get("Authorization"))
	require.Equal(t, "application/json", req.Header.Get("Content-Type"))
	require.Equal(t, "application/json", req.Header.Get("Accept"))
	require.Empty(t, req.Header.Get("OpenAI-Beta"))
	require.Empty(t, req.Header.Get("Session_ID"))
	require.Empty(t, req.Header.Get("X-Codex-Turn-State"))
}

func TestBuildOpenAIAlphaSearchRequest_RejectsMissingInputs(t *testing.T) {
	svc := &OpenAIGatewayService{cfg: &config.Config{}}
	ctx := context.Background()
	oauth := &Account{Type: AccountTypeOAuth}

	_, err := svc.buildOpenAIAlphaSearchRequest(ctx, nil, nil, []byte(`{}`), "t")
	require.Error(t, err)

	_, err = svc.buildOpenAIAlphaSearchRequest(ctx, nil, oauth, []byte(`{}`), "  ")
	require.Error(t, err)
}

type alphaSearchUpstreamStub struct {
	status   int
	body     string
	calls    int
	lastAuth string
	lastBody []byte
	lastURL  string
}

func (s *alphaSearchUpstreamStub) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return s.Do(req, proxyURL, accountID, accountConcurrency)
}

func (s *alphaSearchUpstreamStub) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	s.calls++
	s.lastAuth = req.Header.Get("Authorization")
	s.lastURL = req.URL.String()
	if req.Body != nil {
		buf := new(strings.Builder)
		_, _ = io.Copy(buf, req.Body)
		s.lastBody = []byte(buf.String())
	}
	return &http.Response{
		StatusCode: s.status,
		Header:     http.Header{"Content-Type": []string{"application/json"}, "X-Request-Id": []string{"req-synthetic-1"}},
		Body:       io.NopCloser(strings.NewReader(s.body)),
	}, nil
}

func TestForwardAlphaSearch_OAuthSuccessCountsOneWebSearch(t *testing.T) {
	stub := &alphaSearchUpstreamStub{status: http.StatusOK, body: `{"results":[]}`}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: stub}
	account := &Account{
		ID: 7, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Credentials: map[string]any{"access_token": "synthetic-access-token"},
	}
	rec := httptest.NewRecorder()
	gctx, _ := gin.CreateTestContext(rec)
	gctx.Request = httptest.NewRequest(http.MethodPost, "/alpha/search", nil)

	body := []byte(`{"model":"gpt-5.1","store":false,"prompt_cache_key":"k","commands":{"search_query":[{"q":"news"}]}}`)
	res, err := svc.ForwardAlphaSearch(context.Background(), gctx, account, body)
	require.NoError(t, err)
	require.NotNil(t, res)
	require.Equal(t, 1, res.WebSearchCalls)
	require.Equal(t, "gpt-5.1", res.Model)
	require.Equal(t, "req-synthetic-1", res.RequestID)
	require.Equal(t, 1, stub.calls)
	require.Equal(t, "Bearer synthetic-access-token", stub.lastAuth)
	require.Equal(t, chatgptCodexAlphaSearchURL, stub.lastURL)
	require.False(t, gjson.GetBytes(stub.lastBody, "store").Exists())
	require.False(t, gjson.GetBytes(stub.lastBody, "prompt_cache_key").Exists())
	require.Equal(t, "news", gjson.GetBytes(stub.lastBody, "commands.search_query.0.q").String())
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, `{"results":[]}`, rec.Body.String())
	require.Equal(t, "synthetic-access-token", account.Credentials["access_token"])
}

func TestForwardAlphaSearch_UnsupportedAccountTypeFailsBeforeCredentialUse(t *testing.T) {
	stub := &alphaSearchUpstreamStub{status: http.StatusOK, body: `{}`}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: stub}
	account := &Account{
		ID: 8, Platform: PlatformOpenAI, Type: "unknown",
		Credentials: map[string]any{"access_token": "synthetic-access-token"},
	}
	gctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	gctx.Request = httptest.NewRequest(http.MethodPost, "/alpha/search", nil)

	res, err := svc.ForwardAlphaSearch(context.Background(), gctx, account, []byte(`{"model":"gpt-5.1"}`))
	require.Error(t, err)
	require.Nil(t, res)
	require.Equal(t, 0, stub.calls)
	require.Equal(t, map[string]any{"access_token": "synthetic-access-token"}, account.Credentials)
}

func TestForwardAlphaSearch_RequiresModel(t *testing.T) {
	stub := &alphaSearchUpstreamStub{status: http.StatusOK, body: `{}`}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: stub}
	account := &Account{ID: 9, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Credentials: map[string]any{"access_token": "synthetic-access-token"}}
	gctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	gctx.Request = httptest.NewRequest(http.MethodPost, "/alpha/search", nil)

	res, err := svc.ForwardAlphaSearch(context.Background(), gctx, account, []byte(`{"commands":{}}`))
	require.Error(t, err)
	require.Nil(t, res)
	require.Equal(t, 0, stub.calls)
}
