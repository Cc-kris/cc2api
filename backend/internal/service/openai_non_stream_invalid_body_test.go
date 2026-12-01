package service

import (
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

// Ordinary non-stream 2xx bodies that are neither JSON nor SSE must become a
// typed 502 failover before any client write. The raw body must not leak.
func TestOpenAINonStreamingInvalidBodyTypedFailoverBeforeWrite(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const raw = "raw upstream plain text secret-marker"
	for _, tt := range []struct{ name, body string }{
		{"text plain", raw},
		{"empty", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			resp := &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(tt.body)),
				Header:     http.Header{"Content-Type": {"text/plain"}, "X-Request-Id": {"req-fixture"}, "Retry-After": {"30"}},
			}
			svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{LogUpstreamErrorBody: true}}}
			account := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}

			result, err := svc.handleNonStreamingResponse(c.Request.Context(), resp, c, account, "model", "model")

			require.Nil(t, result)
			var failover *UpstreamFailoverError
			require.ErrorAs(t, err, &failover)
			require.Equal(t, http.StatusBadGateway, failover.StatusCode)
			require.False(t, c.Writer.Written(), "no client write before failover")
			require.Empty(t, rec.Body.String())
			require.Equal(t, "upstream_error", gjson.GetBytes(failover.ResponseBody, "error.type").String())
			require.NotContains(t, string(failover.ResponseBody), raw)
			require.Equal(t, "req-fixture", failover.ResponseHeaders.Get("X-Request-Id"))
			require.Equal(t, "30", failover.ResponseHeaders.Get("Retry-After"))
			detail := c.GetString(OpsUpstreamErrorDetailKey)
			require.Equal(t, "Upstream returned an invalid non-streaming response", gjson.Get(detail, "error.message").String())
			require.NotContains(t, detail, raw)
			events, ok := c.Get(OpsUpstreamErrorsKey)
			require.True(t, ok)
			opsEvents, ok := events.([]*OpsUpstreamErrorEvent)
			require.True(t, ok)
			require.Len(t, opsEvents, 1)
			require.Equal(t, detail, opsEvents[0].Detail)
			require.Empty(t, opsEvents[0].UpstreamResponseBody)
		})
	}
}

func TestOpenAINonStreamingInvalidBodyPolicyAndScope(t *testing.T) {
	for _, tc := range []struct {
		name, platform string
		committed      bool
		wantMapped     bool
	}{
		{name: "OpenAI rule precedes failover", platform: PlatformOpenAI, wantMapped: true},
		{name: "Grok preserves previous behavior", platform: PlatformGrok},
		{name: "committed response is not rewritten", platform: PlatformOpenAI, committed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const raw = "fixture private upstream body"
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			if tc.committed {
				c.String(http.StatusOK, "previous output")
			}
			rule := newNonFailoverPassthroughRule(http.StatusBadGateway, "invalid non-streaming response", http.StatusServiceUnavailable, "mapped protocol error")
			rule.Platforms = []string{PlatformOpenAI}
			rules := &ErrorPassthroughService{}
			rules.setLocalCache([]*model.ErrorPassthroughRule{rule})
			BindErrorPassthroughService(c, rules)
			resp := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(raw))}
			svc := &OpenAIGatewayService{cfg: &config.Config{}}
			account := &Account{Platform: tc.platform, Type: AccountTypeAPIKey}
			result, err := svc.handleNonStreamingResponse(c.Request.Context(), resp, c, account, "model", "model")
			require.Nil(t, result)
			require.Error(t, err)
			var failover *UpstreamFailoverError
			require.NotErrorAs(t, err, &failover)
			switch {
			case tc.wantMapped:
				require.Equal(t, http.StatusServiceUnavailable, rec.Code)
				require.Equal(t, "mapped protocol error", gjson.GetBytes(rec.Body.Bytes(), "error.message").String())
			case tc.committed:
				require.Equal(t, "previous output", rec.Body.String())
			default:
				require.False(t, c.Writer.Written())
			}
			require.NotContains(t, rec.Body.String(), raw)
		})
	}
}

