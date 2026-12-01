//go:build unit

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

// TestAnthropicLongContextSuffixForwardDispatch runs the real Forward path for
// an Anthropic API-key account with an in-process upstream recorder. A repeated
// terminal "[1m]" suffix must be stripped during parse, before model mapping,
// so the body that reaches the upstream carries only the mapped or original base model.
func TestAnthropicLongContextSuffixForwardDispatch(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const incoming = `{"model":"claude-sonnet-4-6[1m][1m]","max_tokens":16,"stream":false,"messages":[{"role":"user","content":"hi"}]}`
	const okResponse = `{"id":"msg_t68","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":1,"output_tokens":1}}`
	const mappedModel = "claude-sonnet-4-5-20250929"

	for _, tc := range []struct {
		name        string
		passthrough bool
		mapped      bool
		wantModel   string
	}{
		{name: "passthrough_unmapped", passthrough: true, wantModel: "claude-sonnet-4-6"},
		{name: "passthrough_mapped", passthrough: true, mapped: true, wantModel: mappedModel},
		{name: "standard_unmapped", passthrough: false, wantModel: "claude-sonnet-4-6"},
		{name: "standard_mapped", passthrough: false, mapped: true, wantModel: mappedModel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := newAnthropicAPIKeyAccountForTest()
			account.Credentials["api_key"] = "fixture-not-a-real-key"
			account.Credentials["base_url"] = "https://anthropic.fixture.invalid"
			account.Extra["anthropic_passthrough"] = tc.passthrough
			if tc.mapped {
				account.Credentials["model_mapping"] = map[string]any{"claude-sonnet-4-6": mappedModel}
			}

			upstream := &anthropicHTTPUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(okResponse)),
			}}
			cfg := &config.Config{}
			svc := &GatewayService{cfg: cfg, httpUpstream: upstream, rateLimitService: &RateLimitService{cfg: cfg}}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

			parsed, err := ParseGatewayRequest([]byte(incoming), PlatformAnthropic)
			require.NoError(t, err)
			require.Equal(t, "claude-sonnet-4-6", parsed.Model)
			parsed.SessionContext = &SessionContext{ClientIP: "192.0.2.1", UserAgent: "fixture/1.0", APIKeyID: 123}

			result, err := svc.Forward(context.Background(), c, account, parsed)
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, 1, upstream.calls)
			require.NotNil(t, upstream.lastReq)
			require.NotContains(t, string(upstream.lastBody), "[1m]")
			require.Equal(t, tc.wantModel, gjson.GetBytes(upstream.lastBody, "model").String())
		})
	}
}
