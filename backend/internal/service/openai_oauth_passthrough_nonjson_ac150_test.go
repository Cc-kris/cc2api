package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// V06-R74 / V06-AC150: a static synthetic OpenAI OAuth passthrough account
// receives HTTP 200 text/plain from the injected in-process upstream. The
// request goes through the real Forward path; no socket is opened.
const ac150OAuthForwardRaw = "ac150 oauth forward text/plain private-marker"

func ac150OAuthForwardAccount() *Account {
	return &Account{
		ID: 15150, Name: "ac150-oauth-forward", Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Concurrency: 1, Status: StatusActive, Schedulable: true, RateMultiplier: f64p(1),
		Credentials: map[string]any{"access_token": "synthetic-oauth-access", "chatgpt_account_id": "synthetic-account"},
		Extra:       map[string]any{"openai_passthrough": true},
	}
}

func ac150OAuthForwardResponse(body string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header: http.Header{
			"Content-Type": {"text/plain; charset=utf-8"},
			"X-Request-Id": {"req-ac150-oauth-forward"},
			"Retry-After":  {"20"},
		},
		Body: io.NopCloser(strings.NewReader(body)),
	}
}

func TestAC150OpenAIOAuthPassthroughForwardNonJSON2xxTypedFailover(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct{ name, body string }{
		{"text plain", ac150OAuthForwardRaw},
		{"empty", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			c.Request.Header.Set("User-Agent", "codex_cli_rs/0.1.0")
			upstream := &httpUpstreamRecorder{resp: ac150OAuthForwardResponse(tc.body)}
			svc := &OpenAIGatewayService{
				cfg:          &config.Config{Gateway: config.GatewayConfig{LogUpstreamErrorBody: true}},
				httpUpstream: upstream,
			}

			result, err := svc.Forward(context.Background(), c, ac150OAuthForwardAccount(),
				[]byte(`{"model":"gpt-5.4","stream":false,"input":"AC150 oauth forward synthetic"}`))

			require.Nil(t, result)
			var failover *UpstreamFailoverError
			require.ErrorAs(t, err, &failover, "non-JSON 2xx must surface a typed failover error")
			require.Len(t, upstream.requests, 1, "one dispatch; no same-account retry for a non-pool OAuth account")
			require.Equal(t, http.StatusBadGateway, failover.StatusCode)
			require.False(t, failover.RetryableOnSameAccount)
			require.False(t, c.Writer.Written(), "no client write before failover")
			require.Empty(t, rec.Body.String())
			require.Equal(t, "upstream_error", gjson.GetBytes(failover.ResponseBody, "error.type").String())
			require.NotContains(t, string(failover.ResponseBody), ac150OAuthForwardRaw)
			require.Equal(t, "req-ac150-oauth-forward", failover.ResponseHeaders.Get("X-Request-Id"))
			require.Equal(t, "20", failover.ResponseHeaders.Get("Retry-After"))

			v, ok := c.Get(OpsUpstreamErrorsKey)
			require.True(t, ok, "ops upstream error event must be recorded")
			events, ok := v.([]*OpsUpstreamErrorEvent)
			require.True(t, ok)
			require.Len(t, events, 1)
			require.Equal(t, "failover", events[0].Kind)
			require.Equal(t, http.StatusBadGateway, events[0].UpstreamStatusCode)
			require.True(t, events[0].Passthrough)
			require.Equal(t, "Upstream returned an invalid non-streaming response", events[0].Message, "must come from the non-stream handler")
			require.NotContains(t, events[0].Detail, ac150OAuthForwardRaw)
		})
	}
}

func TestAC150OpenAIOAuthPassthroughForwardNonJSON2xxRulePrecedesFailover(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name         string
		keyword      string
		wantFailover bool
	}{
		{name: "matching rule maps before failover", keyword: "invalid non-streaming response"},
		{name: "raw body marker cannot match", keyword: ac150OAuthForwardRaw, wantFailover: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			c.Request.Header.Set("User-Agent", "codex_cli_rs/0.1.0")
			rule := newNonFailoverPassthroughRule(http.StatusBadGateway, tc.keyword, http.StatusServiceUnavailable, "mapped oauth passthrough protocol error")
			rule.Platforms = []string{PlatformOpenAI}
			rules := &ErrorPassthroughService{}
			rules.setLocalCache([]*model.ErrorPassthroughRule{rule})
			BindErrorPassthroughService(c, rules)
			upstream := &httpUpstreamRecorder{resp: ac150OAuthForwardResponse(ac150OAuthForwardRaw)}
			svc := &OpenAIGatewayService{
				cfg:          &config.Config{Gateway: config.GatewayConfig{LogUpstreamErrorBody: true}},
				httpUpstream: upstream,
			}

			result, err := svc.Forward(context.Background(), c, ac150OAuthForwardAccount(),
				[]byte(`{"model":"gpt-5.4","stream":false,"input":"AC150 oauth rule synthetic"}`))

			require.Nil(t, result)
			require.Error(t, err)
			var failover *UpstreamFailoverError
			if tc.wantFailover {
				require.ErrorAs(t, err, &failover)
				require.Equal(t, http.StatusBadGateway, failover.StatusCode)
				require.False(t, c.Writer.Written())
				return
			}
			require.NotErrorAs(t, err, &failover, "matched rule must not be replaced by a failover")
			require.Equal(t, http.StatusServiceUnavailable, rec.Code)
			require.Equal(t, "mapped oauth passthrough protocol error", gjson.GetBytes(rec.Body.Bytes(), "error.message").String())
			require.NotContains(t, rec.Body.String(), ac150OAuthForwardRaw)
		})
	}
}