// Passthrough non-stream 2xx bodies that are neither JSON nor SSE must follow
// the same typed 502 failover and rule-precedence contract as standard Responses
// on both OAuth and API Key OpenAI accounts (V06-T66 / AC150).
func TestOpenAINonStreamingPassthroughInvalidBodyTypedFailover(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const raw = "raw passthrough upstream plain text secret-marker"
	for _, auth := range []string{AccountTypeOAuth, AccountTypeAPIKey} {
		for _, tt := range []struct{ name, body string }{
			{"text plain", raw},
			{"empty", ""},
		} {
			t.Run(auth+"/"+tt.name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				resp := &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(tt.body)),
					Header:     http.Header{"Content-Type": {"text/plain"}, "X-Request-Id": {"req-pt-fixture"}, "Retry-After": {"45"}},
				}
				svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{LogUpstreamErrorBody: true}}}
				account := &Account{ID: 15071, Platform: PlatformOpenAI, Type: auth}

				result, err := svc.handleNonStreamingResponsePassthrough(c.Request.Context(), resp, c, "gpt-5.4", "gpt-5.4", account)

				require.Nil(t, result)
				var failover *UpstreamFailoverError
				require.ErrorAs(t, err, &failover)
				require.Equal(t, http.StatusBadGateway, failover.StatusCode)
				require.False(t, c.Writer.Written(), "no client write before failover")
				require.Empty(t, rec.Body.String())
				require.Equal(t, "upstream_error", gjson.GetBytes(failover.ResponseBody, "error.type").String())
				require.NotContains(t, string(failover.ResponseBody), raw)
				require.Equal(t, "req-pt-fixture", failover.ResponseHeaders.Get("X-Request-Id"))
				require.Equal(t, "45", failover.ResponseHeaders.Get("Retry-After"))
				detail := c.GetString(OpsUpstreamErrorDetailKey)
				require.Equal(t, "Upstream returned an invalid non-streaming response", gjson.Get(detail, "error.message").String())
				require.NotContains(t, detail, raw)
				events, ok := c.Get(OpsUpstreamErrorsKey)
				require.True(t, ok)
				opsEvents, ok := events.([]*OpsUpstreamErrorEvent)
				require.True(t, ok)
				require.Len(t, opsEvents, 1)
				require.True(t, opsEvents[0].Passthrough)
				require.Equal(t, detail, opsEvents[0].Detail)
				require.Empty(t, opsEvents[0].UpstreamResponseBody)
			})
		}
	}

	t.Run("matching rule precedes passthrough failover", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		rule := newNonFailoverPassthroughRule(http.StatusBadGateway, "invalid non-streaming response", http.StatusServiceUnavailable, "mapped passthrough protocol error")
		rule.Platforms = []string{PlatformOpenAI}
		rules := &ErrorPassthroughService{}
		rules.setLocalCache([]*model.ErrorPassthroughRule{rule})
		BindErrorPassthroughService(c, rules)
		resp := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(raw))}
		svc := &OpenAIGatewayService{cfg: &config.Config{}}
		account := &Account{ID: 15072, Platform: PlatformOpenAI, Type: AccountTypeOAuth}

		result, err := svc.handleNonStreamingResponsePassthrough(c.Request.Context(), resp, c, "gpt-5.4", "gpt-5.4", account)
		require.Nil(t, result)
		require.Error(t, err)
		var failover *UpstreamFailoverError
		require.NotErrorAs(t, err, &failover)
		require.Equal(t, http.StatusServiceUnavailable, rec.Code)
		require.Equal(t, "mapped passthrough protocol error", gjson.GetBytes(rec.Body.Bytes(), "error.message").String())
		require.NotContains(t, rec.Body.String(), raw)
	})
}
