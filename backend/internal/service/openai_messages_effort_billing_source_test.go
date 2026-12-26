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
	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestMessagesEffortBillingUsesFinalForwardedBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tests := []struct {
		name     string
		effort   string
		max      string
		mappings []ReasoningEffortMapping
		want     string
	}{
		{name: "explicit_cap", effort: "high", max: "medium", want: "medium"},
		{name: "explicit_map", effort: "high", max: "medium", mappings: []ReasoningEffortMapping{{From: "high", To: "low"}}, want: "low"},
		{name: "omitted", max: "low", want: "low"},
		{name: "omitted_map_then_cap", max: "high", mappings: []ReasoningEffortMapping{{From: "medium", To: "xhigh"}}, want: "high"},
		{name: "omitted_map", max: "high", mappings: []ReasoningEffortMapping{{From: "medium", To: "low"}}, want: "low"},
		{name: "control", effort: "high", max: "high", want: "high"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			input := `"output_config":{"effort":"` + tc.effort + `"},`
			if tc.effort == "" {
				input = ""
			}
			body := []byte(`{"model":"public-model","max_tokens":64,"stream":true,` + input + `"messages":[{"role":"user","content":"hello"}]}`)
			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}, "X-Request-Id": {"req-messages-effort"}},
				Body: io.NopCloser(strings.NewReader(strings.Join([]string{
					`data: {"type":"response.completed","response":{"id":"resp_messages_effort","status":"completed","output":[],"usage":{"input_tokens":21,"output_tokens":8}}}`,
					"", "data: [DONE]", "",
				}, "\n"))),
			}}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			account := ac102APIKeyAccount(openai_compat.ResponsesSupportModeForceResponses, true)
			account.Credentials["base_url"] = "https://upstream.example"
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			ctx := WithCompositeRouteDecision(c.Request.Context(), 7, "public-model", CompositeRouteDecision{
				Matched: true, TargetPlatform: PlatformOpenAI, UpstreamModel: "gpt-4o",
			})
			ctx = WithOpenAIReasoningEffortPolicy(ctx, tc.max, tc.mappings, ReasoningEffortOverLimitDowngrade)

			result, err := svc.ForwardAsAnthropic(ctx, c, account, body, "", "gpt-4o")
			require.NoError(t, err)
			require.NotNil(t, result)
			forwarded := gjson.GetBytes(upstream.lastBody, "reasoning.effort").String()
			require.Equal(t, tc.want, forwarded)
			require.Equal(t, forwarded, openAIResultReasoningEffort(result))
		})
	}
}

func TestMessagesEffortBillingServiceTierUsesFinalForwardedBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := []byte(`{"model":"public-model","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hello"}]}`)
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}, "X-Request-Id": {"req-messages-tier"}},
		Body: io.NopCloser(strings.NewReader(strings.Join([]string{
			`data: {"type":"response.completed","response":{"id":"resp_messages_tier","status":"completed","output":[],"usage":{"input_tokens":21,"output_tokens":8}}}`,
			"", "data: [DONE]", "",
		}, "\n"))),
	}}
	settings := openAIFastFilterPriorityPolicy()
	svc := newOpenAIGatewayServiceWithSettings(t, settings)
	svc.cfg = &config.Config{}
	svc.httpUpstream = upstream
	account := ac102APIKeyAccount(openai_compat.ResponsesSupportModeForceResponses, true)
	account.Credentials["base_url"] = "https://upstream.example"
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	c.Request.Header.Set("anthropic-beta", claude.BetaFastMode)
	ctx := WithCompositeRouteDecision(c.Request.Context(), 7, "public-model", CompositeRouteDecision{
		Matched: true, TargetPlatform: PlatformOpenAI, UpstreamModel: "gpt-4o",
	})
	// The Anthropic beta injects priority into the request body; the configured
	// global filter removes it before forwarding, which must leave billing untiered.
	ctx = context.WithValue(ctx, ctxkey.Group, &Group{ID: 7, Platform: PlatformOpenAI})

	result, err := svc.ForwardAsAnthropic(ctx, c, account, body, "", "gpt-4o")
	require.NoError(t, err)
	require.NotNil(t, result)
	forwardedTier := extractOpenAIServiceTierFromBody(upstream.lastBody)
	require.Nil(t, forwardedTier)
	require.Nil(t, result.ServiceTier)
	require.Equal(t, "", gjson.GetBytes(upstream.lastBody, "service_tier").String())
}
